package main

import (
	"context"
	"errors"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/manualtest"
)

func verificationAdmission(composed *composition, store *accounts.Store) manualtest.VerificationAdmission {
	return func(ctx context.Context, task accounttest.ManualTestTaskRecord) (func(*accountquality.ProbeObservation), error) {
		if composed.chain == nil || composed.chain.engine == nil || composed.chain.engine.Concurrency == nil {
			return nil, errors.New("账户容量服务不可用")
		}
		limit, rpm, err := store.HealthVerificationLimits(ctx, task.AccountID, task.ExpectedConfigRevision)
		if err != nil {
			return nil, err
		}
		return acquireVerificationSlot(ctx, composed.chain.engine.Concurrency, task.AccountID, limit, rpm, redisAccountConcurrencySlotTTL)
	}
}

func acquireVerificationSlot(ctx context.Context, capacity gatewaydispatch.AccountConcurrencyStore, id string, limit, rpm int, hold time.Duration) (func(*accountquality.ProbeObservation), error) {
	slot, err := capacity.TryAcquireAsync(ctx, id, limit, gatewaydispatch.AccountConcurrencyAcquireOptions{
		Lane: string(gatewayproto.LaneText), RPMLimit: rpm,
	})
	if err != nil {
		return nil, err
	}
	if !slot.Acquired {
		if slot.RPMLimit > 0 && slot.RPMCurrent >= slot.RPMLimit {
			return nil, errors.New("账户每分钟请求次数已达上限，请稍后验证")
		}
		return nil, errors.New("账户并发已满，请稍后验证")
	}
	return func(obs *accountquality.ProbeObservation) {
		switch {
		case obs == nil || !obs.Evidence.HasRealUpstreamAttempt:
			slot.ReleaseUnused()
		case obs.Evidence.UpstreamCompleted:
			slot.Release()
		default:
			// 本地超时、断流、取消不能证明远端已停止。沿用账户槽租期
			// 作为保守回收窗口，期间该槽仍计入真实并发。
			time.AfterFunc(hold, slot.Release)
		}
	}, nil
}
