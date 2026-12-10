package accountquality

// 质量评分 / EWMA / 自动探针结果分类 / 系统额度不足规则匹配的表驱动测试。
//
// 多 key 退役（2026-12-10）恢复说明：原 score_quota_test.go 同时覆盖
// quota.go 的 key 级额度恢复复测决策（ExtractQuotaRecoveryHint /
// ResolveQuotaRetestDecision / GenericAPIKeyQuotaCooldownUntil /
// DeterministicOffsetMs / quotaRecoveryDelaySeconds 及其测试
// TestExtractQuotaRecoveryHint、TestResolveQuotaRetestDecision、
// TestQuotaRecoveryCooldownUntilDeterministic、
// TestDeterministicOffsetMatchesJS、TestQuotaRecoveryDelaySecondsFloor）。
// 该域已随 account-api-key-cooldown-retest worker 整体退役（quota.go /
// cooldown.go 整文件删除，见 quota_rules.go 头注），相关测试不恢复。
// 本文件只恢复保留函数（score.go / types.go / quota_rules.go）的测试。

import (
	"testing"
	"time"
)

func ptrI64(v int64) *int64 { return &v }

func TestComputeQualityScore(t *testing.T) {
	base := time.Date(2026, 9, 4, 8, 0, 0, 0, time.UTC)
	cases := []struct {
		name       string
		ewma       *int64
		state      QualityState
		updatedAgo time.Duration
		want       int64
	}{
		{"fresh 无延迟", nil, QualityFresh, 0, UnknownQualityScore},
		{"fresh 延迟", ptrI64(120), QualityFresh, 0, 120},
		{"stale 罚分", ptrI64(120), QualityStale, 0, 120 + StalePenaltyMs},
		{"failed 罚分", ptrI64(120), QualityFailed, 0, 120 + FailurePenaltyMs},
		{"unknown 罚分", ptrI64(120), QualityUnknown, 0, 120 + UnknownStatePenaltyMs},
		{"龄期罚分 5 分钟", ptrI64(0), QualityFresh, 5 * time.Minute, 500},
		{"龄期罚分上限", ptrI64(0), QualityFresh, 200 * time.Minute, AgePenaltyCapMs},
		{"上限叠加 20000（下限 0 仅防理论负值）", ptrI64(0), QualityUnknown, 200 * time.Minute, 20_000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ComputeQualityScore(tc.ewma, nil, tc.state, base.Add(-tc.updatedAgo), base)
			if got != tc.want {
				t.Fatalf("got %d want %d", got, tc.want)
			}
		})
	}
}

func TestNextEwma(t *testing.T) {
	cases := []struct {
		name   string
		prev   *int64
		recent *int64
		want   *int64
	}{
		{"都有值 0.6/0.4", ptrI64(100), ptrI64(200), ptrI64(140)},
		{"prev 缺失", nil, ptrI64(200), ptrI64(200)},
		{"recent 缺失", ptrI64(100), nil, ptrI64(100)},
		{"都缺失", nil, nil, nil},
		{"四舍五入", ptrI64(101), ptrI64(102), ptrI64(101)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NextEwma(tc.prev, tc.recent)
			if tc.want == nil {
				if got != nil {
					t.Fatalf("want nil got %v", *got)
				}
				return
			}
			if got == nil || *got != *tc.want {
				t.Fatalf("want %v got %v", *tc.want, got)
			}
		})
	}
}

func TestAutomaticProbeOutcome(t *testing.T) {
	cases := []struct {
		name     string
		result   ProbeResult
		evidence ProbeEvidence
		want     ProbeOutcome
	}{
		{"成功", ProbeResult{Success: true}, ProbeEvidence{HasRealUpstreamAttempt: true, UpstreamCompleted: true, UpstreamStatus: 200}, OutcomeCompleteSuccess},
		{"framing 完成但语义失败", ProbeResult{Success: false}, ProbeEvidence{HasRealUpstreamAttempt: true, UpstreamCompleted: true, UpstreamStatus: 200}, OutcomeFramingCompleteNeutral},
		{"HTTP 500", ProbeResult{Success: false}, ProbeEvidence{HasRealUpstreamAttempt: true, UpstreamCompleted: true, UpstreamStatus: 500}, OutcomeFramingCompleteNeutral},
		{"传输超时", ProbeResult{}, ProbeEvidence{HasRealUpstreamAttempt: true, TransportFailureKind: TransportFailureTimeout}, OutcomeUpstreamFailure},
		{"连接失败", ProbeResult{}, ProbeEvidence{HasRealUpstreamAttempt: true, TransportFailureKind: TransportFailureConnection}, OutcomeUpstreamFailure},
		{"读中断", ProbeResult{}, ProbeEvidence{HasRealUpstreamAttempt: true, TransportFailureKind: TransportFailureRead}, OutcomeUpstreamFailure},
		{"被取消", ProbeResult{Success: true}, ProbeEvidence{Canceled: true}, OutcomeProbeTaskFailure},
		{"诊断超时耗尽后超时", ProbeResult{}, ProbeEvidence{HasRealUpstreamAttempt: true, TimedOut: true, DiagnosticTimeoutExhausted: true}, OutcomeUpstreamFailure},
		{"超时但未耗尽且有真实尝试", ProbeResult{}, ProbeEvidence{HasRealUpstreamAttempt: true, TimedOut: true}, OutcomeProbeTaskFailure},
		{"无任何上游尝试", ProbeResult{}, ProbeEvidence{}, OutcomeProbeTaskFailure},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AutomaticProbeOutcome(tc.result, tc.evidence); got != tc.want {
				t.Fatalf("got %s want %s", got, tc.want)
			}
		})
	}
}

func TestAutomaticProbeOutcomeAcceptsCompleteSemanticResponseWithReadTailError(t *testing.T) {
	got := AutomaticProbeOutcome(
		ProbeResult{Success: true},
		ProbeEvidence{HasRealUpstreamAttempt: true, TransportFailureKind: TransportFailureRead},
	)
	if got != OutcomeCompleteSuccess {
		t.Fatalf("outcome=%q", got)
	}
}

func TestSystemInsufficientQuotaRuleMatches(t *testing.T) {
	cases := []struct {
		name       string
		statusCode int
		errorCode  string
		text       string
		want       bool
	}{
		{"402 无码", 402, "", "", true},
		{"403 稳定码", 403, "insufficient_quota", "", true},
		{"403 quota 代码", 403, "monthly_quota_reached", "", true},
		{"403 非 quota 码", 403, "forbidden", "", false},
		{"403 文本命中", 403, "", "当前余额不足，请充值", true},
		{"403 英文文本", 403, "", "You have insufficient balance", true},
		{"403 排除标识文本", 403, "", "content policy violation: forbidden", false},
		{"429 稳定额度码命中", 429, "insufficient_quota", "", true},
		{"429 普通频控码排除", 429, "rate_limit_exceeded", "", false},
		{"无任何证据", 403, "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SystemInsufficientQuotaRuleMatches(tc.statusCode, tc.errorCode, "", tc.text)
			if got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}
