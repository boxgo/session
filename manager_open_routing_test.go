package session_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/boxgo/session"
)

type validatingDecorator struct {
	session.Store
	validate func(user, id string) error
}

type rejectingUpsert struct{ session.Store }

func (s rejectingUpsert) Upsert(context.Context, *session.Session) error {
	return session.ErrInvalidArgument
}

func (s validatingDecorator) ValidateSessionID(user, id string) error {
	return s.validate(user, id)
}

func TestDecoratedOpenRejectsBeforeRevokingSessions(t *testing.T) {
	ctx := context.Background()
	// The Redis s1 layout routes alice to bucket 39 (27 hex), bob to 20.
	aliceID := "s1.27." + strings.Repeat("A", 43)
	bobID := "s1.14." + strings.Repeat("A", 43)
	for _, mode := range []session.SessionMode{session.ModeSingle, session.ModeMulti} {
		for _, forwardValidator := range []bool{false, true} {
			store := newTestStore()
			var decorated session.Store = rejectingUpsert{store}
			if forwardValidator {
				decorated = validatingDecorator{Store: decorated, validate: func(user, id string) error {
					if user != "bob" || id != aliceID {
						t.Fatal("wrong validation arguments")
					}
					return session.ErrInvalidArgument
				}}
			}
			now := time.Now()
			for user, id := range map[string]string{"alice": aliceID, "bob": bobID} {
				store.records[id] = &session.Session{ID: id, UserID: user, ExpiresAt: now.Add(time.Hour)}
			}
			m := session.NewManager(decorated, session.WithMode(mode), session.WithEventEnabled(true))
			_, events, cancel := m.Subscribe(8)
			_, err := m.Open(ctx, "bob", aliceID, time.Hour, 0, nil)
			cancel()
			if !errors.Is(err, session.ErrInvalidArgument) {
				t.Fatalf("mode %v, forwarding %v: got %v", mode, forwardValidator, err)
			}
			if store.records[aliceID].UserID != "alice" || !store.records[aliceID].DeletedAt.IsZero() || !store.records[bobID].DeletedAt.IsZero() {
				t.Fatal("rejected Open changed an existing session")
			}
			if event, ok := <-events; ok {
				t.Fatalf("rejected Open published %+v", event)
			}
		}
	}
}

func TestDecoratedOpenRespectsBackendIDPolicy(t *testing.T) {
	store := newTestStore()
	m := session.NewManager(validatingDecorator{Store: store, validate: func(string, string) error { return nil }})
	id := "s1.27." + strings.Repeat("A", 43)
	got, err := m.Open(context.Background(), "bob", id, time.Hour, 0, nil)
	if err != nil || got.ID != id {
		t.Fatalf("backend accepted unrestricted ID, Open returned %+v, %v", got, err)
	}
}
