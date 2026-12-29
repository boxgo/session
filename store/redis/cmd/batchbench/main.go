// Command batchbench compares sequential Manager calls with same-user Batch.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/boxgo/session"
	sessredis "github.com/boxgo/session/store/redis"
	"github.com/redis/go-redis/v9"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context) (runErr error) {
	workers := flag.Int("workers", 32, "number of concurrent callers")
	calls := flag.Int("calls", 8000, "calls per comparison phase")
	addrs := flag.String("addrs", "", "comma-separated Redis cluster endpoints")
	prefix := flag.String("prefix", "", "unique Redis namespace sessionbatch-<16 lowercase hex digits>")
	flag.Parse()
	if *workers < 1 || *workers > 512 || *calls < 1 {
		return errors.New("workers must be in 1..512 and calls positive")
	}
	if *addrs == "" || !regexp.MustCompile(`^sessionbatch-[0-9a-f]{16}$`).MatchString(*prefix) {
		return errors.New("Redis requires -addrs and a unique -prefix sessionbatch-<16 lowercase hex digits>")
	}
	password := os.Getenv("SESSION_BENCH_REDIS_PASSWORD")
	if password == "" {
		line, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
		if err != nil {
			return err
		}
		password = strings.TrimRight(string(line), "\r\n")
	}

	client := redis.NewClusterClient(&redis.ClusterOptions{
		Addrs:                 strings.Split(*addrs, ","),
		Password:              password,
		MaxRetries:            -1,
		MaxRedirects:          -1,
		ContextTimeoutEnabled: true,
	})
	defer client.Close()

	prefixA, prefixB := *prefix+":a", *prefix+":b"
	if err := ensureEmpty(ctx, client, prefixA, prefixB); err != nil {
		return err
	}
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		if err := cleanNamespaces(cleanCtx, client, prefixA, prefixB); err != nil {
			runErr = fmt.Errorf("run status %v; namespace cleanup failed: %w", runErr, err)
		}
	}()

	accounts := session.NewManager(sessredis.NewRedisStore(client, prefixA))
	credentials := session.NewManager(sessredis.NewRedisStore(client, prefixB))
	group, err := session.NewGroup(accounts, credentials)
	if err != nil {
		return err
	}

	emit(map[string]interface{}{
		"event": "config", "backend": "redis", "workers": *workers, "calls": *calls,
		"go": runtime.Version(), "gomaxprocs": runtime.GOMAXPROCS(0), "prefix": *prefix,
	})

	if err := measure(ctx, "seq_create_open", *workers, *calls, func(i int) error {
		uid := fmt.Sprintf("u%d", i)
		cred, err := credentials.Create(ctx, uid, time.Hour, 24*time.Hour, nil)
		if err != nil {
			return err
		}
		_, err = accounts.Create(ctx, uid, time.Hour, time.Hour, map[string]string{"ticket": cred.ID})
		return err
	}); err != nil {
		return err
	}
	if err := measure(ctx, "batch_create_open", *workers, *calls, func(i int) error {
		uid := fmt.Sprintf("b%d", i)
		return group.Batch(ctx, uid, func(tx *session.Batch) error {
			cred, err := tx.Create(credentials, time.Hour, 24*time.Hour, nil)
			if err != nil {
				return err
			}
			_, err = tx.Create(accounts, time.Hour, time.Hour, map[string]string{"ticket": cred.ID})
			return err
		})
	}); err != nil {
		return err
	}

	credIDs := make([]string, *calls)
	acctIDs := make([]string, *calls)
	for i := 0; i < *calls; i++ {
		uid := fmt.Sprintf("u%d", i)
		creds, err := credentials.ListByUser(ctx, uid, false)
		if err != nil || len(creds) != 1 {
			return fmt.Errorf("seed cred %s: %v %d", uid, err, len(creds))
		}
		accts, err := accounts.ListByUser(ctx, uid, false)
		if err != nil || len(accts) != 1 {
			return fmt.Errorf("seed acct %s: %v %d", uid, err, len(accts))
		}
		credIDs[i], acctIDs[i] = creds[0].ID, accts[0].ID
	}
	if err := measure(ctx, "seq_get_refresh", *workers, *calls, func(i int) error {
		if _, err := credentials.Get(ctx, credIDs[i], true); err != nil {
			return err
		}
		_, err := accounts.Refresh(ctx, acctIDs[i], time.Hour, time.Hour)
		return err
	}); err != nil {
		return err
	}
	if err := measure(ctx, "batch_get_refresh", *workers, *calls, func(i int) error {
		uid := fmt.Sprintf("u%d", i)
		return group.Batch(ctx, uid, func(tx *session.Batch) error {
			if _, err := tx.Get(credentials, credIDs[i], true); err != nil {
				return err
			}
			return tx.Refresh(accounts, acctIDs[i], time.Hour, time.Hour)
		})
	}); err != nil {
		return err
	}
	return measure(ctx, "batch_preload_refresh", *workers, *calls, func(i int) error {
		uid := fmt.Sprintf("u%d", i)
		return group.Batch(ctx, uid, func(tx *session.Batch) error {
			if err := tx.Preload(session.Ref(credentials, credIDs[i]), session.Ref(accounts, acctIDs[i])); err != nil {
				return err
			}
			if _, err := tx.Get(credentials, credIDs[i], true); err != nil {
				return err
			}
			return tx.Refresh(accounts, acctIDs[i], time.Hour, time.Hour)
		})
	})
}

func measure(ctx context.Context, name string, workers, n int, op func(int) error) error {
	durations := make([]time.Duration, n)
	var failed int
	var first error
	var mu sync.Mutex
	start := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := w; i < n && ctx.Err() == nil; i += workers {
				t := time.Now()
				err := op(i)
				durations[i] = time.Since(t)
				if err != nil {
					mu.Lock()
					failed++
					if first == nil {
						first = err
					}
					mu.Unlock()
					return
				}
			}
		}(w)
	}
	wg.Wait()
	elapsed := time.Since(start)
	if first == nil {
		first = ctx.Err()
	}
	if first != nil {
		return fmt.Errorf("%s: %w", name, first)
	}
	times := append([]time.Duration(nil), durations...)
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	pct := func(p int) float64 {
		return float64(times[(len(times)*p+99)/100-1]) / float64(time.Microsecond)
	}
	ok := n - failed
	rate := 0.0
	if elapsed > 0 {
		rate = float64(ok) / elapsed.Seconds()
	}
	emit(map[string]interface{}{
		"event": "phase", "op": name, "ok": ok, "errors": failed, "seconds": elapsed.Seconds(),
		"ops_per_sec": rate, "p50_us": pct(50), "p95_us": pct(95), "p99_us": pct(99),
	})
	return nil
}

func emit(value interface{}) {
	if err := json.NewEncoder(os.Stdout).Encode(value); err != nil {
		panic(err)
	}
}

func ensureEmpty(ctx context.Context, c *redis.ClusterClient, prefixes ...string) error {
	for _, prefix := range prefixes {
		n, err := namespaceKeys(ctx, c, prefix, false)
		if err != nil {
			return err
		}
		if n != 0 {
			return fmt.Errorf("namespace %s already contains %d keys", prefix, n)
		}
	}
	return nil
}

func cleanNamespaces(ctx context.Context, c *redis.ClusterClient, prefixes ...string) error {
	var matched int64
	for pass := 0; pass < 3; pass++ {
		left := int64(0)
		for _, prefix := range prefixes {
			n, err := namespaceKeys(ctx, c, prefix, true)
			if err != nil {
				return err
			}
			matched += n
			remain, err := namespaceKeys(ctx, c, prefix, false)
			if err != nil {
				return err
			}
			left += remain
		}
		if left == 0 {
			emit(map[string]interface{}{"event": "cleanup", "matched": matched, "remaining": left})
			return nil
		}
	}
	return fmt.Errorf("keys remain in batchbench namespaces")
}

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
