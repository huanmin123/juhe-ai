package schedulejitter

import (
	"testing"
	"time"
)

func TestGlobalPolicy(t *testing.T) {
	tests := []struct{ interval, want time.Duration }{
		{30 * time.Second, 15 * time.Second}, {time.Minute, 30 * time.Second},
		{10 * time.Minute, 30 * time.Second}, {time.Hour, 30 * time.Minute},
		{24 * time.Hour, time.Hour}, {7 * 24 * time.Hour, 8 * time.Hour},
	}
	for _, test := range tests {
		if got := Window(test.interval); got != test.want {
			t.Fatalf("Window(%s)=%s, want %s", test.interval, got, test.want)
		}
	}
}

func TestDelayBoundedAndNonExact(t *testing.T) {
	interval := 10 * time.Minute
	window := Window(interval)
	for i := 0; i < 1000; i++ {
		delay := Delay(interval)
		if delay < interval-window || delay > interval+window || delay == interval {
			t.Fatalf("Delay=%s outside [%s,%s]", delay, interval-window, interval+window)
		}
	}
}

func TestDelayNotBeforeBounded(t *testing.T) {
	interval := 2 * time.Hour
	window := Window(interval)
	for i := 0; i < 1000; i++ {
		delay := DelayNotBefore(interval)
		if delay < interval || delay > interval+window {
			t.Fatalf("DelayNotBefore=%s outside [%s,%s]", delay, interval, interval+window)
		}
	}
	if got := DelayNotBefore(0); got < time.Millisecond {
		t.Fatalf("DelayNotBefore(0)=%s, want >= 1ms", got)
	}
}

func TestRawOffsetAllowsZero(t *testing.T) {
	half := func() float64 { return 0.5 }
	if got := RawOffsetWithinWindowMS(10, half); got != 0 {
		t.Fatalf("raw offset at 0.5 should be 0, got %d", got)
	}
	if got := OffsetWithinWindowMS(10, half); got != 1 {
		t.Fatalf("normalized offset at 0.5 should be 1, got %d", got)
	}
	if got := RawOffsetWithinWindowMS(10, func() float64 { return 1 }); got != 10 {
		t.Fatalf("raw upper bound should be +window, got %d", got)
	}
	if got := OffsetWithinWindowMS(0, half); got != 0 {
		t.Fatalf("zero window normalized offset should be 0, got %d", got)
	}
	if got := RawOffsetWithinWindowMS(0, half); got != 0 {
		t.Fatalf("zero window raw offset should be 0, got %d", got)
	}
}
