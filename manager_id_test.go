package session_test

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/boxgo/session"
	"github.com/boxgo/session/store/memory"
)

func TestCreateIssuesUsableSessionIDs(t *testing.T) {
	ctx := context.Background()
	m := session.NewManager(memory.NewMemoryStore())
	first, err := m.Create(ctx, "alice", time.Hour, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.Open(ctx, "alice", "", time.Hour, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == second.ID {
		t.Fatal("two creations returned the same session ID")
	}
	for _, s := range []*session.Session{first, second} {
		secret, err := base64.RawURLEncoding.Strict().DecodeString(s.ID)
		if err != nil || len(secret) != 32 {
			t.Fatal("expected a 32-byte random token in URL-safe encoding")
		}
		got, err := m.Get(ctx, s.ID, true)
		if err != nil || got.UserID != "alice" {
			t.Fatalf("lookup with issued ID returned %v, %v", got, err)
		}
	}
}

type routedTestStore struct{ *testStore }

func (s *routedTestStore) FormatSessionID(user, token string) string { return user + "." + token }

func TestCreatePassesIssuedIDToStore(t *testing.T) {
	store := &routedTestStore{newTestStore()}
	m := session.NewManager(store)
	created, err := m.Create(context.Background(), "alice", time.Hour, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	user, token, ok := strings.Cut(created.ID, ".")
	if !ok || user != "alice" || len(token) != 43 || store.records[created.ID] == nil {
		t.Fatal("the store and caller must receive the same routed ID")
	}
}

type fixedIDStore struct {
	*testStore
	attempts int
}

func (*fixedIDStore) FormatSessionID(_, _ string) string { return "fixed" }

func (s *fixedIDStore) CreateSession(ctx context.Context, record *session.Session) (bool, error) {
	s.attempts++
	if s.records[record.ID] != nil {
		return false, nil
	}
	return true, s.Upsert(ctx, record)
}

func TestCreateOnlyForNewMultiSessionIDs(t *testing.T) {
	ctx := context.Background()
	store := &fixedIDStore{testStore: newTestStore()}
	m := session.NewManager(store, session.WithEventEnabled(true))
	_, events, cancel := m.Subscribe(8)
	defer cancel()

	first, err := m.Create(ctx, "alice", time.Hour, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Open(ctx, "bob", "", time.Hour, 0, nil); !errors.Is(err, session.ErrSessionIDConflict) {
		t.Fatalf("ID collision: %v", err)
	}
	if store.attempts != 2 || store.records[first.ID].UserID != "alice" || len(events) != 1 {
		t.Fatal("a collision must leave the old session and its event stream intact")
	}
	if e := <-events; e.Type != session.EventCreated || e.SessionID != first.ID {
		t.Fatalf("unexpected creation event: %+v", e)
	}
	if _, err := m.Open(ctx, "bob", first.ID, time.Hour, 0, nil); err != nil {
		t.Fatal(err)
	}
	single := session.NewManager(store, session.WithMode(session.ModeSingle))
	if _, err := single.Create(ctx, "alice", time.Hour, 0, nil); err != nil {
		t.Fatal(err)
	}
	if store.attempts != 2 || store.records[first.ID].UserID != "alice" {
		t.Fatal("explicit Open and single-session Create must use replacement semantics")
	}
}
