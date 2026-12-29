package redis

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/boxgo/session"
	goredis "github.com/redis/go-redis/v9"
)

func TestBatchLifecycle(t *testing.T) {
	for _, codec := range []Codec{JSONCodec(), SonicCodec(), MsgpackCodec()} {
		t.Run(codec.Name(), func(t *testing.T) {
			opts := &goredis.Options{MaxRetries: -1}
			if socket := os.Getenv("SESSION_BATCH_TEST_SOCKET"); socket != "" {
				opts.Network = "unix"
				opts.Addr = socket
			} else {
				opts.Addr = miniredis.RunT(t).Addr()
			}
			client := goredis.NewClient(opts)
			defer client.Close()
			exerciseBatch(t, client, codec)
		})
	}
}

func TestBatchBucket(t *testing.T) {
	exerciseBatch(t, batchClusterClient(t, nil), JSONCodec())
}

func exerciseBatch(t *testing.T, c goredis.UniversalClient, codec Codec) {
	ctx := context.Background()
	prefixA, prefixB := "a:"+codec.Name()+":"+t.Name(), "b:"+codec.Name()+":"+t.Name()
	if _, ok := c.(*goredis.ClusterClient); ok {
		prefixA, prefixB = clusterPrefix(t)+":a", clusterPrefix(t)+":b"
	}
	sa := NewRedisStoreWithCodec(c, prefixA, codec)
	sb := NewRedisStoreWithCodec(c, prefixB, codec)
	a, b := session.NewManager(sa), session.NewManager(sb)
	group, err := session.NewGroup(a, b)
	if err != nil {
		t.Fatal(err)
	}
	var id, ticket string
	err = group.Batch(ctx, "user", func(tx *session.Batch) error {
		ts, err := tx.Create(b, time.Hour, 2*time.Hour, nil)
		if err != nil {
			return err
		}
		ticket = ts.ID
		trade, err := tx.Create(a, time.Hour, 0, map[string]string{"ticket": ticket})
		if err != nil {
			return err
		}
		id = trade.ID
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if cluster, ok := c.(*goredis.ClusterClient); ok {
		cleanupClusterKeys(t, cluster, append(clusterRecordKeys(sa, "user", id), clusterRecordKeys(sb, "user", ticket)...)...)
	}
	rows, err := a.ListByUser(ctx, "user", true)
	if err != nil || len(rows) != 1 || rows[0].Payload["ticket"] != ticket {
		t.Fatalf("index: %v %v", rows, err)
	}
	err = group.Batch(ctx, "user", func(tx *session.Batch) error {
		if err := tx.Preload(session.Ref(a, id), session.Ref(b, ticket)); err != nil {
			return err
		}
		if err := tx.Expire(b, ticket, time.Hour); err != nil {
			return err
		}
		if _, err := tx.Get(a, id, true); err != nil {
			return err
		}
		_, err := a.Open(ctx, "user", id, time.Hour, 0, map[string]string{"key": "changed"})
		return err
	})
	if err != session.ErrConflict {
		t.Fatalf("read conflict: %v", err)
	}
	if _, err = b.Get(ctx, ticket, true); err != nil {
		t.Fatal("partial expiry", err)
	}
	err = group.Batch(ctx, "user", func(tx *session.Batch) error {
		if err := tx.Expire(b, ticket, time.Hour); err != nil {
			return err
		}
		return tx.Delete(a, id)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.Get(ctx, ticket, true); err != session.ErrSessionNotFound {
		t.Fatal(err)
	}
	if _, err = a.Get(ctx, id, false); err != session.ErrSessionNotFound {
		t.Fatal(err)
	}
	err = group.Batch(ctx, "user", func(tx *session.Batch) error {
		if err := tx.Refresh(b, ticket, time.Minute, time.Hour); err != nil {
			return err
		}
		_, err := tx.Open(a, id, time.Hour, 0, map[string]string{"ticket": ticket})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.Get(ctx, ticket, true); err != nil {
		t.Fatal(err)
	}
}

func TestBatchPreflight(t *testing.T) {
	ctx := context.Background()
	c := goredis.NewClient(&goredis.Options{MaxRetries: -1, Addr: miniredis.RunT(t).Addr()})
	defer c.Close()
	a := session.NewManager(NewRedisStore(c, "a"))
	b := session.NewManager(NewRedisStore(c, "b"))
	g, err := session.NewGroup(a, b)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Set(ctx, "b:deleted", "wrong type", 0).Err(); err != nil {
		t.Fatal(err)
	}
	err = g.Batch(ctx, "user", func(tx *session.Batch) error {
		if _, err := tx.Create(a, time.Hour, 0, nil); err != nil {
			return err
		}
		_, err := tx.Create(b, time.Hour, 0, nil)
		return err
	})
	if err != session.ErrInvalidArgument || c.DBSize(ctx).Val() != 1 {
		t.Fatalf("preflight: %v", err)
	}
}

func TestBatchConcurrentCommit(t *testing.T) {
	ctx := context.Background()
	c := goredis.NewClient(&goredis.Options{MaxRetries: -1, Addr: miniredis.RunT(t).Addr()})
	defer c.Close()
	m := session.NewManager(NewRedisStore(c, "concurrent"), session.WithEventEnabled(true))
	g, err := session.NewGroup(m)
	if err != nil {
		t.Fatal(err)
	}
	_, events, unsubscribe := m.Subscribe(4)
	defer unsubscribe()
	ready := make(chan struct{}, 2)
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, v := range []string{"one", "two"} {
		go func(value string) {
			results <- g.Batch(ctx, "user", func(tx *session.Batch) error {
				_, err := tx.Open(m, "id", time.Hour, 0, map[string]string{"v": value})
				ready <- struct{}{}
				<-start
				return err
			})
		}(v)
	}
	<-ready
	<-ready
	close(start)
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || second != session.ErrConflict {
		t.Fatalf("expected one winner: %v %v", first, second)
	}
	if len(events) != 1 {
		t.Fatal("only the winner may publish")
	}
}

func batchFixture(t *testing.T) (*RedisStore, *goredis.Client) {
	c := goredis.NewClient(&goredis.Options{Addr: miniredis.RunT(t).Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = c.Close() })
	return NewRedisStore(c, "batch:"+t.Name()), c
}

type batchProbe struct {
	pipelines int
	after     func(goredis.Cmder) error
}

func (*batchProbe) DialHook(next goredis.DialHook) goredis.DialHook { return next }
func (p *batchProbe) ProcessHook(next goredis.ProcessHook) goredis.ProcessHook {
	return func(ctx context.Context, cmd goredis.Cmder) error {
		if err := next(ctx, cmd); err != nil {
			return err
		}
		if p.after != nil {
			return p.after(cmd)
		}
		return nil
	}
}
func (p *batchProbe) ProcessPipelineHook(next goredis.ProcessPipelineHook) goredis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []goredis.Cmder) error {
		p.pipelines++
		return next(ctx, cmds)
	}
}

func TestBatchPreload(t *testing.T) {
	ctx := context.Background()
	_, client := batchFixture(t)
	probe := &batchProbe{}
	client.AddHook(probe)
	a := session.NewManager(NewRedisStore(client, "probe-a"))
	b := session.NewManager(NewRedisStoreWithCodec(client, "probe-b", MsgpackCodec()))
	g, err := session.NewGroup(a, b)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := a.Create(ctx, "u", time.Hour, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	probe.pipelines = 0
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		_, err := tx.Get(a, rec.ID, true)
		return err
	})
	if err != nil || probe.pipelines != 0 {
		t.Fatalf("single GET pipelines=%d err=%v", probe.pipelines, err)
	}
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		ar, br := session.Ref(a, rec.ID), session.Ref(b, "missing")
		if err := tx.Preload(br, ar, ar); err != nil {
			return err
		}
		if err := tx.Refresh(a, rec.ID, time.Hour, 0); err != nil {
			return err
		}
		if _, err := tx.Open(b, "missing", time.Hour, 0, nil); err != nil {
			return err
		}
		if err := tx.Preload(ar, br); err != nil {
			return err
		}
		_, err := tx.Get(b, "missing", true)
		return err
	})
	if err != nil || probe.pipelines != 1 {
		t.Fatalf("pipelines=%d err=%v", probe.pipelines, err)
	}
}

func TestBatchSizeLimit(t *testing.T) {
	ctx := context.Background()
	s, c := batchFixture(t)
	m := session.NewManager(s)
	g, err := session.NewGroup(m)
	if err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x", MaxBatchRecordBytes+1)
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		if _, err := tx.Create(m, time.Hour, 0, nil); err != nil {
			return err
		}
		_, err := tx.Create(m, time.Hour, 0, map[string]string{"v": big})
		return err
	})
	if err != session.ErrRecordTooLarge || c.Exists(ctx, s.userKey("u"), s.deletedKey()).Val() != 0 {
		t.Fatalf("write: %v", err)
	}
	if err := c.Set(ctx, s.sessionKey("id"), big, 0).Err(); err != nil {
		t.Fatal(err)
	}
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		return tx.Preload(session.Ref(m, "missing"), session.Ref(m, "id"))
	})
	if err != session.ErrRecordTooLarge {
		t.Fatalf("read: %v", err)
	}
	rec := &session.Session{ID: "id", UserID: "u", Payload: map[string]string{"v": "a"}}
	raw, err := s.codec.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	rec.Payload["v"] = strings.Repeat("a", MaxBatchRecordBytes-len(raw)+1)
	if err := c.Del(ctx, s.sessionKey("id")).Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.BatchCommit(ctx, []session.BatchRecord{{Store: s, UserID: "u", ID: "id", Session: rec, Event: session.EventCreated}}); err != nil {
		t.Fatal(err)
	}
	records := []session.BatchRecord{{Store: s, UserID: "u", ID: "id"}}
	err = s.BatchRead(ctx, records)
	if err != nil || len(records[0].Snapshot.([]byte)) != MaxBatchRecordBytes {
		t.Fatalf("boundary: %v", err)
	}
}

func TestBatchReopenPurge(t *testing.T) {
	for _, tc := range []struct {
		name, user string
		retention  time.Duration
		concurrent bool
	}{
		{"permanent", "u", 0, false}, {"later", "u", time.Hour, false}, {"owner", "other", time.Hour, false}, {"concurrent", "u", time.Hour, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, c := batchFixture(t)
			m := session.NewManager(s)
			g, err := session.NewGroup(m)
			if err != nil {
				t.Fatal(err)
			}
			rec, err := m.Create(ctx, "u", time.Hour, 0, nil)
			if err != nil {
				t.Fatal(err)
			}
			id := rec.ID
			if err := g.Batch(ctx, "u", func(tx *session.Batch) error { return tx.Delete(m, id) }); err != nil {
				t.Fatal(err)
			}
			purge := func() error { _, err := s.Purge(ctx, time.Now().Add(time.Minute)); return err }
			reopen := func() error {
				return g.Batch(ctx, tc.user, func(tx *session.Batch) error {
					_, err := tx.Open(m, id, time.Hour, tc.retention, nil)
					return err
				})
			}
			if tc.concurrent {
				// Force a second connection to commit after WATCH selected
				// the stale index member, before Purge reads the primary.
				selected := false
				c.AddHook(&batchProbe{after: func(cmd goredis.Cmder) error {
					if cmd.Name() == "zrangebyscore" && !selected {
						selected = true
						return reopen()
					}
					return nil
				}})
				if err := purge(); err != nil || !selected {
					t.Fatalf("selection=%v err=%v", selected, err)
				}
			} else if err := reopen(); err != nil {
				t.Fatal(err)
			}
			if err := purge(); err != nil {
				t.Fatal(err)
			}
			live, err := m.Get(ctx, id, true)
			if err != nil || live.UserID != tc.user {
				t.Fatalf("lost reopened session: %v", err)
			}
			if err := c.ZScore(ctx, s.userKey(tc.user), id).Err(); err != nil {
				t.Fatal(err)
			}
			if tc.user != "u" && c.ZScore(ctx, s.userKey("u"), id).Err() != goredis.Nil {
				t.Fatal("stale owner")
			}
			score, err := c.ZScore(ctx, s.deletedKey(), s.deletedMember(tc.user, id)).Result()
			if tc.retention == 0 && err != goredis.Nil || tc.retention > 0 && (err != nil || score != deadlineScore(live.DeletedAt)) {
				t.Fatalf("deadline: %v %v", score, err)
			}
		})
	}
}

// BenchmarkBatchRedis requires an isolated Redis instance on a Unix socket.
func BenchmarkBatchRedis(b *testing.B) {
	socket := os.Getenv("SESSION_BATCH_TEST_SOCKET")
	if socket == "" {
		b.Skip("set SESSION_BATCH_TEST_SOCKET to an isolated Redis socket")
	}
	ctx := context.Background()
	c := goredis.NewClient(&goredis.Options{MaxRetries: -1, Network: "unix", Addr: socket})
	defer c.Close()
	for _, n := range []int{1, 2, 5} {
		for _, preload := range []bool{false, true} {
			name := "serial"
			if preload {
				name = "preload"
			}
			b.Run(fmt.Sprintf("%d/%s", n, name), func(b *testing.B) {
				m := session.NewManager(NewRedisStore(c, "bench:"+b.Name()))
				g, err := session.NewGroup(m)
				if err != nil {
					b.Fatal(err)
				}
				var refs []session.BatchRef
				var ids []string
				for i := 0; i < n; i++ {
					rec, err := m.Create(ctx, "u", time.Hour, time.Hour, map[string]string{"data": strings.Repeat("x", 256)})
					if err != nil {
						b.Fatal(err)
					}
					refs = append(refs, session.Ref(m, rec.ID))
					ids = append(ids, rec.ID)
				}
				refresh := func(tx *session.Batch) error {
					if preload {
						if err := tx.Preload(refs...); err != nil {
							return err
						}
					}
					for _, id := range ids {
						if err := tx.Refresh(m, id, time.Hour, time.Hour); err != nil {
							return err
						}
					}
					return nil
				}
				if err := g.Batch(ctx, "u", refresh); err != nil {
					b.Fatal(err)
				}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					if err := g.Batch(ctx, "u", refresh); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func TestBatchRetryPolicy(t *testing.T) {
	for _, tc := range []struct {
		client  goredis.UniversalClient
		allowed bool
	}{
		{goredis.NewClient(&goredis.Options{}), false},
		{goredis.NewClient(&goredis.Options{MaxRetries: -1}), true},
		{goredis.NewClusterClient(&goredis.ClusterOptions{MaxRetries: -1}), false},
		{goredis.NewClusterClient(&goredis.ClusterOptions{MaxRetries: 1, MaxRedirects: -1}), false},
		{goredis.NewClusterClient(&goredis.ClusterOptions{MaxRetries: -1, MaxRedirects: -1}), true},
		{goredis.NewRing(&goredis.RingOptions{}), false},
		{goredis.NewRing(&goredis.RingOptions{MaxRetries: -1}), true},
	} {
		_, err := session.NewGroup(session.NewManager(NewRedisStore(tc.client, "policy")))
		tc.client.Close()
		if tc.allowed && err != nil || !tc.allowed && !errors.Is(err, session.ErrBatchUnsupported) {
			t.Fatalf("%T: %v", tc.client, err)
		}
	}
}

func TestBatchCompatible(t *testing.T) {
	client := goredis.NewClient(&goredis.Options{MaxRetries: -1, Addr: miniredis.RunT(t).Addr()})
	defer client.Close()
	other := goredis.NewClient(&goredis.Options{MaxRetries: -1, Addr: miniredis.RunT(t).Addr()})
	defer other.Close()
	a, b := NewRedisStore(client, "a"), NewRedisStore(client, "b")
	if !a.BatchCompatible(b) || a.BatchCompatible(a) || a.BatchCompatible(NewRedisStore(other, "c")) {
		t.Fatal("standalone stores share one client and distinct prefixes")
	}

	cluster, _, _ := bucketCluster(t)
	opts := *cluster.Options()
	opts.MaxRedirects = -1
	c := goredis.NewClusterClient(&opts)
	defer c.Close()
	left, right := NewRedisStore(c, "left"), NewRedisStore(c, "right")
	if !left.BatchCompatible(right) {
		t.Fatal("bucketed cluster stores")
	}
	tagged, same := NewRedisStore(c, "acct:{sess}"), NewRedisStore(c, "cred:{sess}")
	if !tagged.BatchCompatible(same) {
		t.Fatal("shared hash tag")
	}
	if tagged.BatchCompatible(NewRedisStore(c, "cred:{other}")) || tagged.BatchCompatible(left) {
		t.Fatal("mismatched cluster routing")
	}
}

func TestBatchReadGuards(t *testing.T) {
	ctx := context.Background()
	s, c := batchFixture(t)
	if err := s.BatchRead(ctx, nil); err != session.ErrInvalidArgument {
		t.Fatalf("empty: %v", err)
	}
	tooMany := make([]session.BatchRecord, session.MaxBatchRecords+1)
	if err := s.BatchRead(ctx, tooMany); err != session.ErrInvalidArgument {
		t.Fatalf("too many: %v", err)
	}
	if err := c.Set(ctx, s.sessionKey("bad"), "not-json", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.BatchRead(ctx, []session.BatchRecord{{Store: s, UserID: "u", ID: "bad"}}); err == nil {
		t.Fatal("corrupt payload")
	}
	raw, err := s.codec.Marshal(&session.Session{ID: "owned", UserID: "other"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Set(ctx, s.sessionKey("owned"), raw, 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.BatchRead(ctx, []session.BatchRecord{{Store: s, UserID: "u", ID: "owned"}}); err != session.ErrInvalidArgument {
		t.Fatalf("owner: %v", err)
	}
	if err := c.LPush(ctx, s.sessionKey("list"), "x").Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.BatchRead(ctx, []session.BatchRecord{{Store: s, UserID: "u", ID: "list"}}); err == nil {
		t.Fatal("wrong type")
	}
	cluster, _, _ := bucketCluster(t)
	opts := *cluster.Options()
	opts.MaxRedirects = -1
	bc := goredis.NewClusterClient(&opts)
	defer bc.Close()
	bucketed := NewRedisStore(bc, "bucketed")
	if err := bucketed.BatchRead(ctx, []session.BatchRecord{{Store: bucketed, UserID: "u", ID: "not-a-bucket-id"}}); err != session.ErrInvalidArgument {
		t.Fatalf("bucket id: %v", err)
	}
	if err := c.Set(ctx, s.sessionKey("wrong-type"), "x", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := c.Do(ctx, "SET", s.userKey("u"), "nope").Err(); err != nil {
		t.Fatal(err)
	}
	m := session.NewManager(s)
	g, err := session.NewGroup(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Batch(ctx, "u", func(tx *session.Batch) error {
		_, err := tx.Create(m, time.Hour, 0, nil)
		return err
	}); err != session.ErrInvalidArgument {
		t.Fatalf("index type: %v", err)
	}
}

func TestBatchCommitGuards(t *testing.T) {
	ctx := context.Background()
	s, c := batchFixture(t)
	if err := s.BatchCommit(ctx, nil); err != session.ErrInvalidArgument {
		t.Fatalf("empty: %v", err)
	}
	if err := s.BatchCommit(ctx, []session.BatchRecord{{Store: s, UserID: "u", ID: "id", Snapshot: "token"}}); err != session.ErrInvalidArgument {
		t.Fatalf("snapshot: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.BatchCommit(canceled, []session.BatchRecord{{Store: s, UserID: "u", ID: "id"}}); err != context.Canceled {
		t.Fatalf("canceled: %v", err)
	}
	rec, err := session.NewManager(s).Create(ctx, "u", time.Hour, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BatchCommit(ctx, []session.BatchRecord{{
		Store: s, UserID: "u", ID: rec.ID, CreateOnly: true, Event: session.EventCreated,
		Session: &session.Session{ID: rec.ID, UserID: "u"},
	}}); err != session.ErrSessionIDConflict {
		t.Fatalf("create only: %v", err)
	}
	payload := strings.Repeat("x", 32<<10)
	old := []byte(strings.Repeat("a", MaxBatchRecordBytes))
	records := make([]session.BatchRecord, session.MaxBatchRecords)
	for i := range records {
		id := fmt.Sprintf("big-%d", i)
		records[i] = session.BatchRecord{
			Store: s, UserID: "budget", ID: id, Snapshot: old, Event: session.EventCreated,
			Session: &session.Session{ID: id, UserID: "budget", Payload: map[string]string{"v": payload}},
		}
	}
	if err := s.BatchCommit(ctx, records); err != session.ErrBatchTooLarge {
		t.Fatalf("budget: %v", err)
	}
	if c.Exists(ctx, s.sessionKey("big-0"), s.userKey("budget")).Val() != 0 {
		t.Fatal("partial write")
	}
}

func TestBatchLostReply(t *testing.T) {
	ctx := context.Background()
	s, c := batchFixture(t)
	m := session.NewManager(s, session.WithEventEnabled(true))
	_, events, stop := m.Subscribe(2)
	defer stop()
	g, err := session.NewGroup(m)
	if err != nil {
		t.Fatal(err)
	}
	writes := 0
	c.AddHook(&batchProbe{after: func(cmd goredis.Cmder) error {
		if cmd.Name() == "eval" || cmd.Name() == "evalsha" {
			writes++
			return io.EOF
		}
		return nil
	}})
	calls := 0
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		calls++
		_, err := tx.Open(m, "id", time.Hour, 0, nil)
		return err
	})
	if !errors.Is(err, session.ErrCommitUnknown) || writes != 1 || calls != 1 || len(events) != 0 {
		t.Fatalf("err=%v writes=%d calls=%d events=%d", err, writes, calls, len(events))
	}
	if _, err := m.Get(ctx, "id", true); err != nil {
		t.Fatal(err)
	}
}

func TestBatchKeyRoles(t *testing.T) {
	ctx := context.Background()
	_, c := batchFixture(t)
	a, b := session.NewManager(NewRedisStore(c, "a")), session.NewManager(NewRedisStore(c, "a:session:b"))
	for _, id := range []string{"b:deleted", "b:user:u"} {
		for _, pair := range [][2]*session.Manager{{a, b}, {b, a}} {
			g, err := session.NewGroup(a, b)
			if err != nil {
				t.Fatal(err)
			}
			err = g.Batch(ctx, "u", func(tx *session.Batch) error {
				for _, m := range pair {
					if _, err := tx.Open(m, id, time.Hour, 0, nil); err != nil {
						return err
					}
				}
				return nil
			})
			if err != session.ErrInvalidArgument || c.Exists(ctx, "a:session:"+id, "a:session:b:session:"+id, "a:user:u").Val() != 0 {
				t.Fatalf("alias %s: %v", id, err)
			}
		}
	}
}
