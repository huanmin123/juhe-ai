package gatewayhotquality

import (
	"math"
	"strings"
	"testing"
)

type t386Sample struct {
	id                      string
	ms                      int64
	cache                   int
	busy, degraded, avoided bool
}

// t386Alternative changes only speed qualification after the production key
// materializer. It uses production normalization, comparator and mode ordering.
// Avoidance is a test-side stable partition representing the later IP stage.
func t386Alternative(t *testing.T, mode HotQualityRoutingMode, candidates []HotQualityCandidatePayload, rates map[string]CacheRateWindow, avoided map[string]bool) ([]string, float64, int64) {
	t.Helper()
	normalized, _, err := normalizeCandidates(candidates, baseOf, "scope")
	if err != nil {
		t.Fatal(err)
	}
	params := speedQualificationParamsForMode(mode)
	tiers := distinctTierKeys(normalized)
	byTier := map[string][]*indexedCandidate[HotQualityCandidatePayload]{}
	var reportedBase float64
	var reportedWindow int64
	for _, tierKey := range tiers {
		tier := candidatesOfTier(normalized, tierKey)
		info := materializeTierOrderKeys(tier, rates, params, 0)
		eligible := append([]*indexedCandidate[HotQualityCandidatePayload](nil), tier...)
		filter := func(keep func(*indexedCandidate[HotQualityCandidatePayload]) bool) {
			var filtered []*indexedCandidate[HotQualityCandidatePayload]
			for _, c := range eligible {
				if keep(c) {
					filtered = append(filtered, c)
				}
			}
			if len(filtered) > 0 {
				eligible = filtered
			}
		}
		filter(func(c *indexedCandidate[HotQualityCandidatePayload]) bool { return !avoided[c.base.AccountID] })
		if mode == HotQualityModeSpeedFirst {
			filter(func(c *indexedCandidate[HotQualityCandidatePayload]) bool { return !c.base.LatencyDegraded })
		}
		filter(func(c *indexedCandidate[HotQualityCandidatePayload]) bool { return !c.base.SoftBusy })
		var base float64
		known := false
		for _, c := range eligible {
			if v, ok := ewmaMsOf(c); ok && (!known || v < base) {
				base, known = v, true
			}
		}
		if !known && info.BaseEwmaMs != nil {
			base, known = *info.BaseEwmaMs, true
		}
		var window float64
		if known {
			window = math.Max(params.ratio*base, float64(SpeedQualificationFloorMs))
		}
		for _, c := range tier {
			ewma, ok := ewmaMsOf(c)
			c.orderKey.speedQualified = !known || !ok || (ewma-base <= window && ewma <= float64(params.ceilingMs))
		}
		byTier[tierKey] = sortedWithinTier(tier)
		if len(tiers) == 1 && known {
			reportedBase, reportedWindow = base, int64(window)
		}
	}
	ordered := flattenTiers(tiers, byTier)
	if mode == HotQualityModeSpeedFirst {
		ordered = nil
		for _, degraded := range []bool{false, true} {
			for _, tier := range tiers {
				for _, c := range byTier[tier] {
					if c.base.LatencyDegraded == degraded {
						ordered = append(ordered, c)
					}
				}
			}
		}
	}
	return t386AvoidPartition(payloadsOf(ordered), avoided), reportedBase, reportedWindow
}

func t386AvoidPartition(candidates []HotQualityCandidatePayload, avoided map[string]bool) []string {
	var out []string
	for _, state := range []bool{false, true} {
		for _, c := range candidates {
			if avoided[c.Candidate.AccountID] == state {
				out = append(out, c.Payload.label)
			}
		}
	}
	return out
}

func TestT386WindowComparison(t *testing.T) {
	tests := []struct {
		name                 string
		mode                 HotQualityRoutingMode
		samples              []t386Sample
		current, alternative string
		oldBase, newBase     int
		oldWindow, newWindow int64
	}{
		{"soft_cost", HotQualityModeCostFirst, []t386Sample{{"busy", 100, 0, true, false, false}, {"fast", 1500, 5, false, false, false}, {"rich", 2400, 90, false, false, false}}, "fast,rich,busy", "rich,fast,busy", 100, 1500, 1000, 4500},
		{"soft_speed", HotQualityModeSpeedFirst, []t386Sample{{"busy", 100, 0, true, false, false}, {"fast", 1500, 5, false, false, false}, {"rich", 2400, 90, false, false, false}}, "fast,rich,busy", "rich,fast,busy", 100, 1500, 1000, 1500},
		{"all_busy", HotQualityModeCostFirst, []t386Sample{{"fast", 1500, 5, true, false, false}, {"rich", 2400, 90, true, false, false}}, "rich,fast", "rich,fast", 1500, 1500, 4500, 4500},
		{"degraded_speed", HotQualityModeSpeedFirst, []t386Sample{{"bad", 100, 0, false, true, false}, {"fast", 1500, 5, false, false, false}, {"rich", 2400, 90, false, false, false}}, "fast,rich,bad", "rich,fast,bad", 100, 1500, 1000, 1500},
		{"degraded_cost", HotQualityModeCostFirst, []t386Sample{{"bad", 100, 0, false, true, false}, {"fast", 1500, 5, false, false, false}, {"rich", 2400, 90, false, false, false}}, "bad,fast,rich", "bad,fast,rich", 100, 100, 1000, 1000},
		{"all_degraded", HotQualityModeSpeedFirst, []t386Sample{{"fast", 1500, 5, false, true, false}, {"rich", 2400, 90, false, true, false}}, "rich,fast", "rich,fast", 1500, 1500, 1500, 1500},
		{"avoided_cost", HotQualityModeCostFirst, []t386Sample{{"avoid", 100, 0, false, false, true}, {"fast", 1500, 5, false, false, false}, {"rich", 2400, 90, false, false, false}}, "fast,rich,avoid", "rich,fast,avoid", 100, 1500, 1000, 4500},
		{"all_avoided", HotQualityModeCostFirst, []t386Sample{{"fast", 1500, 5, false, false, true}, {"rich", 2400, 90, false, false, true}}, "rich,fast", "rich,fast", 1500, 1500, 4500, 4500},
		{"missing_eligible", HotQualityModeCostFirst, []t386Sample{{"busy", 100, 0, true, false, false}, {"unknown", 0, 90, false, false, false}}, "unknown,busy", "unknown,busy", 100, 100, 1000, 1000},
		{"no_samples", HotQualityModeCostFirst, []t386Sample{{"a", 0, 19, false, false, false}, {"b", 0, 21, false, false, false}}, "b,a", "b,a", 0, 0, 0, 0},
		{"tier_boundary", HotQualityModeCostFirst, []t386Sample{{"fast19", 1500, 19, false, false, false}, {"slow21", 1600, 21, false, false, false}}, "slow21,fast19", "slow21,fast19", 1500, 1500, 4500, 4500},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var candidates []HotQualityCandidatePayload
			rates := map[string]CacheRateWindow{}
			avoided := map[string]bool{}
			for i, s := range tc.samples {
				s := s
				rates[s.id] = crWindow(s.cache, 200_000)
				avoided[s.id] = s.avoided
				candidates = append(candidates, hqCandidate(s.id, normalTier(), func(c *HotQualityCandidate) {
					c.StableBindingOrder = i
					c.SoftBusy = s.busy
					c.LatencyDegraded = s.degraded
					if s.ms > 0 {
						c.HotQuality = t374SpeedSnapshotView(t, s.ms)
					}
				}))
			}
			decision := crDecide(t, tc.mode, candidates, rates, nil)
			current := strings.Join(t386AvoidPartition(decision.OrderedCandidates, avoided), ",")
			alt, base, window := t386Alternative(t, tc.mode, candidates, rates, avoided)
			oldBase := 0
			if decision.Explanation.SpeedBaseEwmaMs != nil {
				oldBase = int(*decision.Explanation.SpeedBaseEwmaMs)
			}
			if current != tc.current || strings.Join(alt, ",") != tc.alternative || oldBase != tc.oldBase || int(base) != tc.newBase || decision.Explanation.SpeedThresholdMs != tc.oldWindow || window != tc.newWindow {
				t.Fatalf("got current=%s alt=%s base=%d/%v window=%d/%d; want %+v", current, strings.Join(alt, ","), oldBase, base, decision.Explanation.SpeedThresholdMs, window, tc)
			}
			t.Logf("mode=%s current=%s alternative=%s base=%d/%d window=%d/%d", tc.mode, current, strings.Join(alt, ","), oldBase, int(base), tc.oldWindow, window)
		})
	}
}
