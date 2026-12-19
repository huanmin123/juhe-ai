package gatewaydispatch

import (
	"errors"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

// Error taxonomy of the dispatch layer, migrated from
// dispatch/upstream-dispatch.ts and dispatch/upstream-attempts.ts.
//
// REFACTOR-0006 阶段 A：上游传输族错误类型（UpstreamRequestTimeoutError /
// UpstreamRequestAbortedError / FirstByteTimeoutSource / GatewayFirstByteTimeoutError /
// GatewayResponsePrecommitDeadlineError / StartedTransportError /
// StartedBodyTransportError / UpstreamBodyReadIncompleteError /
// UpstreamBodyReadMaxLifetimeError / NonStreamUpstreamBodyPipeError /
// UnsupportedUpstreamResponseEncodingError / UnsafeResolvedUpstreamURLError /
// timeoutLikeText / int64CeilDiv）随传输族迁入 gatewayupstream，本包经
// gatewayupstream_bridge.go 的类型 alias/转发保持消费点零改动；
// OpenAI OAuth Codex 适配器错误族迁入 gatewayoauthcodex（经
// gatewayoauthcodex_bridge.go 转发）。
//
// Node tracks "the request reached the upstream" with WeakSets attached to
// error objects. Go errors are values, so the same facts are carried as
// wrapper error types (StartedTransportError / body transport marker) and
// inspected with errors.As — the predicates keep the Node names.

// ErrKeyModelPermitLost 表示已出站的尝试失去前台许可，客户端仍在线。
// 服务端不得重放，也不能把这次内部中止当成下游断开。
var ErrKeyModelPermitLost = errors.New("网关调度许可已失效，请重试")

const KeyModelPermitLostCode = "gateway_key_model_permit_lost"

// PrimaryStartedGatewayTransportError mirrors the secondary WeakSet in
// dispatch/upstream-attempts.ts: a started transport failure that escaped
// performUpstreamRequestAttempt.
type PrimaryStartedGatewayTransportError struct{ Err error }

func (e *PrimaryStartedGatewayTransportError) Error() string { return e.Err.Error() }
func (e *PrimaryStartedGatewayTransportError) Unwrap() error { return e.Err }

// IsPrimaryStartedGatewayTransportError mirrors
// isPrimaryStartedGatewayTransportError.
func IsPrimaryStartedGatewayTransportError(err error) bool {
	var target *PrimaryStartedGatewayTransportError
	return errors.As(err, &target)
}

// IsProvenUpstreamBodyTransportError mirrors isProvenUpstreamBodyTransportError:
// only failures proven to have happened while consuming an already-started
// upstream response body count.
func IsProvenUpstreamBodyTransportError(err error) bool {
	var started *StartedBodyTransportError
	if errors.As(err, &started) {
		return true
	}
	var incomplete *UpstreamBodyReadIncompleteError
	if errors.As(err, &incomplete) {
		return IsProvenUpstreamBodyTransportError(incomplete.Cause)
	}
	var pipe *NonStreamUpstreamBodyPipeError
	if errors.As(err, &pipe) {
		return IsProvenUpstreamBodyTransportError(pipe.OriginalError)
	}
	return false
}

// UpstreamAttemptError mirrors dispatch/upstream-dispatch.ts
// UpstreamAttemptError: the engine exhausted every candidate.
type UpstreamAttemptError struct {
	Message                 string
	LastAttempt             *UpstreamAttempt
	FailedAccountIDs        []string
	RecoverableAccountIDs   []string
	TerminalUpstreamFailure bool
	// AttemptBudgetExhausted 表示请求级真实上游 attempt 安全上限到达
	//（账户内 API Key 故障隔离设计「64 次真实上游 attempt 安全上限」）：
	// 这是整个请求的终态，链面渲染固定 503
	// gateway_request_attempt_limit_exhausted 契约，不切后备分组、不进入
	// 可恢复等待（后备分组同样受同一请求预算约束）。
	AttemptBudgetExhausted bool
}

func (e *UpstreamAttemptError) Error() string { return e.Message }

// AccountLockHoldError 表示当前账号处于锁死窗口（ENGAGED 且未到死亡窗口）：
// 本次请求已以真实失败结束该账号的 attempt，按设计 §3.4 不得切换到同组其他
// 账号或后备分组，交给客户端重试。AccountID 是触发锁死门的账号。
type AccountLockHoldError struct {
	AccountID string
	Message   string
}

func (e *AccountLockHoldError) Error() string { return e.Message }

// FamilyLockHoldError 表示本轮窗口内已无可用的同族候选。AccountID 是首次
// 锁定的账户。若本轮只试了速度优先预占目标，只有可重放失败才允许恢复
// 剩余同族窗口；任何情况下都不得跨族、跨组。
type FamilyLockHoldError struct {
	FamilyID                string
	AccountID               string
	Message                 string
	TerminalUpstreamFailure bool
}

func (e *FamilyLockHoldError) Error() string { return e.Message }

// 2026-11-07 codex-context 退役：原 GatewayClientRetryMessage（codex 桥摘要
// compact 面的 503 client-retry 识别接口实现）随桥删除；AccountLockHoldError
// 本体的锁死语义不变（设计 §3.4）。

// NormalRouteFirstByteCutoverError mirrors
// dispatch/upstream-dispatch.ts NormalRouteFirstByteCutoverError.
type NormalRouteFirstByteCutoverError struct {
	AccountID          string
	AccountName        string
	Deadline           gatewayrouting.NormalRouteAttemptFirstByteDeadline
	Message            string
	CutoverReservation any
}

func (e *NormalRouteFirstByteCutoverError) Error() string { return e.Message }

// Code mirrors the readonly code property.
func (e *NormalRouteFirstByteCutoverError) Code() string { return "normal_route_first_byte_timeout" }

// GatewayRequestWallBudgetExhaustedError mirrors
// dispatch/upstream-dispatch.ts GatewayRequestWallBudgetExhaustedError.
type GatewayRequestWallBudgetExhaustedError struct {
	WallRemainingMs            int64
	MinimumMeaningfulAttemptMs int64
	BudgetKind                 string // 'wall' | 'coordination'
}

func (e *GatewayRequestWallBudgetExhaustedError) Error() string {
	if e.BudgetKind == WallBudgetKindCoordination {
		return "网关请求协调等待预算已耗尽，需要交接客户端重试"
	}
	return "网关请求墙钟预算已进入最终响应预留区"
}

// Code mirrors the readonly code property.
func (e *GatewayRequestWallBudgetExhaustedError) Code() string {
	if e.BudgetKind == WallBudgetKindCoordination {
		return "gateway_request_coordination_budget_exhausted"
	}
	return "gateway_request_wall_budget_exhausted"
}

// Wall budget kinds.
const (
	WallBudgetKindWall         = "wall"
	WallBudgetKindCoordination = "coordination"
)
