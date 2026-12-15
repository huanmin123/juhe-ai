package main

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
)

var _ gatewaydispatch.PreparedAttemptAuditSink = chainAttemptAuditSink{}

type t382Catalog struct {
	w1gStubCatalogModels
	started chan struct{}
	release chan struct{}
}

func (m *t382Catalog) ListProviderModelCatalog(ctx context.Context, _ gatewayruntimecache.ModelCatalogListOptions) ([]gatewayruntimecache.ProviderModelCatalogItem, error) {
	close(m.started)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-m.release:
		return nil, nil
	}
}

// 只有目录数据源被阻塞。真实链面、同步定价和运行时缓存都必须允许当前请求
// 停止等待，而共享目录装载仍可按自身生命周期完成。
func TestT382ChainAuditPreparationRespectsContext(t *testing.T) {
	for _, cause := range []string{"cancel", "deadline"} {
		t.Run(cause, func(t *testing.T) {
			models := &t382Catalog{started: make(chan struct{}), release: make(chan struct{})}
			cache, err := gatewayruntimecache.New(models, gatewayruntimecache.Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer cache.Close()
			defer close(models.release)
			capture := gatewayusage.NewAuditCaptureContext(gatewayusage.AuditCaptureInput{
				TraceID: "t382", StartedAtMs: time.Now().UnixMilli(), TrafficSource: "gateway", Method: http.MethodPost, Path: "/v1/chat/completions", Model: "gpt-test",
				Settings:           gatewayusage.FixedAuditLogSettingsSource{Settings: gatewayusage.AuditLogSettings{Enabled: true}},
				SyncPricingAllowed: true, Pricing: newChainUsagePricingCatalog(cache),
			})
			defer capture.Cancel()
			var sink gatewaydispatch.PreparedAttemptAuditSink = chainAttemptAuditSink{capture: capture}
			d := 100 * time.Millisecond
			if cause == "cancel" {
				d = 5 * time.Second
			}
			ctx, cancel := context.WithTimeout(context.Background(), d)
			defer cancel()
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = sink.PrepareStartAttempt(ctx, gatewaydispatch.StartAttemptInput{Account: gatewaydispatch.AccountCandidate{ID: "a1", VendorCode: "gpt"}, Method: http.MethodPost, AttemptIndex: 1, UpstreamURL: "https://example.test"})
			}()
			select {
			case <-models.started:
			case <-time.After(2 * time.Second):
				t.Fatal("生产适配器未进入目录读取")
			}
			if cause == "cancel" {
				cancel()
			}
			select {
			case <-done:
				if ctx.Err() == nil {
					t.Fatal("未取消就提前退出了目录等待")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("取消后仍等待目录返回")
			}
		})
	}
}
