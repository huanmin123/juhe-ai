package modelcheckprobe

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"time"
)

// DefaultRetryAttempts is the total number of transport attempts, including
// the first request.
const DefaultRetryAttempts = 3

const (
	retryWaitMin = 1 * time.Second
	retryWaitMax = 5 * time.Second
)

// RetryOptions carries the shared phase policy and the bounded retry
// parameters. Production callers must set Policy. A zero-value RetryOptions
// remains a single legacy attempt for direct unit tests; any other partial
// configuration without a policy is rejected instead of silently falling back
// to the old 30s timeout.
type RetryOptions struct {
	Policy      TimeoutPolicy
	MaxAttempts int
	Delay       func(context.Context) error
	Now         func() time.Time
}

// ExecuteWithRetry retries transport and non-200 responses while every
// attempt shares one absolute TimeoutBudget. HTTP 200 with a complete body is
// definitive even when its content fails a quality assertion.
func ExecuteWithRetry(ctx context.Context, request Request, options Options, retry RetryOptions) (Result, error) {
	if err := retry.Policy.Validate(); err != nil {
		if retry.MaxAttempts == 0 && retry.Delay == nil && retry.Now == nil {
			return Execute(ctx, request, options)
		}
		return Result{}, fmt.Errorf("J3b timeout policy is invalid: %w", err)
	}
	maxAttempts := retry.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = DefaultRetryAttempts
	}
	if maxAttempts > DefaultRetryAttempts {
		return Result{}, fmt.Errorf("J3b retry attempts must not exceed %d", DefaultRetryAttempts)
	}
	now := retry.Now
	if now == nil {
		now = time.Now
	}
	budget, err := NewTimeoutBudget(retry.Policy, now())
	if err != nil {
		return Result{}, err
	}
	attempts := make([]Result, 0, maxAttempts)
	waits := make([]time.Duration, 0, maxAttempts-1)
	for index := 0; index < maxAttempts; index++ {
		if index > 0 {
			if retry.Delay != nil {
				waitStarted := now()
				if err := retry.Delay(ctx); err != nil {
					return attachRetry(attempts, waits, now, maxAttempts), err
				}
				waits = append(waits, now().Sub(waitStarted))
				if retryRemaining(budget, options.Stream, now()) <= 0 {
					result := attachRetry(attempts, waits, now, maxAttempts)
					result.Terminal = true
					return result, nil
				}
			} else {
				wait := randomRetryWait()
				if retryRemaining(budget, options.Stream, now()) <= wait {
					result := attachRetry(attempts, waits, now, maxAttempts)
					result.Terminal = true
					return result, nil
				}
				timer := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					timer.Stop()
					return attachRetry(attempts, waits, now, maxAttempts), ctx.Err()
				case <-timer.C:
				}
				waits = append(waits, wait)
			}
		}
		attemptOptions := options
		attemptOptions.Budget = budget
		// Policy mode ignores Timeout; clearing it keeps the old per-attempt
		// ladder from leaking into the new state machine.
		attemptOptions.Timeout = 0
		attemptStarted := now()
		result, executeErr := Execute(ctx, request, attemptOptions)
		if executeErr != nil {
			return attachRetry(attempts, waits, now, maxAttempts), executeErr
		}
		result.AttemptDetails = []AttemptDetail{{
			StartedAt:          attemptStarted,
			Duration:           result.Duration,
			HTTPStatus:         result.HTTPStatus,
			Error:              result.ErrorMessage,
			TimeoutPhase:       result.TimeoutPhase,
			SemanticResultSeen: result.SemanticResultSeen,
		}}
		attempts = append(attempts, result)
		// HTTP 200 with a complete body is definitive quality evidence even when
		// the body carries a provider error envelope. Incomplete 200 is a
		// transport failure and remains retryable before the first semantic
		// result.
		if result.Success || (result.HTTPStatus == http.StatusOK && !result.Incomplete) || result.Terminal {
			return attachRetry(attempts, waits, now, maxAttempts), nil
		}
		if index == maxAttempts-1 {
			result.Terminal = true
			attempts[len(attempts)-1] = result
			return attachRetry(attempts, waits, now, maxAttempts), nil
		}
	}
	return attachRetry(attempts, waits, now, maxAttempts), nil
}

func retryRemaining(budget *TimeoutBudget, stream bool, now time.Time) time.Duration {
	if budget == nil {
		return 0
	}
	if !stream {
		return budget.RemainingNonStream(now)
	}
	if budget.FirstByteSeen() {
		return budget.RemainingFirstSemantic(now)
	}
	return budget.RemainingFirstResponse(now)
}

func randomRetryWait() time.Duration {
	span := int(retryWaitMax-retryWaitMin) / int(time.Millisecond)
	return retryWaitMin + time.Duration(rand.IntN(span+1))*time.Millisecond
}

// isTerminalProbeFailure reports whether a failed probe has exhausted its
// retry boundary and therefore must stop the containing probe family. The
// Terminal flag is authoritative; the attempt-count fallback keeps the
// existing single-attempt and legacy paths working.
func isTerminalProbeFailure(result Result) bool {
	if result.Terminal {
		return true
	}
	if result.Success {
		return false
	}
	// BUG-0292：Incomplete 200 是传输面请求失败，按设计 §1.2/§5.7 请求失败
	// 口径参与终态判定——尝试边界耗尽时为家族终态；完整 200 的语义失败仍是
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

func attachRetry(attempts []Result, waits []time.Duration, now func() time.Time, maxAttempts int) Result {
	if len(attempts) == 0 {
		return Result{}
	}
	result := attempts[len(attempts)-1]
	started := time.Time{}
	if len(attempts[0].AttemptDetails) > 0 {
		started = attempts[0].AttemptDetails[0].StartedAt
	}
	if !started.IsZero() {
		result.Duration = now().Sub(started)
	}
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
