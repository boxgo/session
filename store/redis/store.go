package redis

import (
	"context"
	"encoding/base64"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/boxgo/session"
	goredis "github.com/redis/go-redis/v9"
)

// RedisStore 是基于 Redis 的 session.Store 实现。
type RedisStore struct {
	client goredis.UniversalClient
	// prefix 作为命名空间前缀，避免不同模块键冲突。
	prefix  string
	codec   Codec
	buckets *[bucketCount]RedisStore
}

const deletedMemberSep = "\x1f"

// NewRedisStore 使用指定前缀创建 RedisStore。
func NewRedisStore(client goredis.UniversalClient, prefix string) *RedisStore {
	return NewRedisStoreWithCodec(client, prefix, nil)
}

// NewRedisStoreWithCodec 使用指定前缀和编解码器创建 RedisStore。
// codec 为空时，默认使用 JSONCodec。
func NewRedisStoreWithCodec(client goredis.UniversalClient, prefix string, codec Codec) *RedisStore {
	if prefix == "" {
		prefix = "session"
	}
	if codec == nil {
		codec = JSONCodec()
	}

	s := &RedisStore{
		client: client,
		prefix: prefix,
		codec:  codec,
	}
	s.initBuckets()
	return s
}

// Upsert 新增或更新会话，并同步维护二级索引。
func (s *RedisStore) Upsert(ctx context.Context, sess *session.Session) error {
	return s.upsert(ctx, sess)
}

// OwnsSessionSnapshots 表示调用者可独占读取结果。
func (*RedisStore) OwnsSessionSnapshots() bool { return true }

// SupportsSessionExtensions keeps decorators in control of their own Store methods.
func (s *RedisStore) SupportsSessionExtensions(store session.Store) bool { return s == store }

// Get 按 ID 查询单个会话。
func (s *RedisStore) Get(ctx context.Context, sessionID string) (*session.Session, error) {
	s, err := s.forID(sessionID)
	if err != nil {
		return nil, err
	}
	key := s.sessionKey(sessionID)
	var cmd *goredis.StringCmd
	if c, ok := s.client.(*goredis.ClusterClient); ok && c.Options().ReadOnly {
		pipe := c.TxPipeline()
		cmd = pipe.Get(ctx, key)
		if _, err := pipe.Exec(ctx); err != nil && err != goredis.Nil {
			return nil, err
		}
	} else {
		cmd = s.client.Get(ctx, key)
	}
	record, err := s.decodeRecord(cmd, sessionID)
	if err == nil && record == nil {
		return nil, session.ErrSessionNotFound
	}
	return record, err
}

// Keep session lookups on primaries when the caller enabled replica reads.
// Cluster transactions are routed to masters even when their commands only read.
func (s *RedisStore) primaryReadPipeline() goredis.Pipeliner {
	if c, ok := s.client.(*goredis.ClusterClient); ok && c.Options().ReadOnly {
		return c.TxPipeline()
	}
	return s.client.Pipeline()
}

func (s *RedisStore) forEachPrimary(ctx context.Context, visit func(context.Context, goredis.Cmdable) error) error {
	visitNode := func(ctx context.Context, node *goredis.Client) error { return visit(ctx, node) }
	switch c := s.client.(type) {
	case *goredis.ClusterClient:
		return c.ForEachMaster(ctx, visitNode)
	case *goredis.Ring:
		return c.ForEachShard(ctx, visitNode)
	default:
		return visit(ctx, c)
	}
}

// ListUsers 查询当前 Redis 索引中的全部用户ID。
func (s *RedisStore) ListUsers(ctx context.Context) ([]string, error) {
	const scanCount = 256
	pattern := escapeGlob(s.prefix) + ":user:*"
	if s.buckets != nil {
		pattern = escapeGlob(s.prefix) + ":{session-bucket-*}:user:*"
	}
	users := make(map[string]struct{})

	var mu sync.Mutex
	err := s.forEachPrimary(ctx, func(ctx context.Context, node goredis.Cmdable) error {
		// SCAN cursors are local to the node that produced them.
		var cursor uint64
		for {
			keys, next, err := node.Scan(ctx, cursor, pattern, scanCount).Result()
			if err != nil {
				return err
			}
			mu.Lock()
			for _, key := range keys {
				if user := s.userFromKey(key); user != "" {
					users[user] = struct{}{}
				}
			}
			mu.Unlock()
			if next == 0 {
				return nil
			}
			cursor = next
		}
	})
	if err != nil {
		return nil, err
	}

	ans := make([]string, 0, len(users))
	for userID := range users {
		ans = append(ans, userID)
	}
	sort.Strings(ans)

	return ans, nil
}

// ListByUser 按更新时间倒序查询某用户全部会话。
func (s *RedisStore) ListByUser(ctx context.Context, userID string) ([]*session.Session, error) {
	if userID == "" {
		return nil, session.ErrInvalidArgument
	}

	s = s.forUser(userID)

	// Capture membership and order in one read: paging this mutable ranking
	// by offset can silently skip or repeat sessions during concurrent updates.
	// The more expensive payload reads below use bounded pipelines.
	pipe := s.primaryReadPipeline()
	index := pipe.ZRevRange(ctx, s.userKey(userID), 0, -1)
	_, err := pipe.Exec(ctx)
	ids := index.Val()
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	records := make([]*session.Session, 0, len(ids))
	for len(ids) != 0 {
		n := len(ids)
		if n > readBatchSize {
			n = readBatchSize
		}
		pages := []recordPage{{user: userID, ids: ids[:n]}}
		if err := s.fetchPages(ctx, pages); err != nil {
			return nil, err
		}
		records = append(records, pages[0].records...)
		ids = ids[n:]
	}
	return records, nil
}

const readBatchSize = 256

type recordPage struct {
	user    string
	ids     []string
	records []*session.Session
}

// fetchPages pipelines independent reads across users while preserving each index's order.
func (s *RedisStore) fetchPages(ctx context.Context, pages []recordPage) error {
	pipe := s.primaryReadPipeline()
	cmds := make([]*goredis.StringCmd, 0)
	for _, page := range pages {
		bucket := s.forUser(page.user)
		for _, id := range page.ids {
			cmds = append(cmds, pipe.Get(ctx, bucket.sessionKey(id)))
		}
	}
	if _, err := pipe.Exec(ctx); err != nil && err != goredis.Nil {
		return err
	}
	for i := range pages {
		page := &pages[i]
		for _, id := range page.ids {
			record, err := s.decodeRecord(cmds[0], id)
			cmds = cmds[1:]
			if err != nil {
				return err
			}
			if record != nil && record.UserID == page.user {
				page.records = append(page.records, record)
			}
		}
	}
	return nil
}

// ListActiveUsers 同时检查一批用户的最新会话；仅对仍未找到活跃会话的用户翻页。
func (s *RedisStore) ListActiveUsers(ctx context.Context, now time.Time) ([]string, error) {
	users, err := s.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	active := make([]string, 0, len(users))
	for len(users) != 0 {
		n := len(users)
		if n > readBatchSize {
			n = readBatchSize
		}
		found, err := s.activeUserBatch(ctx, users[:n], now)
		if err != nil {
			return nil, err
		}
		active = append(active, found...)
		users = users[n:]
	}
	sort.Strings(active)
	return active, nil
}

func (s *RedisStore) activeUserBatch(ctx context.Context, users []string, now time.Time) ([]string, error) {
	// Keep all users in the same round at the same offset. The first round
	// checks just the newest record per user, later rounds share the GET budget.
	var active []string
	offset := int64(0)
	for len(users) > 0 {
		count := int64(1)
		if offset != 0 {
			count = int64(readBatchSize / len(users))
		}
		pipe := s.primaryReadPipeline()
		ranges := make([]*goredis.StringSliceCmd, len(users))
		for i, uid := range users {
			ranges[i] = pipe.ZRevRange(ctx, s.forUser(uid).userKey(uid), offset, offset+count-1)
		}
		if _, err := pipe.Exec(ctx); err != nil {
			return nil, err
		}
		pages := make([]recordPage, len(users))
		for i, uid := range users {
			pages[i] = recordPage{user: uid, ids: ranges[i].Val()}
		}
		if err := s.fetchPages(ctx, pages); err != nil {
			return nil, err
		}
		pending := make([]string, 0, len(users))
		for _, page := range pages {
			found := false
			for _, record := range page.records {
				if record.ActiveAt(now) {
					found = true
					break
				}
			}
			if found {
				active = append(active, page.user)
			} else if int64(len(page.ids)) == count {
				pending = append(pending, page.user)
			}
		}
		users = pending
		offset += count
	}
	return active, nil
}

// Delete 将单个会话标记为删除态。
func (s *RedisStore) Delete(ctx context.Context, sessionID string, deletedAt time.Time) error {
	_, err := s.deleteRecord(ctx, sessionID, deletedAt, scheduleDeletion)
	return err
}

// DeleteByUser 将某个用户下全部会话标记为删除态。
func (s *RedisStore) DeleteByUser(ctx context.Context, userID string, deletedAt time.Time) ([]string, error) {
	return s.deleteByUser(ctx, userID, deletedAt, false)
}

func (s *RedisStore) sessionKey(sessionID string) string {
	return s.prefix + ":session:" + sessionID
}

func (s *RedisStore) userKey(userID string) string {
	return s.prefix + ":user:" + userID
}

func (s *RedisStore) deletedKey() string {
	return s.prefix + ":deleted"
}

func (s *RedisStore) decodeSession(raw []byte) (*session.Session, error) {
	var ans session.Session
	if err := s.codec.Unmarshal(raw, &ans); err != nil {
		return nil, err
	}

	switch s.codec.(type) {
	case jsonCodec, sonicCodec, msgpackCodec:
		return &ans, nil
	default:
		// A custom decoder may reuse payload maps across calls.
		return ans.Clone(), nil
	}
}

func (s *RedisStore) deletedMember(userID, sessionID string) string {
	if !strings.Contains(userID, deletedMemberSep) && !strings.Contains(sessionID, deletedMemberSep) {
		return userID + deletedMemberSep + sessionID
	}
	// This form contains no separator, so it cannot collide with a legacy member.
	enc := base64.RawURLEncoding
	return "v2:" + enc.EncodeToString([]byte(userID)) + ":" + enc.EncodeToString([]byte(sessionID))
}

type deletedOwner struct {
	user string
	id   string
}

// A legacy member with multiple separators may represent several pairs.
// Cleanup verifies the primary record and user index before acting on any pair.
func deletedOwners(member string) []deletedOwner {
	var owners []deletedOwner
	for i := 0; i < len(member); i++ {
		if member[i] == deletedMemberSep[0] && i > 0 && i+1 < len(member) {
			owners = append(owners, deletedOwner{member[:i], member[i+1:]})
		}
	}
	if len(owners) != 0 || !strings.HasPrefix(member, "v2:") {
		return owners
	}
	parts := strings.SplitN(member[3:], ":", 2)
	if len(parts) != 2 {
		return nil
	}
	uid, e1 := base64.RawURLEncoding.DecodeString(parts[0])
	id, e2 := base64.RawURLEncoding.DecodeString(parts[1])
	if e1 != nil || e2 != nil || len(uid) == 0 || len(id) == 0 {
		return nil
	}
	return []deletedOwner{{string(uid), string(id)}}
}

func (s *RedisStore) parseDeletedMember(member string) (userID, sessionID string, ok bool) {
	owners := deletedOwners(member)
	if len(owners) == 0 {
		return "", "", false
	}
	return owners[0].user, owners[0].id, true
}
