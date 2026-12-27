package keymodelrecovery

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http/httptrace"
	"sync"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/modeldemand"
	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
)

// demandStart revalidates the route and reservation after waiting for capacity.
// The marker distinguishes our own PG claim from a replacement lease.
type demandStart func(context.Context, time.Time) (bool, error)
type demandLookup func(context.Context) (map[string]demandPath, error)

// DemandExecutor rechecks exact path ownership and acquires the shared source
// slot. An error after dispatch still counts as a spent probe.
type DemandExecutor func(context.Context, modeldemand.Request, modeldemand.Candidate, demandStart) (attempted, recovered bool, err error)

// RunDemand continuously drains the shared queue. A local worker limit bounds
// PG readers. The shared source/global probe lease remains authoritative.
func RunDemand(ctx context.Context, queue *modeldemand.Store, db *sql.DB, execute DemandExecutor) error {
	if queue == nil || db == nil || execute == nil {
		return errors.New("model demand: missing dependency")
	}
	workers := make(chan struct{}, RecoveryGlobalLimit)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		select {
		case <-ctx.Done():
			return nil
		case workers <- struct{}{}:
		}
		l, err := queue.Take(ctx)
		if err != nil || l == nil {
			<-workers
			if err != nil && ctx.Err() == nil {
				slog.Warn("model demand reservation failed", "error", err)
			}
			delay := 150 * time.Millisecond
			if err != nil {
				delay = time.Second
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(delay):
			}
			continue
		}
		wg.Add(1)
		safego.Go("keymodelrecovery.demand", func() {
			defer wg.Done()
			defer func() { <-workers }()
			if err := runDemandLease(ctx, queue, db, l, execute); err != nil && ctx.Err() == nil {
				slog.Warn("model demand probe failed", "error", err)
			}
		})
	}
}

func runDemandLease(ctx context.Context, queue *modeldemand.Store, db demandReader, l *modeldemand.Lease, execute DemandExecutor) error {
	// Stop before the reservation's 45s deadline. No caller cancellation can
	// abandon a dispatched result or a refundable hold.
	work, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	lookup := func(ctx context.Context) (map[string]demandPath, error) {
		return loadDemandPaths(ctx, db, l.Request)
	}
	chosen, attempted, reason, err := attemptDemand(work, queue, l, lookup, execute)
	settle, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	return errors.Join(err, queue.Complete(settle, l, chosen, attempted, reason))
}

func attemptDemand(ctx context.Context, queue *modeldemand.Store, l *modeldemand.Lease, lookup demandLookup, execute DemandExecutor) (modeldemand.Candidate, bool, string, error) {
	var none modeldemand.Candidate
	paths, err := lookup(ctx)
	if err != nil {
		return none, false, "unknown", err
	}
	candidates, reason := eligibleDemand(l, paths)
	ctx = queue.WithWaiters(ctx, l)
	if !l.Request.Emergency && !l.Request.Auxiliary {
		ctx = observeStandbyDispatch(ctx, queue, l)
	}
	var deferred []modeldemand.Candidate
	for i, c := range candidates {
		// A lease can sit behind normal business. Re-read the exact authorized
		// route (including previously unknown sources) after that wait, then
		// atomically check the live Redis round just before dispatch.
		var stopped string
		start := func(ctx context.Context, marker time.Time) (bool, error) {
			latest, err := lookup(ctx)
			if err != nil {
				return false, err
			}
			if ok, why := stillNeeded(l, c, marker, latest); !ok {
				stopped = why
				return false, nil
			}
			ok, err := queue.CanStart(ctx, l)
			if err == nil && !ok {
				stopped = "stopped"
			}
			return ok, err
		}
		// A busy source must not consume the caller's original wait window
		// while another eligible source may have an idle slot. Only the last
		// available choice may queue, and never open a second wait window.
		req := l.Request
		if req.Emergency && i+1 < len(candidates) {
			req.WaitUntil = time.Time{}
		}
		attempted, recovered, err := execute(ctx, req, c, start)
		if !attempted && err == nil && stopped != "" {
			return none, false, stopped, nil
		}
		if !attempted && errors.Is(err, ErrStandbyExhausted) {
			if err := queue.MarkExhausted(ctx, l, c); err != nil {
				return none, false, "unknown", err
			}
			if reason == "no_candidates" {
				reason = "limit"
			}
			continue
		}
		if err != nil {
			return c, attempted, "unknown", err
		}
		if recovered {
			return c, attempted, "healthy", nil
		}
		if attempted {
			return c, true, "stopped", nil
		}
		deferred = append(deferred, c)
	}
	if len(deferred) > 0 {
		why, err := demandBlockedReason(ctx, queue, l.Request, deferred)
		if err != nil {
			// Failure to enrich a known deferral must not cancel pending demand.
			return none, false, "blocked", err
		}
		if why != "blocked" || reason != "backoff" {
			reason = why
		}
	}
	return none, false, reason, nil
}

// Use the same transport event as exactkeyprobe.Dispatched. A greeting,
// proxy handshake or DNS delay must not turn coalesced demand into new work.
// Neither the business request nor a PG transaction waits for this marker.
func observeStandbyDispatch(ctx context.Context, queue *modeldemand.Store, l *modeldemand.Lease) context.Context {
	mark := sync.OnceFunc(func() {
		write, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if _, err := queue.Start(write, l); err != nil {
			// Complete still charges an actual attempt. Leave demand merged
			// rather than inventing another probe on an uncertain boundary.
			slog.Warn("model standby dispatch marker failed", "error", err)
		}
	})
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: mark})
}

func demandBlockedReason(ctx context.Context, queue *modeldemand.Store, req modeldemand.Request, candidates []modeldemand.Candidate) (string, error) {
	keys, err := NewRedisKeys(queue.KeyModelNamespace())
	if err != nil {
		return "", err
	}
	paths := make([]modeldemand.BlockedPath, 0, len(candidates))
	for _, c := range candidates {
		key := CapabilityKey{CredentialSourceAccountID: c.SourceID, ClientModel: req.Model, ClientEndpointFamily: req.Family,
			FinalUpstreamModel: c.UpstreamModel, UpstreamEndpointMode: c.Mode, DispatchRevision: c.DispatchRevision}
		hash, err := Hash(key)
		if err != nil {
			return "", err
		}
		path, _ := (DemandOptions{}).standby(key)
		paths = append(paths, modeldemand.BlockedPath{SourceID: c.SourceID, StateKey: keys.State(hash), BackoffKey: keys.Prefix + ":demandBackoff:" + path})
	}
	return queue.BlockedReason(ctx, paths)
}
