package redis

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/boxgo/session"
	goredis "github.com/redis/go-redis/v9"
)

func TestManagerRevocationAndScheduledStoreDeletion(t *testing.T) {
	server := miniredis.RunT(t)
	addr := server.Addr()
	local := goredis.NewClient(&goredis.Options{Addr: addr})
	t.Cleanup(func() { _ = local.Close() })
	cluster := goredis.NewClusterClient(&goredis.ClusterOptions{
		Addrs: []string{addr},
		ClusterSlots: func(context.Context) ([]goredis.ClusterSlot, error) {
			return []goredis.ClusterSlot{{Start: 0, End: 16383, Nodes: []goredis.ClusterNode{{Addr: addr}}}}, nil
		},
	})
	t.Cleanup(func() { _ = cluster.Close() })
	for backend, client := range map[string]goredis.UniversalClient{"single": local, "cluster": cluster} {
		t.Run(backend, func(t *testing.T) {
			store := NewRedisStore(client, backend+"-clock")
			ctx := context.Background()
			now := time.Now().Add(4 * time.Hour).Truncate(time.Second).Add(777 * time.Nanosecond)
			mgr := session.NewManager(store, session.WithMode(session.ModeSingle), session.WithNowFunc(func() time.Time { return now }))
			open := func(user, label string) string {
				t.Helper()
				id := bucketTestID(store, user, label)
				if _, err := mgr.Open(ctx, user, id, time.Hour, 24*time.Hour, nil); err != nil {
					t.Fatal(err)
				}
				return id
			}
			ids := map[string]string{}
			for _, user := range []string{"one", "bulk", "previous", "scheduled", "scheduled-user"} {
				ids[user] = open(user, user)
			}
			if err := mgr.Delete(ctx, ids["one"]); err != nil {
				t.Fatal(err)
			}
			if err := mgr.DeleteByUser(ctx, "bulk"); err != nil {
				t.Fatal(err)
			}
			open("previous", "next")
			for _, id := range []string{ids["one"], ids["bulk"], ids["previous"]} {
				if _, err := store.Get(ctx, id); !errors.Is(err, session.ErrSessionNotFound) {
					t.Fatalf("revoked %q read error = %v", id, err)
				}
				if _, err := store.RefreshSession(ctx, id, now.Add(-time.Minute), now.Add(time.Hour), time.Time{}); !errors.Is(err, session.ErrSessionNotFound) {
					t.Fatalf("revoked %q refresh error = %v", id, err)
				}
			}
			if ids, err := mgr.Purge(ctx); err != nil || len(ids) != 3 {
				t.Fatalf("purge = %v, error %v", ids, err)
			}
			when := now.Add(time.Minute)
			if err := store.Delete(ctx, ids["scheduled"], when); err != nil {
				t.Fatal(err)
			}
			if _, err := store.DeleteByUser(ctx, "scheduled-user", when); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{ids["scheduled"], ids["scheduled-user"]} {
				record, err := store.Get(ctx, id)
				if err != nil || !record.DeletedAt.Equal(when) || !record.ActiveAt(now) {
					t.Fatalf("scheduled %q = %+v, error %v", id, record, err)
				}
			}
		})
	}
}
