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

func (f *busyDemandFixture) ObserveAdmission(_ context.Context, route effects.GatewayKeyModelCapability, status effects.AttemptPreparationStatus, wait bool) {
	if route.AccountID != "a" || status != effects.AttemptPreparationBusy || !wait {
		f.h.t.Fatalf("unexpected admission %s, %s, wait=%v", route.AccountID, status, wait)
	}
	f.assists++
}

func (f *busyDemandFixture) BusinessPathHealth(_ context.Context, route effects.GatewayKeyModelCapability) (bool, int64, error) {
	// The first four leases are still busy. Only the independent verification
	// completes, and the next real Prepare must observe that same success.
	f.h.busyFor[route.AccountID] = 0
	return false, time.Now().UnixMilli(), nil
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
