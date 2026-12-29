package redis

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boxgo/session"
	goredis "github.com/redis/go-redis/v9"
)

var (
	sharedClusterOnce     sync.Once
	sharedCluster         *goredis.ClusterClient
	sharedReadOnlyOnce    sync.Once
	sharedReadOnlyCluster *goredis.ClusterClient
)

func realClusterOptions() goredis.ClusterOptions {
	return goredis.ClusterOptions{
		Addrs:        strings.Split(os.Getenv("SESSION_BATCH_TEST_CLUSTER"), ","),
		Password:     os.Getenv("SESSION_BATCH_TEST_PASSWORD"),
		MaxRetries:   -1,
		MaxRedirects: -1,
		DialTimeout:  5 * time.Second,
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 5 * time.Second,
	}
}

func batchClusterClient(t *testing.T, mutate func(*goredis.ClusterOptions)) *goredis.ClusterClient {
	t.Helper()
	if os.Getenv("SESSION_BATCH_TEST_CLUSTER") != "" && mutate == nil {
		sharedClusterOnce.Do(func() {
			opts := realClusterOptions()
			sharedCluster = goredis.NewClusterClient(&opts)
		})
		return sharedCluster
	}
	if os.Getenv("SESSION_BATCH_TEST_CLUSTER") != "" && mutate != nil {
		sharedReadOnlyOnce.Do(func() {
			opts := realClusterOptions()
			mutate(&opts)
			sharedReadOnlyCluster = goredis.NewClusterClient(&opts)
		})
		return sharedReadOnlyCluster
	}
	base, _, _ := bucketCluster(t)
	opts := *base.Options()
	opts.MaxRetries = -1
	opts.MaxRedirects = -1
	if mutate != nil {
		mutate(&opts)
	}
	c := goredis.NewClusterClient(&opts)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func clusterPrefix(t *testing.T) string {
	t.Helper()
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return "sessionbatch-" + hex.EncodeToString(b[:]) + ":" + t.Name()
}

func clusterRecordKeys(store *RedisStore, user, id string) []string {
	bucket := store.forUser(user)
	if id != "" {
		if routed, err := store.forID(id); err == nil {
			bucket = routed
		}
	}
	keys := []string{bucket.userKey(user), bucket.deletedKey()}
	if id != "" {
		keys = append(keys, bucket.sessionKey(id))
	}
	return keys
}

func cleanupClusterKeys(t *testing.T, c *goredis.ClusterClient, keys ...string) {
	t.Helper()
	if os.Getenv("SESSION_BATCH_TEST_CLUSTER") == "" || len(keys) == 0 {
		return
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, key := range keys {
			_ = c.Del(ctx, key).Err()
		}
	})
}

func redisSlot(key string) int {
	if start := strings.IndexByte(key, '{'); start >= 0 {
		if end := strings.IndexByte(key[start+1:], '}'); end > 0 {
			key = key[start+1 : start+1+end]
		}
	}
	var crc uint16
	for i := 0; i < len(key); i++ {
		crc ^= uint16(key[i]) << 8
		for b := 0; b < 8; b++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return int(crc % 16384)
}

func TestBatchClusterSameSlot(t *testing.T) {
	ctx := context.Background()
	c := batchClusterClient(t, nil)
	prefixA, prefixB := clusterPrefix(t)+":acct", clusterPrefix(t)+":cred"
	sa, sb := NewRedisStore(c, prefixA), NewRedisStore(c, prefixB)
	a, b := session.NewManager(sa), session.NewManager(sb)
	g, err := session.NewGroup(a, b)
	if err != nil {
		t.Fatal(err)
	}
	var accountID, ticketID string
	if err := g.Batch(ctx, "alice", func(tx *session.Batch) error {
		cred, err := tx.Create(b, time.Hour, 2*time.Hour, nil)
		if err != nil {
			return err
		}
		account, err := tx.Create(a, time.Hour, time.Hour, map[string]string{"ticket": cred.ID})
		if err != nil {
			return err
		}
		accountID, ticketID = account.ID, cred.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cleanupClusterKeys(t, c, append(clusterRecordKeys(sa, "alice", accountID), clusterRecordKeys(sb, "alice", ticketID)...)...)
	if err := g.Batch(ctx, "alice", func(tx *session.Batch) error {
		if err := tx.Preload(session.Ref(a, accountID), session.Ref(b, ticketID)); err != nil {
			return err
		}
		if err := tx.Refresh(a, accountID, time.Hour, time.Hour); err != nil {
			return err
		}
		return tx.Refresh(b, ticketID, time.Hour, 2*time.Hour)
	}); err != nil {
		t.Fatal(err)
	}

	aliceBucketA, aliceBucketB := sa.forUser("alice"), sb.forUser("alice")
	keys := []string{
		aliceBucketA.sessionKey(accountID), aliceBucketA.userKey("alice"), aliceBucketA.deletedKey(),
		aliceBucketB.sessionKey(ticketID), aliceBucketB.userKey("alice"), aliceBucketB.deletedKey(),
	}
	slot := redisSlot(keys[0])
	for _, key := range keys {
		if redisSlot(key) != slot {
			t.Fatalf("cross slot: %s -> %d, want %d", key, redisSlot(key), slot)
		}
		if n, err := c.Exists(ctx, key).Result(); err != nil || n != 1 {
			t.Fatalf("missing %s: %d %v", key, n, err)
		}
		if os.Getenv("SESSION_BATCH_TEST_CLUSTER") != "" {
			got, err := c.ClusterKeySlot(ctx, key).Result()
			if err != nil || int(got) != slot {
				t.Fatalf("CLUSTER KEYSLOT %s = %d %v, want %d", key, got, err, slot)
			}
		}
	}

	bob, err := a.Create(ctx, "bob", time.Hour, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	cleanupClusterKeys(t, c, clusterRecordKeys(sa, "bob", bob.ID)...)
	bobKey := sa.forUser("bob").sessionKey(bob.ID)
	if bucketForUser("bob") == bucketForUser("alice") {
		t.Fatal("fixture users unexpectedly share a bucket")
	}
	if redisSlot(bobKey) == slot {
		t.Logf("alice and bob buckets differ but landed on the same slot %d", slot)
	}
}

func TestBatchClusterRejectsCrossBucket(t *testing.T) {
	ctx := context.Background()
	c := batchClusterClient(t, nil)
	prefix := clusterPrefix(t)
	store := NewRedisStore(c, prefix)
	m := session.NewManager(store)
	g, err := session.NewGroup(m)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := m.Create(ctx, "bob", time.Hour, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	cleanupClusterKeys(t, c, clusterRecordKeys(store, "bob", bob.ID)...)
	err = g.Batch(ctx, "alice", func(tx *session.Batch) error {
		_, err := tx.Open(m, bob.ID, time.Hour, 0, nil)
		return err
	})
	if err != session.ErrInvalidArgument {
		t.Fatalf("cross bucket: %v", err)
	}
	err = g.Batch(ctx, "alice", func(tx *session.Batch) error {
		_, err := tx.Open(m, "account-1", time.Hour, 0, nil)
		return err
	})
	if err != session.ErrInvalidArgument {
		t.Fatalf("business id: %v", err)
	}
	if _, err := m.Get(ctx, bob.ID, true); err != nil {
		t.Fatal(err)
	}
}

func TestBatchClusterHashTag(t *testing.T) {
	ctx := context.Background()
	c := batchClusterClient(t, nil)
	tag := clusterPrefix(t)
	prefixA, prefixB := "acct:{"+tag+"}", "cred:{"+tag+"}"
	sa, sb := NewRedisStore(c, prefixA), NewRedisStore(c, prefixB)
	a, b := session.NewManager(sa), session.NewManager(sb)
	g, err := session.NewGroup(a, b)
	if err != nil {
		t.Fatal(err)
	}
	var id, ticket string
	if err := g.Batch(ctx, "user", func(tx *session.Batch) error {
		cred, err := tx.Create(b, time.Hour, time.Hour, nil)
		if err != nil {
			return err
		}
		account, err := tx.Create(a, time.Hour, time.Hour, map[string]string{"ticket": cred.ID})
		ticket, id = cred.ID, account.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cleanupClusterKeys(t, c, append(clusterRecordKeys(sa, "user", id), clusterRecordKeys(sb, "user", ticket)...)...)
	if redisSlot(prefixA+":session:"+id) != redisSlot(prefixB+":session:"+ticket) {
		t.Fatal("hash tag prefixes landed on different slots")
	}
	if _, err := session.NewGroup(a, session.NewManager(NewRedisStore(c, "other:{different}"))); err != session.ErrBatchUnsupported {
		t.Fatalf("mismatched tag: %v", err)
	}
}

func TestBatchClusterReadOnly(t *testing.T) {
	ctx := context.Background()
	c := batchClusterClient(t, func(opts *goredis.ClusterOptions) { opts.ReadOnly = true })
	prefix := clusterPrefix(t)
	store := NewRedisStore(c, prefix)
	m := session.NewManager(store)
	g, err := session.NewGroup(m)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := m.Create(ctx, "u", time.Hour, time.Hour, map[string]string{"k": "v"})
	if err != nil {
		t.Fatal(err)
	}
	cleanupClusterKeys(t, c, clusterRecordKeys(store, "u", rec.ID)...)
	if err := g.Batch(ctx, "u", func(tx *session.Batch) error {
		if err := tx.Preload(session.Ref(m, rec.ID)); err != nil {
			return err
		}
		got, err := tx.Get(m, rec.ID, true)
		if err != nil || got.Payload["k"] != "v" {
			t.Fatalf("read: %+v %v", got, err)
		}
		return tx.Refresh(m, rec.ID, time.Hour, time.Hour)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBatchClusterPreflightAndPurge(t *testing.T) {
	ctx := context.Background()
	c := batchClusterClient(t, nil)
	prefixA, prefixB := clusterPrefix(t)+":a", clusterPrefix(t)+":b"
	sa, sb := NewRedisStore(c, prefixA), NewRedisStore(c, prefixB)
	cleanupClusterKeys(t, c, sb.forUser("user").deletedKey())
	a, b := session.NewManager(sa), session.NewManager(sb)
	g, err := session.NewGroup(a, b)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Set(ctx, sb.forUser("user").deletedKey(), "wrong type", 0).Err(); err != nil {
		t.Fatal(err)
	}
	err = g.Batch(ctx, "user", func(tx *session.Batch) error {
		if _, err := tx.Create(a, time.Hour, 0, nil); err != nil {
			return err
		}
		_, err := tx.Create(b, time.Hour, 0, nil)
		return err
	})
	if err != session.ErrInvalidArgument {
		t.Fatalf("preflight: %v", err)
	}
	if rows, err := a.ListByUser(ctx, "user", false); err != nil || len(rows) != 0 {
		t.Fatalf("partial write: %v %v", rows, err)
	}
	if err := c.Del(ctx, sb.forUser("user").deletedKey()).Err(); err != nil {
		t.Fatal(err)
	}

	rec, err := a.Create(ctx, "user", time.Hour, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	cleanupClusterKeys(t, c, clusterRecordKeys(sa, "user", rec.ID)...)
	if err := g.Batch(ctx, "user", func(tx *session.Batch) error { return tx.Delete(a, rec.ID) }); err != nil {
		t.Fatal(err)
	}
	if err := g.Batch(ctx, "user", func(tx *session.Batch) error {
		_, err := tx.Open(a, rec.ID, time.Hour, time.Hour, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sa.Purge(ctx, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Get(ctx, rec.ID, true); err != nil {
		t.Fatalf("purge removed rebuilt session: %v", err)
	}
}
