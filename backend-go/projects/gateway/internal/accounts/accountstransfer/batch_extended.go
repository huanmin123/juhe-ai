package accountstransfer

// 批量编辑扩展字段（AI账户批量编辑设计 §4.1/§4.2/§6/§7）：protocols /
// testProtocol（仅 chat 域）、两个探活开关、余额查询开关与配置、锁死配置两键。
// 这批字段按单账户 PATCH 同一写链在批量事务内逐账户执行（协议/探测/余额走
// patchBody，锁死走事务内 LockConfig 配置臂），校验、副作用文案与单账户一致；
// accountstransfer 只承载 wire 输入输出，写链经 Deps 端口由门面桥接注入
// （transfer_subdomain_bridge.go）。错误处理规则覆盖（errorHandlingRuleOverrides）
// 是凭据字段，走批量原生凭据写链（batch.go batchCredentialFieldMap），不经本文件。

import (
	"database/sql"
	"strings"
)

// ExtendedAccountUpdate 是同值应用于全部目标账户的扩展字段输入（形状对齐
// 单账户 PatchInput 的对应键；余额配置保留 raw 对象，canonical 化在门面桥接
// 内用与单账户 PATCH body 解析同一入口完成）。
type ExtendedAccountUpdate struct {
	// Protocols / TestProtocol 是支持协议整替换与测试协议（仅 chat 域）。
	Protocols        []string
	ProtocolsPresent bool
	TestProtocol     *string
	// BackgroundProbeEnabled / TemporaryUnavailableContinuousProbeEnabled 是
	// 两个探活开关（翻转副作用由 patch 写链承载）。
	BackgroundProbeEnabled                     *bool
	TemporaryUnavailableContinuousProbeEnabled *bool
	// BalanceQueryEnabled / BalanceQueryConfig 是余额查询开关与配置对象
	// （配置规范化形状同单账户 PATCH）。
	BalanceQueryEnabled       *bool
	BalanceQueryConfig        any
	BalanceQueryConfigPresent bool
	// LockDeathTimeoutSeconds / LockRetryIntervalSeconds 是锁死配置两键
	// （30..3600 / 5..30，白名单已校验范围）；nil = 本批未提交该键。
	LockDeathTimeoutSeconds  *int64
	LockRetryIntervalSeconds *int64
}

// BackgroundProbeAuditDetail 是批量后台自动探测翻转事件的变更明细（形状对齐
// 单账户 account_background_probe_disabled/enabled 审计的 Changes）。
type BackgroundProbeAuditDetail struct {
	Field  string
	Before any
	After  any
}

// BackgroundProbeAudit 是批量扩展写链在事务提交并执行提交后清理后产出的
// 单账户探活翻转审计事件（总开关设计 §10）：批量路由据此逐账户落专用
// operationKey，明细包含状态归一化与运行态清理结果。
type BackgroundProbeAudit struct {
	AccountID            string
	AccountName          string
	OwnerSystemAccountID string
	// Event 是 "disabled" / "enabled"（空串 = 无翻转）。
	Event   string
	Details []BackgroundProbeAuditDetail
}

// ExtendedAccountUpdateResult 是扩展写链的单账户结果：ConfigRevision 是扩展
// 写链全部推进后的最终版本；ChangedFields 是扩展写链产生的变更字段（桥接已
// 过滤凭据影子重封的内部 `credentials` 键）；Token 携带桥接侧提交后动作标记，
// 事务提交后经 FinishExtendedAccountUpdate 统一消费（best-effort）。
// ProbeAudit 在 Finish 消费后由桥接填充（提交后运行态清理结果需要追加到
// 明细），批量主流程提交后收集并交给路由落专用审计事件。
type ExtendedAccountUpdateResult struct {
	ConfigRevision int64
	ChangedFields  []string
	Token          any
	ProbeAudit     *BackgroundProbeAudit
}

// Empty 报告本次扩展输入是否没有任何提交键（空输入跳过端口调用）。
func (input *ExtendedAccountUpdate) Empty() bool {
	return !input.ProtocolsPresent && input.TestProtocol == nil &&
		input.BackgroundProbeEnabled == nil && input.TemporaryUnavailableContinuousProbeEnabled == nil &&
		input.BalanceQueryEnabled == nil && !input.BalanceQueryConfigPresent &&
		input.LockDeathTimeoutSeconds == nil && input.LockRetryIntervalSeconds == nil
}

// buildBatchExtendedUpdate 从批量 updates 抽取扩展字段构建输入；无任何扩展键
// 启用时返回 nil（既有纯原生路径零影响）。值形状已由 ValidateBatchUpdateValue
// 白名单校验，这里只做类型投影。
func buildBatchExtendedUpdate(updates map[string]BatchUpdateField) *ExtendedAccountUpdate {
	input := &ExtendedAccountUpdate{}
	if update, ok := updates["protocols"]; ok && update.Enabled {
		list := []string{}
		if items, ok := update.Value.([]any); ok {
			for _, item := range items {
				list = append(list, textString(item))
			}
		}
		input.Protocols = list
		input.ProtocolsPresent = true
	}
	if update, ok := updates["testProtocol"]; ok && update.Enabled {
		text := strings.TrimSpace(textString(update.Value))
		input.TestProtocol = &text
	}
	if update, ok := updates["backgroundProbeEnabled"]; ok && update.Enabled {
		value := BoolValue(update.Value, false)
		input.BackgroundProbeEnabled = &value
	}
	if update, ok := updates["temporaryUnavailableContinuousProbeEnabled"]; ok && update.Enabled {
		value := BoolValue(update.Value, false)
		input.TemporaryUnavailableContinuousProbeEnabled = &value
	}
	if update, ok := updates["balanceQueryEnabled"]; ok && update.Enabled {
		value := BoolValue(update.Value, false)
		input.BalanceQueryEnabled = &value
	}
	if update, ok := updates["balanceQueryConfig"]; ok && update.Enabled {
		input.BalanceQueryConfig = update.Value
		input.BalanceQueryConfigPresent = true
	}
	if update, ok := updates["lockDeathTimeoutSeconds"]; ok && update.Enabled {
		value := int64(IntValue(update.Value, 0))
		input.LockDeathTimeoutSeconds = &value
	}
	if update, ok := updates["lockRetryIntervalSeconds"]; ok && update.Enabled {
		value := int64(IntValue(update.Value, 0))
		input.LockRetryIntervalSeconds = &value
	}
	if input.Empty() {
		return nil
	}
	return input
}

// batchFamilyBaselineRejection 返回子账户命中父基线扩展字段的第一条提示
// （空串 = 无基线字段或非子账户）。文案与单账户 PATCH
// familyChildBaselineFieldMessage 同源（协议 / 探测开关两类；锁死配置与余额
// 查询配置按单账户 §6.2 属子账户可编辑字段放行，子账户批量目标边界见待办
// T382）。错误处理规则覆盖等凭据策略字段的子账户拒绝在批量原生凭据写链入口
// 执行（batch.go）。
func batchFamilyBaselineRejection(familyID sql.NullString, extended *ExtendedAccountUpdate) string {
	if extended == nil {
		return ""
	}
	if !familyID.Valid || strings.TrimSpace(familyID.String) == "" {
		return ""
	}
	switch {
	case extended.ProtocolsPresent || extended.TestProtocol != nil:
		return "子账户协议配置由父账户统一维护，请编辑父账户"
	case extended.BackgroundProbeEnabled != nil || extended.TemporaryUnavailableContinuousProbeEnabled != nil:
		return "子账户探测开关由父账户统一维护，请编辑父账户"
	}
	return ""
}
