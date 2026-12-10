package accountsreset

import (
	"context"
	"log/slog"
)

// RuntimeResetEffects is the narrow cross-package port the runtime-reset
// endpoint (维护者 6f9739e96) needs into the gateway runtime packages. The Go
// semantics already exist — the composition root bridges each method:
//
//	ClearAccountRuntimeAvailability      → gatewayaccounteffects runtime key clear
//	                                       (runtimekeys.GatewayAccountRuntimeClearTarget /
//	                                       ClearKeysForAccount over the runtime-state store;
//	                                       Node clearGatewayAccountRuntimeAvailabilityAsync)
//	ClearNormalRouteLatencyDegradation   → gatewayproxyhealth.LatencyDegradationService.
//	                                       ClearNormalRouteLatencyDegradationForAccount
//	DispatchAccountHealthCheck           → the health-check dispatcher
//	                                       (Node dispatchAccountHealthCheck,
//	                                       internal-api service)
//
// Key 运行态端口（RevalidateAccountAPIKeyRuntimePool / LoadAPIKeyTransientStates
// / ClearAPIKeyFailureGuard / ClearAPIKeyTransientFailure /
// APIKeyPoolAllUnavailable）已随账户内多 Key 机制退役删除。
//
// A nil port keeps the endpoint self-contained for tests: runtime clears
// report unchanged/zero and the health-check dispatch is skipped. Production
// assembly MUST wire a real bridge — see the migration report's runtime-reset
// port assembly table.
type RuntimeResetEffects interface {
	ClearAccountRuntimeAvailability(ctx context.Context, input RuntimeAvailabilityClearInput) (RuntimeAvailabilityClearResult, error)
	ClearNormalRouteLatencyDegradation(ctx context.Context, systemAccountID, accountID string) (int64, error)
	DispatchAccountHealthCheck(accountID, reason string)
}

// RuntimeAvailabilityClearInput mirrors AccountRuntimeAvailabilityClearTarget
// (db-service-ipc.ts normalizeAccountRuntimeClearTarget).
type RuntimeAvailabilityClearInput struct {
	AccountID string
	// AuthorizedBinding carries the grantee binding for authorized instances
	// so the adapter can clear the instance-scoped runtime keys too.
	AuthorizedBinding *RuntimeAuthorizedBinding
	// IncludeBaseAccountKey mirrors includeBaseAccountKey (false for
	// authorized instances).
	IncludeBaseAccountKey bool
	// PreserveConfiguredPolicyAvoidance mirrors preserveConfiguredPolicyAvoidance.
	PreserveConfiguredPolicyAvoidance bool
}

// RuntimeAuthorizedBinding mirrors the authorizedBinding triple of the Node
// clear target.
type RuntimeAuthorizedBinding struct {
	SystemAccountID        string
	GroupID                string
	AccountAuthorizationID string
}

// RuntimeAvailabilityClearResult mirrors the clear outcome tuple the reset
// service consumes: cleared + per-key failures.
type RuntimeAvailabilityClearResult struct {
	Cleared    bool
	FailedKeys []string
}

// effectsOrNil resolves the wired port for the reset paths (装配断线时保持
// 端点自含：返回 nil 让 runtime 清理报 unchanged/zero).
func (s *Service) effectsOrNil() RuntimeResetEffects {
	if s.effects == nil {
		slog.Debug("runtime-reset effects port not wired; runtime surfaces stay untouched")
	}
	return s.effects
}
