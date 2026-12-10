package redis

import (
	"context"
	"strconv"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// Purge removes due sessions in bounded batches. The deletion index outlives
// the primary TTL, so a missing primary can still have a user index to clean.
func (s *RedisStore) Purge(ctx context.Context, now time.Time) ([]string, error) {
	if s.buckets == nil {
		return s.purgeDue(ctx, now)
	}

	// Identify buckets with work in one pipeline before opening transactions.
	pipe := s.primaryReadPipeline()
	var due [bucketCount]*goredis.IntCmd
	cutoff := strconv.FormatFloat(cutoffScore(now), 'g', -1, 64)
	for i := range s.buckets {
		due[i] = pipe.ZCount(ctx, s.buckets[i].deletedKey(), "-inf", cutoff)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	var removed []string
	for i, count := range due {
		if count.Val() > 0 {
			ids, err := s.buckets[i].purgeDue(ctx, now)
			removed = append(removed, ids...)
			if err != nil {
				return removed, err
			}
		}
	}
	return removed, nil
}

func (s *RedisStore) purgeDue(ctx context.Context, now time.Time) ([]string, error) {
	var removed []string
	for {
		ids, count, err := s.purgeBatch(ctx, now)
		if err != nil {
			return removed, err
		}
		removed = append(removed, ids...)
		if count < readBatchSize {
			return removed, nil
		}
	}
}

type purgeCandidate struct {
	owner  deletedOwner
	record *goredis.StringCmd
	index  *goredis.FloatCmd
}

// Redis expiry uses millisecond precision. Schedule a fractional deadline at
// the first representable millisecond at or after it. Whole-second scores
// remain compatible with the legacy deletion index.
func deadlineMillis(t time.Time) int64 {
	ms := t.UnixMilli()
	if t.Nanosecond()%int(time.Millisecond) != 0 {
		ms++
	}
	return ms
}

func deadlineScore(t time.Time) float64 { return float64(deadlineMillis(t)) / 1000 }

func cutoffScore(now time.Time) float64 { return float64(now.UnixMilli()) / 1000 }

func (s *RedisStore) purgeBatch(ctx context.Context, now time.Time) ([]string, int, error) {
	var removed []string
	var count int
	indexKey := s.deletedKey()
	err := s.retryWatch(ctx, func(tx *goredis.Tx) error {
		// Watching the deletion index before selection validates every member's
		// score when the cleanup commits, including entries with missing primaries.
		members, err := tx.ZRangeByScore(ctx, indexKey, &goredis.ZRangeBy{
			Min: "-inf", Max: strconv.FormatFloat(cutoffScore(now), 'g', -1, 64), Count: readBatchSize,
		}).Result()
		if err != nil || len(members) == 0 {
			return err
		}
		var keys []string
		var candidates []purgeCandidate
		for _, member := range members {
			for _, owner := range deletedOwners(member) {
				keys = append(keys, s.sessionKey(owner.id), s.userKey(owner.user))
				candidates = append(candidates, purgeCandidate{owner: owner})
			}
		}
		if len(keys) != 0 {
			if err := tx.Watch(ctx, keys...).Err(); err != nil {
				return err
			}
		}
		reads := tx.Pipeline()
		for i := range candidates {
			c := &candidates[i]
			c.record = reads.Get(ctx, s.sessionKey(c.owner.id))
			c.index = reads.ZScore(ctx, s.userKey(c.owner.user), c.owner.id)
		}
		if _, err := reads.Exec(ctx); err != nil && err != goredis.Nil {
			return err
		}
		write := tx.TxPipeline()
		// Remove observed scores first; live records below can restore the
		// correct deadline under their canonical (unambiguous) member.
		args := make([]interface{}, len(members))
		for i, m := range members {
			args[i] = m
		}
		write.ZRem(ctx, indexKey, args...)
		seen := make(map[string]bool, len(candidates))
		ids := make([]string, 0, len(candidates))
		for _, c := range candidates {
			id, uid := c.owner.id, c.owner.user
			record, err := s.decodeRecord(c.record, id)
			if err != nil {
				return err
			}
			if err := c.index.Err(); err != nil && err != goredis.Nil {
				return err
			}
			indexed := c.index.Err() == nil
			if record != nil && record.UserID == uid {
				switch {
				case record.DeletedAt.IsZero():
					continue
				case record.DeletedAt.After(now):
					write.ZAdd(ctx, indexKey, goredis.Z{Score: deadlineScore(record.DeletedAt), Member: s.deletedMember(uid, id)})
					continue
				}
				write.Del(ctx, s.sessionKey(id))
			}
			if indexed {
				write.ZRem(ctx, s.userKey(uid), id)
			}
			// A different owner means this was just a stale secondary index.
			if (record != nil && record.UserID == uid || record == nil && indexed) && !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		if _, err := write.Exec(ctx); err != nil {
			return err
		}
		removed, count = ids, len(members)
		return nil
	}, indexKey)
	return removed, count, err
}
