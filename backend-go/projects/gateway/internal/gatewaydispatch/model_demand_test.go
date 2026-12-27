package gatewaydispatch

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	effects "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
)

type busyDemandFixture struct {
	effects.ModelHealthObserver
	h       *foregroundBusyFixture
	assists int
}

func TestModelDemandUsesSourceRevisionOnlyForSharedModelAdmission(t *testing.T) {
	local, source, config := int64(2), int64(19), int64(7)
	id, auth, sourceConfig := "physical", "auth", int64(13)
	a := AccountCandidate{ID: "authorized", ConfigRevision: &config, DispatchRevision: &local, SourceDispatchRevision: &source, CredentialSourceAccountID: &id, AccountAuthorizationID: &auth, SourceConfigRevision: &sourceConfig}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	route := ResolveGatewayKeyModelAttemptCapability(req, a)
	if route == nil || route.ConfigRevision != config || route.Capability.DispatchRevision != source ||
		route.Capability.CredentialSourceAccountID != id || *a.DispatchRevision != local || route.SourceConfigRevision != sourceConfig || route.AuthorizationID != auth {
		t.Fatalf("local and physical fences were mixed: %+v", route)
	}
	a.CredentialSourceAccountID = nil
	if own := ResolveGatewayKeyModelAttemptCapability(req, a); own == nil || own.Capability.DispatchRevision != local {
		t.Fatalf("own account has wrong revision: %+v", own)
	}
}

func (f *busyDemandFixture) ObserveAdmission(_ context.Context, route effects.GatewayKeyModelCapability, status effects.AttemptPreparationStatus, wait bool) {
	if route.AccountID != "a" || status != effects.AttemptPreparationBusy || !wait {
		f.h.t.Fatalf("unexpected admission %s, %s, wait=%v", route.AccountID, status, wait)
	}
	f.assists++
}

func (f *busyDemandFixture) BusinessPathHealth(_ context.Context, route effects.GatewayKeyModelCapability) (effects.BusinessPathAdmission, error) {
	// The first four leases are still busy. Only the independent verification
	// completes, and the next real Prepare must observe that same success.
	f.h.busyFor[route.AccountID] = 0
	return effects.BusinessPathAdmission{VerifiedAtMs: time.Now().UnixMilli()}, nil
}

func TestModelDemandVerifiedWhileFirstRequestsStillBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newForegroundBusyFixture(t, "a")
		demand := &busyDemandFixture{h: h}
		h.args.RequestCoordination.ModelDemand = demand
		h.dispatch("a")
		if demand.assists != 1 || h.peeks != 1 || time.Since(h.start) > time.Second {
			t.Fatalf("assists=%d peeks=%d elapsed=%s", demand.assists, h.peeks, time.Since(h.start))
		}
	})
}

func TestModelDemandNeverExtendsForegroundWindow(t *testing.T) {
	var w ForegroundBusyWindow
	now := time.UnixMilli(100000)
	deadline := w.ModelWaitUntil(now, 60000)
	if !deadline.Equal(now.Add(10*time.Second)) || !w.ModelWaitUntil(now.Add(9*time.Second), 60000).Equal(deadline) ||
		!w.ModelWaitUntil(deadline, 60000).IsZero() || !w.ModelWaitUntil(now, 0).IsZero() ||
		!w.ModelWaitUntil(now, 500).Equal(now.Add(500*time.Millisecond)) {
		t.Fatalf("unexpected foreground window: %v", deadline)
	}
}
