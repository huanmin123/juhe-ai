package gatewayclientip

import "testing"

func TestParseRedisEvalCommandStats(t *testing.T) {
	info := "# Commandstats\ncmdstat_eval:calls=42,usec=12345,usec_per_call=293.93\n# Stats\ninstantaneous_ops_per_sec:17\n"
	calls, usec := parseRedisEvalCommandStats(info)
	if calls != 42 || usec != 12345 {
		t.Fatalf("eval stats = %d/%d, want 42/12345", calls, usec)
	}
	if got := parseRedisInfoInt(info, "instantaneous_ops_per_sec"); got != 17 {
		t.Fatalf("ops = %d, want 17", got)
	}
}

func TestParseRedisLatestLatencyMs(t *testing.T) {
	raw := []interface{}{
		[]interface{}{"command", int64(10), int64(7), int64(100)},
		[]interface{}{"fork", int64(11), int64(23), int64(101)},
	}
	if got := parseRedisLatestLatencyMs(raw); got != 23 {
		t.Fatalf("latest latency = %d, want 23", got)
	}
}
