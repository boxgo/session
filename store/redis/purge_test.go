package redis

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/boxgo/session"
	goredis "github.com/redis/go-redis/v9"
)

func TestPurgeProtectsCurrentOwnerAndDeadline(t *testing.T) {
	ctx := context.Background()
	store, client := mutationFixture(t)
	now := time.Now().Truncate(time.Second)
	record := &session.Session{ID: "shared", UserID: "new", ExpiresAt: now.Add(time.Hour), DeletedAt: now.Add(2 * time.Hour)}
	seedIndexedRecord(t, store, client, record, 0)
	if err := client.ZAdd(ctx, store.userKey("old"), goredis.Z{Member: record.ID}).Err(); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []string{"old", "new"} {
		if err := client.ZAdd(ctx, store.deletedKey(), goredis.Z{Member: store.deletedMember(uid, record.ID), Score: float64(now.Unix())}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	ids, err := store.Purge(ctx, now)
	if err != nil || len(ids) != 0 {
		t.Fatalf("purged = %v, err = %v", ids, err)
	}
	got, err := store.Get(ctx, record.ID)
	if err != nil || got.UserID != record.UserID {
		t.Fatalf("surviving record = %v, err = %v", got, err)
	}
	if n, err := client.ZCard(ctx, store.userKey("old")).Result(); err != nil || n != 0 {
		t.Fatalf("stale user index = %d, err = %v", n, err)
	}
	if score, err := client.ZScore(ctx, store.deletedKey(), store.deletedMember("new", record.ID)).Result(); err != nil || score != float64(record.DeletedAt.Unix()) {
		t.Fatalf("repaired score = %v, err = %v", score, err)
	}
}

func TestPurgeLegacySeparatorCollisionAndCanonicalEncoding(t *testing.T) {
	ctx := context.Background()
	store, client := mutationFixture(t)
	now := time.Now().Truncate(time.Second)
	early := &session.Session{UserID: "a" + deletedMemberSep + "b", ID: "c", DeletedAt: now}
	late := &session.Session{UserID: "a", ID: "b" + deletedMemberSep + "c", DeletedAt: now.Add(time.Hour)}
	for _, rec := range []*session.Session{early, late} {
		seedIndexedRecord(t, store, client, rec, 0)
		member := store.deletedMember(rec.UserID, rec.ID)
		uid, id, ok := store.parseDeletedMember(member)
		if !ok || uid != rec.UserID || id != rec.ID {
			t.Fatalf("cannot round trip %q", member)
		}
	}
	if store.deletedMember(early.UserID, early.ID) == store.deletedMember(late.UserID, late.ID) {
		t.Fatal("ambiguous new encoding")
	}
	legacy := early.UserID + deletedMemberSep + early.ID
	if err := client.ZAdd(ctx, store.deletedKey(), goredis.Z{Member: legacy, Score: float64(now.Unix())}).Err(); err != nil {
		t.Fatal(err)
	}
	ids, err := store.Purge(ctx, now)
	if err != nil || !reflect.DeepEqual(ids, []string{early.ID}) {
		t.Fatalf("purged = %v, err = %v", ids, err)
	}
	if _, err := store.Get(ctx, late.ID); err != nil {
		t.Fatal(err)
	}
	ids, err = store.Purge(ctx, late.DeletedAt)
	if err != nil || !reflect.DeepEqual(ids, []string{late.ID}) {
		t.Fatalf("second purge = %v, err = %v", ids, err)
	}
}

func TestPurgeDrainsMultipleBatches(t *testing.T) {
	ctx := context.Background()
	store, client := mutationFixture(t)
	now := time.Now().Truncate(time.Second)
	pipe := client.Pipeline()
	const total = readBatchSize + 3
	for i := 0; i < total; i++ {
		id := fmt.Sprint(i)
		pipe.ZAdd(ctx, store.userKey("u"), goredis.Z{Member: id})
		pipe.ZAdd(ctx, store.deletedKey(), goredis.Z{Member: store.deletedMember("u", id), Score: float64(now.Unix())})
	}
	if _, err := pipe.Exec(ctx); err != nil {
		t.Fatal(err)
	}
	ids, err := store.Purge(ctx, now)
	if err != nil || len(ids) != total {
		t.Fatalf("purged count = %d, err = %v", len(ids), err)
	}
	if n, err := client.Exists(ctx, store.userKey("u"), store.deletedKey()).Result(); err != nil || n != 0 {
		t.Fatalf("indexes remain = %d, err = %v", n, err)
	}
}

func TestPurgeRepairsFullBatchOfFractionalLegacyDeadlines(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, client := mutationFixture(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	deadline := now.Add(time.Nanosecond)
	pipe := client.Pipeline()
	for i := 0; i < readBatchSize; i++ {
		id := fmt.Sprint(i)
		rec := &session.Session{ID: id, UserID: "u", DeletedAt: deadline}
		data, err := store.codec.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		pipe.Set(ctx, store.sessionKey(id), data, 0)
		pipe.ZAdd(ctx, store.userKey("u"), goredis.Z{Member: id})
		pipe.ZAdd(ctx, store.deletedKey(), goredis.Z{Member: store.deletedMember("u", id), Score: float64(now.Unix())})
	}
	if _, err := pipe.Exec(ctx); err != nil {
		t.Fatal(err)
	}
	ids, err := store.Purge(ctx, now)
	if err != nil || len(ids) != 0 {
		t.Fatalf("purged ahead of deadline: count=%d, err=%v", len(ids), err)
	}
	ids, err = store.Purge(ctx, now.Add(time.Millisecond))
	if err != nil || len(ids) != readBatchSize {
		t.Fatalf("purged at millisecond boundary: count=%d, err=%v", len(ids), err)
	}
}
