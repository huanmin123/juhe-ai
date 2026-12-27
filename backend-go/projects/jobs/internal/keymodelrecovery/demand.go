package keymodelrecovery

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/modeldemand"
	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
)

// DemandExecutor rechecks exact path ownership and acquires the shared source
// slot. An error after dispatch still counts as a spent probe.
type DemandExecutor func(context.Context, modeldemand.Request, modeldemand.Candidate) (attempted, recovered bool, err error)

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
	paths, err := loadDemandPaths(work, db, l.Request)
	var chosen modeldemand.Candidate
	var attempted bool
	reason := "unknown"
	if err == nil {
		chosen, attempted, reason, err = attemptDemand(work, queue, l, paths, execute)
	}
	settle, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	return errors.Join(err, queue.Complete(settle, l, chosen, attempted, reason))
}

func attemptDemand(ctx context.Context, queue *modeldemand.Store, l *modeldemand.Lease, paths map[string]demandPath, execute DemandExecutor) (modeldemand.Candidate, bool, string, error) {
	var none modeldemand.Candidate
	candidates, reason := eligibleDemand(l, paths)
	ctx = queue.WithWaiters(ctx, l)
	for i, c := range candidates {
		current, err := queue.Start(ctx, l)
		if err != nil {
			return none, false, "unknown", err
		}
		if !current {
			return none, false, "stopped", nil
		}
		// A busy source must not consume the caller's original wait window
		// while another eligible source may have an idle slot. Only the last
		// available choice may queue, and never open a second wait window.
		req := l.Request
		if req.Emergency && i+1 < len(candidates) {
			req.WaitUntil = time.Time{}
		}
		attempted, recovered, err := execute(ctx, req, c)
		if !attempted && errors.Is(err, ErrStandbyExhausted) {
			if err := queue.MarkExhausted(ctx, l, c); err != nil {
				return none, false, "unknown", err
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
		reason = "blocked"
	}
	return none, false, reason, nil
}
