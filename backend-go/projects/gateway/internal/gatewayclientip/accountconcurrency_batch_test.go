package gatewayclientip

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	redis "github.com/redis/go-redis/v9"
)

// 只计快照 EVAL，区分直接发送与 pipeline，忽略建连握手等命令。
type slotCountHook struct {
	direct  int
	batches []int
	fail    error
}

func (h *slotCountHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h *slotCountHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "eval" && cmd.Args()[1] == redisAccountConcurrencyCountScript {
			h.direct++
		}
		return next(ctx, cmd)
	}
}

func (h *slotCountHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		if len(cmds) != 0 && cmds[0].Name() == "eval" {
			h.batches = append(h.batches, len(cmds))
			if h.fail != nil {
				return h.fail
			}
		}
		return next(ctx, cmds)
	}
}

func TestRedisSlotCountBatches(t *testing.T) {
	now := int64(1800000000000)
	tracker, client := newSlotLeaseTestTracker(t, &now)
	ctx := context.Background()
	hook := &slotCountHook{}
	client.AddHook(hook)
	for _, ids := range [][]string{nil, {"", " "}} {
		got, err := tracker.LoadAccountCurrentConcurrencyByID(ctx, ids)
		if err != nil || got == nil || len(got) != 0 || hook.direct != 0 || len(hook.batches) != 0 {
			t.Fatalf("empty: got %v, %v, hook=%+v", got, err, hook)
		}
	}
	ids := make([]string, 100)
	for i := range ids {
		ids[i] = fmt.Sprintf("id-%d", i)
	}
	if got, err := tracker.LoadAccountCurrentConcurrencyByID(ctx, ids[:1]); err != nil || !maps.Equal(got, map[string]int{"id-0": 0}) || hook.direct != 1 {
		t.Fatalf("single: got %v, %v, hook=%+v", got, err, hook)
	}
	for _, item := range []struct {
		id, lane string
		ttl      int64
	}{
		{ids[0], AccountConcurrencyLaneImage, 1000},
		{ids[0], AccountConcurrencyLaneText, 1000},
		{ids[64], AccountConcurrencyLaneImage, 50},
		{ids[99], AccountConcurrencyLaneImage, 1000},
	} {
		result, err := tracker.AcquireAccountConcurrency(ctx, item.id, item.lane, item.ttl, 2, 2, 0)
		if err != nil || !result.Acquired {
			t.Fatalf("setup %+v: %+v %v", item, result, err)
		}
	}
	want := make(map[string]int, len(ids))
	for _, id := range ids {
		want[id] = 0
	}
	want[ids[0]], want[ids[64]], want[ids[99]] = 2, 1, 1
	got, err := tracker.LoadAccountCurrentConcurrencyByID(ctx, ids)
	if err != nil || !maps.Equal(got, want) || hook.direct != 1 || !slices.Equal(hook.batches, []int{64, 36}) {
		t.Fatalf("total: got %v, %v, hook=%+v", got, err, hook)
	}
	now += 50
	got, err = tracker.LoadAccountCurrentConcurrencyByLane(ctx, []string{ids[64], "", ids[0], " ", ids[99], ids[0]}, AccountConcurrencyLaneImage)
	if err != nil || !maps.Equal(got, map[string]int{ids[0]: 1, ids[64]: 0, ids[99]: 1}) || !slices.Equal(hook.batches, []int{64, 36, 4}) {
		t.Fatalf("image: got %v, %v, hook=%+v", got, err, hook)
	}
	if n, err := client.ZCard(ctx, tracker.laneSlotsKey(ids[64], AccountConcurrencyLaneImage)).Result(); err != nil || n != 0 {
		t.Fatalf("expired lane slot: n=%d err=%v", n, err)
	}
	if result, err := tracker.AcquireAccountConcurrency(ctx, ids[0], AccountConcurrencyLaneImage, 1000, 2, 2, 0); err != nil || result.Acquired || result.Total != 2 {
		t.Fatalf("snapshot must not free live slots: %+v %v", result, err)
	}
}

func TestRedisSlotCountBatchFailures(t *testing.T) {
	now := int64(1800000000000)
	tracker, client := newSlotLeaseTestTracker(t, &now)
	ctx := context.Background()
	ids := []string{"first", "bad", "last"}
	if err := client.Set(ctx, tracker.slotsKey("bad"), "wrong type", 0).Err(); err != nil {
		t.Fatal(err)
	}
	got, err := tracker.LoadAccountCurrentConcurrencyByID(ctx, ids)
	if err == nil || !strings.Contains(err.Error(), "WRONGTYPE") || got != nil {
		t.Fatalf("script failure: got %v, %v", got, err)
	}
	hook := &slotCountHook{fail: errors.New("pipeline interrupted")}
	client.AddHook(hook)
	got, err = tracker.LoadAccountCurrentConcurrencyByLane(ctx, ids, AccountConcurrencyLaneImage)
	if !errors.Is(err, hook.fail) || got != nil {
		t.Fatalf("transport failure: got %v, %v", got, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	got, err = tracker.LoadAccountCurrentConcurrencyByID(canceled, ids)
	if !errors.Is(err, context.Canceled) || got != nil || len(hook.batches) != 1 {
		t.Fatalf("canceled: got %v, %v, hook=%+v", got, err, hook)
	}
}
