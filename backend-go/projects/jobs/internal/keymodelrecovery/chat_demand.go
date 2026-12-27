package keymodelrecovery

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/modeldemand"
)

func (r *Runner) RunChatDemand(ctx context.Context) error {
	if r.dialGuardErr != nil {
		return r.dialGuardErr
	}
	c := r.chat
	return RunDemand(ctx, modeldemand.New(c.store.client, c.namespace), c.db, r.executeDemand)
}

func (r *Runner) executeDemand(ctx context.Context, req modeldemand.Request, target modeldemand.Candidate, start demandStart) (bool, bool, error) {
	s := State{CapabilityKey: CapabilityKey{CredentialSourceAccountID: target.SourceID, ClientModel: req.Model, ClientEndpointFamily: req.Family,
		FinalUpstreamModel: target.UpstreamModel, UpstreamEndpointMode: target.Mode, DispatchRevision: target.DispatchRevision}}
	store := r.chat.store
	ctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
	defer cancel()
	id := newLeaseID()
	now, err := store.ServerNow(ctx)
	if err != nil {
		return false, false, err
	}
	s, ok, err := store.AcquireDemand(ctx, s, id, now, DemandOptions{Emergency: req.Emergency, Auxiliary: req.Auxiliary || req.CrossCheck,
		ConfigRevision: target.SourceConfigRevision, LastSuccessAt: target.LastSuccessAt, PathIdentity: target.PathIdentity})
	if err != nil || !ok {
		return false, false, err
	}
	path := pathRequest{revision: target.SourceConfigRevision, auxiliary: req.Auxiliary && !req.CrossCheck, crossCheck: req.CrossCheck, start: start}
	if req.Emergency {
		path.waitUntil = req.WaitUntil
	}
	// 只重查最终候选，避免在长探测返回后沿用已撤销的授权。
	req.Candidates = []modeldemand.Candidate{target}
	req.Healthy = nil
	req.WatchOnly = nil
	path.authorized = func(ctx context.Context, tx *sql.Tx) (bool, error) {
		candidates, err := loadDemandPaths(ctx, tx, req)
		p, ok := candidates[target.SourceID]
		return ok && p.enabled && p.sourceConfigRevision == target.SourceConfigRevision, err
	}
	out, attempted, probeErr := r.runPath(ctx, s, id, path)
	if !attempted {
		out = Deferred
	}
	settle, stop := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer stop()
	at, err := store.ServerNow(settle)
	if err == nil {
		err = store.CommitDemand(settle, s, id, out, at)
	}
	return attempted, out == CompleteSuccess && err == nil, errors.Join(probeErr, err)
}
