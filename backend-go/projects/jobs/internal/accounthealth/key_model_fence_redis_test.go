package accounthealth

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestMainProbeFenceOwnerAndUnknownRetry(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer client.Close()
	ctx := context.Background()
	key, other := "fence:a", "fence:b"
	server.Set(key, "new-owner")
	server.Set(other, "other")
	server.SetTTL(key, 90*time.Second)
	if err := settleKeyModelFenceScript.Run(ctx, client, []string{key}, "old-owner", "clear").Err(); err != nil {
		t.Fatal(err)
	}
	if value, _ := server.Get(key); value != "new-owner" {
		t.Fatal("old owner cleared new fence")
	}
	if err := settleKeyModelFenceScript.Run(ctx, client, []string{key}, "new-owner", "unknown").Err(); err != nil {
		t.Fatal(err)
	}
	if ttl := server.TTL(key); ttl != 10*time.Second {
		t.Fatalf("unknown ttl = %v", ttl)
	}
	server.FastForward(4 * time.Second)
	if err := settleKeyModelFenceScript.Run(ctx, client, []string{key}, "new-owner", "unknown").Err(); err != nil {
		t.Fatal(err)
	}
	if ttl := server.TTL(key); ttl != 6*time.Second {
		t.Fatalf("replay extended ttl = %v", ttl)
	}
	if err := settleKeyModelFenceScript.Run(ctx, client, []string{key}, "new-owner", "clear").Err(); err != nil {
		t.Fatal(err)
	}
	if server.Exists(key) || !server.Exists(other) {
		t.Fatal("clear was not limited to matching capability")
	}
}
