package main

// T312：chainKeyModelAdmission 的 Prepare 装配级验证——派发入口不传 Logger
// 时注入组合根 slog，许可结算与释放失败在生产装配下同时可见于日志和指标。

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
)

type t312FailingReleaseStore struct {
	gatewayaccounteffects.KeyModelRuntimeStore
	err error
}

func (s t312FailingReleaseStore) ReleaseForeground(context.Context, gatewayaccounteffects.KeyModelForegroundPermit) (bool, error) {
	return false, s.err
}

func t312CmdMetricValue(t *testing.T, prefix string) float64 {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/__aisys__/metrics", nil)
	recorder := httptest.NewRecorder()
	gatewayusage.MetricsHandler().ServeHTTP(recorder, request)
	for _, line := range strings.Split(recorder.Body.String(), "\n") {
		if !strings.HasPrefix(line, prefix+" ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			break
		}
		value, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			t.Fatalf("解析指标 %q 失败: %v", line, err)
		}
		return value
	}
	t.Fatalf("指标序列缺失 %q:\n%s", prefix, recorder.Body.String())
	return 0
}

func TestChainKeyModelAdmissionInjectsProductionLoggerAndMetrics(t *testing.T) {
	stores := newChainKeyModelRuntimeStoreSelector("", "w2x-t312")
	store, err := stores.Select("memory")
	if err != nil {
		t.Fatalf("select memory key-model store: %v", err)
	}
	request := newW2CTestRequest(t, `{"model":"gpt-4o","stream":true}`)
	account := gatewayruntimecache.OpenAIAccountSecret{
		ID:               "w2x-t312-acc",
		DispatchRevision: int64PtrOf(1),
		ProtocolCode:     "openai",
		ProtocolVersion:  "v1",
	}
	route := gatewaydispatch.ResolveGatewayKeyModelAttemptCapability(request, account)
	if route == nil {
		t.Fatal("完整路由必须解析出 capability")
	}
	var logs bytes.Buffer
	admission := chainKeyModelAdmission{
		logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})),
	}
	// 派发入口不传 Logger：模拟 gatewaydispatch.Prepare 调用形态。
	preparation, err := admission.Prepare(context.Background(), t312FailingReleaseStore{
		KeyModelRuntimeStore: store,
		err:                  errors.New("redis release 失败"),
	}, gatewayaccounteffects.PrepareGatewayKeyModelAttemptInput{
		Route:         *route,
		RequestID:     "req-w2x-t312",
		AttemptID:     "att-w2x-t312",
		FailureBudget: gatewayaccounteffects.NewGatewayKeyModelFailureBudget(),
		Scheduler:     gatewayaccounteffects.NewManualScheduler(),
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if preparation.Status != gatewayaccounteffects.AttemptPreparationAdmitted || preparation.Attempt == nil {
		t.Fatalf("preparation = %+v，want admitted + attempt", preparation)
	}

	const settlementPrefix = `juhe_ai_gateway_key_model_permit_settlements_total{outcome="complete_success",service="juhe-ai"}`
	const failurePrefix = `juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="release_failed"}`
	beforeSettlement := t312CmdMetricValue(t, settlementPrefix)
	beforeFailure := t312CmdMetricValue(t, failurePrefix)

	if err := preparation.Attempt.ReportCompleteSuccess(context.Background()); err != nil {
		t.Fatalf("ReportCompleteSuccess: %v", err)
	}
	if got := t312CmdMetricValue(t, settlementPrefix); got != beforeSettlement+1 {
		t.Fatalf("生产装配结算计数未增加: before=%v after=%v", beforeSettlement, got)
	}
	if got := t312CmdMetricValue(t, failurePrefix); got != beforeFailure+1 {
		t.Fatalf("生产装配释放失败计数未增加: before=%v after=%v", beforeFailure, got)
	}
	logText := logs.String()
	if !strings.Contains(logText, "foreground_permit_release_failed") {
		t.Fatalf("生产装配未注入 Logger，释放失败日志缺失:\n%s", logText)
	}
	if !strings.Contains(logText, "redis release 失败") {
		t.Fatalf("释放失败告警缺少原始错误:\n%s", logText)
	}
}
