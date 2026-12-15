package gatewayhotquality

import (
	"fmt"
	"strings"
	"testing"
)

// T365：orderedPayloadsFromDecision 用 runtime key 索引替代逐个全量扫描，
// 重复 runtime key 保留首个下标，保持旧线性查找的命中语义。
func TestOrderedPayloadsFromDecisionIndexesRuntimeKeys(t *testing.T) {
	candidates := []HotQualityCandidate{
		{AccountRuntimeKey: "a"},
		{AccountRuntimeKey: "b"},
		{AccountRuntimeKey: "a"},
	}
	payloads := []orderedCandidatePayload[string]{
		{account: "first-a"},
		{account: "first-b"},
		{account: "second-a"},
	}
	ordered := []HotQualityCandidate{
		{AccountRuntimeKey: "b"},
		{AccountRuntimeKey: "a"},
	}
	got, err := orderedPayloadsFromDecision(payloads, candidates, ordered)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 || got[0].account != "first-b" || got[1].account != "first-a" {
		t.Fatalf("payloads = %+v, want [first-b first-a]", got)
	}
}

func TestOrderedPayloadsFromDecisionRejectsMissingRuntimeKey(t *testing.T) {
	candidates := []HotQualityCandidate{{AccountRuntimeKey: "a"}}
	payloads := []orderedCandidatePayload[string]{{account: "a"}}
	ordered := []HotQualityCandidate{{AccountRuntimeKey: "a"}, {AccountRuntimeKey: "missing"}}
	_, err := orderedPayloadsFromDecision(payloads, candidates, ordered)
	if err == nil || err.Error() != "热质量候选缺少账号 missing" {
		t.Fatalf("error = %v, want exact missing runtime key error", err)
	}
}

func TestOrderedPayloadsFromDecisionEmpty(t *testing.T) {
	got, err := orderedPayloadsFromDecision[string](nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("payloads = %#v, want non-nil empty slice", got)
	}
	// 非空候选 + 空 ordered：返回非 nil 空切片，不扫描键。
	got, err = orderedPayloadsFromDecision(
		[]orderedCandidatePayload[string]{{account: "a"}},
		[]HotQualityCandidate{{AccountRuntimeKey: "a"}},
		nil,
	)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty ordered: payloads = %#v, err = %v", got, err)
	}
	// 空候选 + 非空 ordered：缺键报错。
	if _, err := orderedPayloadsFromDecision[string](nil, nil,
		[]HotQualityCandidate{{AccountRuntimeKey: "missing"}}); err == nil ||
		!strings.Contains(err.Error(), "missing") {
		t.Fatalf("error = %v, want missing runtime key", err)
	}
}

// TestCompareMaterializedSpeedMixedP95Properties 直接对 speed 键断言总序：
// 旧实现 known/unknown 平局、known 之间按桶，等价关系不传递；新规则下
// 等价类可传递（相同桶或都缺桶），且 known 桶恒在缺桶之前。
func TestCompareMaterializedSpeedMixedP95Properties(t *testing.T) {
	known := func(bucket float64) tierOrderKey {
		return tierOrderKey{speedSignalRank: 0, ewmaMs: 1_000, p95Known: true, p95Bucket: bucket}
	}
	missing := tierOrderKey{speedSignalRank: 0, ewmaMs: 1_000}
	keys := []tierOrderKey{known(1), known(3), missing, known(1)}
	compare := compareMaterializedSpeed
	name := func(key tierOrderKey) string {
		if !key.p95Known {
			return "missing"
		}
		return fmt.Sprintf("bucket-%v", key.p95Bucket)
	}
	for i := range keys {
		if compare(keys[i], keys[i]) != 0 {
			t.Fatalf("irreflexivity violated for %s", name(keys[i]))
		}
		for j := range keys {
			if compare(keys[i], keys[j]) != -compare(keys[j], keys[i]) {
				t.Fatalf("antisymmetry violated: %s vs %s", name(keys[i]), name(keys[j]))
			}
			for k := range keys {
				ab := compare(keys[i], keys[j])
				bc := compare(keys[j], keys[k])
				ac := compare(keys[i], keys[k])
				if ab < 0 && bc < 0 && ac >= 0 {
					t.Fatalf("transitivity violated: %s < %s < %s", name(keys[i]), name(keys[j]), name(keys[k]))
				}
				if ab == 0 && bc == 0 && ac != 0 {
					t.Fatalf("equality transitivity violated: %s == %s == %s", name(keys[i]), name(keys[j]), name(keys[k]))
				}
			}
		}
	}
	if compare(known(1), known(3)) >= 0 || compare(known(3), missing) >= 0 || compare(known(1), missing) >= 0 {
		t.Fatal("known bucket must order before larger bucket and before missing bucket")
	}
	if compare(known(1), known(1)) != 0 || compare(missing, missing) != 0 {
		t.Fatal("equal buckets / both missing must compare equal")
	}
}

// TestMixedP95PresenceOrdersTotally：EWMA 完全平局且 P95 桶存在性混合时，
// 比较器按总序判定——已有桶按索引升序，缺桶排在有桶之后；六种输入排列在
// 两种模式下得到同一顺序，且满足传递性（旧实现 A 胜 B、B 胜 C、C 胜 A 的
// 循环不再出现）。
func TestMixedP95PresenceOrdersTotally(t *testing.T) {
	build := func() []HotQualityCandidatePayload {
		withBucket := func(bucket int, bindingOrder int) func(*HotQualityCandidate) {
			return func(candidate *HotQualityCandidate) {
				candidate.StableBindingOrder = bindingOrder
				crSpeed(1_000, true, floatPtr(float64(bucket)))(candidate)
			}
		}
		missingBucket := func(bindingOrder int) func(*HotQualityCandidate) {
			return func(candidate *HotQualityCandidate) {
				candidate.StableBindingOrder = bindingOrder
				crSpeed(1_000, true, nil)(candidate)
			}
		}
		return []HotQualityCandidatePayload{
			hqCandidate("A", normalTier(), withBucket(3, 0)),
			hqCandidate("B", normalTier(), missingBucket(1)),
			hqCandidate("C", normalTier(), withBucket(1, 2)),
		}
	}
	permutations := [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	for _, mode := range []HotQualityRoutingMode{HotQualityModeCostFirst, HotQualityModeSpeedFirst} {
		for _, order := range permutations {
			source := build()
			permuted := []HotQualityCandidatePayload{source[order[0]], source[order[1]], source[order[2]]}
			decision := crDecide(t, mode, permuted, nil, nil)
			crAssertOrder(t, decision, "C", "A", "B")
		}
	}

	normalized, _, err := normalizeCandidates(build(), baseOf, "scope")
	if err != nil {
		t.Fatalf("normalizeCandidates: %v", err)
	}
	tier := candidatesOfTier(normalized, normalized[0].tierKey)
	if len(tier) != 3 {
		t.Fatalf("tier split across keys: %d/3", len(tier))
	}
	materializeTierOrderKeys(tier, nil, speedQualificationParamsForMode(HotQualityModeCostFirst), 0)
	compare := compareWithinTier[HotQualityCandidatePayload]
	name := func(candidate *indexedCandidate[HotQualityCandidatePayload]) string { return candidate.base.AccountID }
	for i := range tier {
		for j := range tier {
			for k := range tier {
				ab := compare(tier[i], tier[j])
				bc := compare(tier[j], tier[k])
				ac := compare(tier[i], tier[k])
				if ab < 0 && bc < 0 && ac >= 0 {
					t.Fatalf("transitivity violated: %s < %s < %s but not %s < %s",
						name(tier[i]), name(tier[j]), name(tier[k]), name(tier[i]), name(tier[k]))
				}
				if ab == 0 && bc == 0 && ac != 0 {
					t.Fatalf("equality transitivity violated: %s == %s == %s but %s vs %s = %d",
						name(tier[i]), name(tier[j]), name(tier[k]), name(tier[i]), name(tier[k]), ac)
				}
			}
		}
	}
}
