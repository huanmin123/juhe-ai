package main

import (
	"context"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/statsagg"
)

func TestCanStartUsageBatch(t *testing.T) {
	deadline := time.Now().Add(time.Minute)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	boundary := deadline.Add(-statsagg.StatsAggregationBatchTimeBudget)
	for _, tc := range []struct {
		name      string
		completed int
		now       time.Time
		want      bool
	}{
		{"first", 0, boundary.Add(time.Second), true},
		{"enough", 1, boundary.Add(-time.Second), true},
		{"exact", 1, boundary, true},
		{"short", 1, boundary.Add(time.Nanosecond), false},
	} {
		if got := canStartUsageBatch(ctx, tc.completed, tc.now); got != tc.want {
			t.Errorf("%s: got %t, want %t", tc.name, got, tc.want)
		}
	}
	if !canStartUsageBatch(context.Background(), 1, boundary) {
		t.Error("unbounded context blocked")
	}
	cancel()
	if canStartUsageBatch(ctx, 0, boundary) || canStartUsageBatch(ctx, 1, boundary) {
		t.Error("cancelled context allowed")
	}
}
