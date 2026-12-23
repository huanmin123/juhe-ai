package modelcheckowner

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 2026-12-18 单档契约（设计 §4.6，AC-07）：超时一律不处罚。
// timeout_penalty_enabled 配置列、timeoutPenaltyEnabled 配置字段与
// TimeoutCoreUnavailableException 处罚资格输入已全部退役：
//   - QualityPolicyView/QualityPolicyPatch/QualityScheduleInput/
//     QualitySchedulePatch/QualityScheduleView 不再有开关字段（结构体形状
//     编译期锁定，视图恒不含超时处罚键）；
//   - HTTP 严格解码下携带 timeoutPenaltyEnabled 的请求体一律 400
//     「请求体无效」（decodeOwnerJSON DisallowUnknownFields）；
//   - enforcement 输入门无任何超时例外、unavailable 不处罚（见
//     TestBusinessEnforcementApplierTimeoutNeverExemptsInputGate）；
//   - 探针层 summary 无 TimeoutCoreUnavailableException 异常类型（W1 契约）。
func TestBusinessQualityTimeoutPenaltyRetired(t *testing.T) {
	// 策略 patch：携带已删的 timeoutPenaltyEnabled 一律「请求体无效」。
	policyReq := httptest.NewRequest(http.MethodPatch, "/model-check/quality/policy", strings.NewReader(`{"timeoutPenaltyEnabled":true}`))
	var policyPatch QualityPolicyPatch
	if err := decodeOwnerJSON(policyReq, 1<<20, &policyPatch); err == nil || err.Error() != "请求体无效" {
		t.Fatalf("retired timeoutPenaltyEnabled on policy patch must be rejected: %v", err)
	}
	// 计划创建：携带已删字段同样拒绝。2026-12-22 两档间隔契约后 intervalMinutes
	// 也已退役，请求体改用三个新必填字段，保证本用例只因 timeoutPenaltyEnabled
	// 被拒（单因覆盖见 TestW52RetiredIntervalMinutesRejectedByStrictDecode）。
	createReq := httptest.NewRequest(http.MethodPost, "/model-check/quality/schedules", strings.NewReader(`{"accountId":"acct","model":"gpt-5.6-sol","activeIntervalMinutes":10,"idleIntervalMinutes":60,"penaltyFailureThreshold":2,"penaltyThreshold":70,"penaltyAction":"fallback","recoveryIntervalMinutes":10,"timeoutPenaltyEnabled":true}`))
	var scheduleInput QualityScheduleInput
	if err := decodeOwnerJSON(createReq, 1<<20, &scheduleInput); err == nil || err.Error() != "请求体无效" {
		t.Fatalf("retired timeoutPenaltyEnabled on schedule create must be rejected: %v", err)
	}
	// 计划 patch：同语义。
	schedulePatchReq := httptest.NewRequest(http.MethodPatch, "/model-check/quality/schedules/s1", strings.NewReader(`{"expectedRevision":1,"timeoutPenaltyEnabled":false}`))
	var schedulePatch QualitySchedulePatch
	if err := decodeOwnerJSON(schedulePatchReq, 1<<20, &schedulePatch); err == nil || err.Error() != "请求体无效" {
		t.Fatalf("retired timeoutPenaltyEnabled on schedule patch must be rejected: %v", err)
	}
	// 合法请求体（不含已删字段）仍可正常解码，未误伤正常配置路径。
	legalReq := httptest.NewRequest(http.MethodPatch, "/model-check/quality/policy", strings.NewReader(`{"expectedRevision":1,"penaltyThreshold":80}`))
	var legalPatch QualityPolicyPatch
	if err := decodeOwnerJSON(legalReq, 1<<20, &legalPatch); err != nil {
		t.Fatalf("legal policy patch must still decode: %v", err)
	}
	if legalPatch.ExpectedRevision != 1 || legalPatch.PenaltyThreshold == nil || *legalPatch.PenaltyThreshold != 80 {
		t.Fatalf("legal patch decoded=%+v", legalPatch)
	}
}
