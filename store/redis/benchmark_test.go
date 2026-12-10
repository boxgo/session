package redis_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/boxgo/session"
	sessredis "github.com/boxgo/session/store/redis"
	goredis "github.com/redis/go-redis/v9"
)

func BenchmarkManagerOpenRedisMulti(b *testing.B) {
	ctx := context.Background()
	manager := newRedisBenchmarkManager(b)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		id := strconv.Itoa(i)
		if _, err := manager.Open(ctx, "u"+id, "s"+id, time.Hour, 24*time.Hour, nil); err != nil {
			b.Fatalf("open failed: %v", err)
		}
	}
}

func BenchmarkManagerOpenRedisMultiEventOff(b *testing.B) {
	ctx := context.Background()
	manager := newRedisBenchmarkManagerWithEvent(b, false)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		id := strconv.Itoa(i)
		if _, err := manager.Open(ctx, "u"+id, "s"+id, time.Hour, 24*time.Hour, nil); err != nil {
			b.Fatalf("open failed: %v", err)
		}
	}
}

func BenchmarkManagerRefreshRedis(b *testing.B) {
	ctx := context.Background()
	manager := newRedisBenchmarkManager(b)

	if _, err := manager.Open(ctx, "u1", "s1", time.Hour, 24*time.Hour, nil); err != nil {
		b.Fatalf("open failed: %v", err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := manager.Refresh(ctx, "s1", time.Hour, 24*time.Hour); err != nil {
			b.Fatalf("refresh failed: %v", err)
		}
	}
}

func BenchmarkManagerRefreshRedisEventOff(b *testing.B) {
	ctx := context.Background()
	manager := newRedisBenchmarkManagerWithEvent(b, false)

	if _, err := manager.Open(ctx, "u1", "s1", time.Hour, 24*time.Hour, nil); err != nil {
		b.Fatalf("open failed: %v", err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := manager.Refresh(ctx, "s1", time.Hour, 24*time.Hour); err != nil {
			b.Fatalf("refresh failed: %v", err)
		}
	}
}

func BenchmarkManagerOpenRedisCodecEventOff(b *testing.B) {
	for _, c := range redisBenchmarkCodecs() {
		benchRedisCodecEventOffOpen(b, c)
	}
}

func BenchmarkManagerRefreshRedisCodecEventOff(b *testing.B) {
	for _, c := range redisBenchmarkCodecs() {
		benchRedisCodecEventOffRefresh(b, c)
	}
}

func redisBenchmarkCodecs() []sessredis.Codec {
	return []sessredis.Codec{
		sessredis.JSONCodec(),
		sessredis.SonicCodec(),
		sessredis.MsgpackCodec(),
	}
}

func BenchmarkCodecMarshal(b *testing.B) {
	sess := sampleSessionForCodecBench()
	for _, c := range redisBenchmarkCodecs() {
		c := c
		b.Run(c.Name(), func(b *testing.B) {
			var out []byte
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				var err error
				out, err = c.Marshal(sess)
				if err != nil {
					b.Fatal(err)
				}
			}
			_ = out
		})
	}
}

func BenchmarkCodecUnmarshal(b *testing.B) {
	sess := sampleSessionForCodecBench()
	byCodec := make(map[string][]byte, 3)
	for _, c := range redisBenchmarkCodecs() {
		data, err := c.Marshal(sess)
		if err != nil {
			b.Fatalf("marshal %s: %v", c.Name(), err)
		}
		byCodec[c.Name()] = data
	}
	for _, c := range redisBenchmarkCodecs() {
		c := c
		data := byCodec[c.Name()]
		b.Run(c.Name(), func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				var got session.Session
				if err := c.Unmarshal(data, &got); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func sampleSessionForCodecBench() *session.Session {
	return &session.Session{
		ID:        "s1",
		UserID:    "u1",
		CreatedAt: time.Unix(1700000000, 0).UTC(),
		UpdatedAt: time.Unix(1700003600, 0).UTC(),
		ExpiresAt: time.Unix(1700086400, 0).UTC(),
		Payload: map[string]string{
			"device":  "ios",
			"ip":      "127.0.0.1",
			"ua":      "Mozilla/5.0",
			"version": "1.0.0",
			"biz":     "session",
		},
	}
}

func BenchmarkManagerListByUserRedis(b *testing.B) {
	ctx := context.Background()
	manager := newRedisBenchmarkManager(b)

	for i := 0; i < 1024; i++ {
		id := strconv.Itoa(i)
		if _, err := manager.Open(ctx, "u1", "s"+id, time.Hour, 24*time.Hour, nil); err != nil {
			b.Fatalf("seed open failed: %v", err)
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := manager.ListByUser(ctx, "u1", false); err != nil {
			b.Fatalf("list failed: %v", err)
		}
	}
}

func BenchmarkManagerListByUserRedisEventOff(b *testing.B) {
	ctx := context.Background()
	manager := newRedisBenchmarkManagerWithEvent(b, false)

	for i := 0; i < 1024; i++ {
		id := strconv.Itoa(i)
		if _, err := manager.Open(ctx, "u1", "s"+id, time.Hour, 24*time.Hour, nil); err != nil {
			b.Fatalf("seed open failed: %v", err)
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := manager.ListByUser(ctx, "u1", false); err != nil {
			b.Fatalf("list failed: %v", err)
		}
	}
}

func BenchmarkManagerListActiveUsersRedis(b *testing.B) {
	ctx := context.Background()
	manager := newRedisBenchmarkManagerWithEvent(b, false)
	seedGlobalSessions(b, ctx, manager, 1024)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		users, err := manager.ListActiveUsers(ctx)
		if err != nil {
			b.Fatalf("list active users: %v", err)
		}
		if len(users) != 64 {
			b.Fatalf("got %d active users, want 64", len(users))
		}
	}
}

func BenchmarkManagerListByUserRedisScale(b *testing.B) {
	scales := []int{10, 100, 1000, 5000}

	for _, scale := range scales {
		scale := scale
		b.Run("sessions_"+strconv.Itoa(scale), func(b *testing.B) {
			ctx := context.Background()
			manager := newRedisBenchmarkManager(b)
			seedUserSessions(b, ctx, manager, "u1", scale)

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := manager.ListByUser(ctx, "u1", false); err != nil {
					b.Fatalf("list failed: %v", err)
				}
			}
		})
	}
}

func BenchmarkManagerOpenRedisScale(b *testing.B) {
	scales := []int{10, 100, 1000, 5000}

	for _, scale := range scales {
		scale := scale
		b.Run("sessions_"+strconv.Itoa(scale), func(b *testing.B) {
			ctx := context.Background()
			manager := newRedisBenchmarkManagerWithEvent(b, false)
			seedGlobalSessions(b, ctx, manager, scale)

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				id := "bench_" + strconv.Itoa(i)
				if _, err := manager.Open(ctx, "ubench", id, time.Hour, 24*time.Hour, nil); err != nil {
					b.Fatalf("open failed: %v", err)
				}
			}
		})
	}
}

func BenchmarkManagerGetRedisScale(b *testing.B) {
	scales := []int{10, 100, 1000, 5000}

	for _, scale := range scales {
		scale := scale
		b.Run("sessions_"+strconv.Itoa(scale), func(b *testing.B) {
			ctx := context.Background()
			manager := newRedisBenchmarkManagerWithEvent(b, false)
			sessionIDs := seedGlobalSessions(b, ctx, manager, scale)

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				id := sessionIDs[i%len(sessionIDs)]
				if _, err := manager.Get(ctx, id, false); err != nil {
					b.Fatalf("get failed: %v", err)
				}
			}
		})
	}
}

func newRedisBenchmarkManager(b *testing.B) *session.Manager {
	return newRedisBenchmarkManagerWithCodecAndEvent(b, sessredis.JSONCodec(), true)
}

func newRedisBenchmarkManagerWithEvent(b *testing.B, eventEnabled bool) *session.Manager {
	return newRedisBenchmarkManagerWithCodecAndEvent(b, sessredis.JSONCodec(), eventEnabled)
}

func newRedisBenchmarkManagerWithCodecAndEvent(b *testing.B, codec sessredis.Codec, eventEnabled bool) *session.Manager {
	b.Helper()

	client := newBenchmarkClient(b)
	store := sessredis.NewRedisStoreWithCodec(client, "bench", codec)
	return session.NewManager(
		store,
		session.WithMode(session.ModeMulti),
		session.WithEventEnabled(eventEnabled),
	)
}

func newBenchmarkClient(b *testing.B) *goredis.Client {
	b.Helper()
	var opts goredis.Options
	if binary := os.Getenv("SESSION_BENCH_REDIS_SERVER"); binary != "" {
		// Keep the socket name below the Unix path limit, including on macOS.
		dir, err := os.MkdirTemp("/tmp", "session-redis-")
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { os.RemoveAll(dir) })
		opts.Network = "unix"
		opts.Addr = filepath.Join(dir, "redis.sock")
		cmd := exec.Command(binary, "--port", "0", "--unixsocket", opts.Addr,
			"--unixsocketperm", "700", "--dir", dir, "--save", "", "--appendonly", "no")
		if err := cmd.Start(); err != nil {
			b.Fatalf("start redis-server: %v", err)
		}
		b.Cleanup(func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		})
	} else {
		svr, err := miniredis.Run()
		if err != nil {
			b.Fatalf("start miniredis: %v", err)
		}
		b.Cleanup(svr.Close)
		opts.Addr = svr.Addr()
	}
	client := goredis.NewClient(&opts)
	b.Cleanup(func() { client.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		if err := client.Ping(ctx).Err(); err == nil {
			return client
		} else if ctx.Err() != nil {
			b.Fatalf("wait for benchmark Redis on %s: %v", opts.Addr, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func benchRedisCodecEventOffOpen(b *testing.B, codec sessredis.Codec) {
	b.Helper()
	b.Run(codec.Name(), func(b *testing.B) {
		ctx := context.Background()
		manager := newRedisBenchmarkManagerWithCodecAndEvent(b, codec, false)

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			id := strconv.Itoa(i)
			payload := map[string]string{
				"device":  "ios",
				"ip":      "127.0.0.1",
				"ua":      "Mozilla/5.0",
				"version": "1.0.0",
				"biz":     "session",
			}
			if _, err := manager.Open(ctx, "u"+id, "s"+id, time.Hour, 24*time.Hour, payload); err != nil {
				b.Fatalf("open failed: %v", err)
			}
		}
	})
}

func benchRedisCodecEventOffRefresh(b *testing.B, codec sessredis.Codec) {
	b.Helper()
	b.Run(codec.Name(), func(b *testing.B) {
		ctx := context.Background()
		manager := newRedisBenchmarkManagerWithCodecAndEvent(b, codec, false)

		payload := map[string]string{
			"device":  "ios",
			"ip":      "127.0.0.1",
			"ua":      "Mozilla/5.0",
			"version": "1.0.0",
			"biz":     "session",
		}
		if _, err := manager.Open(ctx, "u1", "s1", time.Hour, 24*time.Hour, payload); err != nil {
			b.Fatalf("open failed: %v", err)
		}

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := manager.Refresh(ctx, "s1", time.Hour, 24*time.Hour); err != nil {
				b.Fatalf("refresh failed: %v", err)
			}
		}
	})
}

func seedUserSessions(b *testing.B, ctx context.Context, manager *session.Manager, userID string, count int) {
	b.Helper()
	for i := 0; i < count; i++ {
		id := strconv.Itoa(i)
		if _, err := manager.Open(ctx, userID, "s"+id, time.Hour, 24*time.Hour, nil); err != nil {
			b.Fatalf("seed open failed: %v", err)
		}
	}
}

func seedGlobalSessions(b *testing.B, ctx context.Context, manager *session.Manager, count int) []string {
	b.Helper()
	ids := make([]string, 0, count)
	for i := 0; i < count; i++ {
		id := "seed_" + strconv.Itoa(i)
		userID := "u" + strconv.Itoa(i%64)
		if _, err := manager.Open(ctx, userID, id, time.Hour, 24*time.Hour, nil); err != nil {
			b.Fatalf("seed open failed: %v", err)
		}
		ids = append(ids, id)
	}

	return ids
}
