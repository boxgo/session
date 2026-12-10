package redis

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/boxgo/session"
)

func TestBucketedSingleSessionConcurrentOpen(t *testing.T) {
	ctx := context.Background()
	client, _, _ := bucketCluster(t)
	store := NewRedisStore(client, "concurrent")
	mgr := session.NewManager(store, session.WithMode(session.ModeSingle))
	const writers = 6
	start := make(chan struct{})
	done := make(chan error, writers)
	for i := 0; i < writers; i++ {
		id := bucketTestID(store, "alice", strconv.Itoa(i))
		go func() {
			<-start
			_, err := mgr.Open(ctx, "alice", id, time.Hour, 24*time.Hour, nil)
			done <- err
		}()
	}
	close(start)
	for i := 0; i < writers; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	rows, err := mgr.ListByUser(ctx, "alice", true)
	if err != nil || len(rows) != 1 {
		t.Fatalf("active sessions = %+v, %v", rows, err)
	}
	removed, err := mgr.Purge(ctx)
	if err != nil || len(removed) != writers-1 {
		t.Fatalf("purge = %v, %v", removed, err)
	}
	if _, err := mgr.Get(ctx, rows[0].ID, true); err != nil {
		t.Fatalf("winning login was purged: %v", err)
	}
}
