package session_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/boxgo/session"
)

// testStore deliberately returns shared records to exercise the original Store contract.
type testStore struct {
	records          map[string]*session.Session
	getErr, writeErr error
}

func newTestStore() *testStore {
	return &testStore{records: make(map[string]*session.Session)}
}

func (s *testStore) Get(_ context.Context, id string) (*session.Session, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	record := s.records[id]
	if record == nil {
		return nil, session.ErrSessionNotFound
	}
	return record, nil
}

func (s *testStore) Upsert(_ context.Context, v *session.Session) error {
	if s.writeErr != nil {
		return s.writeErr
	}
	s.records[v.ID] = v
	return nil
}

func (s *testStore) ListByUser(_ context.Context, uid string) ([]*session.Session, error) {
	var result []*session.Session
	for _, record := range s.records {
		if record.UserID == uid {
			result = append(result, record)
		}
	}
	return result, nil
}

func (s *testStore) ListUsers(_ context.Context) ([]string, error) {
	var users []string
	seen := make(map[string]bool)
	for _, record := range s.records {
		if !seen[record.UserID] {
			users = append(users, record.UserID)
			seen[record.UserID] = true
		}
	}
	return users, nil
}

func (s *testStore) Delete(ctx context.Context, id string, at time.Time) error {
	record, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	record.DeletedAt = at
	return nil
}

func (s *testStore) DeleteByUser(_ context.Context, uid string, at time.Time) ([]string, error) {
	var ids []string
	for _, record := range s.records {
		if record.UserID == uid {
			record.DeletedAt = at
			ids = append(ids, record.ID)
		}
	}
	return ids, nil
}

func (s *testStore) Purge(_ context.Context, now time.Time) ([]string, error) {
	var ids []string
	for id, record := range s.records {
		if !record.DeletedAt.IsZero() && !record.DeletedAt.After(now) {
			delete(s.records, id)
			ids = append(ids, id)
		}
	}
	return ids, nil
}

type partialPurgeStore struct {
	*testStore
	err error
}

func (s *partialPurgeStore) Purge(context.Context, time.Time) ([]string, error) {
	return []string{"removed"}, s.err
}

func TestPurgePublishesConfirmedIDsOnPartialFailure(t *testing.T) {
	failure := errors.New("next batch unavailable")
	m := session.NewManager(&partialPurgeStore{newTestStore(), failure}, session.WithEventEnabled(true))
	_, events, cancel := m.Subscribe(1)
	defer cancel()

	ids, err := m.Purge(context.Background())
	if !errors.Is(err, failure) || len(ids) != 1 || ids[0] != "removed" {
		t.Fatalf("Purge returned %v, %v", ids, err)
	}
	select {
	case event := <-events:
		if event.Type != session.EventPurged || event.SessionID != ids[0] {
			t.Fatalf("unexpected event: %+v", event)
		}
	default:
		t.Fatal("missing event for the confirmed deletion")
	}
}

func TestLegacyStoreSnapshotsAndFailedWrites(t *testing.T) {
	ctx := context.Background()
	s := newTestStore()
	now := time.Unix(123, 0)
	m := session.NewManager(s, session.WithNowFunc(func() time.Time { return now }), session.WithMode(session.ModeSingle))
	payload := map[string]string{"key": "original"}
	result, err := m.Open(ctx, "u", "s", time.Hour, time.Hour, payload)
	if err != nil {
		t.Fatal(err)
	}
	result.Payload["key"] = "result"
	payload["key"] = "input"
	list, err := m.ListByUser(ctx, "u", false)
	if err != nil || len(list) != 1 || list[0].Payload["key"] != "original" {
		t.Fatalf("list %v, %v", list, err)
	}
	list[0].Payload["key"] = "list"
	saved, err := m.Get(ctx, "s", false)
	if err != nil || saved.Payload["key"] != "original" {
		t.Fatalf("get %v, %v", saved, err)
	}
	empty, err := m.ListByUser(ctx, "missing", true)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("missing user %v, %v", empty, err)
	}
	before := *s.records["s"]
	s.getErr = errors.New("read failed")
	if _, err := m.Open(ctx, "u", "new", time.Hour, time.Hour, nil); !errors.Is(err, s.getErr) {
		t.Fatalf("Open returned %v", err)
	}
	if s.records["s"].ID != before.ID || s.records["s"].DeletedAt != before.DeletedAt {
		t.Fatal("failed lookup changed existing session")
	}
	s.getErr = nil
	s.writeErr = errors.New("write failed")
	now = now.Add(time.Second)
	if _, err := m.Refresh(ctx, "s", time.Minute, 0); !errors.Is(err, s.writeErr) {
		t.Fatalf("Refresh returned %v", err)
	}
	if s.records["s"].UpdatedAt != before.UpdatedAt || s.records["s"].DeletedAt != before.DeletedAt || s.records["s"].ExpiresAt != before.ExpiresAt {
		t.Fatal("failed refresh modified a borrowed record")
	}
}

func TestEventPayloadsAreIsolated(t *testing.T) {
	ctx := context.Background()
	m := session.NewManager(newTestStore(), session.WithEventEnabled(true))
	_, one, cancelOne := m.Subscribe(1)
	defer cancelOne()
	_, two, cancelTwo := m.Subscribe(1)
	defer cancelTwo()
	v, err := m.Open(ctx, "u", "s", time.Hour, 0, map[string]string{"k": "v"})
	if err != nil {
		t.Fatal(err)
	}
	v.Payload["k"] = "changed"
	a, b := <-one, <-two
	if a.Session.Payload["k"] != "v" {
		t.Fatal("event aliases Open result")
	}
	a.Session.Payload["k"] = "changed"
	if b.Session.Payload["k"] != "v" {
		t.Fatal("events share a payload")
	}
	got, err := m.Get(ctx, "s", false)
	if err != nil || got.Payload["k"] != "v" {
		t.Fatalf("store leaked mutable state: %v, %v", got, err)
	}
}

// These promoted methods expose accidental bypasses of the decorator's Upsert.
type extendedStore struct{ *testStore }

func (s *extendedStore) SupportsSessionExtensions(store session.Store) bool { return store == s }

func (*extendedStore) OpenSession(context.Context, *session.Session, bool) (*session.Session, []string, error) {
	return nil, nil, errors.New("OpenSession bypassed the decorator")
}

func (*extendedStore) RefreshSession(context.Context, string, time.Time, time.Time, time.Time) (*session.Session, error) {
	return nil, errors.New("RefreshSession bypassed the decorator")
}

type decoratedStore struct {
	*extendedStore
	upserts int
}

func (s *decoratedStore) Upsert(ctx context.Context, v *session.Session) error {
	s.upserts++
	return s.extendedStore.Upsert(ctx, v)
}

func TestPromotedExtensionsRespectStoreDecorator(t *testing.T) {
	s := &decoratedStore{extendedStore: &extendedStore{newTestStore()}}
	m := session.NewManager(s)
	ctx := context.Background()
	if _, err := m.Open(ctx, "u", "s", time.Hour, time.Hour, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Refresh(ctx, "s", time.Hour, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := m.Expire(ctx, "s", time.Hour); err != nil {
		t.Fatal(err)
	}
	if s.upserts != 3 {
		t.Fatalf("decorator saw %d writes, want 3", s.upserts)
	}
}
