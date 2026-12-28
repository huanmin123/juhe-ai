package main

import (
	"context"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest"
)

// chainModelHealthObserver adapts gateway attempt terminal outcomes to the
// account store's current-fact writer. The store performs the final revision
// and authorization checks under a row lock.
type chainModelHealthObserver struct {
	store *accounts.Store
}

func (o chainModelHealthObserver) BusinessPathHealth(ctx context.Context, route gatewayaccounteffects.GatewayKeyModelCapability) (gatewayaccounteffects.BusinessPathAdmission, error) {
	if o.store == nil || route.ConfigRevision < 1 {
		return gatewayaccounteffects.BusinessPathAdmission{}, nil
	}
	c := route.Capability
	blocked, verified, retired, err := o.store.BusinessPathHealth(ctx, route.AccountID, c.CredentialSourceAccountID, route.ConfigRevision, route.SourceConfigRevision, c.ClientModel, c.ClientEndpointFamily, c.FinalUpstreamModel, c.UpstreamEndpointMode)
	return gatewayaccounteffects.BusinessPathAdmission{Blocked: blocked, VerifiedAtMs: verified, RetiredConfigRevision: retired}, err
}

func (o chainModelHealthObserver) ObserveModelHealth(ctx context.Context, route gatewayaccounteffects.GatewayKeyModelCapability, outcome gatewayaccounteffects.KeyModelOutcome) error {
	if o.store == nil {
		return nil
	}
	input := accounts.BusinessModelHealthObservation{
		AccountID:              route.AccountID,
		SourceAccountID:        route.Capability.CredentialSourceAccountID,
		SourceDispatchRevision: route.Capability.DispatchRevision,
		SourceConfigRevision:   route.SourceConfigRevision,
		AuthorizationID:        route.AuthorizationID,
		ClientModel:            route.Capability.ClientModel,
		ClientEndpointFamily:   route.Capability.ClientEndpointFamily,
		FinalUpstreamModel:     route.Capability.FinalUpstreamModel,
		UpstreamEndpointMode:   route.Capability.UpstreamEndpointMode,
		ExpectedConfigRevision: route.ConfigRevision,
		Outcome:                string(outcome),
	}
	started := time.Now()
	result, err := o.store.WriteBusinessModelHealth(ctx, input)
	gatewayusage.RecordGatewayStageDurationMetric("model_health_pg_write", time.Since(started).Milliseconds())
	if err == nil && result == accounttest.HealthWritebackSkippedStale {
		return gatewayaccounteffects.ErrStaleModelHealthObservation
	}
	return err
}

var _ gatewayaccounteffects.ModelHealthObserver = chainModelHealthObserver{}
