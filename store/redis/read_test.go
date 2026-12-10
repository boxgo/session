package redis

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/boxgo/session"
	goredis "github.com/redis/go-redis/v9"
)

func seedIndexedRecord(t *testing.T, store *RedisStore, client *goredis.Client, rec *session.Session, score float64) {
	t.Helper()
	ctx := context.Background()
	data, err := store.codec.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Set(ctx, store.sessionKey(rec.ID), data, 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := client.ZAdd(ctx, store.userKey(rec.UserID), goredis.Z{Member: rec.ID, Score: score}).Err(); err != nil {
		t.Fatal(err)
	}
}

func TestListsCheckOwnershipAndContinuePastStaleCandidates(t *testing.T) {
	ctx := context.Background()
	store, client := mutationFixture(t)
	now := time.Now().Truncate(time.Second)
	for _, rec := range []*session.Session{
		{ID: "old-active", UserID: "u1", ExpiresAt: now.Add(time.Hour)},
		{ID: "new-expired", UserID: "u1", ExpiresAt: now},
		{ID: "other-owner", UserID: "u2", ExpiresAt: now.Add(time.Hour)},
	} {
		var score float64
		if rec.ID == "new-expired" {
			score = 5
		}
		seedIndexedRecord(t, store, client, rec, score)
	}
	if err := client.ZAdd(ctx, store.userKey("stale"), goredis.Z{Member: "other-owner", Score: 10}, goredis.Z{Member: "missing", Score: 11}).Err(); err != nil {
		t.Fatal(err)
	}
	users, err := store.ListActiveUsers(ctx, now)
	if err != nil || !reflect.DeepEqual(users, []string{"u1", "u2"}) {
		t.Fatalf("active users = %v, err = %v", users, err)
	}
	stale, err := store.ListByUser(ctx, "stale")
	if err != nil || len(stale) != 0 {
		t.Fatalf("stale list = %v, err = %v", stale, err)
	}
}

func TestListErrorsAfterMissingPrimary(t *testing.T) {
	ctx := context.Background()
	store, client := mutationFixture(t)
	if err := client.ZAdd(ctx, store.userKey("u"), goredis.Z{Member: "missing", Score: 2}, goredis.Z{Member: "bad", Score: 1}).Err(); err != nil {
		t.Fatal(err)
	}
	key := store.sessionKey("bad")
	if err := client.Set(ctx, key, "bad JSON", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ListByUser(ctx, "u"); err == nil {
		t.Fatal("expected codec error")
	}
	if _, err := store.ListActiveUsers(ctx, time.Now()); err == nil {
		t.Fatal("expected codec error in subsequent page")
	}
	if err := client.Del(ctx, key).Err(); err != nil {
		t.Fatal(err)
	}
	if err := client.SAdd(ctx, key, "wrong type").Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ListByUser(ctx, "u"); err == nil {
		t.Fatal("expected GET failure after missing primary")
	}
}
