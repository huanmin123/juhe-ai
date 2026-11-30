package gatewaydispatch

// w14e 覆盖率补强：usageheaders / capacity / shims / transport_urlpolicy /
// keymodelcapability / builtintools / errors 的剩余可达臂（第二批）。

import (
	"context"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

func gatewayaccounteffectsCapabilityKeyForW14E() gatewayaccounteffects.CapabilityKey {
	return gatewayaccounteffects.CapabilityKey{
		CredentialSourceAccountID: "w14e-km",
		KeyFingerprint:            "fp",
		ClientModel:               "gpt-x",
		ClientEndpointFamily:      "chat_completions",
		FinalUpstreamModel:        "gpt-x-up",
		UpstreamEndpointMode:      "chat_json",
		DispatchRevision:          3,
	}
}

func TestW14EParseIsoDateArms(t *testing.T) {
	if parseIsoDate("not-a-date") != nil {
		t.Fatal("invalid date must return nil")
	}
	if got := parseIsoDate("2026-01-02T03:04:05+0000"); got == nil {
		t.Fatal("loose ISO form must parse")
	}
	if got := parseIsoDate("2026-01-02T03:04:05Z"); got == nil {
		t.Fatal("strict ISO form must parse")
	}
}

func TestW14EShimsAndCapacityArms(t *testing.T) {
	// shims：媒体车道上限恒等于账户硬上限（nil policy 与带 policy 两分支一致）。
	if got := gatewayhotqualityEffectiveImageLaneConcurrencyLimit(5, nil); got != 5 {
		t.Fatalf("nil policy limit = %d", got)
	}
	policy := gatewayruntimecache.GroupSchedulingPolicy{DefaultSoftConcurrency: 2}
	if got := gatewayhotqualityEffectiveImageLaneConcurrencyLimit(9, &policy); got != 9 {
		t.Fatalf("policy limit = %d, want 硬上限 9", got)
	}

	// capacity：空 runtime key 跳过 + 取更小上限的合并分支。
	accounts := []AccountCandidate{
		{ID: "w14e-cap", ConcurrencyLimit: 7},
		{ID: "w14e-cap", ConcurrencyLimit: 3},
	}
	limits := GatewayAccountConcurrencyLimitsByAccountID(accounts)
	if _, ok := limits[""]; ok {
		t.Fatal("empty account id must be skipped")
	}
	if got := limits["w14e-cap"]; got != 3 {
		t.Fatalf("merged limit = %d", got)
	}
}

func TestW14EBuiltinToolsJSONValueEqualArms(t *testing.T) {
	if jsonValueEqual(func() {}, nil) {
		t.Fatal("unmarshalable input must not be equal")
	}
	if !jsonValueEqual(map[string]any{"a": 1.0}, map[string]any{"a": 1.0}) {
		t.Fatal("equal structures must compare equal")
	}
	if jsonValueEqual(map[string]any{"a": 1.0}, map[string]any{"a": 2.0}) {
		t.Fatal("different structures must not compare equal")
	}
}

func TestW14EKeyModelCapabilityArms(t *testing.T) {
	// 缺 model/family/fingerprint/revision 时返回 nil。
	bare := AccountCandidate{ID: "w14e-km"}
	if got := gatewayKeyModelCapabilityForRoute(bare, "", "chat", false); got != nil {
		t.Fatalf("empty model capability = %+v", got)
	}
	// 主探针匹配：health check 模型不一致直接 false。
	capability := gatewayaccounteffectsCapabilityKeyForW14E()
	probeAccount := AccountCandidate{ID: "w14e-km", HealthCheckModel: "gpt-x", HealthCheckEndpointMode: "chat_json"}
	if gatewayKeyModelRouteMatchesMainProbe(bare, "other-model", "chat_completions", false, capability) {
		t.Fatal("model mismatch must not match main probe")
	}
	if gatewayKeyModelRouteMatchesMainProbe(probeAccount, "gpt-x", "responses", false, capability) {
		t.Fatal("endpoint family mismatch must not match main probe")
	}
	// MergePermitLostSignal：nil lost 通道返回父 context。
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	if MergePermitLostSignal(parent, nil) != parent {
		t.Fatal("nil lost channel must return parent")
	}
	// lost 通道关闭后派生 context 取消。
	lost := make(chan struct{})
	derived := MergePermitLostSignal(parent, lost)
	close(lost)
	<-derived.Done()
}

func TestW14ETransportURLPolicyNilArms(t *testing.T) {
	var nilPolicy *ResolvedUpstreamURLPolicy
	if nilPolicy.Guard() != nil {
		t.Fatal("nil policy guard must be nil")
	}
	if _, err := nilPolicy.PrepareSafeUpstreamRequestURL(context.Background(), "http://example.com"); err != nil {
		t.Fatalf("nil policy passthrough = %v", err)
	}
	guardless := &ResolvedUpstreamURLPolicy{}
	if _, err := guardless.PrepareSafeUpstreamRequestURL(context.Background(), "http://example.com"); err != nil {
		t.Fatalf("guard-less passthrough = %v", err)
	}
}

func TestW14EProvenTransportPipeError(t *testing.T) {
	cause := &StartedBodyTransportError{Err: errorsNewW14E("pipe boom")}
	pipe := &NonStreamUpstreamBodyPipeError{Message: "pipe broke", OriginalError: cause}
	if !IsProvenUpstreamBodyTransportError(pipe) {
		t.Fatal("pipe error wrapping a started transport error must be proven")
	}
	if pipe.Error() != "pipe broke" {
		t.Fatalf("pipe error text = %q", pipe.Error())
	}
}
