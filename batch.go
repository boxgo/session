package session

import (
	"context"
	"errors"
	"time"
)

var (
	ErrBatchUnsupported = errors.New("incompatible session batch stores or modes")
	ErrBatchClosed      = errors.New("session batch closed")
	ErrRecordTooLarge   = errors.New("encoded session exceeds batch record limit")
	ErrBatchTooLarge    = errors.New("session batch too large")
	ErrConflict         = errors.New("session snapshot conflict")
	ErrCommitUnknown    = errors.New("session batch commit outcome unknown")
)

const MaxBatchRecords = 16

// BatchStore is an optional extension for multi-session stores. Implementations
// must compare every read (including absent keys) before applying any writes.
type BatchStore interface {
	Store
	BatchCompatible(BatchStore) bool
	// BatchRead fills Session and Snapshot in place for one or more records.
	BatchRead(context.Context, []BatchRecord) error
	BatchCommit(context.Context, []BatchRecord) error
}

// BatchRecord is the storage protocol. Event zero means compare only.
// Snapshot is an opaque backend token. Session is nil only for a missing read.
type BatchRecord struct {
	Store      BatchStore
	ID, UserID string
	Snapshot   any
	Session    *Session
	Event      EventType
	CreateOnly bool
	ValidUntil time.Time
	now        func() time.Time
}

// Group is reusable across concurrent requests.
type Group struct {
	stores map[*Manager]BatchStore
	first  BatchStore
}

// NewGroup groups compatible multi-session managers. No sequential fallback.
func NewGroup(managers ...*Manager) (*Group, error) {
	if len(managers) == 0 {
		return nil, ErrInvalidArgument
	}
	g := &Group{stores: make(map[*Manager]BatchStore)}
	for _, m := range managers {
		if m == nil || m.mode != ModeMulti {
			return nil, ErrBatchUnsupported
		}
		s, ok := m.extensions.(BatchStore)
		if !ok {
			return nil, ErrBatchUnsupported
		}
		if v, ok := s.(interface{ ValidateBatch() error }); ok {
			if err := v.ValidateBatch(); err != nil {
				return nil, err
			}
		}
		if g.first == nil {
			g.first = s
		}
		for _, other := range g.stores {
			if !other.BatchCompatible(s) || !s.BatchCompatible(other) {
				return nil, ErrBatchUnsupported
			}
		}
		g.stores[m] = s
	}
	return g, nil
}

// BatchRef identifies a session within the current batch user.
type BatchRef struct {
	m  *Manager
	id string
}

// Batch is scoped to one callback and one user. Do not share between goroutines.
type Batch struct {
	group   *Group
	ctx     context.Context
	user    string
	keys    []BatchRef
	records []BatchRecord
	failure error
}

// Batch executes fn once. Only a successful return commits the staged writes.
// Values returned inside fn are provisional until Batch returns nil.
func (g *Group) Batch(ctx context.Context, user string, fn func(*Batch) error) error {
	if g == nil || g.first == nil || user == "" || fn == nil {
		return ErrInvalidArgument
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b := &Batch{group: g, ctx: ctx, user: user}
	defer func() { b.group = nil; b.records = nil; b.keys = nil }()
	if err := fn(b); err != nil {
		return err
	}
	if b.failure != nil {
		return b.failure
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(b.records) == 0 {
		return nil
	}
	if err := g.first.BatchCommit(ctx, b.records); err != nil {
		return err
	}
	for i, r := range b.records {
		if r.Event != 0 {
			b.keys[i].m.publishSession(r.Event, r.Session, r.Session.UpdatedAt)
		}
	}
	return nil
}

func (b *Batch) fail(err error) error {
	if b.failure == nil {
		b.failure = err
	}
	return err
}

// Ref selects an existing session ID for Preload.
func Ref(m *Manager, id string) BatchRef { return BatchRef{m, id} }

// Preload reads previously unseen records together. Missing records are cached
// as absent and participate in commit checks. Existing staged writes win.
func (b *Batch) Preload(refs ...BatchRef) error {
	if b.group == nil {
		return ErrBatchClosed
	}
	if b.failure != nil {
		return b.failure
	}
	start := len(b.records)
	for _, ref := range refs {
		if _, _, err := b.reserve(ref.m, ref.id, false); err != nil {
			return err
		}
	}
	return b.load(b.records[start:])
}

func (b *Batch) load(pending []BatchRecord) error {
	if len(pending) == 0 {
		return nil
	}
	if err := b.group.first.BatchRead(b.ctx, pending); err != nil {
		return b.fail(err)
	}
	for _, r := range pending {
		if r.Session != nil && (r.Session.UserID != r.UserID || r.Session.ID != r.ID) {
			return b.fail(ErrInvalidArgument)
		}
	}
	return nil
}

func (b *Batch) record(m *Manager, id string, create bool) (*BatchRecord, error) {
	r, fresh, err := b.reserve(m, id, create)
	if err != nil || !fresh || create {
		return r, err
	}
	return r, b.load(b.records[len(b.records)-1:])
}

func (b *Batch) reserve(m *Manager, id string, create bool) (*BatchRecord, bool, error) {
	if b.group == nil {
		return nil, false, ErrBatchClosed
	}
	if b.failure != nil {
		return nil, false, b.failure
	}
	store := b.group.stores[m]
	if store == nil || id == "" {
		return nil, false, b.fail(ErrInvalidArgument)
	}
	key := BatchRef{m, id}
	for i, k := range b.keys {
		if k == key {
			if create {
				return nil, false, b.fail(ErrSessionIDConflict)
			}
			return &b.records[i], false, nil
		}
	}
	if len(b.keys) >= MaxBatchRecords {
		return nil, false, b.fail(ErrBatchTooLarge)
	}
	r := BatchRecord{Store: store, ID: id, UserID: b.user, CreateOnly: create, now: m.nowFn}
	b.keys = append(b.keys, key)
	b.records = append(b.records, r)
	return &b.records[len(b.records)-1], true, nil
}

func (r *BatchRecord) limit(t time.Time) {
	if !t.IsZero() && (r.ValidUntil.IsZero() || t.Before(r.ValidUntil)) {
		r.ValidUntil = t
	}
}

// Now returns the manager clock for stores without their own server clock.
func (r *BatchRecord) Now() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// Get returns a detached snapshot, including prior writes in the callback.
func (b *Batch) Get(m *Manager, id string, activeOnly bool) (*Session, error) {
	r, err := b.record(m, id, false)
	if err != nil {
		return nil, err
	}
	s := r.Session
	if s == nil || r.Event == EventDeleted {
		return nil, ErrSessionNotFound
	}
	if activeOnly {
		if !s.ActiveAt(m.nowFn()) {
			return nil, ErrSessionNotFound
		}
		r.limit(s.ExpiresAt)
		r.limit(s.DeletedAt)
	}
	return s.Clone(), nil
}

// Create issues an ID immediately so another staged record can reference it.
func (b *Batch) Create(m *Manager, ttl, retention time.Duration, payload map[string]string) (*Session, error) {
	return b.Open(m, "", ttl, retention, payload)
}

// Open stages a new or replacement session without transferring ownership.
func (b *Batch) Open(m *Manager, id string, ttl, retention time.Duration, payload map[string]string) (*Session, error) {
	if b.group == nil {
		return nil, ErrBatchClosed
	}
	if ttl <= 0 || b.group.stores[m] == nil {
		return nil, b.fail(ErrInvalidArgument)
	}
	create := id == ""
	if create {
		var err error
		id, err = m.issueID(b.user)
		if err != nil {
			return nil, b.fail(err)
		}
	}
	r, err := b.record(m, id, create)
	if err != nil {
		return nil, err
	}
	now := m.nowFn()
	s := &Session{ID: id, UserID: b.user, CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(ttl), DeletedAt: calcDeletedAt(now, retention), Payload: cloneMap(payload)}
	if r.Session != nil && r.Event != EventDeleted {
		s.CreatedAt = r.Session.CreatedAt
	}
	r.Session, r.Event = s, EventCreated
	return s.Clone(), nil
}

func (b *Batch) change(m *Manager, id string, ttl, retention time.Duration, event EventType) error {
	r, err := b.record(m, id, false)
	if err != nil {
		return err
	}
	if r.Session == nil || r.Event == EventDeleted {
		return b.fail(ErrSessionNotFound)
	}
	s := r.Session.Clone()
	now := m.nowFn()
	if !s.DeletedAt.IsZero() && !s.DeletedAt.After(now) {
		return b.fail(ErrSessionDeleted)
	}
	// Refresh and Expire replace DeletedAt. Preserve the deadline they relied on.
	r.limit(s.DeletedAt)
	s.UpdatedAt = now
	if event == EventDeleted {
		s.DeletedAt = now
	} else {
		s.ExpiresAt = now.Add(ttl)
		s.DeletedAt = calcDeletedAt(now, retention)
	}
	r.Session, r.Event = s, event
	return nil
}

// Refresh renews a recoverable session.
func (b *Batch) Refresh(m *Manager, id string, ttl, retention time.Duration) error {
	if ttl <= 0 {
		return b.fail(ErrInvalidArgument)
	}
	return b.change(m, id, ttl, retention, EventRefreshed)
}

// Expire ends activity while preserving a recovery window.
func (b *Batch) Expire(m *Manager, id string, retention time.Duration) error {
	return b.change(m, id, 0, retention, EventExpired)
}

// Delete revokes the record immediately on commit.
func (b *Batch) Delete(m *Manager, id string) error {
	return b.change(m, id, 0, 0, EventDeleted)
}
