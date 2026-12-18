package redis

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/boxgo/session"
	goredis "github.com/redis/go-redis/v9"
)

func mutationFixture(t *testing.T) (*RedisStore, *goredis.Client) {
	t.Helper()
	server := miniredis.RunT(t)
	client := goredis.NewClient(&goredis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return NewRedisStore(client, "mutation"), client
}

func TestCreateSessionInsertsOnce(t *testing.T) {
	store, client := mutationFixture(t)
	ctx := context.Background()
	now := time.Now()
	record := session.Session{ID: "sid", UserID: "alice", CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour), DeletedAt: now.Add(2 * time.Hour)}
	const writers = 8
	type result struct {
		label    string
		inserted bool
		err      error
	}
	start := make(chan struct{})
	done := make(chan result, writers)
	for i := 0; i < writers; i++ {
		go func(label string) {
			<-start
			candidate := record
			candidate.Payload = map[string]string{"winner": label}
			inserted, err := store.CreateSession(ctx, &candidate)
			done <- result{label, inserted, err}
		}(fmt.Sprint(i))
	}
	close(start)
	var winner string
	for i := 0; i < writers; i++ {
		r := <-done
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.inserted {
			if winner != "" {
				t.Fatal("multiple creates succeeded")
			}
			winner = r.label
		}
	}
	list, err := store.ListByUser(ctx, record.UserID)
	if err != nil || winner == "" || len(list) != 1 || list[0].Payload["winner"] != winner {
		t.Fatalf("persisted winner: %+v, want %q, err %v", list, winner, err)
	}
	score, err := client.ZScore(ctx, store.deletedKey(), store.deletedMember(record.UserID, record.ID)).Result()
	if err != nil || score != deadlineScore(record.DeletedAt) {
		t.Fatalf("unexpected deletion index: %v, %v", score, err)
	}
	if ttl, err := client.PTTL(ctx, store.sessionKey(record.ID)).Result(); err != nil || ttl <= 0 {
		t.Fatalf("expected expiring session key, got %v, %v", ttl, err)
	}
	if err := store.DeleteSessionNow(ctx, record.ID, now); err != nil {
		t.Fatal(err)
	}
	if inserted, err := store.CreateSession(ctx, &record); err != nil || inserted {
		t.Fatalf("replayed create after revocation: %v, %v", inserted, err)
	}
}

func TestCreateSessionChecksIndexesBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name      string
		userIndex bool
		wrongType bool
	}{
		{"wrong user index type", true, true}, {"wrong deletion index type", false, true},
		{"existing user index member", true, false}, {"existing deletion index member", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, client := mutationFixture(t)
			ctx := context.Background()
			now := time.Now()
			rec := &session.Session{ID: "sid", UserID: "new", CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour)}
			key, member := store.deletedKey(), store.deletedMember(rec.UserID, rec.ID)
			other := store.userKey(rec.UserID)
			if tc.userIndex {
				key, member, other = other, rec.ID, key
			}
			var err error
			if tc.wrongType {
				err = client.Set(ctx, key, "existing", 0).Err()
			} else {
				err = client.ZAdd(ctx, key, goredis.Z{Score: 1, Member: member}).Err()
			}
			if err != nil {
				t.Fatal(err)
			}
			inserted, err := store.CreateSession(ctx, rec)
			if inserted || (err != nil) != tc.wrongType {
				t.Fatalf("unexpected create result: inserted=%v err=%v", inserted, err)
			}
			n, err := client.Exists(ctx, store.sessionKey(rec.ID), other).Result()
			if err != nil || n != 0 {
				t.Fatalf("partial creation: new keys=%d, err=%v", n, err)
			}
			if tc.wrongType {
				if v, err := client.Get(ctx, key).Result(); err != nil || v != "existing" {
					t.Fatalf("existing key changed: %q, %v", v, err)
				}
			} else if v, err := client.ZScore(ctx, key, member).Result(); err != nil || v != 1 {
				t.Fatalf("existing member changed: %v, %v", v, err)
			}
		})
	}
}

func TestOpenSessionUpdatesOwnershipAndKeepsCreationTime(t *testing.T) {
	store, client := mutationFixture(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	first := &session.Session{ID: "sid", UserID: "first", CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour), DeletedAt: now.Add(2 * time.Hour)}
	if _, _, err := store.OpenSession(ctx, first, false); err != nil {
		t.Fatal(err)
	}
	second := *first
	second.UserID = "second"
	second.CreatedAt = now.Add(time.Minute)
	old, _, err := store.OpenSession(ctx, &second, false)
	if err != nil || old == nil || old.UserID != first.UserID {
		t.Fatalf("unexpected previous owner: %+v, %v", old, err)
	}
	if n, err := client.ZCard(ctx, store.userKey(first.UserID)).Result(); err != nil || n != 0 {
		t.Fatalf("old user index has %d members, error %v", n, err)
	}
	if _, err := client.ZScore(ctx, store.deletedKey(), store.deletedMember(first.UserID, first.ID)).Result(); !errors.Is(err, goredis.Nil) {
		t.Fatalf("old cleanup entry still exists: %v", err)
	}
	third := second
	third.CreatedAt = second.CreatedAt.Add(time.Minute)
	if previous, _, err := store.OpenSession(ctx, &third, false); err != nil || previous != nil || !third.CreatedAt.Equal(second.CreatedAt) {
		t.Fatalf("same owner's creation time = %v, error %v", third.CreatedAt, err)
	}
}

func TestSingleSessionConcurrentOpen(t *testing.T) {
	store, _ := mutationFixture(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	// All Opens for this one user must complete as if run in some serial order.
	const writers = 6
	start := make(chan struct{})
	complete := make(chan error, writers)
	for i := 0; i < writers; i++ {
		id := fmt.Sprintf("sid-%d", i)
		go func() {
			<-start
			rec := &session.Session{ID: id, UserID: "one", CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour)}
			_, _, err := store.OpenSession(ctx, rec, true)
			complete <- err
		}()
	}
	close(start)
	for i := 0; i < writers; i++ {
		if err := <-complete; err != nil {
			t.Fatal(err)
		}
	}
	records, err := store.ListByUser(ctx, "one")
	if err != nil {
		t.Fatal(err)
	}
	active := 0
	for _, rec := range records {
		if rec.ActiveAt(now) {
			active++
		}
	}
	if active != 1 {
		t.Fatalf("expected 1 active session, got %d", active)
	}
}

func TestMutationsPreserveUndecodableRecord(t *testing.T) {
	store, client := mutationFixture(t)
	ctx := context.Background()
	key := store.sessionKey("sid")
	const contents = "invalid session data"
	if err := client.Set(ctx, key, contents, 0).Err(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	record := &session.Session{ID: "sid", UserID: "u", CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if _, _, err := store.OpenSession(ctx, record, false); err == nil {
		t.Fatal("open should report the decoding error")
	}
	if _, err := store.RefreshSession(ctx, record.ID, now, record.ExpiresAt, time.Time{}); err == nil {
		t.Fatal("refresh should report the decoding error")
	}
	if got, err := client.Get(ctx, key).Result(); err != nil || got != contents {
		t.Fatalf("record changed: got %q, error %v", got, err)
	}
}

func TestExpireKeepsRedisRecordUntilDeletion(t *testing.T) {
	store, client := mutationFixture(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Millisecond)
	mgr := session.NewManager(store, session.WithNowFunc(func() time.Time { return now }))
	opened, err := mgr.Open(ctx, "alice", "sid", time.Hour, 2*time.Hour, map[string]string{"k": "v"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Expire(ctx, opened.ID, 30*time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Get(ctx, opened.ID, true); err != session.ErrSessionNotFound {
		t.Fatalf("expired session still active: %v", err)
	}
	saved, err := mgr.Get(ctx, opened.ID, false)
	if err != nil || !saved.ExpiresAt.Equal(now) || !saved.DeletedAt.Equal(now.Add(30*time.Minute)) || saved.Payload["k"] != "v" {
		t.Fatalf("saved %+v, error %v", saved, err)
	}
	ttl, err := client.PTTL(ctx, store.sessionKey(opened.ID)).Result()
	if err != nil || ttl <= 0 {
		t.Fatalf("record TTL = %v, error %v", ttl, err)
	}
	if _, err := mgr.Refresh(ctx, opened.ID, time.Minute, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Get(ctx, opened.ID, true); err != nil {
		t.Fatalf("refresh after expire: %v", err)
	}
}

func TestRefreshAndBulkDeleteSnapshots(t *testing.T) {
	store, _ := mutationFixture(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	for _, record := range []*session.Session{
		{ID: "one", UserID: "u", Payload: map[string]string{"device": "phone"}},
		{ID: "two", UserID: "u"},
		{ID: "other", UserID: "another"},
	} {
		record.CreatedAt, record.UpdatedAt, record.ExpiresAt = now, now, now.Add(time.Hour)
		if err := store.upsert(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	expiry := now.Add(2 * time.Hour)
	refreshed, err := store.RefreshSession(ctx, "one", now, expiry, time.Time{})
	if err != nil || refreshed == nil || !refreshed.ExpiresAt.Equal(expiry) || refreshed.Payload["device"] != "phone" {
		t.Fatalf("refresh returned %+v, error %v", refreshed, err)
	}
	ids, err := store.DeleteUserSessionsNow(ctx, "u", now)
	if err != nil || len(ids) != 2 {
		t.Fatalf("bulk delete returned %v, error %v", ids, err)
	}
	for _, id := range []string{"one", "two"} {
		rec, err := store.Get(ctx, id)
		if errors.Is(err, session.ErrSessionNotFound) {
			continue
		}
		if err != nil || rec == nil || rec.ActiveAt(now) {
			t.Fatalf("unexpected state for %q: %+v, error %v", id, rec, err)
		}
	}
	before, err := store.DeleteSession(ctx, "other", now)
	if err != nil || before == nil || !before.ActiveAt(now) || before.UserID != "another" {
		t.Fatalf("expected original snapshot, got %+v, error %v", before, err)
	}
}

func TestWrongIndexTypeAbortsOpen(t *testing.T) {
	store, client := mutationFixture(t)
	ctx := context.Background()
	if err := client.Set(ctx, store.userKey("u"), "unrelated value", 0).Err(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	rec := &session.Session{ID: "sid", UserID: "u", CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if _, _, err := store.OpenSession(ctx, rec, false); err == nil {
		t.Fatal("expected an index type error")
	}
	if n, err := client.Exists(ctx, store.sessionKey(rec.ID)).Result(); err != nil || n != 0 {
		t.Fatalf("primary should not have been written: count %v, error %v", n, err)
	}
}
