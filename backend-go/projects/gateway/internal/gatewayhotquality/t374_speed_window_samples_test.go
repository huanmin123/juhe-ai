package gatewayhotquality

import (
	"strings"
	"testing"
)

// T374 速度基准受控样本：用真实 CreateHotQualitySnapshot 从分钟桶构造
// 1500 ms / 5% 与 2400 ms / 90% 两个闲账户，再加一个 100 ms 软忙对照，
// 跑真实排序决策并记录当前 cost_first 行为。
//
// 边界：这是基于真实热质量窗口/快照投影的受控样本，不是 dev 真实线上流量
// 采样，也不改变默认规则；是否把软忙/降级/避让候选排除出速度基准窗口属
// 策略取舍，需另行裁决。
func t374SpeedSnapshotView(t *testing.T, ewmaMs int64) *HotQualitySelectionSnapshot {
	t.Helper()
	now := int64(1_700_000_040_000)
	bucketStart := (now / 60_000) * 60_000
	const samples = int64(20)
	state := HotQualitySnapshotState{
		ScopeKey: "t374-speed",
		Scope: HotQualityScope{
			AccountRuntimeKey: "rt-t374",
			ProtocolProfile:   "openai:2024",
			RequestLane:       "text",
			ModelFamily:       "model-bucket-00",
		},
		Buckets: []HotQualityBucketState{{
			MinuteStartedAtMs: bucketStart,
			HotQualityCounters: HotQualityCounters{
				Attempts:             samples,
				CompletedResponses:   samples,
				FirstByteSampleCount: samples,
				FirstByteSumMs:       ewmaMs * samples,
			},
		}},
		ExpiresAtMs: now + 600_000,
	}
	snapshot := CreateHotQualitySnapshot(state, now)
	if snapshot.SampleState != HotQualitySampleKnown {
		t.Fatalf("sample state = %q, want known", snapshot.SampleState)
	}
	if snapshot.ReliabilityLevel != HotQualityReliabilityHealthy {
		t.Fatalf("reliability level = %q, want healthy", snapshot.ReliabilityLevel)
	}
	if snapshot.FirstByteEwma5m == nil || *snapshot.FirstByteEwma5m != float64(ewmaMs) {
		t.Fatalf("first byte ewma = %v, want %d", snapshot.FirstByteEwma5m, ewmaMs)
	}
	view := snapshot.SelectionView()
	return &view
}

func TestT374SpeedWindowSamplesWithSoftBusy(t *testing.T) {
	candidateWithSnapshot := func(label string, ewmaMs int64, softBusy bool, binding int) HotQualityCandidatePayload {
		return hqCandidate(label, normalTier(), func(candidate *HotQualityCandidate) {
			candidate.StableBindingOrder = binding
			candidate.SoftBusy = softBusy
			candidate.HotQuality = t374SpeedSnapshotView(t, ewmaMs)
		})
	}

	// 配对组 A：两个闲账户，1500 ms/5% 缓存率 与 2400 ms/90% 缓存率。
	cacheRates := map[string]CacheRateWindow{
		"idle_low_cache_1500ms":  crWindow(5, 200_000),
		"idle_high_cache_2400ms": crWindow(90, 200_000),
		"soft_busy_100ms":        crWindow(0, 200_000),
	}
	noSoftBusy := []HotQualityCandidatePayload{
		candidateWithSnapshot("idle_low_cache_1500ms", 1_500, false, 0),
		candidateWithSnapshot("idle_high_cache_2400ms", 2_400, false, 1),
	}
	decisionNoSoftBusy := crDecide(t, HotQualityModeCostFirst, noSoftBusy, cacheRates, nil)
	crAssertOrder(t, decisionNoSoftBusy, "idle_high_cache_2400ms", "idle_low_cache_1500ms")
	explanation := decisionNoSoftBusy.Explanation
	if explanation.SpeedBaseEwmaMs == nil || *explanation.SpeedBaseEwmaMs != 1_500 {
		t.Fatalf("no-soft-busy base ewma = %v, want 1500", explanation.SpeedBaseEwmaMs)
	}
	if explanation.SpeedThresholdMs != 4_500 {
		t.Fatalf("no-soft-busy threshold = %d, want 4500 (3*1500)", explanation.SpeedThresholdMs)
	}
	if !explanation.CacheRateEnabled {
		t.Fatal("no-soft-busy cache rate key must be enabled with valid 200k-token samples")
	}
	t.Logf("t374_speed_sample group=idle_pair order=%v base_ms=%v window_ms=%d cache_enabled=%v",
		crLabels(decisionNoSoftBusy), *explanation.SpeedBaseEwmaMs, explanation.SpeedThresholdMs, explanation.CacheRateEnabled)

	// 配对组 B：加入 100 ms 软忙对照后，层内速度基准降到 100 ms，窗口缩到
	// 1000 ms（floor），两个闲账户均超出窗口失去缓存优先资格；1500 ms 闲账户
	// 按速度键排第一，软忙账户受软忙第一顺位排在最后。
	withSoftBusy := []HotQualityCandidatePayload{
		candidateWithSnapshot("soft_busy_100ms", 100, true, 2),
		candidateWithSnapshot("idle_low_cache_1500ms", 1_500, false, 0),
		candidateWithSnapshot("idle_high_cache_2400ms", 2_400, false, 1),
	}
	decisionWithSoftBusy := crDecide(t, HotQualityModeCostFirst, withSoftBusy, cacheRates, nil)
	crAssertOrder(t, decisionWithSoftBusy, "idle_low_cache_1500ms", "idle_high_cache_2400ms", "soft_busy_100ms")
	explanation = decisionWithSoftBusy.Explanation
	if explanation.SpeedBaseEwmaMs == nil || *explanation.SpeedBaseEwmaMs != 100 {
		t.Fatalf("with-soft-busy base ewma = %v, want 100", explanation.SpeedBaseEwmaMs)
	}
	if explanation.SpeedThresholdMs != 1_000 {
		t.Fatalf("with-soft-busy threshold = %d, want 1000 (floor)", explanation.SpeedThresholdMs)
	}
	if !explanation.CacheRateEnabled {
		t.Fatal("with-soft-busy cache rate key must still be enabled")
	}
	t.Logf("t374_speed_sample group=idle_pair_plus_soft_busy order=%v base_ms=%v window_ms=%d cache_enabled=%v",
		crLabels(decisionWithSoftBusy), *explanation.SpeedBaseEwmaMs, explanation.SpeedThresholdMs, explanation.CacheRateEnabled)

	// 对照：同一 100 ms 候选不作为软忙时，窗口仍为 1000 ms，但它作为合格集
	// 内最快候选排第一，两个闲账户均不合格（缓存率不参与），1500 ms 仍先于
	// 2400 ms。该组说明差异来自软忙成员参与窗口计算 + 层内软忙降权，而不是
	// 缓存率数据本身。
	control := []HotQualityCandidatePayload{
		candidateWithSnapshot("fast_100ms", 100, false, 2),
		candidateWithSnapshot("idle_low_cache_1500ms", 1_500, false, 0),
		candidateWithSnapshot("idle_high_cache_2400ms", 2_400, false, 1),
	}
	decisionControl := crDecide(t, HotQualityModeCostFirst, control, cacheRates, nil)
	crAssertOrder(t, decisionControl, "fast_100ms", "idle_low_cache_1500ms", "idle_high_cache_2400ms")
	if decisionControl.Explanation.SpeedThresholdMs != 1_000 {
		t.Fatalf("control threshold = %d, want 1000", decisionControl.Explanation.SpeedThresholdMs)
	}
	t.Logf("t374_speed_sample group=fast_control order=%v base_ms=%v window_ms=%d cache_enabled=%v",
		crLabels(decisionControl), *decisionControl.Explanation.SpeedBaseEwmaMs,
		decisionControl.Explanation.SpeedThresholdMs, decisionControl.Explanation.CacheRateEnabled)

	if strings.Join(crLabels(decisionWithSoftBusy), ",") == strings.Join(crLabels(decisionNoSoftBusy), ",") {
		t.Fatal("soft-busy control did not demonstrate the documented base-window shift")
	}
}
