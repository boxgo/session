// Command sessionbench runs the same closed-loop workload against both session stores.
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
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/boxgo/session"
	"github.com/boxgo/session/store/memory"
	sessredis "github.com/boxgo/session/store/redis"
	"github.com/redis/go-redis/v9"
)

const perUser = 5

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context) (runErr error) {
	backend := flag.String("backend", "memory", "memory or redis (cluster)")
	workers := flag.Int("workers", 32, "number of concurrent callers")
	samples := flag.Int("samples", 5000, "max calls per read or refresh phase")
	users := flag.String("users", "1000,10000,100000", "increasing user counts (five sessions per user)")
	addrs := flag.String("addrs", "", "comma-separated Redis cluster endpoints")
	prefix := flag.String("prefix", "", "unique Redis namespace sessionbench-<16 lowercase hex digits>")
	cleanup := flag.Bool("cleanup-only", false, "remove only the supplied benchmark namespace")
	codecName := flag.String("codec", "json", "redis codec: json, sonic, or msgpack")
	flag.Parse()
	if *workers < 1 || *workers > 512 || *samples < 1 {
		return errors.New("workers must be in 1..512 and samples positive")
	}
	var levels []int
	last := 0
	for _, s := range strings.Split(*users, ",") {
		n, err := strconv.Atoi(s)
		if err != nil || n <= last || n > 100000 {
			return errors.New("users must be increasing integers in 1..100000")
		}
		levels, last = append(levels, n), n
	}

	var store session.Store
	var cluster *redis.ClusterClient
	var check func() error
	var snapshot func(int) error
	switch *backend {
	case "memory":
		if *cleanup {
			return errors.New("cleanup-only requires Redis")
		}
		store = memory.NewMemoryStore()
	case "redis":
		if *addrs == "" || !regexp.MustCompile(`^sessionbench-[0-9a-f]{16}$`).MatchString(*prefix) {
			return errors.New("Redis requires -addrs and a unique -prefix sessionbench-<16 lowercase hex digits>")
		}
		password := os.Getenv("SESSION_BENCH_REDIS_PASSWORD")
		if password == "" {
			line, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
			if err != nil {
				return err
			}
			password = strings.TrimRight(string(line), "\r\n")
		}
		c := redis.NewClusterClient(&redis.ClusterOptions{Addrs: strings.Split(*addrs, ","), Password: password, ContextTimeoutEnabled: true})
		cluster = c
		defer c.Close()
		if *cleanup {
			return cleanNamespace(ctx, c, *prefix)
		}
		count, err := namespaceKeys(ctx, c, *prefix, false)
		if err != nil {
			return err
		}
		if count != 0 {
			return fmt.Errorf("namespace %s already contains %d keys", *prefix, count)
		}
		baseline := make(map[string]int64)
		snapshot = func(users int) error { return checkHeadroom(ctx, c, baseline, users) }
		check = func() error { return snapshot(-1) }
		if err := snapshot(0); err != nil {
			return err
		}
		defer func() {
			cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
			defer cancel()
			if e := cleanNamespace(cleanCtx, c, *prefix); e != nil {
				runErr = fmt.Errorf("run status %v; namespace cleanup failed: %w", runErr, e)
			}
		}()
		codec, err := sessionCodec(*codecName)
		if err != nil {
			return err
		}
		store = sessredis.NewRedisStoreWithCodec(c, *prefix, codec)
	default:
		return errors.New("unknown backend")
	}
	mgr := session.NewManager(store, session.WithMode(session.ModeMulti))
	emit(map[string]interface{}{"event": "config", "backend": *backend, "codec": *codecName, "workers": *workers, "samples": *samples, "users": levels, "go": runtime.Version(), "gomaxprocs": runtime.GOMAXPROCS(0), "sessions_per_user": perUser, "prefix": *prefix})
	var issuedIDs []string
	for _, users := range levels {
		total := users * perUser
		start := len(issuedIDs)
		issuedIDs = append(issuedIDs, make([]string, total-start)...)
		var cpuBefore float64
		if cluster != nil {
			var err error
			cpuBefore, err = primaryCPUSeconds(ctx, cluster)
			if err != nil {
				return err
			}
		}
		if err := measure(ctx, "Open", users, total-start, *workers, check, func(ctx context.Context, i int) error {
			n := start + i
			uid := userID(n / perUser)
			record, err := mgr.Open(ctx, uid, "", 24*time.Hour, 48*time.Hour, nil)
			if err != nil {
				return err
			}
			if record == nil || record.UserID != uid || record.ID == "" {
				return fmt.Errorf("Open returned invalid session for %s", uid)
			}
			issuedIDs[n] = record.ID
			return nil
		}); err != nil {
			return err
		}
		if cluster != nil {
			cpuAfter, err := primaryCPUSeconds(ctx, cluster)
			if err != nil {
				return err
			}
			emit(map[string]interface{}{"event": "open_cpu", "users": users, "sum_primary_cpu_seconds": cpuAfter - cpuBefore})
		}
		for _, name := range []string{"Get", "Refresh", "ListByUser"} {
			population := total
			if name == "ListByUser" {
				population = users
			}
			size := *samples
			if size > population {
				size = population
			}
			// A coprime multiplier visits distinct IDs spread across the population.
			step := 7919
			for gcd(step, population) != 1 {
				step++
			}
			err := measure(ctx, name, users, size, *workers, nil, func(ctx context.Context, i int) error {
				n := int((int64(i)*int64(step) + 17) % int64(population))
				if name == "ListByUser" {
					uid := userID(n)
					records, err := mgr.ListByUser(ctx, uid, true)
					if err != nil {
						return err
					}
					return validateList(records, uid, issuedIDs[n*perUser:(n+1)*perUser])
				}
				uid, sid := userID(n/perUser), issuedIDs[n]
				var rec *session.Session
				var err error
				if name == "Get" {
					rec, err = mgr.Get(ctx, sid, true)
				} else {
					rec, err = mgr.Refresh(ctx, sid, 24*time.Hour, 48*time.Hour)
				}
				return validate(rec, err, uid, sid)
			})
			if err != nil {
				return err
			}
		}
		if snapshot != nil {
			if err := snapshot(users); err != nil {
				return err
			}
		}
		// Both backends retain the issued IDs on behalf of the load generator.
		var idTextBytes int
		for _, id := range issuedIDs {
			idTextBytes += len(id)
		}
		runtime.GC()
		var mem runtime.MemStats
		runtime.ReadMemStats(&mem)
		emit(map[string]interface{}{"event": "footprint", "users": users, "sessions": total, "heap_bytes": mem.HeapAlloc, "rss_bytes": rss(), "issued_id_text_bytes": idTextBytes})
		runtime.KeepAlive(mgr)
		runtime.KeepAlive(issuedIDs)
	}
	return nil
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

func userID(i int) string { return "u" + strconv.Itoa(i) }

func validateList(records []*session.Session, uid string, expected []string) error {
	if len(records) != len(expected) {
		return fmt.Errorf("user %s returned %d sessions, want %d", uid, len(records), len(expected))
	}
	var found [perUser]bool
	for _, record := range records {
		if record == nil || record.UserID != uid {
			return fmt.Errorf("wrong owner in list for %s", uid)
		}
		matched := false
		for i, id := range expected {
			if record.ID == id {
				if found[i] {
					return fmt.Errorf("duplicate session in list for %s", uid)
				}
				found[i], matched = true, true
				break
			}
		}
		if !matched {
			return fmt.Errorf("unexpected session in list for %s", uid)
		}
	}
	return nil
}

func validate(s *session.Session, err error, uid, sid string) error {
	if err != nil {
		return err
	}
	if s == nil || s.ID != sid || s.UserID != uid {
		return fmt.Errorf("unexpected result for %s/%s", uid, sid)
	}
	return nil
}

func sessionCodec(name string) (sessredis.Codec, error) {
	switch name {
	case "json":
		return sessredis.JSONCodec(), nil
	case "sonic":
		return sessredis.SonicCodec(), nil
	case "msgpack":
		return sessredis.MsgpackCodec(), nil
	default:
		return nil, errors.New("codec must be json, sonic, or msgpack")
	}
}

func emit(value interface{}) {
	if err := json.NewEncoder(os.Stdout).Encode(value); err != nil {
		panic(err)
	}
}

func rss() int64 {
	data, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return 0
	}
	pages, _ := strconv.ParseInt(fields[1], 10, 64)
	return pages * int64(os.Getpagesize())
}

// Each call has one sample slot. A batch barrier lets the Redis guard stop a growing dataset.
func measure(ctx context.Context, name string, users, count, workers int, guard func() error, op func(context.Context, int) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	durations := make([]time.Duration, count)
	var failed int
	var firstErr error
	var mu sync.Mutex
	var elapsed time.Duration
	progress := time.Now()
	for start := 0; start < count && ctx.Err() == nil; start += 5000 {
		end := start + 5000
		if end > count {
			end = count
		}
		var wg sync.WaitGroup
		begin := time.Now()
		for w := 0; w < workers && start+w < end; w++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				for ; i < end && ctx.Err() == nil; i += workers {
					t := time.Now()
					e := op(ctx, i)
					d := time.Since(t)
					if e != nil {
						mu.Lock()
						failed++
						if firstErr == nil {
							firstErr = e
							cancel()
						}
						mu.Unlock()
						return
					}
					durations[i] = d
				}
			}(start + w)
		}
		wg.Wait()
		elapsed += time.Since(begin)
		if firstErr != nil {
			break
		}
		if guard != nil {
			if e := guard(); e != nil {
				firstErr = e
				break
			}
		}
		if time.Since(progress) > 15*time.Second {
			fmt.Fprintf(os.Stderr, "%s target users=%d completed=%d/%d\n", name, users, end, count)
			progress = time.Now()
		}
	}
	if firstErr == nil {
		firstErr = ctx.Err()
	}
	times := durations[:0]
	for _, d := range durations {
		if d > 0 {
			times = append(times, d)
		}
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	percentile := func(p int) float64 {
		if len(times) == 0 {
			return 0
		}
		return float64(times[(len(times)*p+99)/100-1]) / float64(time.Microsecond)
	}
	rate := float64(0)
	if elapsed > 0 {
		rate = float64(len(times)) / elapsed.Seconds()
	}
	emit(map[string]interface{}{"event": "phase", "op": name, "target_users": users, "target_sessions": users * perUser, "planned": count, "ok": len(times), "errors": failed, "seconds": elapsed.Seconds(), "ops_per_sec": rate, "p50_us": percentile(50), "p95_us": percentile(95), "p99_us": percentile(99)})
	return firstErr
}
