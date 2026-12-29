package memory

import (
	"context"
	"testing"
	"time"

	"github.com/boxgo/session"
)

func TestMemoryBatchCompatible(t *testing.T) {
	a, b := NewMemoryStore(), NewMemoryStore()
	if !a.BatchCompatible(b) || a.BatchCompatible(a) || a.BatchCompatible(nil) {
		t.Fatal("compatible stores must be distinct memory backends")
	}
}

func TestMemoryBatchReadAndCommit(t *testing.T) {
	ctx := context.Background()
	a, b := NewMemoryStore(), NewMemoryStore()
	now := time.Now()
	live := &session.Session{ID: "a", UserID: "u", CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour), Payload: map[string]string{"k": "v"}}
	if err := a.Upsert(ctx, live); err != nil {
		t.Fatal(err)
	}
	records := []session.BatchRecord{
		{Store: a, ID: "a", UserID: "u"},
		{Store: b, ID: "missing", UserID: "u"},
	}
	if err := a.BatchRead(ctx, records); err != nil {
		t.Fatal(err)
	}
	if records[0].Session == nil || records[0].Session.Payload["k"] != "v" || records[1].Session != nil || records[1].Snapshot != nil {
		t.Fatalf("read: %+v %+v", records[0], records[1])
	}
	records[0].Session.Payload["k"] = "mutated"
	again := []session.BatchRecord{{Store: a, ID: "a", UserID: "u"}}
	if err := a.BatchRead(ctx, again); err != nil || again[0].Session.Payload["k"] != "v" {
		t.Fatal("snapshot aliased")
	}
	wrong := []session.BatchRecord{{Store: a, ID: "a", UserID: "other"}}
	if err := a.BatchRead(ctx, wrong); err != session.ErrInvalidArgument {
		t.Fatalf("owner: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := a.BatchRead(canceled, again); err != context.Canceled {
		t.Fatalf("canceled read: %v", err)
	}

	created := live.Clone()
	created.Payload = map[string]string{"k": "next"}
	commit := []session.BatchRecord{
		{Store: a, ID: "a", UserID: "u", Snapshot: records[0].Snapshot, Session: created, Event: session.EventCreated},
		{Store: b, ID: "b", UserID: "u", Session: &session.Session{ID: "b", UserID: "u", CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour)}, Event: session.EventCreated, CreateOnly: true},
	}
	if err := a.BatchCommit(ctx, commit); err != nil {
		t.Fatal(err)
	}
	got, err := a.Get(ctx, "a")
	if err != nil || got.Payload["k"] != "next" {
		t.Fatalf("put: %+v %v", got, err)
	}
	if _, err := b.Get(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := a.BatchCommit(ctx, commit); err != session.ErrConflict {
		t.Fatalf("stale snapshot: %v", err)
	}

	fresh := []session.BatchRecord{{Store: a, ID: "a", UserID: "u"}}
	if err := a.BatchRead(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	if err := a.BatchCommit(ctx, []session.BatchRecord{{
		Store: a, ID: "a", UserID: "u", Snapshot: fresh[0].Snapshot, Session: created, Event: session.EventCreated, CreateOnly: true,
	}}); err != session.ErrSessionIDConflict {
		t.Fatalf("create only: %v", err)
	}
	if err := a.BatchCommit(ctx, []session.BatchRecord{{
		Store: a, ID: "a", UserID: "u", Snapshot: fresh[0].Snapshot, Session: created, ValidUntil: time.Now().Add(-time.Second),
	}}); err != session.ErrConflict {
		t.Fatalf("deadline: %v", err)
	}
	deleted := created.Clone()
	deleted.DeletedAt = now
	if err := a.BatchCommit(ctx, []session.BatchRecord{{
		Store: a, ID: "a", UserID: "u", Snapshot: fresh[0].Snapshot, Session: deleted, Event: session.EventDeleted,
	}}); err != nil {
		t.Fatal(err)
	}
	got, err = a.Get(ctx, "a")
	if err != nil || got.DeletedAt.IsZero() {
		t.Fatalf("delete: %+v %v", got, err)
	}
}

func TestMemoryBatchCommitGuards(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	if err := s.BatchCommit(ctx, nil); err != session.ErrInvalidArgument {
		t.Fatalf("empty: %v", err)
	}
	tooMany := make([]session.BatchRecord, session.MaxBatchRecords+1)
	if err := s.BatchCommit(ctx, tooMany); err != session.ErrInvalidArgument {
		t.Fatalf("too many: %v", err)
	}
	if err := s.BatchCommit(ctx, []session.BatchRecord{{Store: s, ID: "a", UserID: "u"}, {Store: s, ID: "b", UserID: "other"}}); err != session.ErrInvalidArgument {
		t.Fatalf("mixed user: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.BatchCommit(canceled, []session.BatchRecord{{Store: s, ID: "a", UserID: "u"}}); err != context.Canceled {
		t.Fatalf("canceled commit: %v", err)
	}
	if err := s.BatchRead(ctx, []session.BatchRecord{{ID: "a", UserID: "u"}}); err != session.ErrBatchUnsupported {
		t.Fatalf("foreign read: %v", err)
	}
	expired := &session.Session{ID: "late", UserID: "u", DeletedAt: time.Now().Add(-time.Second)}
	if err := s.BatchCommit(ctx, []session.BatchRecord{{
		Store: s, ID: "late", UserID: "u", Session: expired, Event: session.EventCreated,
	}}); err != session.ErrConflict {
		t.Fatalf("expired put: %v", err)
	}
}
