package accounthealth

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
)

// ExecuteInputProbe runs exactly one request against the immutable input. The
// caller owns scheduling and outcome persistence; this function never calls a
// service or mutates a business database.
//
// 账户多 key 退役（2026-12-10）：原 Key 池轮询执行核（api_key_pool_missing
// 池守卫、account_health_key_cursors 轮询游标、逐 Key 超时阶梯环回与
// WinnerIndex/WinnerKeyFingerprint 记账）随 api_keys 凭据池整体退役；J1 探测
// 按账户唯一 api_key（input.Credential）执行，仅「真实上游尝试后超时」晋级
// 的超时阶梯保留。LoadKeyCursor/SaveKeyCursor 与 OwnerLease 签名随之不再被
// 本执行核消费（owner lease 仍由 scheduler 侧调度围栏使用）。
func ExecuteInputProbe(ctx context.Context, store *Store, lease OwnerLease, input exactkeyprobe.Input, request ProbeRequest, options exactkeyprobe.ProbeOptions) (Outcome, error) {
	// 签名占位（有意保留）：store/lease 随多 key 池执行核退役不再被本执行核
	// 消费（见上方函数注释），保留参数维持调用方签名兼容。
	_ = store
	_ = lease
	if strings.TrimSpace(request.RequestID) == "" || request.AccountID != input.AccountID || request.InputVersion != input.InputVersion || request.ConfigRevision != input.ConfigRevision || request.DispatchRevision != input.DispatchRevision {
		return newOutcome(input, request, exactkeyprobe.ProbeResult{Outcome: exactkeyprobe.OutcomeTaskFailed, ErrorCode: "request_fence_invalid", ErrorMessage: "请求与 input fence 不匹配"}, now(options)), nil
	}
	if !request.Deadline.IsZero() && !request.Deadline.After(now(options)) {
		return newOutcome(input, request, exactkeyprobe.ProbeResult{Outcome: exactkeyprobe.OutcomeTaskFailed, ErrorCode: "request_deadline_elapsed", ErrorMessage: "探活请求已过期"}, now(options)), nil
	}
	if strings.TrimSpace(input.Credential.Ciphertext) == "" {
		return newOutcome(input, request, exactkeyprobe.ProbeResult{Outcome: exactkeyprobe.OutcomeTaskFailed, ErrorCode: "account_credential_missing", ErrorMessage: "账户凭据缺失"}, now(options)), nil
	}
	var last exactkeyprobe.ProbeResult
	for _, timeout := range probeTimeoutLadder(options.Timeout) {
		attemptOptions := options
		attemptOptions.Timeout = timeout
		result := exactkeyprobe.ProbeOpenAI(ctx, input, input.Credential, attemptOptions)
		if result.Outcome == exactkeyprobe.OutcomeSuccess {
			return newOutcome(input, request, result, now(options)), nil
		}
		last = result
		if result.ErrorCode != "upstream_timeout" {
			break
		}
	}
	return newOutcome(input, request, last, now(options)), nil
}

func probeTimeoutLadder(configured time.Duration) []time.Duration {
	// 2026-10-07 与 accountprobe.DiagnosticRetryTimeouts 同源上调（原
	// 10s/20s/30s）；configured 低于档位时按预算截断阶梯。
	const (
		first  = 20 * time.Second
		second = 30 * time.Second
		third  = 40 * time.Second
	)
	if configured <= 0 || configured >= third {
		return []time.Duration{first, second, third}
	}
	if configured <= first {
		return []time.Duration{configured}
	}
	if configured <= second {
		return []time.Duration{first, configured}
	}
	return []time.Duration{first, second, configured}
}

func newOutcome(input exactkeyprobe.Input, request ProbeRequest, result exactkeyprobe.ProbeResult, observedAt time.Time) Outcome {
	return Outcome{
		OutcomeID:        newOutcomeID(),
		RequestID:        request.RequestID,
		AccountID:        input.AccountID,
		Outcome:          result.Outcome,
		ObservedAt:       observedAt.UTC(),
		InputVersion:     input.InputVersion,
		ConfigRevision:   input.ConfigRevision,
		DispatchRevision: input.DispatchRevision,
		StatusCode:       result.StatusCode,
		ErrorCode:        result.ErrorCode,
		ErrorMessage:     result.ErrorMessage,
		SourceFence:      request.SourceFence,
		KeyModelFence:    request.KeyModelFence,
	}
}

func now(options exactkeyprobe.ProbeOptions) time.Time {
	if options.Now != nil {
		return options.Now().UTC()
	}
	return time.Now().UTC()
}

func newOutcomeID() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return fmt.Sprintf("outcome-fallback-%d", time.Now().UnixNano())
	}
	return fmt.Sprintf("outcome-%x", value[:])
}
