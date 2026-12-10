package redis

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/boxgo/session"
	goredis "github.com/redis/go-redis/v9"
)

// Force bob's bucket to a different node from alice, independent of Redis CRC16.
type ringFixtureHash struct{}

func (ringFixtureHash) Get(tag string) string {
	if tag == "session-bucket-20" {
		return "right"
	}
	return "left"
}

func TestRingBucketsAndExplicitTag(t *testing.T) {
	for _, prefix := range []string{"ring", "ring:{same}"} {
		t.Run(prefix, func(t *testing.T) {
			left, right := miniredis.RunT(t), miniredis.RunT(t)
			ring := goredis.NewRing(&goredis.RingOptions{
				Addrs:             map[string]string{"left": left.Addr(), "right": right.Addr()},
				NewConsistentHash: func([]string) goredis.ConsistentHash { return ringFixtureHash{} },
			})
			t.Cleanup(func() { _ = ring.Close() })
			ctx := context.Background()
			store := NewRedisStore(ring, prefix)
			mgr := session.NewManager(store, session.WithMode(session.ModeSingle))
			open := func(user, label string) string {
				t.Helper()
				id := label
				if prefix == "ring" {
					id = bucketTestID(store, user, label)
				}
				if _, err := mgr.Open(ctx, user, id, time.Hour, 24*time.Hour, nil); err != nil {
					t.Fatal(err)
				}
				return id
			}
			old := open("alice", "old")
			bob := open("bob", "arbitrary:id}")
			if prefix == "ring" {
				if !right.Exists("ring:{session-bucket-20}:session:"+bob) || !left.Exists("ring:{session-bucket-39}:session:"+old) {
					t.Fatalf("custom ring routed to wrong node: left=%v right=%v", left.Keys(), right.Keys())
				}
			} else if !left.Exists(prefix+":session:"+bob) || len(right.Keys()) != 0 {
				t.Fatalf("explicit hash tag did not pin records: left=%v right=%v", left.Keys(), right.Keys())
			}
			users, err := mgr.ListActiveUsers(ctx)
			if err != nil {
				t.Fatal(err)
			}
			assertIDs(t, users, []string{"alice", "bob"})
			open("alice", "new")
			removed, err := mgr.Purge(ctx)
			if err != nil {
				t.Fatal(err)
			}
			assertIDs(t, removed, []string{old})
			if record, err := mgr.Get(ctx, bob, true); err != nil || record.UserID != "bob" {
				t.Fatalf("other user's session %+v, %v", record, err)
			}
			// The create script and ordinary reads must pick the same Ring shard.
			multi := session.NewManager(store)
			fresh, err := multi.Open(ctx, "bob", "", time.Hour, 0, nil)
			if err != nil {
				t.Fatal(err)
			}
			routed := store.forUser("bob")
			if record, err := multi.Get(ctx, fresh.ID, true); err != nil || record.UserID != "bob" {
				t.Fatalf("script-created session %+v, %v", record, err)
			}
			if ttl, err := ring.PTTL(ctx, routed.sessionKey(fresh.ID)).Result(); err != nil || ttl != -1 {
				t.Fatalf("session with no deletion deadline has TTL %v, err %v", ttl, err)
			}
		})
	}
}
