package modelcheckprobe

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// DefaultRetryAttempts is the total number of transport attempts, including
// the first request. Keep this aligned with the Node J3b oracle.
const DefaultRetryAttempts = 3

// retryAttemptWait 是相邻两次尝试之间的固定等待（Node 1–3 秒随机等待的
// 确定性中点）。探针阶梯（defaultRetryDelay）与题库阶梯（QuizRetryOptions）
// 共用同一常量，保证 QuizWorstCaseDuration 的总时间推导与实际等待同源。
const retryAttemptWait = 2 * time.Second

type RetryOptions struct {
	AttemptTimeouts []time.Duration
	Delay           func(context.Context) error
	Now             func() time.Time
}

// DefaultRetryOptions is the bounded production policy used by Gateway.
func DefaultRetryOptions() RetryOptions {
	return RetryOptionsForProfile("full")
}

func RetryOptionsForProfile(profile string) RetryOptions {
	// Node's diagnostic oracle uses one shared per-attempt schedule for quick
	// and full profiles. Keep the schedule explicit so a slow reasoning turn
	// gets the same bounded retry budget on both paths. Node 时代为
	// 10s/20s/30s；2026-10-07 与账户诊断阶梯一起统一上调（probe.go
	// DiagnosticRetryTimeouts 同源裁决）。
	_ = profile
	timeouts := []time.Duration{20 * time.Second, 30 * time.Second, 40 * time.Second}
	return RetryOptions{AttemptTimeouts: timeouts}
}

// QuizRetryOptions 是题库两跳（作答 + 裁判，每跳 quizMaxOutputTokens 完整
// 生成）专用的每尝试阶梯，按总时间口径独立于通用探针阶梯（2026-12-07 用户
// 裁决：通用 20/30/40 不动，题库族例外）。题库跳按 1024 token 完整生成计
// 总时间（非首字时间），同题不同模型实测耗时差几十倍、可达几百秒；
// 90/180/300 分别覆盖 ≥11 / ≥5.7 / ≥3.4 token/s，300 秒上限（5 分钟）仍
// 生成不完即判请求失败——真慢到不可用，超时罚则按既有口径。四条触发链
// （manual / schedule_now / scheduled 计划 / quality_recovery 恢复）与题库
// 测试链全装配（2026-12-07 第二次裁决）；计划/恢复链执行预算=
// ScheduleRunBudget(LeaseForQuestions(题量))，租约与预算同源推导，题库
// 最坏时长装得下。
func QuizRetryOptions() RetryOptions {
	return RetryOptions{AttemptTimeouts: []time.Duration{90 * time.Second, 180 * time.Second, 300 * time.Second}}
}

// QuizWorstCaseDuration 推导 n 题题库按题库阶梯的最坏总时间（总时间口径）：
// 每题两跳，每跳最坏 = 阶梯和 + retryAttemptWait×(尝试次数-1)，与
// QuizRetryOptions 和 defaultRetryDelay 同源常量推导，防止注释与实现漂移。
// 题库题量写入时校验 ≤3；供 run-now 预算推导（business_scheduler）使用。
// questions<=0 返回 0（无题库不产生预算加项）。
func QuizWorstCaseDuration(questions int) time.Duration {
	if questions <= 0 {
		return 0
	}
	timeouts := QuizRetryOptions().AttemptTimeouts
	sum := time.Duration(0)
	for _, timeout := range timeouts {
		sum += timeout
	}
	sum += retryAttemptWait * time.Duration(len(timeouts)-1)
	return time.Duration(questions) * 2 * sum
}

// ExecuteWithRetry retries transport and non-200 responses. A 200 response
// is definitive even when its content fails a quality assertion.
func ExecuteWithRetry(ctx context.Context, request Request, options Options, retry RetryOptions) (Result, error) {
	if len(retry.AttemptTimeouts) == 0 && retry.Delay == nil && retry.Now == nil {
		return Execute(ctx, request, options)
	}
	timeouts := retry.AttemptTimeouts
	if len(timeouts) == 0 {
		// A zero RetryOptions is the suite's ordinary direct-probe mode. Keep
		// it single-attempt and deterministic; production retry policy must be
		// supplied explicitly by the owner instead of silently adding 60s of
		// backoff to every diagnostic run.
		attemptTimeout := options.Timeout
		if attemptTimeout <= 0 {
			attemptTimeout = DefaultTimeout
		}
		timeouts = []time.Duration{attemptTimeout}
	}
	now := retry.Now
	if now == nil {
		now = time.Now
	}
	started := now()
	attempts := make([]Result, 0, len(timeouts))
	waits := make([]time.Duration, 0, len(timeouts)-1)
	for index, timeout := range timeouts {
		if timeout <= 0 {
			return Result{}, errors.New("J3b retry timeout must be positive")
		}
		if index > 0 {
			delay := retry.Delay
			var err error
			if delay != nil {
				waitStarted := now()
				err = delay(ctx)
				waits = append(waits, now().Sub(waitStarted))
			} else {
				waitStarted := now()
				err = defaultRetryDelay(ctx, index)
				waits = append(waits, now().Sub(waitStarted))
			}
			if err != nil {
				return attachRetry(attempts, waits, started, now, len(timeouts)), err
			}
		}
		attemptOptions := options
		attemptOptions.Timeout = timeout
		attemptStarted := now()
		result, err := Execute(ctx, request, attemptOptions)
		if err != nil {
			return attachRetry(attempts, waits, started, now, len(timeouts)), err
		}
		result.AttemptDetails = []AttemptDetail{{StartedAt: attemptStarted, Duration: result.Duration, HTTPStatus: result.HTTPStatus, Error: result.ErrorMessage}}
		attempts = append(attempts, result)
		// HTTP 200 is definitive quality evidence even when the body carries a
		// provider error envelope (for example model_not_found). Node does not
		// retry such responses; only transport/non-200 failures consume retries.
		// BUG-0292：200 定论仅指完整读取的响应体；Incomplete 200 是传输面
		// 请求失败，消耗阶梯晋级下一级更大预算，末轮照常返回。
		if result.Success || (result.HTTPStatus == http.StatusOK && !result.Incomplete) || index == len(timeouts)-1 {
			return attachRetry(attempts, waits, started, now, len(timeouts)), nil
		}
	}
	return attachRetry(attempts, waits, started, now, len(timeouts)), nil
}

// isTerminalProbeFailure reports whether a failed probe has exhausted the
// retry boundary and therefore must stop the containing probe family. A
// zero-valued RetryOptions intentionally means one direct attempt, so a
// non-200 result in that mode is terminal as well.
func isTerminalProbeFailure(result Result) bool {
	if result.Success {
		return false
	}
	// BUG-0292：Incomplete 200 是传输面请求失败，按设计 §1.2/§5.7 请求失败
	// 口径参与终态判定——阶梯耗尽时为家族终态；完整 200 的语义失败仍是
	// 质量定论，不终止家族。
	if result.HTTPStatus == http.StatusOK && !result.Incomplete {
		return false
	}
	if result.RetryMaxAttempts <= 0 {
		return true
	}
	attemptCount := result.RetryAttemptCount + 1
	if len(result.AttemptStatusCodes) > attemptCount {
		attemptCount = len(result.AttemptStatusCodes)
	}
	return attemptCount >= result.RetryMaxAttempts
}

func attachRetry(attempts []Result, waits []time.Duration, started time.Time, now func() time.Time, maxAttempts int) Result {
	if len(attempts) == 0 {
		return Result{}
	}
	result := attempts[len(attempts)-1]
	result.Duration = now().Sub(started)
	statuses := make([]int, 0, len(attempts))
	details := make([]AttemptDetail, 0, len(attempts))
	for _, attempt := range attempts {
		statuses = append(statuses, attempt.HTTPStatus)
		details = append(details, attempt.AttemptDetails...)
	}
	result.RetryAttemptCount = len(attempts) - 1
	result.RetryMaxAttempts = maxAttempts
	result.AttemptStatusCodes = statuses
	result.RetryWaitDurations = append([]time.Duration(nil), waits...)
	result.AttemptDetails = details
	return result
}

func defaultRetryDelay(ctx context.Context, attempt int) error {
	// Node waits a bounded random 1-3 seconds between diagnostic attempts.
	// A deterministic 2-second midpoint keeps Go tests reproducible while
	// preserving the same retry envelope and avoiding the old 5/15/30/60s
	// backoff that could outlive the claim lease. 确定性中点语义不变；
	// 常量与题库阶梯共享（retryAttemptWait）。
	_ = attempt
	delay := retryAttemptWait
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
