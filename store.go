package session

import (
	"context"
	"time"
)

// Store 定义可替换的会话存储后端接口。
type Store interface {
	// Upsert 新增或更新会话记录。
	Upsert(ctx context.Context, session *Session) error
	// Get 按 ID 查询单个会话。
	Get(ctx context.Context, sessionID string) (*Session, error)
	// ListUsers 查询当前存储中的全部用户ID（去重）。
	ListUsers(ctx context.Context) ([]string, error)
	// ListByUser 查询某个用户的全部会话。
	ListByUser(ctx context.Context, userID string) ([]*Session, error)
	// Delete 将单个会话在 deletedAt 标记为删除态。
	Delete(ctx context.Context, sessionID string, deletedAt time.Time) error
	// DeleteByUser 将某个用户下全部会话标记为删除态。
	DeleteByUser(ctx context.Context, userID string, deletedAt time.Time) ([]string, error)
	// Purge 物理删除达到删除时间的会话。分批清理遇错时返回已确认删除的 ID 和错误。
	Purge(ctx context.Context, now time.Time) ([]string, error)
}

// SessionIDFormatter lets a store add routing information to a newly issued ID.
// token is 32 cryptographically random bytes encoded as unpadded base64url.
// Implementations must preserve its entropy. Store decorators should forward
// this method when wrapping a backend that relies on routed IDs.
type SessionIDFormatter interface {
	FormatSessionID(userID, token string) string
}

// SessionIDValidator checks whether a user may open an ID without writing to
// the store. Decorators can forward it to preserve backend-specific ID rules.
type SessionIDValidator interface {
	ValidateSessionID(userID, id string) error
}

// SnapshotStore 表示 Get 和 ListByUser 返回独立快照，且写入后不保留调用方数据的引用。
// ListByUser 返回的切片、Session 及 Payload 均允许调用方直接修改。
type SnapshotStore interface {
	OwnsSessionSnapshots() bool
}

// SessionCreator inserts a newly issued ID in multi-session mode. Return false
// with no error when the ID is occupied. Never overwrite an existing session.
type SessionCreator interface {
	CreateSession(ctx context.Context, sess *Session) (bool, error)
}

// SessionOpener 可由存储实现，以一次操作保存会话并按需替换同用户的其他会话。
// 同一用户重开时将原 CreatedAt 回填到 sess，归属变更时返回变更前的快照。
// replaced 为单会话模式下被软删除的其他会话 ID。
type SessionOpener interface {
	OpenSession(ctx context.Context, sess *Session, single bool) (previous *Session, replaced []string, err error)
}

// SessionRefresher 将可刷新状态的检查和续期合并为一次存储操作，并返回更新后的快照。
type SessionRefresher interface {
	RefreshSession(ctx context.Context, id string, now, expiresAt, deletedAt time.Time) (*Session, error)
}

// SessionDeleter 软删除会话并返回删除前的快照。
type SessionDeleter interface {
	DeleteSession(ctx context.Context, id string, at time.Time) (*Session, error)
}

// ActiveUserStore 仅查询至少有一个会话满足 ActiveAt(now) 的用户。
type ActiveUserStore interface {
	ListActiveUsers(ctx context.Context, now time.Time) ([]string, error)
}

// immediateDeleter separates explicit revocation from scheduling a timestamp
// through the original Store.Delete and Store.DeleteByUser methods.
type immediateDeleter interface {
	DeleteSessionNow(ctx context.Context, id string, now time.Time) error
	DeleteUserSessionsNow(ctx context.Context, userID string, now time.Time) ([]string, error)
}
