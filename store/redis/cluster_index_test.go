package redis

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/boxgo/session"
	goredis "github.com/redis/go-redis/v9"
)

func bucketCluster(t *testing.T) (*goredis.ClusterClient, *miniredis.Miniredis, *miniredis.Miniredis) {
	t.Helper()
	left, right := miniredis.RunT(t), miniredis.RunT(t)
	client := goredis.NewClusterClient(&goredis.ClusterOptions{
		Addrs: []string{left.Addr(), right.Addr()},
		ClusterSlots: func(context.Context) ([]goredis.ClusterSlot, error) {
			return []goredis.ClusterSlot{
				{Start: 0, End: 8191, Nodes: []goredis.ClusterNode{{Addr: left.Addr()}}},
				{Start: 8192, End: 16383, Nodes: []goredis.ClusterNode{{Addr: right.Addr()}}},
			}, nil
		},
	})
	t.Cleanup(func() { _ = client.Close() })
	return client, left, right
}

func bucketTestID(store *RedisStore, uid, label string) string {
	sum := sha256.Sum256([]byte(label))
	return store.FormatSessionID(uid, base64.RawURLEncoding.EncodeToString(sum[:]))
}

func assertIDs(t *testing.T, got, want []string) {
	t.Helper()
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestBucketedClusterQueriesAndPurge(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	client, left, right := bucketCluster(t)
	store := NewRedisStore(client, "lifecycle")
	mgr := session.NewManager(store, session.WithNowFunc(func() time.Time { return now }))
	open := func(user string) string {
		t.Helper()
		record, err := mgr.Open(ctx, user, "", time.Hour, 24*time.Hour, nil)
		if err != nil {
			t.Fatal(err)
		}
		return record.ID
	}
	alice1 := open("alice")
	alice2 := open("alice")
	bob := open("bob")
	// Fixed vectors pin the routing contract independent of the store's parser.
	if !left.Exists("lifecycle:{session-bucket-39}:session:"+alice1) ||
		!right.Exists("lifecycle:{session-bucket-20}:session:"+bob) {
		t.Fatalf("unexpected slot placement: left=%v right=%v", left.Keys(), right.Keys())
	}
	if len(left.Keys()) != 4 || len(right.Keys()) != 3 {
		t.Fatalf("expected just primary, membership and deadline keys: left=%v right=%v", left.Keys(), right.Keys())
	}
	fresh := NewRedisStore(client, "lifecycle")
	reader := session.NewManager(fresh, session.WithNowFunc(func() time.Time { return now }))
	if s, err := reader.Get(ctx, bob, true); err != nil || s.UserID != "bob" {
		t.Fatalf("lookup in new manager = %+v, %v", s, err)
	}
	s, err := reader.Refresh(ctx, alice1, 2*time.Hour, 24*time.Hour)
	if err != nil || !s.ExpiresAt.Equal(now.Add(2*time.Hour)) {
		t.Fatalf("refresh = %+v, %v", s, err)
	}

	users, err := fresh.ListUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertIDs(t, users, []string{"alice", "bob"})
	active, err := reader.ListActiveUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertIDs(t, active, []string{"alice", "bob"})

	if err := reader.DeleteByUser(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Get(ctx, bob, true); err != nil {
		t.Fatalf("other user after DeleteByUser: %v", err)
	}
	active, err = reader.ListActiveUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertIDs(t, active, []string{"bob"})
	if err := reader.Delete(ctx, bob); err != nil {
		t.Fatal(err)
	}
	removed, err := reader.Purge(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertIDs(t, removed, []string{alice1, alice2, bob})
	if len(left.Keys())+len(right.Keys()) != 0 {
		t.Fatalf("remaining keys: left=%v right=%v", left.Keys(), right.Keys())
	}
}

func TestBucketedNamespaceIsolation(t *testing.T) {
	ctx := context.Background()
	client, _, _ := bucketCluster(t)
	// An empty hash tag disables hash-tag routing in Redis when it precedes
	// the desired tag. Glob characters are also legal in an application prefix.
	for _, prefix := range []string{"svc[*]?", "svc{}open{"} {
		t.Run(prefix, func(t *testing.T) {
			store := NewRedisStore(client, prefix)
			other := NewRedisStore(client, prefix+"-other")
			for uid, st := range map[string]*RedisStore{"user:[7]*": store, "different": other} {
				id := bucketTestID(st, uid, "same")
				m := session.NewManager(st)
				if _, err := m.Open(ctx, uid, id, time.Hour, 0, nil); err != nil {
					t.Fatal(err)
				}
				if _, err := m.Get(ctx, id, true); err != nil {
					t.Fatal(err)
				}
			}
			users, err := store.ListUsers(ctx)
			if err != nil {
				t.Fatal(err)
			}
			assertIDs(t, users, []string{"user:[7]*"})
			users, err = other.ListActiveUsers(ctx, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			assertIDs(t, users, []string{"different"})
		})
	}
}

func TestBucketedStoreRejectsMismatchedAndMalformedIDs(t *testing.T) {
	ctx := context.Background()
	client, left, right := bucketCluster(t)
	store := NewRedisStore(client, "ownership")
	mgr := session.NewManager(store)
	id := bucketTestID(store, "alice", "test")
	for _, bad := range []string{"legacy", id[1:], "s1.40." + strings.Repeat("A", 43), id + "=", id[:6] + strings.Repeat("!", 43)} {
		rec := &session.Session{UserID: "alice", ID: bad}
		if err := store.Upsert(ctx, rec); !errors.Is(err, session.ErrInvalidArgument) {
			t.Fatalf("Upsert(%q) = %v", bad, err)
		}
		if _, err := store.Get(ctx, bad); !errors.Is(err, session.ErrInvalidArgument) {
			t.Fatalf("Get(%q) = %v", bad, err)
		}
	}
	if len(left.Keys())+len(right.Keys()) != 0 {
		t.Fatal("malformed IDs created Redis keys")
	}
	first, err := mgr.Open(ctx, "alice", id, time.Hour, 24*time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	wrong := *first
	wrong.UserID = "bob"
	if err := store.Upsert(ctx, &wrong); !errors.Is(err, session.ErrInvalidArgument) {
		t.Fatalf("cross-bucket Upsert = %v", err)
	}
	if _, err := mgr.Open(ctx, "bob", id, time.Hour, 0, nil); !errors.Is(err, session.ErrInvalidArgument) {
		t.Fatalf("cross-bucket Open = %v", err)
	}
	saved, err := mgr.Get(ctx, id, true)
	if err != nil || saved.UserID != first.UserID || !saved.DeletedAt.Equal(first.DeletedAt) || len(right.Keys()) != 0 {
		t.Fatalf("failed rebind changed store: record=%+v right=%v err=%v", saved, right.Keys(), err)
	}
	// alias31 and alice hash to the same bucket. Existing same-slot rebinding
	// can update the primary and both users' membership indexes atomically.
	if _, err := mgr.Open(ctx, "alias31", id, time.Hour, 0, nil); err != nil {
		t.Fatal(err)
	}
	old, err := mgr.ListByUser(ctx, "alice", true)
	if err != nil || len(old) != 0 {
		t.Fatalf("old owner after rebind: %+v, %v", old, err)
	}
	rows, err := mgr.ListByUser(ctx, "alias31", true)
	if err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].UserID != "alias31" {
		t.Fatalf("new owner after rebind: %+v, %v", rows, err)
	}
}
