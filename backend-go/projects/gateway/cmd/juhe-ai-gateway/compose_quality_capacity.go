package main

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckowner"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprobe"
)

// Model quality tasks charge the same physical account limits as customer
// traffic, once per outbound HTTP attempt. The owner is created before the
// business chain, so the chain is published only after successful composition.
func modelQualityAdmission(holder *atomic.Pointer[composition], db *sql.DB) func(context.Context, string, string) (int, modelcheckprobe.AttemptAdmission, error) {
	return func(ctx context.Context, id, revision string) (int, modelcheckprobe.AttemptAdmission, error) {
		c := holder.Load()
		if c == nil || c.chain == nil || c.chain.engine == nil || c.chain.engine.Concurrency == nil {
			return 0, nil, errors.New("账户容量服务不可用")
		}
		config, err := strconv.ParseInt(revision, 10, 64)
		if err != nil {
			return 0, nil, err
		}
		var limit, rpm int
		err = db.QueryRowContext(ctx, `SELECT concurrency_limit,rpm_limit FROM juhe_business.accounts
 WHERE id=$1 AND config_revision=$2 AND deleted_at IS NULL AND authorization_instance_source_account_id IS NULL`, id, config).Scan(&limit, &rpm)
		if err != nil {
			return 0, nil, err
		}
		return limit, func(ctx context.Context) (func(bool), error) {
			return acquireModelQualityAttempt(ctx, c.chain.engine.Concurrency, id, limit, rpm, redisAccountConcurrencySlotTTL)
		}, nil
	}
}

func acquireModelQualityAttempt(ctx context.Context, capacity gatewaydispatch.AccountConcurrencyStore, id string, limit, rpm int, hold time.Duration) (func(bool), error) {
	slot, err := capacity.TryAcquireAsync(ctx, id, limit, gatewaydispatch.AccountConcurrencyAcquireOptions{Lane: string(gatewayproto.LaneText), RPMLimit: rpm})
	if err != nil {
		return nil, err
	}
	if !slot.Acquired {
		return nil, modelcheckowner.ErrQualityCapacity
	}
	return func(completed bool) {
		if completed {
			slot.Release()
			return
		}
		// Local cancellation cannot prove that the upstream server stopped.
		time.AfterFunc(hold, slot.Release)
	}, nil
}
