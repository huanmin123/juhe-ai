package main

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	effects "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaygemini"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-platform/modeldemand"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/redis/go-redis/v9"
)

type demandHealth interface {
	effects.ModelHealthObserver
	BusinessPathHealth(context.Context, effects.GatewayKeyModelCapability) (effects.BusinessPathAdmission, error)
}

type demandQueue interface {
	Nominate(context.Context, modeldemand.Request) (modeldemand.Ticket, error)
	Wait(context.Context, modeldemand.Ticket) (bool, error)
	Assist(context.Context, modeldemand.Request) error
}

type chainModelDemand struct {
	health    demandHealth
	queue     demandQueue
	db        *sql.DB
	redis     redis.UniversalClient
	namespace string
}

func newChainModelDemand(db *sql.DB, client redis.UniversalClient, namespace string) *chainModelDemand {
	if client == nil {
		return nil
	}
	return &chainModelDemand{db: db, redis: client, namespace: namespace, queue: modeldemand.New(client, namespace)}
}

type demandPath struct {
	candidate modeldemand.Candidate
	group     string
	disabled  bool
}

// One immutable routing snapshot per foreground round. It carries no request
// body, credentials or provider URLs into terminal callbacks or Redis.
type chainDemandRound struct {
	demandHealth
	service                                 *chainModelDemand
	routeGroupID, apiKeyID, systemAccountID string
	model, family, requestID                string
	paths                                   map[string]demandPath
	standby                                 bool

	// Only the dispatch goroutine accesses these admission observations.
	blocked           []string
	assisted, mayWait bool
}

func (l *v1DispatchLoop) bindModelDemand(coord *gatewaydispatch.RequestCoordinationContext, pool []gatewaydispatch.AccountCandidate) {
	l.modelDemand = nil
	s := l.c.modelDemand
	current := l.current
	usage := current.UsageContext
	if s == nil || s.health == nil || current.RequestLane != gatewayproto.LaneText ||
		usage.TrafficSource != gatewayTrafficSource || usage.APIKeyID == "" || usage.SystemAccountID == "" ||
		usage.TraceID == "" || current.InteractionResourceAffinity != nil || coord.SameAccountRetry != nil ||
		coord.RequestBodyOverride != nil || coord.SemanticRetryID != "" || coord.AccountLockRetryLease != nil {
		return
	}
	r := &chainDemandRound{demandHealth: s.health, service: s, routeGroupID: usage.GroupID, apiKeyID: usage.APIKeyID,
		systemAccountID: usage.SystemAccountID, requestID: usage.TraceID, paths: make(map[string]demandPath, len(pool)), standby: !l.emergencyUsed}
	for _, a := range pool {
		route := gatewaydispatch.ResolveGatewayKeyModelAttemptCapability(l.req, a)
		if route == nil || route.ConfigRevision < 1 {
			continue
		}
		c := route.Capability
		switch c.ClientEndpointFamily {
		case gatewayrouting.EndpointFamilyInteractions:
			if !gatewaygemini.IsInteractionCreateRequest(l.req.HTTP) {
				continue
			}
		case gatewayrouting.EndpointFamilyChatCompletions, gatewayrouting.EndpointFamilyResponses,
			gatewayrouting.EndpointFamilyMessages, gatewayrouting.EndpointFamilyGenerateContent, gatewayrouting.EndpointFamilyStreamGenerate:
		default:
			continue
		}
		group := usage.GroupID
		if a.BoundGroupID != nil && *a.BoundGroupID != "" {
			group = *a.BoundGroupID
		}
		r.model, r.family = c.ClientModel, c.ClientEndpointFamily
		r.paths[a.ID] = demandPath{candidate: modeldemand.Candidate{AccountID: a.ID, SourceID: c.CredentialSourceAccountID,
			ConfigRevision: route.ConfigRevision, SourceConfigRevision: route.SourceConfigRevision, DispatchRevision: c.DispatchRevision, UpstreamModel: c.FinalUpstreamModel, Mode: c.UpstreamEndpointMode},
			group: group, disabled: route.BackgroundProbeDisabled}
	}
	if len(r.paths) > 0 {
		l.modelDemand = r
		coord.ModelDemand = r
	}
}

func (r *chainDemandRound) request(group string) modeldemand.Request {
	return modeldemand.Request{GroupID: group, Model: r.model, Family: r.family, RequestID: r.requestID,
		RouteGroupID: r.routeGroupID, APIKeyID: r.apiKeyID, SystemAccountID: r.systemAccountID}
}

func (r *chainDemandRound) ObserveAdmission(ctx context.Context, route effects.GatewayKeyModelCapability, status effects.AttemptPreparationStatus, wait bool) {
	path, ok := r.paths[route.AccountID]
	if !ok || path.disabled || ctx.Err() != nil {
		return
	}
	switch status {
	case effects.AttemptPreparationBlocked:
		r.blocked = append(r.blocked, route.AccountID)
		r.mayWait = r.mayWait || wait
	case effects.AttemptPreparationBusy:
		if r.assisted {
			return
		}
		r.assisted = true
		if err := r.assist(ctx, route, path); err != nil {
			slog.Warn("首用模型辅助验证提名失败", "accountId", route.AccountID, "error", err)
		}
	}
}

func (r *chainDemandRound) assist(ctx context.Context, route effects.GatewayKeyModelCapability, path demandPath) error {
	hash, err := effects.SourceAdmissionHash(route.Capability)
	if err != nil {
		return err
	}
	keys, err := effects.NewKeyModelRedisKeys(rediscfg.DomainNamespace(r.service.namespace, rediscfg.DomainKeyModel))
	if err != nil {
		return err
	}
	ready, err := r.service.redis.Exists(ctx, keys.SourceReady(hash)).Result()
	if err != nil {
		return err
	}
	req := r.request(path.group)
	req.FirstSource = ready == 0
	req.Candidates = []modeldemand.Candidate{path.candidate}
	return r.service.queue.Assist(ctx, req)
}

func (r *chainDemandRound) ObserveModelHealth(ctx context.Context, route effects.GatewayKeyModelCapability, outcome effects.KeyModelOutcome) error {
	if err := r.demandHealth.ObserveModelHealth(ctx, route, outcome); err != nil {
		return err
	}
	path, ok := r.paths[route.AccountID]
	if !ok {
		return nil
	}
	// Delivery has already been decided. Bound extra work and keep failure of
	// the optional nomination separate from the health write itself.
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var err error
	switch outcome {
	case effects.KeyModelOutcomeCompleteSuccess:
		if r.standby && len(r.paths) > 1 {
			err = r.nominateStandby(ctx, path)
		}
	case effects.KeyModelOutcomeUpstreamNotComplete:
		if !path.disabled {
			err = r.crossCheck(ctx, path)
		}
	}
	if err != nil {
		slog.Warn("业务模型恢复提名失败", "accountId", route.AccountID, "error", err)
	}
	return nil
}

func (r *chainDemandRound) nominateStandby(ctx context.Context, served demandPath) error {
	req := r.request(served.group)
	for _, p := range r.paths {
		if p.group == served.group && p.candidate.SourceID != served.candidate.SourceID {
			req.Candidates = append(req.Candidates, p.candidate)
		}
	}
	if len(req.Candidates) == 0 {
		return nil
	}
	req.Candidates = append(req.Candidates, served.candidate)
	if err := r.readPaths(ctx, &req); err != nil {
		return err
	}
	// Explicitly retract pending work on the second healthy source. A delayed
	// older nomination is still rechecked by jobs against its original route.
	if len(req.Healthy) > 1 {
		_, err := r.service.queue.Nominate(ctx, req)
		return err
	}
	if len(req.Healthy) != 1 || req.Healthy[0].SourceID != served.candidate.SourceID || len(req.Candidates) == 0 {
		return nil
	}
	_, err := r.service.queue.Nominate(ctx, req)
	return err
}

func (l *v1DispatchLoop) modelWaitDeadline(ctx context.Context) time.Time {
	if !l.modelDemand.mayWait || l.budgets.tracker == nil || l.budgets.tracker.RealOutboundAttempts() != 0 || l.serverRetryBudget == nil || l.res == nil || l.res.HeadersSent() || l.res.WritableEnded() {
		return time.Time{}
	}
	now := time.Now()
	remaining := l.serverRetryBudget.RemainingMs(nil)
	if wall := l.budgets.wall; wall != nil {
		remaining = min(remaining, wall.RemainingMs(now.UnixMilli())-gatewayrouting.DefaultGatewayFinalResponseReserveMs-l.current.ActiveGatewaySettings.GatewayAttemptStartMinWindowMs)
	}
	if deadline, ok := ctx.Deadline(); ok {
		remaining = min(remaining, deadline.Sub(now).Milliseconds())
	}
	return l.foregroundBusy.ModelWaitUntil(now, remaining)
}

// Called only after the real dispatch and all permitted fallback choices are
// exhausted. A capacity refusal, lock, committed reply or stale PG row is not
// evidence of isolation. One logical request can enter this branch only once.
func (l *v1DispatchLoop) tryModelEmergency(ctx context.Context, failure *gatewaydispatch.UpstreamAttemptError) bool {
	r := l.modelDemand
	if r == nil || len(r.blocked) == 0 || l.emergencyUsed || ctx.Err() != nil || failure.LastAttempt == nil ||
		failure.TerminalUpstreamFailure || failure.LastAttempt.SemanticCommitted || failure.AttemptBudgetExhausted ||
		failure.LastAttempt.UpstreamURL != "account:key_model_unavailable" || r.assisted {
		return false
	}
	l.emergencyUsed = true
	req, err := r.emergencyPaths(ctx, l.modelWaitDeadline(ctx))
	if err != nil {
		slog.Warn("模型应急候选读取失败", "groupId", req.GroupID, "error", err)
		return false
	}
	// The previous caller can complete recovery between Prepare and this
	// snapshot. Recheck dispatch directly instead of starting another search.
	if len(req.Healthy) != 0 {
		return l.useRecoveredPaths(ctx, req)
	}
	if len(req.Candidates) == 0 || ctx.Err() != nil {
		return false
	}
	if !req.WaitUntil.IsZero() && !req.WaitUntil.After(time.Now()) {
		req.WaitUntil = time.Time{}
	}
	ticket, err := r.service.queue.Nominate(ctx, req)
	if err != nil {
		slog.Warn("模型应急提名失败", "groupId", req.GroupID, "error", err)
		return false
	}
	if req.WaitUntil.IsZero() {
		return false
	}
	l.serverRetryBudget.BeginNoAvailableWait(nil)
	ready, err := r.service.queue.Wait(ctx, ticket)
	l.serverRetryBudget.PauseNoAvailableWait(nil)
	if err != nil {
		slog.Warn("模型应急等待失败", "groupId", req.GroupID, "error", err)
		return false
	}
	if !ready || ctx.Err() != nil || !time.Now().Before(req.WaitUntil) {
		return false
	}
	// A shared wake may concern a different caller, binding, mapping or mode.
	// Only this request's original candidates may authorize a retry.
	if err := r.readPaths(ctx, &req); err != nil {
		slog.Warn("模型应急恢复复核失败", "groupId", req.GroupID, "error", err)
		return false
	}
	return l.useRecoveredPaths(ctx, req)
}

// Preserve the order of the attempted member groups. A revoked path or a
// quality penalty in the first group must not hide an eligible later group.
// A single logical request may still start only one emergency lookup.
func (r *chainDemandRound) emergencyPaths(ctx context.Context, until time.Time) (modeldemand.Request, error) {
	byGroup := make(map[string][]modeldemand.Candidate)
	var groups []string
	for _, id := range r.blocked {
		p := r.paths[id]
		if len(byGroup[p.group]) == 0 {
			groups = append(groups, p.group)
		}
		byGroup[p.group] = append(byGroup[p.group], p.candidate)
	}
	for _, group := range groups {
		req := r.request(group)
		req.Emergency, req.WaitUntil, req.Candidates = true, until, byGroup[group]
		if err := r.readPaths(ctx, &req); err != nil {
			return req, err
		}
		if len(req.Healthy) > 0 || len(req.Candidates) > 0 {
			return req, nil
		}
	}
	return modeldemand.Request{}, nil
}

func (l *v1DispatchLoop) useRecoveredPaths(ctx context.Context, req modeldemand.Request) bool {
	if len(req.Healthy) == 0 || ctx.Err() != nil || !time.Now().Before(req.WaitUntil) || l.modelWaitDeadline(ctx).IsZero() {
		return false
	}
	// Only the revalidated subset may re-enter dispatch. A simultaneous
	// recovery of another path must not reopen an expired grant or a prior
	// exclusion from the original preflight snapshot.
	l.emergencyAccountIDs = make(map[string]bool, len(req.Healthy))
	for _, candidate := range req.Healthy {
		l.emergencyAccountIDs[candidate.AccountID] = true
	}
	return true
}
