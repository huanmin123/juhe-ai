// Package gatewaydispatch owns one Go-side upstream attempt. It is transport
// focused: routing, credential lookup, account policy and response framing are
// injected interfaces, so this package never calls Node or another process.
package gatewaydispatch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	keymodelruntime "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/key_model_runtime"
	sharedupstreamhttp "github.com/huanminabc/juhe-ai/backend-go-platform/upstreamhttp"
)

var (
	ErrClientRequired = errors.New("gateway dispatch HTTP client is required")
	// ErrAttemptBusy means the key-model foreground capacity is full for this
	// CapabilityKey. It is retryable once an in-flight attempt settles and is
	// deliberately distinct from ErrAttemptBlocked (runtime state fence), so a
	// leaked permit cannot be misreported as an account circuit block.
	ErrAttemptBusy           = errors.New("gateway dispatch key-model admission busy")
	ErrAttemptBlocked        = errors.New("gateway dispatch key-model admission blocked")
	ErrAccountCircuitBlocked = errors.New("gateway dispatch account circuit admission blocked")
	ErrAttemptSettled        = errors.New("gateway dispatch attempt already settled")
)

type Client interface {
	Do(*http.Request) (*http.Response, error)
}

type KeyModelGate interface {
	AdmitForeground(context.Context, keymodelruntime.Capability, string) (keymodelruntime.ForegroundDecision, keymodelruntime.ForegroundPermit, uint64, error)
	ReleaseForeground(context.Context, keymodelruntime.ForegroundPermit) (bool, error)
	RenewForeground(context.Context, keymodelruntime.ForegroundPermit) (keymodelruntime.ForegroundPermit, bool, error)
	RecordFailureIntent(context.Context, keymodelruntime.FailureIntent) (keymodelruntime.MutationStatus, keymodelruntime.State, error)
}

// AccountCircuitGate is the in-process account/protocol-model circuit owner.
// Implementations may use the Redis runtime directly; this package deliberately
// does not know about storage, routing, credentials, or Node bridges.
type AccountCircuitGate interface {
	Prepare(context.Context, AccountCircuitInput) (AccountCircuitDecision, AccountCircuitAttempt, error)
}

type AccountCircuitInput struct {
	AccountID                 string
	RequestLane               string
	Model                     string
	DispatchRevision          int64
	ConfirmationLeaseDuration time.Duration
	ConfirmationEligible      bool
	FailureEvidenceKey        string
	// Diagnostic marks a model-check probe request（BUG-0262）。诊断请求的
	// 传输失败按中性结算（ReportUnknown），不得把被测账户推入 SUSPECT——
	// 模型检测契约（docs/functions/模型检测设计.md §230）明确探针失败不处罚
	// 被测账户；真熔断证据应来自生产流量。否则探针第一次超时会触发熔断，
	// 挡死自己的 10/20/30s 重试预算（§1.2），慢上游检测恒 unavailable。
	Diagnostic bool
}

type AccountCircuitDecision string

const (
	AccountCircuitDispatchable AccountCircuitDecision = "dispatchable"
	AccountCircuitBlocked      AccountCircuitDecision = "blocked"
)

// AccountCircuitAttempt owns exactly one prepared circuit attempt. The first
// terminal report wins; implementations must fence late reports by generation,
// revision, and lease identity.
type AccountCircuitAttempt interface {
	ReportFramingComplete(context.Context) error
	ReportTransportFailure(context.Context, error) error
	ReportUnknown(context.Context) error
}

type Request struct {
	HTTP *http.Request
	// Client optionally overrides Dispatcher.Client for this single attempt.
	// The resolved model-check target supplies this when it has a scoped proxy.
	Client         Client
	Capability     keymodelruntime.Capability
	AttemptID      string
	AccountCircuit *AccountCircuitInput
}

type Result struct {
	Response *http.Response
	Permit   keymodelruntime.ForegroundPermit
	Attempt  *Attempt
}

type Attempt struct {
	gate           KeyModelGate
	permit         keymodelruntime.ForegroundPermit
	cap            keymodelruntime.Capability
	attemptID      string
	circuit        AccountCircuitAttempt
	settled        bool
	circuitSettled bool
}

func (a *Attempt) Permit() keymodelruntime.ForegroundPermit { return a.permit }

// Renew is intentionally explicit so callers can tie it to a request context
// and stop renewing immediately when the upstream attempt ends.
func (a *Attempt) Renew(ctx context.Context) (bool, error) {
	if a == nil || a.gate == nil || a.settled {
		return false, ErrAttemptSettled
	}
	permit, ok, err := a.gate.RenewForeground(ctx, a.permit)
	if err != nil || !ok {
		return ok, err
	}
	a.permit = permit
	return true, nil
}

func (a *Attempt) Release(ctx context.Context) error {
	if a == nil || a.gate == nil {
		return nil
	}
	if a.settled {
		return nil
	}
	a.settled = true
	_, err := a.gate.ReleaseForeground(ctx, a.permit)
	return err
}

func (a *Attempt) ReportFramingComplete(ctx context.Context) error {
	if a == nil || a.circuit == nil || a.circuitSettled {
		return nil
	}
	a.circuitSettled = true
	return a.circuit.ReportFramingComplete(ctx)
}

// CompleteSuccess records a complete upstream frame and releases the
// foreground key-model permit. Both operations are attempted even when one
// fails so a transient circuit-store error cannot strand the permit.
func (a *Attempt) CompleteSuccess(ctx context.Context) error {
	if a == nil {
		return nil
	}
	var errs []error
	if err := a.ReportFramingComplete(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := a.Release(ctx); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (a *Attempt) ReportTransportFailure(ctx context.Context, cause error) error {
	if a == nil || a.circuit == nil || a.circuitSettled {
		return nil
	}
	a.circuitSettled = true
	return a.circuit.ReportTransportFailure(ctx, cause)
}

func (a *Attempt) ReportUnknown(ctx context.Context) error {
	if a == nil || a.circuit == nil || a.circuitSettled {
		return nil
	}
	a.circuitSettled = true
	return a.circuit.ReportUnknown(ctx)
}

func (a *Attempt) Unknown(ctx context.Context, now time.Time, requestID string) error {
	if a == nil || a.gate == nil {
		return nil
	}
	if a.settled {
		return ErrAttemptSettled
	}
	// RecordFailureIntent releases the foreground permit atomically on the
	// happy path. Do not mark the attempt settled before that write succeeds:
	// if the intent write fails, the permit is still ours and must be released
	// explicitly, otherwise a transient Redis error strands it until lease
	// expiry (BUG-0380).
	_, _, err := a.gate.RecordFailureIntent(ctx, keymodelruntime.FailureIntent{
		IntentID: requestID, RequestID: requestID, AttemptID: a.attemptID,
		Capability: a.cap, ObservedAt: now, Permit: &a.permit,
	})
	if err != nil {
		if releaseErr := a.Release(ctx); releaseErr != nil {
			return errors.Join(err, fmt.Errorf("release key-model foreground after failure intent: %w", releaseErr))
		}
		return err
	}
	a.settled = true
	return nil
}

type Dispatcher struct {
	Client   Client
	KeyModel KeyModelGate
	Circuit  AccountCircuitGate
	// DialGuard is the optional upstream URL-security guard (T164/D-192). When
	// set, every attempt validates its target before any key-model/circuit
	// admission, so a private/reserved target is refused as a configuration
	// error instead of being recorded as an account transport failure. Direct
	// clients built over the same guard also pin the validated address at dial
	// time; the send-time check is what covers proxy-backed clients whose
	// transport dials the proxy, not the target.
	DialGuard *sharedupstreamhttp.DialGuard
}

func (d Dispatcher) Dispatch(ctx context.Context, input Request) (result Result, err error) {
	client := input.Client
	if client == nil {
		client = d.Client
	}
	if client == nil {
		return Result{}, ErrClientRequired
	}
	if input.HTTP == nil || input.HTTP.Context() == nil {
		return Result{}, errors.New("gateway dispatch request is required")
	}
	if strings.TrimSpace(input.AttemptID) == "" {
		return Result{}, errors.New("gateway dispatch attempt id is required")
	}
	if d.KeyModel == nil {
		return Result{}, errors.New("gateway dispatch key-model gate is required")
	}
	if err := d.validateTarget(ctx, input.HTTP); err != nil {
		return Result{}, err
	}
	var circuitAttempt AccountCircuitAttempt
	if d.Circuit != nil {
		if input.AccountCircuit == nil {
			return Result{}, errors.New("gateway dispatch account circuit input is required")
		}
		decision, prepared, err := d.Circuit.Prepare(ctx, *input.AccountCircuit)
		if err != nil {
			return Result{}, fmt.Errorf("prepare account circuit attempt: %w", err)
		}
		if decision != AccountCircuitDispatchable {
			return Result{}, ErrAccountCircuitBlocked
		}
		if prepared == nil {
			return Result{}, errors.New("account circuit dispatchable decision has no attempt")
		}
		circuitAttempt = prepared
	}
	decision, permit, _, err := d.KeyModel.AdmitForeground(ctx, input.Capability, input.AttemptID)
	if err != nil {
		if circuitAttempt != nil {
			_ = circuitAttempt.ReportUnknown(context.WithoutCancel(ctx))
		}
		return Result{}, fmt.Errorf("admit key-model foreground: %w", err)
	}
	if decision == keymodelruntime.ForegroundBusy {
		if circuitAttempt != nil {
			_ = circuitAttempt.ReportUnknown(context.WithoutCancel(ctx))
		}
		return Result{}, ErrAttemptBusy
	}
	if decision != keymodelruntime.ForegroundAdmitted {
		if circuitAttempt != nil {
			_ = circuitAttempt.ReportUnknown(context.WithoutCancel(ctx))
		}
		return Result{}, ErrAttemptBlocked
	}
	attempt := &Attempt{gate: d.KeyModel, permit: permit, cap: input.Capability, attemptID: input.AttemptID, circuit: circuitAttempt}
	diagnostic := input.AccountCircuit != nil && input.AccountCircuit.Diagnostic
	var transportErr error
	upstreamAttempted := false
	// Every post-admission error exit settles both the circuit attempt and the
	// foreground permit at exactly one place. The success path transfers both
	// to the caller through Result and never runs this defer. This is the
	// ownership boundary that prevents a timed-out probe from leaking a
	// ForegroundLimit slot and blocking its own retries (BUG-0380).
	defer func() {
		if err == nil {
			return
		}
		settleCtx := context.WithoutCancel(ctx)
		var settleErrs []error
		if !attempt.circuitSettled {
			var circuitErr error
			if transportErr != nil && !diagnostic {
				circuitErr = attempt.ReportTransportFailure(settleCtx, transportErr)
			} else {
				// A diagnostic probe never pushes the tested account toward
				// SUSPECT (BUG-0262), and an error before the upstream request
				// has no protocol outcome for any caller.
				circuitErr = attempt.ReportUnknown(settleCtx)
			}
			if circuitErr != nil {
				settleErrs = append(settleErrs, fmt.Errorf("settle account circuit: %w", circuitErr))
			}
		}
		if !attempt.settled {
			var permitErr error
			if diagnostic || !upstreamAttempted {
				// Diagnostic failures are neutral: release the permit without
				// recording a FailureIntent, otherwise the capability leaves
				// CLOSED and later attempts are blocked (BUG-0262/BUG-0380).
				permitErr = attempt.Release(settleCtx)
			} else {
				// RecordFailureIntent releases the permit atomically; its
				// implementation falls back to Release if the intent write
				// fails, so a transient store error cannot strand the slot.
				permitErr = attempt.Unknown(settleCtx, time.Now().UTC(), input.AttemptID)
			}
			if permitErr != nil {
				settleErrs = append(settleErrs, fmt.Errorf("settle key-model foreground permit: %w", permitErr))
			}
		}
		if len(settleErrs) > 0 {
			err = errors.Join(err, errors.Join(settleErrs...))
		}
	}()
	upstreamAttempted = true
	response, doErr := client.Do(input.HTTP.WithContext(ctx))
	if doErr != nil {
		transportErr = doErr
		return Result{Attempt: attempt, Permit: permit}, fmt.Errorf("gateway upstream transport: %w", doErr)
	}
	if response == nil || response.Body == nil {
		return Result{Attempt: attempt, Response: response, Permit: permit}, errors.New("gateway upstream response/body is missing")
	}
	return Result{Attempt: attempt, Response: response, Permit: permit}, nil
}

// validateTarget applies the upstream URL-security guard before the attempt
// touches key-model or circuit state. A nil guard keeps the historical
// passthrough behavior for callers that already police their targets.
func (d Dispatcher) validateTarget(ctx context.Context, request *http.Request) error {
	if d.DialGuard == nil || request == nil || request.URL == nil {
		return nil
	}
	scheme := strings.ToLower(request.URL.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("gateway dispatch target scheme %q is not allowed", request.URL.Scheme)
	}
	host := sharedupstreamhttp.NormalizeHostToken(request.URL.Hostname())
	if host == "" {
		return errors.New("gateway dispatch target host is required")
	}
	if err := d.DialGuard.ValidateHost(ctx, host, request.URL.Port()); err != nil {
		return fmt.Errorf("gateway dispatch target: %w", err)
	}
	return nil
}

// CloseResponse releases the foreground permit after the caller has consumed
// the body. It preserves body close errors and permit release errors.
func (r Result) CloseResponse() error {
	var errs []error
	if r.Response != nil && r.Response.Body != nil {
		if err := r.Response.Body.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if r.Attempt != nil {
		if err := r.Attempt.Release(context.Background()); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// ReportFramingComplete settles both circuit and key-model state after the
// caller has consumed a complete upstream frame. It does not close the body;
// callers may still need the body for response transformation.
func (r Result) ReportFramingComplete(ctx context.Context) error {
	if r.Attempt == nil {
		return nil
	}
	return r.Attempt.ReportFramingComplete(ctx)
}

func (r Result) CompleteSuccess(ctx context.Context) error {
	if r.Attempt == nil {
		return nil
	}
	return r.Attempt.CompleteSuccess(ctx)
}

func (r Result) ReportTransportFailure(ctx context.Context, cause error) error {
	if r.Attempt == nil {
		return nil
	}
	return r.Attempt.ReportTransportFailure(ctx, cause)
}

func (r Result) ReportUnknown(ctx context.Context) error {
	if r.Attempt == nil {
		return nil
	}
	return r.Attempt.ReportUnknown(ctx)
}

func ReadBody(response *http.Response, limit int64) ([]byte, error) {
	if response == nil || response.Body == nil {
		return nil, errors.New("gateway response body is missing")
	}
	if limit <= 0 {
		limit = 64 << 20
	}
	data, readErr := io.ReadAll(io.LimitReader(response.Body, limit+1))
	closeErr := response.Body.Close()
	if int64(len(data)) > limit {
		return nil, errors.Join(fmt.Errorf("gateway response body exceeds %d bytes", limit), closeErr)
	}
	return data, errors.Join(readErr, closeErr)
}
