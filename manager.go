package session

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"hash/fnv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Manager 提供用户会话生命周期管理能力。
type Manager struct {
	store         Store
	extensions    Store
	ownsSnapshots bool
	mode          SessionMode
	nowFn         func() time.Time
	// eventEnabled 控制是否开启会话事件发布与订阅。
	eventEnabled bool

	listenerSeq atomic.Uint64
	listenerMu  sync.RWMutex
	listeners   map[uint64]chan SessionEvent
}

// NewManager 创建会话管理器。
// 默认值：
//   - 模式：ModeMulti
//   - 事件：eventEnabled=false（关闭）
func NewManager(store Store, opts ...Option) *Manager {
	m := &Manager{
		store:        store,
		mode:         ModeMulti,
		nowFn:        time.Now,
		eventEnabled: false,
		listeners:    make(map[uint64]chan SessionEvent),
	}
	// A concrete decorator can inherit a built-in store's optional methods while
	// overriding Get or Upsert. Run those operations through the decorator.
	if owner, ok := store.(interface{ SupportsSessionExtensions(Store) bool }); !ok || owner.SupportsSessionExtensions(store) {
		m.extensions = store
	}
	if snapshots, ok := m.extensions.(SnapshotStore); ok {
		m.ownsSnapshots = snapshots.OwnsSessionSnapshots()
	}
	for _, opt := range opts {
		opt(m)
	}

	return m
}

func (m *Manager) issueID(userID string) (string, error) {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", err
	}
	id := base64.RawURLEncoding.EncodeToString(secret[:])
	if f, ok := m.store.(SessionIDFormatter); ok {
		id = f.FormatSessionID(userID, id)
	}
	if id == "" {
		return "", ErrInvalidArgument
	}
	return id, nil
}

// Create 创建新会话，由库生成 ID；调用方使用返回的 Session.ID 读取或续期。
func (m *Manager) Create(ctx context.Context, userID string, ttl, deleteAfter time.Duration, payload map[string]string) (*Session, error) {
	return m.Open(ctx, userID, "", ttl, deleteAfter, payload)
}

// Open 创建或更新会话。sessionID 为空时签发新 ID，显式 ID 须符合存储后端的路由规则。
// ttl 控制过期时间，deleteAfter 控制删除时间（到点后不可刷新）。
func (m *Manager) Open(
	ctx context.Context,
	userID, sessionID string,
	ttl, deleteAfter time.Duration,
	payload map[string]string,
) (*Session, error) {
	if userID == "" || ttl <= 0 {
		return nil, ErrInvalidArgument
	}
	issuedID := sessionID == ""
	if issuedID {
		var err error
		sessionID, err = m.issueID(userID)
		if err != nil {
			return nil, err
		}
	}

	now := m.nowFn()
	session := &Session{
		ID:        sessionID,
		UserID:    userID,
		Payload:   cloneMap(payload),
		CreatedAt: now,
		UpdatedAt: now,
		ExpiresAt: now.Add(ttl),
		DeletedAt: calcDeletedAt(now, deleteAfter),
	}

	if creator, ok := m.extensions.(SessionCreator); ok && issuedID && m.mode == ModeMulti {
		created, err := creator.CreateSession(ctx, session)
		if err != nil {
			return nil, err
		}
		if !created {
			return nil, ErrSessionIDConflict
		}
	} else if opener, ok := m.extensions.(SessionOpener); ok {
		previous, ids, err := opener.OpenSession(ctx, session, m.mode == ModeSingle)
		if err != nil {
			return nil, err
		}
		m.publishIDs(EventReplaced, ids, userID, now)
		if previous != nil {
			m.publishSession(EventReplaced, previous, now)
		}
	} else if err := m.openFallback(ctx, session); err != nil {
		return nil, err
	}
	m.publishSession(EventCreated, session, now)
	return m.snapshot(session), nil
}

// openFallback 使用基础 Store 方法；各步独立提交，事件随成功的变更发布。
func (m *Manager) openFallback(ctx context.Context, sess *Session) error {
	if validator, ok := m.store.(SessionIDValidator); ok {
		if err := validator.ValidateSessionID(sess.UserID, sess.ID); err != nil {
			return err
		}
	} else if routedIDOwnerMismatch(sess.UserID, sess.ID) {
		return ErrInvalidArgument
	}
	current, err := m.store.Get(ctx, sess.ID)
	if err != nil {
		if !errors.Is(err, ErrSessionNotFound) {
			return err
		}
		current = nil
	}
	if m.mode == ModeSingle {
		others, err := m.store.ListByUser(ctx, sess.UserID)
		if err != nil {
			return err
		}
		for _, other := range others {
			if other == nil || other.ID == sess.ID {
				continue
			}
			if err := m.store.Delete(ctx, other.ID, sess.UpdatedAt); err != nil {
				return err
			}
			m.publish(SessionEvent{Type: EventReplaced, SessionID: other.ID, UserID: sess.UserID, At: sess.UpdatedAt})
		}
	}
	if current != nil {
		if current.UserID == sess.UserID {
			sess.CreatedAt = current.CreatedAt
		} else {
			// 第三方后端可能原地修改 current，先保存删除前的事件快照。
			notify := m.ListenerCount() != 0
			if notify && !m.ownsSnapshots {
				current = current.Clone()
			}
			if err := m.store.Delete(ctx, sess.ID, sess.UpdatedAt); err != nil {
				return err
			}
			if notify {
				m.publishSession(EventReplaced, current, sess.UpdatedAt)
			}
		}
	}
	return m.store.Upsert(ctx, sess)
}

// A decorator exposing only Store hides the backend's routing checks. Recognize
// the library-issued s1 format before a single-session Open revokes any IDs.
// Other ID formats belong to the store. A validator can explicitly allow all IDs.
func routedIDOwnerMismatch(user, id string) bool {
	const digits = "0123456789abcdef"
	if len(id) != 6+43 || !strings.HasPrefix(id, "s1.") || id[5] != '.' ||
		id[3] < '0' || id[3] > '3' || strings.IndexByte(digits, id[4]) < 0 {
		return false
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(user))
	bucket := h.Sum32() % 64
	if id[3] == digits[bucket>>4] && id[4] == digits[bucket&15] {
		return false
	}
	var token [32]byte
	n, err := base64.RawURLEncoding.Strict().Decode(token[:], []byte(id[6:]))
	return err == nil && n == len(token)
}

// Refresh 刷新会话：用当前时间与 Open 相同的语义重算 ExpiresAt（now+ttl）与 DeletedAt（calcDeletedAt(now, deleteAfter)）；仅未到删除时间的会话可刷新。
func (m *Manager) Refresh(ctx context.Context, sessionID string, ttl, deleteAfter time.Duration) (*Session, error) {
	if sessionID == "" || ttl <= 0 {
		return nil, ErrInvalidArgument
	}

	now := m.nowFn()
	expiresAt, deletedAt := now.Add(ttl), calcDeletedAt(now, deleteAfter)
	var sess *Session
	var err error
	if refresher, ok := m.extensions.(SessionRefresher); ok {
		sess, err = refresher.RefreshSession(ctx, sessionID, now, expiresAt, deletedAt)
	} else {
		sess, err = m.refreshFallback(ctx, sessionID, now, expiresAt, deletedAt)
	}
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, ErrSessionNotFound
	}
	m.publishSession(EventRefreshed, sess, now)
	return m.snapshot(sess), nil
}

// Expire 立即逻辑过期，保留指定的可恢复期限。
// 将 ExpiresAt 设为当前时间，并按与 Open、Refresh 相同的规则用 deleteAfter 重算 DeletedAt（小于等于 0 时不设删除期限）。
// 会话不再活跃，但在删除时间之前仍可 Refresh。已到删除时间时返回 ErrSessionDeleted。
func (m *Manager) Expire(ctx context.Context, sessionID string, deleteAfter time.Duration) error {
	if sessionID == "" {
		return ErrInvalidArgument
	}

	now := m.nowFn()
	var sess *Session
	var err error
	if refresher, ok := m.extensions.(SessionRefresher); ok {
		sess, err = refresher.RefreshSession(ctx, sessionID, now, now, calcDeletedAt(now, deleteAfter))
	} else {
		sess, err = m.refreshFallback(ctx, sessionID, now, now, calcDeletedAt(now, deleteAfter))
	}
	if err != nil {
		return err
	}
	if sess == nil {
		return ErrSessionNotFound
	}
	m.publishSession(EventExpired, sess, now)
	return nil
}

func (m *Manager) refreshFallback(ctx context.Context, id string, now, expiresAt, deletedAt time.Time) (*Session, error) {
	current, err := m.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if current == nil {
		return nil, ErrSessionNotFound
	}
	if !current.DeletedAt.IsZero() && !current.DeletedAt.After(now) {
		return nil, ErrSessionDeleted
	}
	sess := m.snapshot(current)
	sess.UpdatedAt = now
	sess.ExpiresAt = expiresAt
	sess.DeletedAt = deletedAt
	return sess, m.store.Upsert(ctx, sess)
}

// Get 按 sessionID 查询会话。
// activeOnly=true 时，会过滤掉过期或已删除会话。
func (m *Manager) Get(ctx context.Context, sessionID string, activeOnly bool) (*Session, error) {
	if sessionID == "" {
		return nil, ErrInvalidArgument
	}

	session, err := m.store.Get(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if session == nil {
		return nil, ErrSessionNotFound
	}

	if activeOnly && !session.ActiveAt(m.nowFn()) {
		return nil, ErrSessionNotFound
	}

	return m.snapshot(session), nil
}

// ListByUser 查询某用户下的会话列表。
// activeOnly=true 时，仅返回活跃会话。
func (m *Manager) ListByUser(ctx context.Context, userID string, activeOnly bool) ([]*Session, error) {
	if userID == "" {
		return nil, ErrInvalidArgument
	}

	sessions, err := m.store.ListByUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	if len(sessions) == 0 {
		return []*Session{}, nil
	}
	if m.ownsSnapshots && !activeOnly {
		return sessions, nil
	}

	var result []*Session
	if m.ownsSnapshots {
		result = sessions[:0]
	} else {
		result = make([]*Session, 0, len(sessions))
	}
	var now time.Time
	if activeOnly {
		now = m.nowFn()
	}
	for _, sess := range sessions {
		if !activeOnly || sess.ActiveAt(now) {
			result = append(result, m.snapshot(sess))
		}
	}
	// 原地过滤后清除尾部引用，避免保留未返回的 Payload。
	if m.ownsSnapshots {
		for i := len(result); i < len(sessions); i++ {
			sessions[i] = nil
		}
	}
	return result, nil
}

func (m *Manager) snapshot(sess *Session) *Session {
	if m.ownsSnapshots {
		return sess
	}
	return sess.Clone()
}

// ListActiveUsers 查询当前活跃用户列表（至少存在一个活跃会话）。
func (m *Manager) ListActiveUsers(ctx context.Context) ([]string, error) {
	now := m.nowFn()
	if store, ok := m.extensions.(ActiveUserStore); ok {
		users, err := store.ListActiveUsers(ctx, now)
		if err != nil {
			return nil, err
		}
		if users == nil {
			return []string{}, nil
		}
		return users, nil
	}
	userIDs, err := m.store.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	ans := make([]string, 0, len(userIDs))
	for _, userID := range userIDs {
		sessions, err := m.store.ListByUser(ctx, userID)
		if err != nil {
			return nil, err
		}
		for _, sess := range sessions {
			if sess.ActiveAt(now) {
				ans = append(ans, userID)
				break
			}
		}
	}
	return ans, nil
}

// Delete 将单个会话标记为已删除（软删除）。
func (m *Manager) Delete(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return ErrInvalidArgument
	}

	now := m.nowFn()
	var sess *Session
	var err error
	if deleter, ok := m.extensions.(SessionDeleter); ok {
		if m.ListenerCount() == 0 {
			if immediate, ok := m.extensions.(immediateDeleter); ok {
				return immediate.DeleteSessionNow(ctx, sessionID, now)
			}
			return m.store.Delete(ctx, sessionID, now)
		}
		sess, err = deleter.DeleteSession(ctx, sessionID, now)
	} else {
		sess, err = m.store.Get(ctx, sessionID)
		if err != nil {
			return err
		}
		if sess == nil {
			return ErrSessionNotFound
		}
		if m.ListenerCount() == 0 {
			return m.store.Delete(ctx, sessionID, now)
		}
		if !m.ownsSnapshots {
			sess = sess.Clone()
		}
		err = m.store.Delete(ctx, sessionID, now)
	}
	if err != nil {
		return err
	}
	if sess != nil {
		m.publishSession(EventDeleted, sess, now)
	}
	return nil
}

// DeleteByUser 将某个用户下全部会话标记为已删除。
func (m *Manager) DeleteByUser(ctx context.Context, userID string) error {
	if userID == "" {
		return ErrInvalidArgument
	}

	now := m.nowFn()
	var ids []string
	var err error
	if immediate, ok := m.extensions.(immediateDeleter); ok {
		ids, err = immediate.DeleteUserSessionsNow(ctx, userID, now)
	} else {
		ids, err = m.store.DeleteByUser(ctx, userID, now)
	}
	if err != nil {
		return err
	}

	m.publishIDs(EventDeleted, ids, userID, now)
	return nil
}

// Purge 物理清理达到删除时间的会话。若部分批次失败，仍返回已确认清理的 ID。
func (m *Manager) Purge(ctx context.Context) ([]string, error) {
	now := m.nowFn()
	ids, err := m.store.Purge(ctx, now)
	m.publishIDs(EventPurged, ids, "", now)
	return ids, err
}

// Subscribe 注册会话事件监听器。
// 返回值依次是：监听器ID、事件通道、取消订阅函数。
func (m *Manager) Subscribe(buffer int) (uint64, <-chan SessionEvent, func()) {
	if !m.eventEnabled {
		// 事件关闭时返回一个已关闭通道，调用方可安全 range 退出。
		ch := make(chan SessionEvent)
		close(ch)
		return 0, ch, func() {}
	}

	if buffer < 0 {
		buffer = 0
	}
	ch := make(chan SessionEvent, buffer)
	id := m.listenerSeq.Add(1)

	m.listenerMu.Lock()
	m.listeners[id] = ch
	m.listenerMu.Unlock()

	cancel := func() {
		m.listenerMu.Lock()
		if c, ok := m.listeners[id]; ok {
			delete(m.listeners, id)
			close(c)
		}
		m.listenerMu.Unlock()
	}

	return id, ch, cancel
}

// ListenerCount 返回当前活跃监听器数量。
func (m *Manager) ListenerCount() int {
	if !m.eventEnabled {
		return 0
	}

	m.listenerMu.RLock()
	defer m.listenerMu.RUnlock()

	return len(m.listeners)
}

func (m *Manager) publish(evt SessionEvent) {
	if !m.eventEnabled {
		return
	}

	m.listenerMu.RLock()
	defer m.listenerMu.RUnlock()

	for _, ch := range m.listeners {
		delivery := evt
		delivery.Session = evt.Session.Clone()
		// 非阻塞投递：慢消费者会被丢弃，避免影响主链路性能。
		select {
		case ch <- delivery:
		default:
		}
	}
}

func (m *Manager) publishSession(typ EventType, sess *Session, at time.Time) {
	if m.eventEnabled {
		m.publish(SessionEvent{Type: typ, SessionID: sess.ID, UserID: sess.UserID, At: at, Session: sess})
	}
}

func (m *Manager) publishIDs(typ EventType, ids []string, user string, at time.Time) {
	if len(ids) == 0 || m.ListenerCount() == 0 {
		return
	}
	for _, id := range ids {
		m.publish(SessionEvent{Type: typ, SessionID: id, UserID: user, At: at})
	}
}

func calcDeletedAt(now time.Time, deleteAfter time.Duration) time.Time {
	if deleteAfter <= 0 {
		return time.Time{}
	}
	return now.Add(deleteAfter)
}

func cloneMap(src map[string]string) map[string]string {
	if src == nil {
		return nil
	}
	cp := make(map[string]string, len(src))
	for k, v := range src {
		cp[k] = v
	}

	return cp
}
