package accounts

// 批量编辑扩展字段桥接（AI账户批量编辑设计 §7）纯单测：错误折算
// convertPatchErrorForBatch 的错误族映射与余额配置 canonical 链（桥接
// applyExtendedAccountUpdate 内与单账户 PATCH body 解析同一入口）。patch/lock
// 写链本身为 PG 集成路径，由门面 PG 测试承载。

import (
	"fmt"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountstransfer"
)

func TestConvertPatchErrorForBatch(t *testing.T) {
	// nil 透传。
	if convertPatchErrorForBatch(nil, "acc-1") != nil {
		t.Fatal("nil 错误应透传为 nil")
	}
	// RevisionConflict → BatchVersionConflictError（409 整批冲突）。
	conflict := convertPatchErrorForBatch(&RevisionConflictError{Message: RevisionConflictMessage}, "acc-2")
	batchConflict, ok := conflict.(*accountstransfer.BatchVersionConflictError)
	if !ok {
		t.Fatalf("版本冲突应折算为批量冲突错误：%T", conflict)
	}
	if batchConflict.AccountID != "acc-2" {
		t.Fatalf("批量冲突错误应携带账户 ID：%+v", batchConflict)
	}
	// 包装的版本冲突同样识别（errors.As 链）。
	wrapped := convertPatchErrorForBatch(fmt.Errorf("外层: %w", &RevisionConflictError{Message: "x"}), "acc-3")
	if _, ok := wrapped.(*accountstransfer.BatchVersionConflictError); !ok {
		t.Fatalf("包装版本冲突应折算：%T", wrapped)
	}
	// ValidationError → accountscore.ValidationError（400），消息保留。
	validation := convertPatchErrorForBatch(&ValidationError{Message: "测试协议必须属于支持协议"}, "acc-4")
	batchValidation, ok := validation.(*accountscore.ValidationError)
	if !ok {
		t.Fatalf("校验错误应折算为 accountscore.ValidationError：%T", validation)
	}
	if batchValidation.Message != "测试协议必须属于支持协议" {
		t.Fatalf("校验消息应保留：%q", batchValidation.Message)
	}
	// 其余错误原样透传（500）。
	original := fmt.Errorf("数据库不可用")
	if convertPatchErrorForBatch(original, "acc-5") != original {
		t.Fatal("其余错误应原样透传")
	}
}

func TestBatchExtendedBalanceConfigCanonicalChain(t *testing.T) {
	// 桥接余额配置链与单账户 PATCH body 解析同一入口：归一 + canonical JSON。
	config, err := NormalizeAccountBalanceConfig(map[string]any{
		"adapter":         "builtin",
		"intervalMinutes": float64(5),
	})
	if err != nil {
		t.Fatalf("合法余额配置应归一成功：%v", err)
	}
	raw, err := canonicalBalanceConfigJSON(config)
	if err != nil || raw == "" {
		t.Fatalf("合法余额配置应产出 canonical JSON：%q %v", raw, err)
	}
	if _, err := NormalizeAccountBalanceConfig("x"); err == nil {
		t.Fatal("非对象余额配置应拒绝")
	}
	if _, err := NormalizeAccountBalanceConfig(map[string]any{"adapter": "bogus"}); err == nil {
		t.Fatal("未知余额查询类型应拒绝")
	}
}

func TestLockConfigUnchanged(t *testing.T) {
	int64Ptr := func(v int64) *int64 { return &v }
	// 无锁死行时生效值 = 默认 300/5：提交同值视为无变更，避免创建空行并推进 generation。
	if !lockConfigUnchanged(nil, int64Ptr(300), int64Ptr(5)) {
		t.Fatal("无锁死行且提交默认值时应判定为无变更")
	}
	if lockConfigUnchanged(nil, int64Ptr(301), int64Ptr(5)) {
		t.Fatal("无锁死行且超时不同应判定为有变更")
	}
	previous := &accountLockRow{enabled: 1, deathTimeout: 600, retryInterval: 10, generation: 3}
	// 只提交部分键时仅比较提交键。
	if !lockConfigUnchanged(previous, int64Ptr(600), nil) {
		t.Fatal("只提交相同超时应判定为无变更")
	}
	if !lockConfigUnchanged(previous, nil, int64Ptr(10)) {
		t.Fatal("只提交相同重试间隔应判定为无变更")
	}
	if !lockConfigUnchanged(previous, int64Ptr(600), int64Ptr(10)) {
		t.Fatal("两键同值应判定为无变更")
	}
	if lockConfigUnchanged(previous, int64Ptr(600), int64Ptr(11)) {
		t.Fatal("重试间隔变化应判定为有变更")
	}
	if lockConfigUnchanged(previous, int64Ptr(601), int64Ptr(10)) {
		t.Fatal("超时变化应判定为有变更")
	}
	// 存量越界值按 setLockTx 同款默认值口径比较。
	invalid := &accountLockRow{deathTimeout: 0, retryInterval: 0}
	if !lockConfigUnchanged(invalid, int64Ptr(300), int64Ptr(5)) {
		t.Fatal("存量越界值应按默认 300/5 比较")
	}
}

func TestBackgroundProbeAuditFromPatchResult(t *testing.T) {
	if backgroundProbeAuditFromPatchResult(nil) != nil {
		t.Fatal("nil PatchResult 不应产出审计事件")
	}
	if backgroundProbeAuditFromPatchResult(&PatchResult{}) != nil {
		t.Fatal("无探活翻转不应产出审计事件")
	}
	patchResult := &PatchResult{
		ID:                   "acc-probe",
		Name:                 "账户探活",
		OwnerSystemAccountID: "sys-owner",
		BackgroundProbeEvent: "disabled",
		BackgroundProbeDetails: []PatchChange{
			{Field: "status", Before: "pending_test", After: "active"},
			{Field: "runtimeCleanup", Before: "待清理", After: "已清理"},
		},
	}
	audit := backgroundProbeAuditFromPatchResult(patchResult)
	if audit == nil {
		t.Fatal("探活翻转应产出审计事件")
	}
	if audit.AccountID != "acc-probe" || audit.AccountName != "账户探活" ||
		audit.OwnerSystemAccountID != "sys-owner" || audit.Event != "disabled" {
		t.Fatalf("审计事件主体不一致：%+v", audit)
	}
	if len(audit.Details) != 2 || audit.Details[0].Field != "status" ||
		audit.Details[1].Field != "runtimeCleanup" || audit.Details[1].After != "已清理" {
		t.Fatalf("审计明细不一致：%+v", audit.Details)
	}
	enabled := &PatchResult{BackgroundProbeEvent: "enabled"}
	if got := backgroundProbeAuditFromPatchResult(enabled); got == nil || got.Event != "enabled" {
		t.Fatalf("开启事件应保留方向：%+v", got)
	}
}
