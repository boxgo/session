package memory

import (
	"context"
	"sync"

	"github.com/boxgo/session"
)

// Serialize multi-store lock acquisition only. Never lock across a callback.
var batchLocks sync.Mutex

type batchToken struct{ snapshot *session.Session }

func (s *MemoryStore) BatchCompatible(other session.BatchStore) bool {
	o, ok := other.(*MemoryStore)
	return ok && s != o
}

func (s *MemoryStore) BatchRead(ctx context.Context, records []session.BatchRecord) error {
	for i := range records {
		if err := ctx.Err(); err != nil {
			return err
		}
		r := &records[i]
		st, ok := r.Store.(*MemoryStore)
		if !ok || st == nil {
			return session.ErrBatchUnsupported
		}
		st.mu.RLock()
		e := st.sessions[r.ID]
		var snapshot *session.Session
		if e != nil {
			snapshot = e.snapshot
		}
		st.mu.RUnlock()
		r.Session, r.Snapshot = nil, nil
		if snapshot != nil {
			if snapshot.UserID != r.UserID {
				return session.ErrInvalidArgument
			}
			r.Session, r.Snapshot = snapshot.Clone(), batchToken{snapshot}
		}
	}
	return nil
}

func (s *MemoryStore) BatchCommit(ctx context.Context, records []session.BatchRecord) error {
	if len(records) == 0 || len(records) > session.MaxBatchRecords {
		return session.ErrInvalidArgument
	}
	for _, r := range records {
		st, ok := r.Store.(*MemoryStore)
		if !ok || st == nil || r.UserID == "" || r.ID == "" || r.UserID != records[0].UserID {
			return session.ErrInvalidArgument
		}
		if r.Event != 0 && (r.Session == nil || r.Session.ID != r.ID || r.Session.UserID != r.UserID) {
			return session.ErrInvalidArgument
		}
	}
	locked := make(map[*MemoryStore]bool)
	batchLocks.Lock()
	for _, r := range records {
		st := r.Store.(*MemoryStore)
		if !locked[st] {
			st.mu.Lock()
			locked[st] = true
		}
	}
	batchLocks.Unlock()
	defer func() {
		for st := range locked {
			st.mu.Unlock()
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}

	for _, r := range records {
		e := r.Store.(*MemoryStore).sessions[r.ID]
		now := r.Now()
		if !r.ValidUntil.IsZero() && !now.Before(r.ValidUntil) {
			return session.ErrConflict
		}
		if r.Event != 0 && r.Event != session.EventDeleted && !r.Session.DeletedAt.IsZero() && !now.Before(r.Session.DeletedAt) {
			return session.ErrConflict
		}
		if e != nil && r.CreateOnly {
			return session.ErrSessionIDConflict
		}
		if e == nil && r.Snapshot != nil || e != nil && r.Snapshot != (batchToken{e.snapshot}) {
			return session.ErrConflict
		}
	}
	for _, r := range records {
		st := r.Store.(*MemoryStore)
		if r.Event == session.EventDeleted {
			if e := st.sessions[r.ID]; e != nil {
				st.deleteLocked(e, r.Session.UpdatedAt, true)
			}
		} else if r.Event != 0 {
			st.putLocked(r.Session.Clone())
		}
	}
	return nil
}
