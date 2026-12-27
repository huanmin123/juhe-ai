package gatewayaccounteffects

import (
	"context"
	"errors"
	"testing"
)

type rejectedBusinessObservation struct{ err error }

func (o rejectedBusinessObservation) ObserveModelHealth(context.Context, GatewayKeyModelCapability, KeyModelOutcome) error {
	return o.err
}

type observationFenceStore struct {
	*mockKeyModelStore
	successes int
}

func (s *observationFenceStore) RecordCompleteSuccess(context.Context, GatewayKeyModelCapability) error {
	s.successes++
	return nil
}

func TestAttemptBusinessHealthRejectedGrantDoesNotPublishRedis(t *testing.T) {
	for _, writeErr := range []error{ErrStaleModelHealthObservation, errors.New("authority unavailable")} {
		for _, outcome := range []KeyModelOutcome{KeyModelOutcomeCompleteSuccess, KeyModelOutcomeUpstreamNotComplete} {
			store := &observationFenceStore{mockKeyModelStore: newMockKeyModelStore()}
			prepared, err := PrepareGatewayKeyModelAttempt(t.Context(), store, PrepareGatewayKeyModelAttemptInput{
				Route:     GatewayKeyModelCapability{AccountID: "authorized-instance", Capability: testCapability()},
				RequestID: "request", AttemptID: "attempt", FailureBudget: NewGatewayKeyModelFailureBudget(),
				Scheduler: NewManualScheduler(), Logger: NopLogger{}, ObserveBusinessHealth: true, ModelHealthObserver: rejectedBusinessObservation{writeErr},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := prepared.Attempt.settle(t.Context(), outcome); err != nil {
				t.Fatal(err)
			}
			if store.successes != 0 || len(store.failures) != 0 || len(store.releases) != 1 {
				t.Fatalf("outcome=%s err=%v successes=%d failures=%d releases=%d", outcome, writeErr, store.successes, len(store.failures), len(store.releases))
			}
		}
	}
}
