package session_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/boxgo/session"
	"github.com/boxgo/session/store/memory"
)

func TestBatchCallbackAndConflict(t *testing.T) {
	ctx := context.Background()
	a := session.NewManager(memory.NewMemoryStore())
	b := session.NewManager(memory.NewMemoryStore())
	g, err := session.NewGroup(a, b)
	if err != nil {
		t.Fatal(err)
	}
	var saved *session.Batch
	abort := errors.New("abort")
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		saved = tx
		if _, err := tx.Open(a, "a", time.Hour, 0, nil); err != nil {
			return err
		}
		return abort
	})
	if err != abort {
		t.Fatal(err)
	}
	if _, err = saved.Get(a, "a", false); err != session.ErrBatchClosed {
		t.Fatal(err)
	}
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		if _, err := tx.Open(a, "a", time.Hour, 0, nil); err != nil {
			return err
		}
		if err := tx.Preload(session.Ref(a, "a"), session.Ref(b, "b")); err != nil {
			return err
		}
		if _, err := tx.Get(b, "b", false); err != session.ErrSessionNotFound {
			t.Fatalf("missing: %v", err)
		}
		_, err := b.Open(ctx, "u", "b", time.Hour, 0, nil)
		return err
	})
	if err != session.ErrConflict {
		t.Fatal(err)
	}
	if _, err = a.Get(ctx, "a", false); err != session.ErrSessionNotFound {
		t.Fatal("partial commit")
	}
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		rec, err := tx.Create(a, time.Hour, 0, map[string]string{"key": "initial"})
		if err != nil {
			return err
		}
		rec.Payload["key"] = "mutated"
		read, err := tx.Get(a, rec.ID, true)
		if err != nil || read.Payload["key"] != "initial" {
			t.Fatal("snapshot aliased")
		}
		return tx.Delete(b, "b")
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.Get(ctx, "b", true); err != session.ErrSessionNotFound {
		t.Fatal(err)
	}
	if _, err = session.NewGroup(session.NewManager(memory.NewMemoryStore(), session.WithMode(session.ModeSingle))); err != session.ErrBatchUnsupported {
		t.Fatal(err)
	}
}

func TestBatchGroupAndCallbackGuards(t *testing.T) {
	ctx := context.Background()
	store := memory.NewMemoryStore()
	m := session.NewManager(store)
	g, err := session.NewGroup(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.NewGroup(); err != session.ErrInvalidArgument {
		t.Fatalf("empty group: %v", err)
	}
	if _, err := session.NewGroup(nil); err != session.ErrBatchUnsupported {
		t.Fatalf("nil manager: %v", err)
	}
	if _, err := session.NewGroup(m, session.NewManager(store)); err != session.ErrBatchUnsupported {
		t.Fatalf("same store: %v", err)
	}
	if _, err := session.NewGroup(session.NewManager(newTestStore())); err != session.ErrBatchUnsupported {
		t.Fatalf("plain store: %v", err)
	}
	if err := g.Batch(ctx, "", func(*session.Batch) error { return nil }); err != session.ErrInvalidArgument {
		t.Fatalf("empty user: %v", err)
	}
	if err := g.Batch(ctx, "u", nil); err != session.ErrInvalidArgument {
		t.Fatalf("nil callback: %v", err)
	}
	var closed *session.Group
	if err := closed.Batch(ctx, "u", func(*session.Batch) error { return nil }); err != session.ErrInvalidArgument {
		t.Fatalf("nil group: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := g.Batch(canceled, "u", func(*session.Batch) error { t.Fatal("callback"); return nil }); err != context.Canceled {
		t.Fatalf("canceled: %v", err)
	}
	if err := g.Batch(ctx, "u", func(*session.Batch) error { return nil }); err != nil {
		t.Fatal(err)
	}
	during, stop := context.WithCancel(ctx)
	err = g.Batch(during, "u", func(tx *session.Batch) error {
		if _, err := tx.Create(m, time.Hour, 0, nil); err != nil {
			return err
		}
		stop()
		return nil
	})
	if err != context.Canceled {
		t.Fatalf("canceled after callback: %v", err)
	}
	if rows, err := m.ListByUser(ctx, "u", false); err != nil || len(rows) != 0 {
		t.Fatalf("canceled commit wrote: %v %v", rows, err)
	}
}

func TestBatchStickyFailureAndLimits(t *testing.T) {
	ctx := context.Background()
	m := session.NewManager(memory.NewMemoryStore())
	other := session.NewManager(memory.NewMemoryStore())
	g, err := session.NewGroup(m)
	if err != nil {
		t.Fatal(err)
	}
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		if err := tx.Refresh(m, "missing", time.Hour, 0); err != session.ErrSessionNotFound {
			t.Fatalf("refresh missing: %v", err)
		}
		if _, err := tx.Get(m, "missing", false); err != session.ErrSessionNotFound {
			t.Fatalf("sticky get: %v", err)
		}
		if err := tx.Preload(session.Ref(m, "missing")); err != session.ErrSessionNotFound {
			t.Fatalf("sticky preload: %v", err)
		}
		return nil
	})
	if err != session.ErrSessionNotFound {
		t.Fatalf("ignored failure: %v", err)
	}
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		if _, err := tx.Open(m, "id", 0, 0, nil); err != session.ErrInvalidArgument {
			t.Fatalf("ttl: %v", err)
		}
		return tx.Delete(m, "id")
	})
	if err != session.ErrInvalidArgument {
		t.Fatalf("ignored open: %v", err)
	}
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		if err := tx.Refresh(other, "id", time.Hour, 0); err != session.ErrInvalidArgument {
			t.Fatalf("foreign manager: %v", err)
		}
		return nil
	})
	if err != session.ErrInvalidArgument {
		t.Fatal(err)
	}
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		refs := make([]session.BatchRef, session.MaxBatchRecords+1)
		for i := range refs {
			refs[i] = session.Ref(m, string(rune('a'+i)))
		}
		if err := tx.Preload(refs...); err != session.ErrBatchTooLarge {
			t.Fatalf("limit: %v", err)
		}
		return nil
	})
	if err != session.ErrBatchTooLarge {
		t.Fatal(err)
	}
	var saved *session.Batch
	if err := g.Batch(ctx, "u", func(tx *session.Batch) error {
		saved = tx
		return tx.Preload()
	}); err != nil {
		t.Fatal(err)
	}
	if err := saved.Preload(session.Ref(m, "id")); err != session.ErrBatchClosed {
		t.Fatalf("closed preload: %v", err)
	}
	if _, err := saved.Open(m, "id", time.Hour, 0, nil); err != session.ErrBatchClosed {
		t.Fatalf("closed open: %v", err)
	}
}

func TestBatchLifecycleOnMemory(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(100, 0)
	m := session.NewManager(memory.NewMemoryStore(), session.WithNowFunc(func() time.Time { return now }), session.WithEventEnabled(true))
	g, err := session.NewGroup(m)
	if err != nil {
		t.Fatal(err)
	}
	_, events, stop := m.Subscribe(8)
	defer stop()
	var id string
	var created time.Time
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		rec, err := tx.Create(m, time.Hour, 2*time.Hour, map[string]string{"k": "v"})
		if err != nil {
			return err
		}
		id, created = rec.ID, rec.CreatedAt
		now = now.Add(time.Minute)
		opened, err := tx.Open(m, id, time.Hour, 2*time.Hour, map[string]string{"k": "v2"})
		if err != nil || !opened.CreatedAt.Equal(created) {
			t.Fatalf("createdAt: %v %v", opened, err)
		}
		if err := tx.Refresh(m, id, 0, 0); err != session.ErrInvalidArgument {
			t.Fatalf("refresh ttl: %v", err)
		}
		return nil
	})
	if err != session.ErrInvalidArgument {
		t.Fatal(err)
	}
	if _, err := m.Get(ctx, id, false); err != session.ErrSessionNotFound {
		t.Fatal("failed refresh committed")
	}
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		rec, err := tx.Create(m, time.Hour, 2*time.Hour, map[string]string{"k": "v"})
		if err != nil {
			return err
		}
		id, created = rec.ID, rec.CreatedAt
		now = now.Add(time.Minute)
		opened, err := tx.Open(m, id, time.Hour, 2*time.Hour, map[string]string{"k": "v2"})
		if err != nil || !opened.CreatedAt.Equal(created) || opened.Payload["k"] != "v2" {
			t.Fatalf("reopen: %+v %v", opened, err)
		}
		if err := tx.Expire(m, id, time.Hour); err != nil {
			return err
		}
		if _, err := tx.Get(m, id, true); err != session.ErrSessionNotFound {
			t.Fatalf("expired get: %v", err)
		}
		if err := tx.Refresh(m, id, time.Hour, 2*time.Hour); err != nil {
			return err
		}
		got, err := tx.Get(m, id, true)
		if err != nil || got.Payload["k"] != "v2" {
			t.Fatalf("refresh: %+v %v", got, err)
		}
		if err := tx.Delete(m, id); err != nil {
			return err
		}
		if _, err := tx.Get(m, id, false); err != session.ErrSessionNotFound {
			t.Fatalf("deleted get: %v", err)
		}
		_, err = tx.Open(m, id, time.Hour, 0, map[string]string{"k": "rebuilt"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	live, err := m.Get(ctx, id, true)
	if err != nil || live.Payload["k"] != "rebuilt" || live.CreatedAt.Equal(created) {
		t.Fatalf("rebuild: %+v %v", live, err)
	}
	select {
	case evt := <-events:
		if evt.Type != session.EventCreated || evt.SessionID != id {
			t.Fatalf("event: %+v", evt)
		}
	default:
		t.Fatal("missing create event")
	}
	select {
	case evt := <-events:
		t.Fatalf("extra event: %+v", evt)
	default:
	}

	now = live.CreatedAt
	rec, err := m.Create(ctx, "u", time.Minute, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	now = rec.ExpiresAt
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		if _, err := tx.Get(m, rec.ID, true); err != session.ErrSessionNotFound {
			t.Fatalf("inactive: %v", err)
		}
		_, err := tx.Get(m, rec.ID, false)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	now = rec.DeletedAt
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		return tx.Refresh(m, rec.ID, time.Hour, time.Hour)
	})
	if err != session.ErrSessionDeleted {
		t.Fatalf("deleted refresh: %v", err)
	}
}

type stubBatchStore struct {
	*memory.MemoryStore
	read func([]session.BatchRecord) error
}

func (s *stubBatchStore) SupportsSessionExtensions(session.Store) bool { return true }

func (s *stubBatchStore) BatchRead(ctx context.Context, records []session.BatchRecord) error {
	if s.read != nil {
		return s.read(records)
	}
	return s.MemoryStore.BatchRead(ctx, records)
}

func TestBatchLoadRejectsMismatchedSnapshot(t *testing.T) {
	ctx := context.Background()
	store := &stubBatchStore{MemoryStore: memory.NewMemoryStore()}
	m := session.NewManager(store)
	g, err := session.NewGroup(m)
	if err != nil {
		t.Fatal(err)
	}
	store.read = func(records []session.BatchRecord) error {
		records[0].Session = &session.Session{ID: "other", UserID: "u"}
		return nil
	}
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		_, err := tx.Get(m, "id", false)
		return err
	})
	if err != session.ErrInvalidArgument {
		t.Fatalf("mismatch: %v", err)
	}
	store.read = func([]session.BatchRecord) error { return session.ErrConflict }
	err = g.Batch(ctx, "u", func(tx *session.Batch) error {
		_, err := tx.Get(m, "id", false)
		return err
	})
	if err != session.ErrConflict {
		t.Fatalf("read error: %v", err)
	}
}

func TestBatchClockAndDeadline(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(100, 0)
	m := session.NewManager(memory.NewMemoryStore(), session.WithNowFunc(func() time.Time { return now }))
	g, err := session.NewGroup(m)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := m.Create(ctx, "u", time.Hour, time.Minute, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = g.Batch(ctx, "u", func(tx *session.Batch) error { _, err := tx.Get(m, rec.ID, true); return err })
	if err != nil {
		t.Fatal(err)
	}
	for _, refresh := range []bool{true, false} {
		now = rec.CreatedAt
		err = g.Batch(ctx, "u", func(tx *session.Batch) error {
			if _, err := tx.Open(m, "other", time.Hour, 0, nil); err != nil {
				return err
			}
			var err error
			if refresh {
				err = tx.Refresh(m, rec.ID, time.Hour, time.Hour)
			} else {
				err = tx.Expire(m, rec.ID, time.Hour)
			}
			now = rec.DeletedAt
			return err
		})
		if err != session.ErrConflict {
			t.Fatalf("refresh=%t: %v", refresh, err)
		}
		if _, err := m.Get(ctx, "other", false); err != session.ErrSessionNotFound {
			t.Fatal("partial write")
		}
	}
}
