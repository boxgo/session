package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/redis/go-redis/v9"
)

// All benchmark keys, including bucket-local indexes, share the validated prefix.
func namespaceKeys(ctx context.Context, c *redis.ClusterClient, prefix string, remove bool) (int64, error) {
	var mu sync.Mutex
	var total int64
	err := c.ForEachMaster(ctx, func(ctx context.Context, node *redis.Client) error {
		var found int64
		var cursor uint64
		for {
			keys, next, err := node.Scan(ctx, cursor, prefix+":*", 1000).Result()
			if err != nil {
				return err
			}
			found += int64(len(keys))
			if remove && len(keys) > 0 {
				cmds := node.Pipeline()
				for _, key := range keys {
					cmds.Unlink(ctx, key)
				}
				if _, err := cmds.Exec(ctx); err != nil {
					return err
				}
			}
			cursor = next
			if cursor == 0 {
				break
			}
		}
		mu.Lock()
		total += found
		mu.Unlock()
		return nil
	})
	return total, err
}

func cleanNamespace(ctx context.Context, c *redis.ClusterClient, prefix string) error {
	var matched int64
	for pass := 0; pass < 3; pass++ {
		n, err := namespaceKeys(ctx, c, prefix, true)
		if err != nil {
			return err
		}
		matched += n
		left, err := namespaceKeys(ctx, c, prefix, false)
		if err != nil {
			return err
		}
		if left == 0 {
			emit(map[string]interface{}{"event": "cleanup", "prefix": prefix, "matched": matched, "remaining": left})
			return nil
		}
	}
	return fmt.Errorf("keys remain in benchmark namespace %s", prefix)
}

func infoNumber(info, field string) (int64, error) {
	for _, line := range strings.Split(info, "\n") {
		if strings.HasPrefix(line, field+":") {
			return strconv.ParseInt(strings.TrimSpace(line[len(field)+1:]), 10, 64)
		}
	}
	return 0, fmt.Errorf("%s missing from Redis INFO", field)
}

// Sum process CPU time across the primaries, including concurrent cluster traffic.
func primaryCPUSeconds(ctx context.Context, c *redis.ClusterClient) (float64, error) {
	var mu sync.Mutex
	var total float64
	err := c.ForEachMaster(ctx, func(ctx context.Context, node *redis.Client) error {
		info, err := node.Info(ctx, "cpu").Result()
		if err != nil {
			return err
		}
		var seconds float64
		var fields int
		for _, line := range strings.Split(info, "\n") {
			key, raw, _ := strings.Cut(line, ":")
			if key == "used_cpu_sys" || key == "used_cpu_user" {
				value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
				if err != nil {
					return err
				}
				seconds += value
				fields++
			}
		}
		if fields != 2 {
			return fmt.Errorf("missing Redis CPU counters on %s", node.Options().Addr)
		}
		mu.Lock()
		total += seconds
		mu.Unlock()
		return nil
	})
	return total, err
}

// Check each primary before writing and after every 5,000 completed Opens.
func checkHeadroom(ctx context.Context, c *redis.ClusterClient, baseline map[string]int64, users int) error {
	var mu sync.Mutex
	var sum, peak int64
	var nodes int
	err := c.ForEachMaster(ctx, func(ctx context.Context, node *redis.Client) error {
		pipe := node.Pipeline()
		memory := pipe.Info(ctx, "memory")
		stats := pipe.Info(ctx, "stats")
		if _, err := pipe.Exec(ctx); err != nil {
			return err
		}
		used, err := infoNumber(memory.Val(), "used_memory")
		if err != nil {
			return err
		}
		limit, err := infoNumber(memory.Val(), "maxmemory")
		if err != nil {
			return err
		}
		evicted, err := infoNumber(stats.Val(), "evicted_keys")
		if err != nil {
			return err
		}
		addr := node.Options().Addr
		mu.Lock()
		nodes++
		sum += used
		if used > peak {
			peak = used
		}
		base, ok := baseline[addr]
		if !ok {
			baseline[addr] = evicted
		}
		mu.Unlock()
		if ok && base != evicted {
			return fmt.Errorf("Redis eviction counter on %s changed from %d to %d", addr, base, evicted)
		}
		if limit <= 0 || used >= limit-limit/5 {
			return fmt.Errorf("insufficient measured Redis headroom on %s: used %d maxmemory %d", addr, used, limit)
		}
		return nil
	})
	if users >= 0 && err == nil {
		emit(map[string]interface{}{"event": "redis_footprint", "users": users, "sessions": users * perUser, "primaries": nodes, "sum_primary_used_bytes": sum, "max_primary_used_bytes": peak})
	}
	return err
}
