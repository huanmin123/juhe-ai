package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprobe"
)

func TestTimeoutPolicyHolderFailsClosedBeforeAttach(t *testing.T) {
	holder := &timeoutPolicyHolder{}
	if _, err := holder.Load(context.Background()); !errors.Is(err, errModelCheckTimeoutPolicyUnset) {
		t.Fatalf("unattached holder err=%v, want fail-closed sentinel", err)
	}
}

func TestTimeoutPolicyHolderRejectsNilStore(t *testing.T) {
	holder := &timeoutPolicyHolder{}
	if err := holder.Attach(nil); err == nil {
		t.Fatal("attaching a nil settings store must fail instead of caching a default policy")
	}
	if _, err := holder.Load(context.Background()); !errors.Is(err, errModelCheckTimeoutPolicyUnset) {
		t.Fatalf("holder err=%v after rejected attach, want fail-closed sentinel", err)
	}
}

// TestTimeoutPolicyHolderLoadsPerCall pins the per-run projection contract:
// the holder must not cache the first policy at startup, otherwise a management
// PATCH would not affect the next run.
func TestTimeoutPolicyHolderLoadsPerCall(t *testing.T) {
	holder := &timeoutPolicyHolder{}
	calls := 0
	policy := modelcheckprobe.TimeoutPolicy{
		FirstResponse: 120 * time.Second,
		StreamIdle:    30 * time.Second,
		FirstSemantic: 600 * time.Second,
		NonStream:     600 * time.Second,
	}
	holder.setLoader(func(context.Context) (modelcheckprobe.TimeoutPolicy, error) {
		calls++
		return policy, nil
	})
	for attempt := 0; attempt < 2; attempt++ {
		got, err := holder.Load(context.Background())
		if err != nil {
			t.Fatalf("load %d: %v", attempt+1, err)
		}
		if got != policy {
			t.Fatalf("load %d policy=%+v, want %+v", attempt+1, got, policy)
		}
	}
	if calls != 2 {
		t.Fatalf("loader calls=%d, want one projection per Load", calls)
	}
}
