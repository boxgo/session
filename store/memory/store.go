package memory

import (
	"container/heap"
	"context"
	"sync"
	"time"

	"github.com/boxgo/session"
)

// MemoryStore 是基于内存的 session.Store 实现，适用于低时延场景。
type MemoryStore struct {
	mu       sync.RWMutex
	sessions map[string]*entry
	userIdx  map[string]*userIndex
	due      deadlineHeap
}

// snapshot 发布后保持不可变，读者可在释放锁后复制 Payload。
type entry struct {
	snapshot     *session.Session
	candidatePos int  // 用户替换候选切片中的下标，-1 表示已经撤销。
	heapPos      int  // 未设置删除时间时为 -1。
	softDeleted  bool // 显式软删除会阻止使用旧请求时间续期。
}

// all 保留可查询的完整历史，candidates 仅维护仍可能需要被单会话登录替换的记录。
type userIndex struct {
	all        map[string]*entry
	candidates []*entry
}

func (u *userIndex) include(e *entry) {
	if e.candidatePos < 0 {
		e.candidatePos = len(u.candidates)
		u.candidates = append(u.candidates, e)
	}
}

func (u *userIndex) exclude(e *entry) {
	if e.candidatePos < 0 {
		return
	}
	last := len(u.candidates) - 1
	moved := u.candidates[last]
	u.candidates[e.candidatePos] = moved
	moved.candidatePos = e.candidatePos
	u.candidates[last] = nil
	u.candidates = u.candidates[:last]
	e.candidatePos = -1
}

// NewMemoryStore 创建一个空的 MemoryStore。
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		sessions: make(map[string]*entry, 1024),
		userIdx:  make(map[string]*userIndex, 256),
	}
}

// SupportsSessionExtensions 仅在 Manager 直接使用本实例时启用可选接口。
func (s *MemoryStore) SupportsSessionExtensions(store session.Store) bool { return s == store }

// OwnsSessionSnapshots 表示所有读取结果（包括 Payload）由调用者独占。
func (*MemoryStore) OwnsSessionSnapshots() bool { return true }

// Upsert 在内存中新增或更新会话。
func (s *MemoryStore) Upsert(_ context.Context, sess *session.Session) error {
	if sess == nil || sess.ID == "" || sess.UserID == "" {
		return session.ErrInvalidArgument
	}

	cp := sess.Clone()
	s.mu.Lock()
	s.putLocked(cp)
	s.mu.Unlock()
	return nil
}

// OpenSession 原子地替换单会话模式下的其他会话、迁移归属并保存记录。
// 同用户重开时回填 CreatedAt，跨用户重开时返回原归属快照。
func (s *MemoryStore) OpenSession(_ context.Context, sess *session.Session, single bool) (*session.Session, []string, error) {
	if sess == nil || sess.ID == "" || sess.UserID == "" {
		return nil, nil, session.ErrInvalidArgument
	}

	cp := sess.Clone()
	var previous *session.Session
	var replaced []string
	s.mu.Lock()
	if idx := s.userIdx[cp.UserID]; single && idx != nil {
		// exclude moves the tail into the removed position. The tail was already
		// examined while walking backwards, including when it is the kept ID.
		for i := len(idx.candidates) - 1; i >= 0; i-- {
			other := idx.candidates[i]
			if other.snapshot.ID == cp.ID {
				continue
			}
			if d := other.snapshot.DeletedAt; !d.IsZero() && !d.After(cp.UpdatedAt) {
				other.softDeleted = true
				idx.exclude(other)
				continue
			}
			s.deleteLocked(other, cp.UpdatedAt, true)
			replaced = append(replaced, other.snapshot.ID)
		}
	}
	if old := s.sessions[cp.ID]; old != nil {
		if old.snapshot.UserID == cp.UserID {
			cp.CreatedAt = old.snapshot.CreatedAt
			sess.CreatedAt = cp.CreatedAt
		} else {
			previous = old.snapshot
		}
	}
	s.putLocked(cp)
	s.mu.Unlock()
	return previous.Clone(), replaced, nil
}

// RefreshSession 一次加锁完成删除时间检查与续期。
func (s *MemoryStore) RefreshSession(_ context.Context, id string, now, expiresAt, deletedAt time.Time) (*session.Session, error) {
	if id == "" {
		return nil, session.ErrInvalidArgument
	}

	s.mu.Lock()
	e := s.sessions[id]
	if e == nil {
		s.mu.Unlock()
		return nil, session.ErrSessionNotFound
	}
	if d := e.snapshot.DeletedAt; e.softDeleted || (!d.IsZero() && !d.After(now)) {
		s.mu.Unlock()
		return nil, session.ErrSessionDeleted
	}
	cp := *e.snapshot
	cp.UpdatedAt = now
	cp.ExpiresAt = expiresAt
	cp.DeletedAt = deletedAt
	s.userIdx[cp.UserID].include(e)
	s.replaceLocked(e, &cp)
	s.mu.Unlock()
	return cp.Clone(), nil
}

// Get 按 ID 查询单个会话。
func (s *MemoryStore) Get(_ context.Context, sessionID string) (*session.Session, error) {
	if sessionID == "" {
		return nil, session.ErrInvalidArgument
	}

	s.mu.RLock()
	e := s.sessions[sessionID]
	if e == nil {
		s.mu.RUnlock()
		return nil, session.ErrSessionNotFound
	}
	snapshot := e.snapshot
	s.mu.RUnlock()
	return snapshot.Clone(), nil
}

// ListUsers 查询当前内存中的全部用户ID。
func (s *MemoryStore) ListUsers(_ context.Context) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	ans := make([]string, 0, len(s.userIdx))
	for userID := range s.userIdx {
		ans = append(ans, userID)
	}
	return ans, nil
}

// ListActiveUsers 按用户查询活跃性，每个用户遇到第一条活跃会话即停止检查。
func (s *MemoryStore) ListActiveUsers(_ context.Context, now time.Time) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	users := make([]string, 0, len(s.userIdx))
	for uid, entries := range s.userIdx {
		for _, e := range entries.all {
			if e.snapshot.ActiveAt(now) {
				users = append(users, uid)
				break
			}
		}
	}
	return users, nil
}

// ListByUser 查询某个用户的全部会话。
func (s *MemoryStore) ListByUser(_ context.Context, userID string) ([]*session.Session, error) {
	if userID == "" {
		return nil, session.ErrInvalidArgument
	}

	s.mu.RLock()
	idx := s.userIdx[userID]
	if idx == nil {
		s.mu.RUnlock()
		return nil, nil
	}
	ans := make([]*session.Session, 0, len(idx.all))
	for _, e := range idx.all {
		ans = append(ans, e.snapshot)
	}
	s.mu.RUnlock()

	for i, snapshot := range ans {
		ans[i] = snapshot.Clone()
	}
	return ans, nil
}

// Delete 将单个会话标记为删除态（软删除）。
func (s *MemoryStore) Delete(_ context.Context, sessionID string, deletedAt time.Time) error {
	_, err := s.markDeleted(sessionID, deletedAt, false)
	return err
}

// DeleteSession 原子地标记删除并返回变更前的快照。
func (s *MemoryStore) DeleteSession(_ context.Context, id string, at time.Time) (*session.Session, error) {
	previous, err := s.markDeleted(id, at, true)
	return previous.Clone(), err
}

// DeleteSessionNow 立即撤销会话，跳过删除前快照的复制。
func (s *MemoryStore) DeleteSessionNow(_ context.Context, id string, now time.Time) error {
	_, err := s.markDeleted(id, now, true)
	return err
}

func (s *MemoryStore) markDeleted(id string, at time.Time, immediate bool) (*session.Session, error) {
	if id == "" {
		return nil, session.ErrInvalidArgument
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.sessions[id]
	if e == nil {
		return nil, session.ErrSessionNotFound
	}
	previous := e.snapshot
	s.deleteLocked(e, at, immediate)
	return previous, nil
}

// DeleteByUser 将某个用户下全部会话标记为删除态。
func (s *MemoryStore) DeleteByUser(_ context.Context, userID string, deletedAt time.Time) ([]string, error) {
	return s.markUserDeleted(userID, deletedAt, false)
}

// DeleteUserSessionsNow 立即撤销一个用户的全部会话。
func (s *MemoryStore) DeleteUserSessionsNow(_ context.Context, userID string, now time.Time) ([]string, error) {
	return s.markUserDeleted(userID, now, true)
}

func (s *MemoryStore) markUserDeleted(userID string, deletedAt time.Time, immediate bool) ([]string, error) {
	if userID == "" {
		return nil, session.ErrInvalidArgument
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.userIdx[userID]
	if idx == nil {
		return nil, nil
	}
	ans := make([]string, 0, len(idx.all))
	for id, e := range idx.all {
		s.deleteLocked(e, deletedAt, immediate)
		ans = append(ans, id)
	}
	return ans, nil
}

// Purge 物理删除达到删除时间的会话。
func (s *MemoryStore) Purge(_ context.Context, now time.Time) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	removed := make([]string, 0)
	for len(s.due) > 0 && !s.due[0].snapshot.DeletedAt.After(now) {
		e := heap.Pop(&s.due).(*entry)
		sess := e.snapshot
		delete(s.sessions, sess.ID)
		s.unlinkUserLocked(sess)
		removed = append(removed, sess.ID)
	}
	return removed, nil
}

func (s *MemoryStore) deleteLocked(e *entry, at time.Time, immediate bool) {
	idx := s.userIdx[e.snapshot.UserID]
	if immediate {
		idx.exclude(e)
	} else {
		idx.include(e)
	}
	e.softDeleted = immediate
	cp := *e.snapshot
	cp.UpdatedAt = at
	cp.DeletedAt = at
	s.replaceLocked(e, &cp)
}

// putLocked 接管调用方已独立复制的会话。
func (s *MemoryStore) putLocked(sess *session.Session) {
	e := s.sessions[sess.ID]
	if e == nil {
		e = &entry{heapPos: -1, candidatePos: -1}
		s.sessions[sess.ID] = e
	} else if e.snapshot.UserID != sess.UserID {
		s.unlinkUserLocked(e.snapshot)
	}

	idx := s.userIdx[sess.UserID]
	if idx == nil {
		idx = &userIndex{all: make(map[string]*entry)}
		s.userIdx[sess.UserID] = idx
	}
	idx.all[sess.ID] = e
	idx.include(e)
	e.softDeleted = false
	s.replaceLocked(e, sess)
}

func (s *MemoryStore) unlinkUserLocked(sess *session.Session) {
	idx := s.userIdx[sess.UserID]
	idx.exclude(idx.all[sess.ID])
	delete(idx.all, sess.ID)
	if len(idx.all) == 0 {
		delete(s.userIdx, sess.UserID)
	}
}

func (s *MemoryStore) replaceLocked(e *entry, sess *session.Session) {
	old := e.snapshot
	e.snapshot = sess
	if old != nil && old.DeletedAt.Equal(sess.DeletedAt) {
		return
	}
	switch {
	case sess.DeletedAt.IsZero():
		if e.heapPos >= 0 {
			heap.Remove(&s.due, e.heapPos)
		}
	case e.heapPos < 0:
		heap.Push(&s.due, e)
	default:
		heap.Fix(&s.due, e.heapPos)
	}
}
