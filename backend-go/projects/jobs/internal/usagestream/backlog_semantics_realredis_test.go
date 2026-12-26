//go:build scenario

package usagestream

import (
	"log/slog"
	"testing"
)

// 用真实消费组观察未投递、已领取、已 ACK 三种状态。三者 XLEN 相同。
func TestStreamBacklogExternalAckDoesNotDelete(t *testing.T) {
	c, _, client, keys := newRealStreamConsumer(t)
	handler := &captureHandler{}
	c.logger = slog.New(handler)
	id := xaddPayload(t, client, keys, []byte("fixture"))
	check := func(lag, pending int64) {
		t.Helper()
		handler.entries = nil
		c.observeBacklog(t.Context())
		if n, err := client.XLen(t.Context(), keys.Stream).Result(); err != nil || n != 1 {
			t.Fatalf("XLEN=%d err=%v", n, err)
		}
		for _, entry := range handler.entries {
			if entry["event"] == "usage_stream_consumer_backlog" && entry["lag"] == lag && entry["pending"] == pending && entry["backlog"] == lag+pending {
				return
			}
		}
		t.Fatalf("missing lag=%d pending=%d: %v", lag, pending, handler.entries)
	}
	check(1, 0)
	if len(claimAll(t, client, keys)) != 1 {
		t.Fatal("expected one claimed message")
	}
	check(0, 1)
	if n, err := client.XAck(t.Context(), keys.Stream, keys.Group, id).Result(); err != nil || n != 1 {
		t.Fatalf("XACK=%d err=%v", n, err)
	}
	check(0, 0)
}
