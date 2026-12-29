package redis

import (
	"context"
	_ "embed"
	"fmt"
	"strconv"
	"strings"

	"github.com/boxgo/session"
	goredis "github.com/redis/go-redis/v9"
)

//go:embed batch.lua
var batchLua string
var commitBatch = goredis.NewScript(batchLua)

func (s *RedisStore) BatchCompatible(other session.BatchStore) bool {
	o, ok := other.(*RedisStore)
	if !ok || s.client != o.client || s.prefix == o.prefix {
		return false
	}
	switch s.client.(type) {
	case *goredis.ClusterClient, *goredis.Ring:
		if s.buckets != nil || o.buckets != nil {
			return s.buckets != nil && o.buckets != nil
		}
		tag := func(p string) string { _, tail, _ := strings.Cut(p, "{"); t, _, _ := strings.Cut(tail, "}"); return t }
		return tag(s.prefix) == tag(o.prefix)
	}
	return true
}

// MaxBatchRecordBytes limits each encoded snapshot and replacement independently.
const MaxBatchRecordBytes = 64 << 10

// ValidateBatch rejects implicit replays of a possibly committed Lua script.
// These are normalized go-redis options, not the constructor arguments.
func (s *RedisStore) ValidateBatch() error {
	switch c := s.client.(type) {
	case *goredis.Client:
		if c.Options().MaxRetries == 0 {
			return nil
		}
	case *goredis.ClusterClient:
		if c.Options().MaxRetries == -1 && c.Options().MaxRedirects == 0 {
			return nil
		}
	case *goredis.Ring:
		if c.Options().MaxRetries == 0 {
			return nil
		}
	default:
		return fmt.Errorf("%w: cannot verify retry policy of %T", session.ErrBatchUnsupported, s.client)
	}
	return fmt.Errorf("%w: set MaxRetries=-1 and, for Cluster, MaxRedirects=-1", session.ErrBatchUnsupported)
}

// BatchRead uses one GET for a single key and a primary pipeline otherwise.
func (s *RedisStore) BatchRead(ctx context.Context, records []session.BatchRecord) error {
	if len(records) == 0 || len(records) > session.MaxBatchRecords {
		return session.ErrInvalidArgument
	}
	c, cluster := s.client.(*goredis.ClusterClient)
	single := len(records) == 1 && !(cluster && c.Options().ReadOnly)
	var pipe goredis.Pipeliner
	var cmds []*goredis.StringCmd
	if !single {
		pipe = s.primaryReadPipeline()
		cmds = make([]*goredis.StringCmd, len(records))
	}
	for i := range records {
		r := &records[i]
		store, ok := r.Store.(*RedisStore)
		if !ok || store != s && !s.BatchCompatible(store) || r.UserID != records[0].UserID {
			return session.ErrBatchUnsupported
		}
		bucket, err := store.forOwner(r.UserID, r.ID)
		if err != nil {
			return err
		}
		if single {
			return bucket.decodeBatch(r, s.client.Get(ctx, bucket.sessionKey(r.ID)))
		}
		cmds[i] = pipe.Get(ctx, bucket.sessionKey(r.ID))
	}
	if _, err := pipe.Exec(ctx); err != nil && err != goredis.Nil {
		return err
	}
	for i, cmd := range cmds {
		r := &records[i]
		if err := r.Store.(*RedisStore).decodeBatch(r, cmd); err != nil {
			return err
		}
	}
	return nil
}

func (s *RedisStore) decodeBatch(r *session.BatchRecord, cmd *goredis.StringCmd) error {
	raw, err := cmd.Bytes()
	if err == goredis.Nil {
		r.Session, r.Snapshot = nil, nil
		return nil
	}
	if err != nil {
		return err
	}
	if len(raw) > MaxBatchRecordBytes {
		return session.ErrRecordTooLarge
	}
	rec, err := s.decodeSession(raw)
	if err != nil {
		return err
	}
	if rec == nil || rec.ID != r.ID || rec.UserID != r.UserID {
		return session.ErrInvalidArgument
	}
	r.Session, r.Snapshot = rec, raw
	return nil
}

// BatchCommit uses the existing record and index layout. Redis compares the
// exact bytes read by BatchRead, independent of the configured codec.
func (s *RedisStore) BatchCommit(ctx context.Context, records []session.BatchRecord) error {
	if len(records) == 0 || len(records) > session.MaxBatchRecords {
		return session.ErrInvalidArgument
	}
	if err := s.ValidateBatch(); err != nil {
		return err
	}
	keys := make([]string, 0, 3*len(records))
	args := make([]interface{}, 0, 10*len(records))
	// A primary cannot double as an index, even if both are absent at preflight.
	// Only indexes of the same kind may be shared by multiple records.
	roles := make(map[string]int, 3*len(records))
	size := 0
	for _, r := range records {
		store, ok := r.Store.(*RedisStore)
		if !ok || store != s && !s.BatchCompatible(store) || r.UserID != records[0].UserID {
			return session.ErrBatchUnsupported
		}
		bucket, err := store.forOwner(r.UserID, r.ID)
		if err != nil {
			return err
		}
		old, exists := r.Snapshot.([]byte)
		if r.Snapshot != nil && !exists {
			return session.ErrInvalidArgument
		}
		expected := "absent"
		if exists {
			expected = "match"
		} else if r.CreateOnly {
			expected = "create"
		}
		op := "check"
		rec := r.Session
		var raw []byte
		if r.Event != 0 {
			if rec == nil || rec.UserID != r.UserID || rec.ID != r.ID {
				return session.ErrInvalidArgument
			}
			op = "put"
			if r.Event == session.EventDeleted {
				op = "delete"
			} else {
				raw, err = bucket.codec.Marshal(rec)
				if err != nil {
					return err
				}
			}
		} else {
			rec = &session.Session{ID: r.ID, UserID: r.UserID}
		}
		if len(old) > MaxBatchRecordBytes || len(raw) > MaxBatchRecordBytes {
			return session.ErrRecordTooLarge
		}
		k, a := bucket.recordWriteArgs(rec, raw, op == "delete")
		for role, key := range k {
			if previous, ok := roles[key]; ok && (role == 0 || previous != role) {
				return session.ErrInvalidArgument
			}
			roles[key] = role
		}
		size += len(old) + len(raw) + len(k[0]) + len(k[1]) + len(k[2]) + len(r.ID) + len(a[4].(string)) + 128
		if size > 1<<20 {
			return session.ErrBatchTooLarge
		}
		until := ""
		if !r.ValidUntil.IsZero() {
			until = strconv.FormatInt(deadlineMillis(r.ValidUntil), 10)
		}
		keys = append(keys, k...)
		args = append(args, op, expected, old, until)
		args = append(args, a...)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	result, err := commitBatch.Run(ctx, s.client, keys, args...).Int()
	if err != nil {
		return fmt.Errorf("%w: %v", session.ErrCommitUnknown, err)
	}
	switch result {
	case 1:
		return nil
	case 0:
		return session.ErrConflict
	case -1:
		return session.ErrSessionIDConflict
	default:
		return session.ErrInvalidArgument
	}
}
