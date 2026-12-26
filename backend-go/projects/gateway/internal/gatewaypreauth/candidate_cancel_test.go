package gatewaypreauth

import (
	"context"
	"errors"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

type cancelProbeCache struct {
	*fakeRuntimeCache
	read func(context.Context, string)
}

func (c *cancelProbeCache) ListCachedOpenAIAccountsForGroupAsync(ctx context.Context, group, _ string, _ gatewayruntimecache.CachedOpenAIAccountsForGroupOptions) ([]gatewayruntimecache.OpenAIAccountSecret, error) {
	c.read(ctx, "cached:"+group)
	return nil, nil
}

func (c *cancelProbeCache) ListFreshOpenAIAccountsForGroupAsync(ctx context.Context, group, _ string, _ gatewayruntimecache.CachedOpenAIAccountsForGroupOptions) ([]gatewayruntimecache.OpenAIAccountSecret, error) {
	c.read(ctx, "fresh:"+group)
	return nil, nil
}

func (c *cancelProbeCache) ListRecoverableUnavailableOpenAIAccountsForGroupAsync(ctx context.Context, group, _ string, _ gatewayruntimecache.CachedOpenAIAccountsForGroupOptions, _ *int64) ([]gatewayruntimecache.OpenAIAccountSecret, error) {
	c.read(ctx, "cool:"+group)
	return []gatewayruntimecache.OpenAIAccountSecret{{ID: "cool"}}, nil
}

type cancelProbeWait func(context.Context, RecoverableWaitInput) error

func (w cancelProbeWait) WaitForRecoverableUnavailableState(ctx context.Context, in RecoverableWaitInput) error {
	return w(ctx, in)
}

func TestCandidateLoadersStopOnRequestCancellation(t *testing.T) {
	row := &gatewayruntimecache.GatewayAPIKeyRow{GroupBindings: []gatewayruntimecache.GatewayAPIKeyGroupBindingRow{
		{GroupID: "pool", GroupKind: "super", MemberGroupIDs: []string{"a", "b"}},
	}}
	for _, tc := range []struct {
		name  string
		model bool
		stop  string
		want  int
	}{
		{"cancel_before_model", true, "before", 0},
		{"cancel_during_model_fanout", true, "cached:a", 1},
		{"cancel_before_empty_pool", false, "before", 0},
		{"cancel_during_refresh", false, "fresh:a", 1},
		{"cancel_during_cooldown", false, "cool:a", 3},
		{"cancel_before_wait", false, "cool:b", 4},
		{"cancel_in_wait", false, "wait", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var reads int
			cache := &cancelProbeCache{fakeRuntimeCache: whRuntimeCacheFor(nil), read: func(got context.Context, key string) {
				if got.Done() != ctx.Done() || got.Err() != nil {
					t.Fatalf("invalid request context at %s", key)
				}
				reads++
				if key == tc.stop {
					cancel()
				}
			}}
			s, _, _ := newTestService(t, func(s *Service) { s.RuntimeCache = cache })
			s.Recoverable = cancelProbeWait(func(got context.Context, in RecoverableWaitInput) error {
				if got.Done() != ctx.Done() || tc.stop != "wait" {
					t.Fatal("unexpected wait")
				}
				cancel()
				if !errors.Is(in.Refresh(got), context.Canceled) || in.IsReady(got) {
					t.Fatal("refresh ignored cancellation")
				}
				if _, ok := in.NextRetryAfterMs(got); ok {
					t.Fatal("unexpected retry")
				}
				return nil // 即使等待器报告就绪，也不能在已取消的请求上启动最终复读。
			})
			if tc.stop == "before" {
				cancel()
			}
			var err error
			if tc.model {
				_, err = candidateLoader(ctx, s, &PreflightOptions{}, nil, row, "pool", "sys")("m", "chat")
			} else {
				_, err = recoverableLoader(ctx, s, &PreflightOptions{}, nil, row, recoveryInput{
					req: whNewRequest("POST", "/v1/chat/completions"), systemAccountID: "sys", groupID: "pool", signal: ctx,
					serverRetryBudget: NewServerRetryBudget(5000, newFakeClock(1_700_000_000_000)),
				})()
			}
			if !errors.Is(err, context.Canceled) || reads != tc.want {
				t.Fatalf("reads=%d want=%d err=%v", reads, tc.want, err)
			}
		})
	}
}
