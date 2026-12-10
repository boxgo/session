package redis

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/boxgo/session"
	goredis "github.com/redis/go-redis/v9"
)

// retryWatch is used for operations whose complete input can be re-evaluated
// against a fresh snapshot. Never replay a partially observed session update.
func (s *RedisStore) retryWatch(ctx context.Context, fn func(*goredis.Tx) error, keys ...string) error {
	const attempts = 16
	for i := 0; i < attempts; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.client.Watch(ctx, fn, keys...); err != goredis.TxFailedErr {
			return err
		}
	}
	return goredis.TxFailedErr
}

func (s *RedisStore) queueRecord(pipe goredis.Pipeliner, ctx context.Context, sess *session.Session, raw []byte) {
	setDeadline(pipe, ctx, s.sessionKey(sess.ID), raw, sess.DeletedAt)
	member := s.deletedMember(sess.UserID, sess.ID)
	if sess.DeletedAt.IsZero() {
		pipe.ZRem(ctx, s.deletedKey(), member)
	} else {
		pipe.ZAdd(ctx, s.deletedKey(), goredis.Z{Score: deadlineScore(sess.DeletedAt), Member: member})
	}
	pipe.ZAdd(ctx, s.userKey(sess.UserID), goredis.Z{Score: float64(sess.UpdatedAt.Unix()), Member: sess.ID})
}

// SetArgs.ExpireAt uses EXAT and truncates to whole seconds. Round upward
// to Redis' millisecond precision so the key survives until its deadline.
func setDeadline(pipe goredis.Pipeliner, ctx context.Context, key string, value interface{}, deadline time.Time) {
	if deadline.IsZero() {
		pipe.Set(ctx, key, value, 0)
		return
	}
	ms := deadlineMillis(deadline)
	if ms <= 0 {
		pipe.Del(ctx, key)
		return
	}
	pipe.Do(ctx, "SET", key, value, "PXAT", ms)
}

// A missing record is normal after TTL expiry. A failed read or an invalid
// record must abort the mutation before any writes are submitted.
func (s *RedisStore) decodeRecord(cmd *goredis.StringCmd, id string) (*session.Session, error) {
	raw, err := cmd.Bytes()
	if err == goredis.Nil {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	record, err := s.decodeSession(raw)
	if err != nil {
		return nil, err
	}
	if record.ID != id || record.UserID == "" {
		return nil, fmt.Errorf("redis: invalid owner or ID in session %q", id)
	}
	return record, nil
}

// MULTI/EXEC does not roll back previously executed commands on WRONGTYPE.
// Validate the namespace before writing. Ordinary Store writers maintain these
// types; unrelated clients should not change the type of a managed index.
func (s *RedisStore) readForWrite(ctx context.Context, tx *goredis.Tx, id, targetUser string) (*session.Session, error) {
	reads := tx.Pipeline()
	get := reads.Get(ctx, s.sessionKey(id))
	reads.ZCard(ctx, s.deletedKey())
	if targetUser != "" {
		reads.ZCard(ctx, s.userKey(targetUser))
	}
	cmds, err := reads.Exec(ctx)
	if err != nil && err != goredis.Nil {
		return nil, err
	}
	for _, cmd := range cmds[1:] {
		if err := cmd.Err(); err != nil {
			return nil, err
		}
	}
	current, err := s.decodeRecord(get, id)
	if err != nil {
		return nil, err
	}
	if current != nil && current.UserID != targetUser {
		if err := tx.ZCard(ctx, s.userKey(current.UserID)).Err(); err != nil {
			return nil, err
		}
	}
	return current, nil
}

// ownedRecords reads all records for an already watched user index. Watch the
// primary keys before fetching them, even when the ID belongs to a stale index.
func (s *RedisStore) ownedRecords(ctx context.Context, tx *goredis.Tx, user, keepID string) ([]*session.Session, error) {
	ids, err := tx.ZRevRange(ctx, s.userKey(user), 0, -1).Result()
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(ids))
	included := ids[:0]
	for _, id := range ids {
		if id != keepID {
			included = append(included, id)
			keys = append(keys, s.sessionKey(id))
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	if err := tx.Watch(ctx, keys...).Err(); err != nil {
		return nil, err
	}
	pipe := tx.Pipeline()
	cmds := make([]*goredis.StringCmd, len(keys))
	for i, key := range keys {
		cmds[i] = pipe.Get(ctx, key)
	}
	if _, err := pipe.Exec(ctx); err != nil && err != goredis.Nil {
		return nil, err
	}
	records := make([]*session.Session, 0, len(keys))
	for i, cmd := range cmds {
		record, err := s.decodeRecord(cmd, included[i])
		if err != nil {
			return nil, err
		}
		if record != nil && record.UserID == user {
			records = append(records, record)
		}
	}
	return records, nil
}

func (s *RedisStore) queueSoftDeletes(ctx context.Context, pipe goredis.Pipeliner, records []*session.Session, at time.Time, immediate bool) ([]string, error) {
	ids := make([]string, 0, len(records))
	for _, record := range records {
		if immediate {
			// Keep the owner and deletion indexes until Purge. The payload is
			// gone as soon as the transaction commits, independent of clocks.
			pipe.Del(ctx, s.sessionKey(record.ID))
			pipe.ZAdd(ctx, s.userKey(record.UserID), goredis.Z{Score: float64(at.Unix()), Member: record.ID})
			pipe.ZAdd(ctx, s.deletedKey(), goredis.Z{Score: cutoffScore(at), Member: s.deletedMember(record.UserID, record.ID)})
			ids = append(ids, record.ID)
			continue
		}
		record.DeletedAt = at
		record.UpdatedAt = at
		raw, err := s.codec.Marshal(record)
		if err != nil {
			return nil, err
		}
		s.queueRecord(pipe, ctx, record, raw)
		ids = append(ids, record.ID)
	}
	return ids, nil
}

// OpenSession commits the new session and, in single-session mode, replaces
// the same user's other sessions in the same write.
func (s *RedisStore) OpenSession(ctx context.Context, sess *session.Session, single bool) (*session.Session, []string, error) {
	return s.putSession(ctx, sess, single, true)
}

func (s *RedisStore) upsert(ctx context.Context, sess *session.Session) error {
	_, _, err := s.putSession(ctx, sess, false, false)
	return err
}

func (s *RedisStore) putSession(ctx context.Context, sess *session.Session, single, preserveCreated bool) (*session.Session, []string, error) {
	if sess == nil {
		return nil, nil, session.ErrInvalidArgument
	}
	s, err := s.forOwner(sess.UserID, sess.ID)
	if err != nil {
		return nil, nil, err
	}
	key := s.sessionKey(sess.ID)
	keys := []string{key}
	if single {
		keys = append(keys, s.userKey(sess.UserID))
	}
	var previous *session.Session
	var replaced []string
	err = s.retryWatch(ctx, func(tx *goredis.Tx) error {
		current, err := s.readForWrite(ctx, tx, sess.ID, sess.UserID)
		if err != nil {
			return err
		}
		next := *sess
		if preserveCreated && current != nil && current.UserID == next.UserID {
			next.CreatedAt = current.CreatedAt
		}
		raw, err := s.codec.Marshal(&next)
		if err != nil {
			return err
		}

		pipe := tx.TxPipeline()
		var ids []string
		if single {
			others, err := s.ownedRecords(ctx, tx, next.UserID, next.ID)
			if err != nil {
				return err
			}
			ids, err = s.queueSoftDeletes(ctx, pipe, others, next.UpdatedAt, true)
			if err != nil {
				return err
			}
		}
		if current != nil && current.UserID != next.UserID {
			pipe.ZRem(ctx, s.userKey(current.UserID), next.ID)
			pipe.ZRem(ctx, s.deletedKey(), s.deletedMember(current.UserID, next.ID))
		}
		s.queueRecord(pipe, ctx, &next, raw)
		if _, err := pipe.Exec(ctx); err != nil {
			return err
		}
		if preserveCreated {
			sess.CreatedAt = next.CreatedAt
		}
		if current != nil && current.UserID != next.UserID {
			previous = current
		}
		replaced = ids
		return nil
	}, keys...)
	return previous, replaced, err
}

// RefreshSession conditionally rewrites the current record. A concurrent
// mutation returns TxFailedErr so a stale request cannot target a reused ID.
func (s *RedisStore) RefreshSession(ctx context.Context, id string, now, expiresAt, deletedAt time.Time) (*session.Session, error) {
	return s.changeSession(ctx, id, func(next *session.Session) error {
		if !next.DeletedAt.IsZero() && !next.DeletedAt.After(now) {
			return session.ErrSessionDeleted
		}
		next.UpdatedAt = now
		next.ExpiresAt = expiresAt
		next.DeletedAt = deletedAt
		return nil
	}, updateTimes)
}

// DeleteSession conditionally soft-deletes a record and returns its old snapshot.
func (s *RedisStore) DeleteSession(ctx context.Context, id string, at time.Time) (*session.Session, error) {
	return s.deleteRecord(ctx, id, at, revokeNow)
}

// DeleteSessionNow revokes the payload immediately without waiting for Redis TTL.
func (s *RedisStore) DeleteSessionNow(ctx context.Context, id string, at time.Time) error {
	_, err := s.DeleteSession(ctx, id, at)
	return err
}

type recordChange uint8

const (
	updateTimes recordChange = iota
	scheduleDeletion
	revokeNow
)

func (s *RedisStore) deleteRecord(ctx context.Context, id string, at time.Time, op recordChange) (*session.Session, error) {
	return s.changeSession(ctx, id, func(next *session.Session) error {
		next.UpdatedAt = at
		next.DeletedAt = at
		return nil
	}, op)
}

func (s *RedisStore) changeSession(ctx context.Context, id string, update func(*session.Session) error, op recordChange) (*session.Session, error) {
	s, err := s.forID(id)
	if err != nil {
		return nil, err
	}
	key := s.sessionKey(id)
	initialKeys := []string{key}
	if _, singleNode := s.client.(*goredis.Client); singleNode {
		// Standalone/Sentinel need no key to route the transaction. WATCH
		// and GET can share the same request on its sticky connection.
		initialKeys = nil
	}
	var result *session.Session
	err = s.client.Watch(ctx, func(tx *goredis.Tx) error {
		reads := tx.Pipeline()
		if len(initialKeys) == 0 {
			reads.Do(ctx, "WATCH", key)
		}
		record := reads.Get(ctx, key)
		if _, err := reads.Exec(ctx); err != nil && err != goredis.Nil {
			return err
		}
		old, err := s.decodeRecord(record, id)
		if err != nil {
			return err
		}
		if old == nil {
			return session.ErrSessionNotFound
		}
		next := *old
		if err := update(&next); err != nil {
			return err
		}
		var raw []byte
		if op != revokeNow {
			raw, err = s.codec.Marshal(&next)
			if err != nil {
				return err
			}
		}
		pipe := tx.TxPipeline()
		s.queueCheckedRecord(pipe, ctx, &next, raw, op == revokeNow)
		if _, err := pipe.Exec(ctx); err != nil {
			return err
		}
		result = &next
		if op != updateTimes {
			result = old
		}
		return nil
	}, initialKeys...)
	return result, err
}

const checkIndexTypes = `
for i = 2, 3 do
    local kind = redis.call('TYPE', KEYS[i]).ok
    if kind ~= 'none' and kind ~= 'zset' then
        return redis.error_reply('WRONGTYPE session index must be a sorted set')
    end
end
`

const writeRecord = `
if ARGV[4] == '' then
    redis.call('SET', KEYS[1], ARGV[1])
    redis.call('ZREM', KEYS[3], ARGV[5])
else
    if tonumber(ARGV[4]) <= 0 then
        redis.call('DEL', KEYS[1])
    else
        redis.call('SET', KEYS[1], ARGV[1], 'PXAT', ARGV[4])
    end
    redis.call('ZADD', KEYS[3], ARGV[6], ARGV[5])
end
redis.call('ZADD', KEYS[2], ARGV[2], ARGV[3])
return 1`

// ZSCORE also checks the index types before any write. An expired or revoked
// record can still own these entries until Purge removes them.
var createRecord = goredis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 1
    or redis.call('ZSCORE', KEYS[2], ARGV[3])
    or redis.call('ZSCORE', KEYS[3], ARGV[5]) then
    return 0
end
` + writeRecord)

// CreateSession atomically inserts a fresh ID and its indexes in the same slot.
func (s *RedisStore) CreateSession(ctx context.Context, rec *session.Session) (bool, error) {
	if rec == nil {
		return false, session.ErrInvalidArgument
	}
	s, err := s.forOwner(rec.UserID, rec.ID)
	if err != nil {
		return false, err
	}
	raw, err := s.codec.Marshal(rec)
	if err != nil {
		return false, err
	}
	keys, args := s.recordWriteArgs(rec, raw, false)
	inserted, err := createRecord.Run(ctx, s.client, keys, args...).Int()
	return inserted == 1, err
}

// A single-record update learns the owner from the watched payload. Check
// both index types inside its commit, without a separate owner lookup.
func (s *RedisStore) queueCheckedRecord(pipe goredis.Pipeliner, ctx context.Context, rec *session.Session, raw []byte, immediate bool) {
	keys, args := s.recordWriteArgs(rec, raw, immediate)
	pipe.Eval(ctx, checkIndexTypes+writeRecord, keys, args...)
}

func (s *RedisStore) recordWriteArgs(rec *session.Session, raw []byte, immediate bool) ([]string, []interface{}) {
	var deadline string
	var score float64
	if immediate {
		deadline = "0" // Delete the payload now, even if the application clock leads Redis.
		score = cutoffScore(rec.DeletedAt)
	} else if !rec.DeletedAt.IsZero() {
		deadline = strconv.FormatInt(deadlineMillis(rec.DeletedAt), 10)
		score = deadlineScore(rec.DeletedAt)
	}
	keys := []string{s.sessionKey(rec.ID), s.userKey(rec.UserID), s.deletedKey()}
	return keys, []interface{}{raw, rec.UpdatedAt.Unix(), rec.ID, deadline, s.deletedMember(rec.UserID, rec.ID), score}
}

// DeleteUserSessionsNow immediately revokes a user's sessions at the manager boundary.
func (s *RedisStore) DeleteUserSessionsNow(ctx context.Context, user string, at time.Time) ([]string, error) {
	return s.deleteByUser(ctx, user, at, true)
}

func (s *RedisStore) deleteByUser(ctx context.Context, user string, at time.Time, immediate bool) ([]string, error) {
	if user == "" {
		return nil, session.ErrInvalidArgument
	}
	s = s.forUser(user)
	var deleted []string
	err := s.retryWatch(ctx, func(tx *goredis.Tx) error {
		if err := tx.ZCard(ctx, s.deletedKey()).Err(); err != nil {
			return err
		}
		records, err := s.ownedRecords(ctx, tx, user, "")
		if err != nil {
			return err
		}
		pipe := tx.TxPipeline()
		if len(records) == 0 {
			// Validate the watch even if all candidates expired during the read.
			pipe.ZCard(ctx, s.userKey(user))
		}
		ids, err := s.queueSoftDeletes(ctx, pipe, records, at, immediate)
		if err != nil {
			return err
		}
		if _, err := pipe.Exec(ctx); err != nil {
			return err
		}
		deleted = ids
		return nil
	}, s.userKey(user))
	return deleted, err
}
