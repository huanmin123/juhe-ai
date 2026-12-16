package main

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprobe"
	gatewaysettings "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/settings"
)

// modelCheckFirstSemanticBudget is the fixed budget from the logical request
// start to the first semantic result for streaming probes. It is not a
// settings key: docs/functions/模型检测设计.md §1.2 fixes it at 600s so a
// model-check run cannot inherit the much larger uncommitted-attempt lifetime
// used by normal user requests.
const modelCheckFirstSemanticBudget = 600 * time.Second

var errModelCheckTimeoutPolicyUnset = errors.New("J3b model check timeout policy is not initialized")

// timeoutPolicyHolder carries the gateway settings projection from the
// system-api composition root (the only owner of the settings store) to the
// model-check probe constructors. Attach only binds the shared store; every
// Load re-projects it, so a management PATCH is visible on the next run just
// like the normal request chain. Until Attach runs, Load fails closed: the 3307
// management listener starts before composeSystemAPI, so an early question-bank
// test must be rejected instead of silently falling back to the retired 30s
// single-attempt timeout.
type timeoutPolicyHolder struct {
	mu   sync.RWMutex
	load func(context.Context) (modelcheckprobe.TimeoutPolicy, error)
}

func (h *timeoutPolicyHolder) Attach(store *gatewaysettings.Store) error {
	if store == nil {
		return errors.New("J3b model check timeout policy settings store is required")
	}
	h.setLoader(func(ctx context.Context) (modelcheckprobe.TimeoutPolicy, error) {
		return readModelCheckTimeoutPolicy(ctx, store)
	})
	return nil
}

func (h *timeoutPolicyHolder) setLoader(load func(context.Context) (modelcheckprobe.TimeoutPolicy, error)) {
	h.mu.Lock()
	h.load = load
	h.mu.Unlock()
}

func (h *timeoutPolicyHolder) Load(ctx context.Context) (modelcheckprobe.TimeoutPolicy, error) {
	h.mu.RLock()
	load := h.load
	h.mu.RUnlock()
	if load == nil {
		return modelcheckprobe.TimeoutPolicy{}, errModelCheckTimeoutPolicyUnset
	}
	return load(ctx)
}

// readModelCheckTimeoutPolicy projects the three gateway text timeout settings
// onto the shared model-check phase policy. The first-semantic budget stays a
// fixed constant; the others mirror the normal request chain so model checks do
// not drift onto a private timeout ladder.
func readModelCheckTimeoutPolicy(ctx context.Context, store *gatewaysettings.Store) (modelcheckprobe.TimeoutPolicy, error) {
	settings, err := gatewayruntimecache.ReadGatewaySettingsFromStore(ctx, store)
	if err != nil {
		return modelcheckprobe.TimeoutPolicy{}, err
	}
	policy := modelcheckprobe.TimeoutPolicy{
		FirstResponse: time.Duration(settings.TextFirstResponseTimeoutSeconds) * time.Second,
		StreamIdle:    time.Duration(settings.TextStreamIdleTimeoutSeconds) * time.Second,
		FirstSemantic: modelCheckFirstSemanticBudget,
		NonStream:     time.Duration(settings.TextNonStreamFirstResponseTimeoutSeconds) * time.Second,
	}
	if err := policy.Validate(); err != nil {
		return modelcheckprobe.TimeoutPolicy{}, err
	}
	return policy, nil
}
