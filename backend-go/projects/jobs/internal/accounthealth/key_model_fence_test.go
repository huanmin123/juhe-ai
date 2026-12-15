package accounthealth

import (
	"fmt"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
)

func TestProbeOutboxFencesCompatibility(t *testing.T) {
	hash := strings.Repeat("a", 64)
	source, fence, err := ParseProbeOutboxFences("")
	if err != nil || source != nil || fence != nil {
		t.Fatalf("empty: %v %v %v", source, fence, err)
	}
	source, fence, err = ParseProbeOutboxFences(`{"state_key":"source","config_revision":7}`)
	if err != nil || source == nil || source.StateKey != "source" || fence != nil {
		t.Fatalf("source: %v %v %v", source, fence, err)
	}
	source, fence, err = ParseProbeOutboxFences(fmt.Sprintf(`{"key_model_fence":{"capability_hash":%q,"dispatch_revision":3,"owner_id":"owner"}}`, hash))
	if err != nil || source != nil || fence == nil || fence.CapabilityHash != hash || fence.DispatchRevision != 3 || fence.OwnerID != "owner" {
		t.Fatalf("main: %v %v %v", source, fence, err)
	}
	for _, raw := range []string{`{"key_model_fence":null}`, `{"key_model_fence":{},"state_key":"source"}`} {
		if _, _, err := ParseProbeOutboxFences(raw); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestMainProbeFenceOutcomeDecisions(t *testing.T) {
	fence := &KeyModelFence{CapabilityHash: strings.Repeat("a", 64), DispatchRevision: 1, OwnerID: "owner"}
	row := ProbeOutboxRow{AccountID: "a", KeyModelFence: fence}
	applied, rejected := true, false
	base := Outcome{AccountID: "a", InputVersion: 1, ConfigRevision: 1, DispatchRevision: 1, KeyModelFence: fence, StateApplied: &applied, Outcome: exactkeyprobe.OutcomeSuccess}
	cases := []struct {
		name     string
		outcome  *Outcome
		eligible bool
		revision int64
		want     string
	}{
		{"success", &base, true, 1, "clear"},
		{"no outcome", nil, true, 1, "unknown"},
		{"revision changed", &base, true, 2, "unknown"},
		{"not eligible", &base, false, 1, "unknown"},
	}
	miss := base
	miss.StateApplied = &rejected
	failure := base
	failure.Outcome = exactkeyprobe.OutcomeHTTPFailure
	unknown := base
	unknown.Outcome = exactkeyprobe.OutcomeTaskFailed
	cases = append(cases, struct {
		name     string
		outcome  *Outcome
		eligible bool
		revision int64
		want     string
	}{"CAS miss", &miss, true, 1, "unknown"}, struct {
		name     string
		outcome  *Outcome
		eligible bool
		revision int64
		want     string
	}{"upstream failure", &failure, true, 1, "failure"}, struct {
		name     string
		outcome  *Outcome
		eligible bool
		revision int64
		want     string
	}{"task failure", &unknown, true, 1, "unknown"})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := keyModelFenceDecision(tc.outcome, row, tc.eligible, 1, tc.revision, 1); got != tc.want {
				t.Fatalf("got %s want %s", got, tc.want)
			}
		})
	}
}
