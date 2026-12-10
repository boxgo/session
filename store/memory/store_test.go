package memory

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/boxgo/session"
)

func TestPurgeTracksDeadlineChanges(t *testing.T) {
	ctx := context.Background()
	base := time.Unix(100, 0)
	later := base.Add(time.Hour)
	s := NewMemoryStore()
	put := func(id, uid string, deadline time.Time) {
		t.Helper()
		if err := s.Upsert(ctx, &session.Session{ID: id, UserID: uid, DeletedAt: deadline}); err != nil {
			t.Fatal(err)
		}
	}
	purge := func(at time.Time, want ...string) {
		t.Helper()
		got, err := s.Purge(ctx, at)
		if err != nil || got == nil || len(got) != len(want) {
			t.Fatalf("Purge(%v) = %v, %v; want %v", at, got, err, want)
		}
		set := make(map[string]bool)
		for _, id := range got {
			set[id] = true
		}
		for _, id := range want {
			if !set[id] {
				t.Fatalf("missing purged ID %q", id)
			}
		}
	}

	put("renew", "u1", base)
	put("cancel", "u1", base)
	put("move", "old", later)
	put("batch", "new", time.Time{})
	if _, err := s.RefreshSession(ctx, "renew", base.Add(-time.Second), later, later); err != nil {
		t.Fatal(err)
	}
	put("cancel", "u1", time.Time{})
	put("move", "new", later)
	purge(base)
	if _, err := s.DeleteByUser(ctx, "new", base); err != nil {
		t.Fatal(err)
	}
	purge(base, "move", "batch")
	purge(later, "renew")
	got, err := s.ListUsers(ctx)
	if err != nil || len(got) != 1 || got[0] != "u1" {
		t.Fatalf("ListUsers() = %v, %v", got, err)
	}
	for i := 0; i < 100; i++ {
		put("cancel", "u1", later.Add(time.Duration(i)))
	}
	if len(s.due) != 1 {
		t.Fatalf("heap retained %d deadlines for one record", len(s.due))
	}
}

func TestMutationsReturnIndependentSnapshots(t *testing.T) {
	ctx := context.Background()
	base := time.Unix(100, 0)
	s := NewMemoryStore()
	v := &session.Session{ID: "s", UserID: "u", Payload: map[string]string{"k": "v"}, CreatedAt: base, UpdatedAt: base}
	if _, _, err := s.OpenSession(ctx, v, false); err != nil {
		t.Fatal(err)
	}
	v.CreatedAt = base.Add(time.Minute)
	if old, _, err := s.OpenSession(ctx, v, false); err != nil || old != nil || v.CreatedAt != base {
		t.Fatalf("re-open = %v, %v, created %v", old, err, v.CreatedAt)
	}
	v.Payload["k"] = "mutated"
	got, err := s.RefreshSession(ctx, "s", base, base.Add(time.Hour), time.Time{})
	if err != nil || got.Payload["k"] != "v" {
		t.Fatalf("RefreshSession() = %v, %v", got, err)
	}
	got.Payload["k"] = "mutated"
	beforeDelete, err := s.DeleteSession(ctx, "s", base)
	if err != nil || !beforeDelete.DeletedAt.IsZero() || beforeDelete.Payload["k"] != "v" {
		t.Fatalf("DeleteSession() = %v, %v", beforeDelete, err)
	}
	beforeDelete.Payload["k"] = "mutated"
	if _, err := s.RefreshSession(ctx, "s", base.Add(-time.Second), base.Add(time.Hour), time.Time{}); err != session.ErrSessionDeleted {
		t.Fatalf("expected ErrSessionDeleted, got %v", err)
	}
	v.UserID = "other"
	old, _, err := s.OpenSession(ctx, v, false)
	if err != nil || old.UserID != "u" || old.Payload["k"] != "v" || !old.DeletedAt.Equal(base) {
		t.Fatalf("transfer = %v, %v", old, err)
	}
	if got, err := s.ListByUser(ctx, "u"); got != nil || err != nil {
		t.Fatalf("old owner's index = %v, %v", got, err)
	}
}

// All managers sharing this store must observe a single active session after concurrent opens.
func TestConcurrentSingleOpen(t *testing.T) {
	ctx := context.Background()
	base := time.Unix(100, 0)
	s := NewMemoryStore()
	const count = 32
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		id := fmt.Sprint(i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := &session.Session{ID: id, UserID: "u", CreatedAt: base, UpdatedAt: base, ExpiresAt: base.Add(time.Hour)}
			_, _, err := s.OpenSession(ctx, rec, true)
			if err != nil {
				t.Error(err)
			}
			if _, err := s.ListByUser(ctx, "u"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	users, err := s.ListActiveUsers(ctx, base)
	if err != nil || len(users) != 1 || users[0] != "u" {
		t.Fatalf("active users = %v, %v", users, err)
	}
	removed, err := s.Purge(ctx, base)
	if err != nil || len(removed) != count-1 {
		t.Fatalf("purged %d of %d, %v", len(removed), count, err)
	}
}

func TestDirectStoreSupportsScheduledDelete(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	now := time.Unix(123, 0)
	if err := s.Upsert(ctx, &session.Session{ID: "s", UserID: "u"}); err != nil {
		t.Fatal(err)
	}
	future := now.Add(time.Hour)
	if err := s.Delete(ctx, "s", future); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RefreshSession(ctx, "s", now, future, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteByUser(ctx, "u", future); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RefreshSession(ctx, "s", now, future, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteUserSessionsNow(ctx, "u", now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RefreshSession(ctx, "s", now.Add(-time.Second), future, time.Time{}); err != session.ErrSessionDeleted {
		t.Fatalf("stale refresh = %v", err)
	}
}

func TestSingleReplacesOnlyRevivableSessions(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	start := time.Unix(100, 0)
	now := start
	clock := session.WithNowFunc(func() time.Time { return now })
	multi := session.NewManager(store, clock)
	single := session.NewManager(store, clock, session.WithMode(session.ModeSingle), session.WithEventEnabled(true))
	_, events, cancel := single.Subscribe(20)
	defer cancel()
	open := func(m *session.Manager, user, id string, ttl, deleteAfter time.Duration) {
		t.Helper()
		if _, err := m.Open(ctx, user, id, ttl, deleteAfter, nil); err != nil {
			t.Fatal(err)
		}
	}
	open(multi, "alice", "expired", time.Second, time.Hour)
	open(multi, "alice", "past-deadline", time.Hour, time.Second)
	now = start.Add(time.Minute)
	open(single, "alice", "phone", time.Hour, time.Hour)
	now = start.Add(2 * time.Minute)
	open(single, "alice", "tablet", time.Hour, time.Hour)
	for id, want := range map[string]time.Time{"expired": start.Add(time.Minute), "past-deadline": start.Add(time.Second)} {
		got, err := store.Get(ctx, id)
		if err != nil || !got.DeletedAt.Equal(want) {
			t.Fatalf("%s: %v, %v; want deletion at %v", id, got, err, want)
		}
	}
	// Re-admitting a revoked ID under a new owner must re-index it only there.
	open(single, "bob", "expired", time.Hour, time.Hour)
	open(single, "alice", "laptop", time.Hour, time.Hour)
	open(single, "bob", "other", time.Hour, time.Hour)
	var replacements []string
	for len(events) > 0 {
		evt := <-events
		if evt.Type == session.EventReplaced {
			replacements = append(replacements, evt.UserID+"/"+evt.SessionID)
		}
	}
	// Ownership transfer emits its own replacement event for the old owner.
	want := []string{"alice/expired", "alice/phone", "alice/expired", "alice/tablet", "bob/expired"}
	if len(replacements) != len(want) {
		t.Fatalf("replacements %v, want %v", replacements, want)
	}
	for i := range want {
		if replacements[i] != want[i] {
			t.Fatalf("replacements %v, want %v", replacements, want)
		}
	}
}
