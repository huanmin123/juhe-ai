package gatewaydispatch

import (
	"context"
	"fmt"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

func proxyFailureOf(kind ProxyFailureKind, scope ProxyFailureScope) ProxyDispatchFailure {
	return ProxyDispatchFailure{
		Reason: ProxyFailureDispatchReason(kind, scope),
		Kind:   kind,
		Scope:  scope,
	}
}

// TestClearRecoverableProxyDispatchFailuresKeepsTerminalMemory 锁定整池可恢复
// 等待后的重扫只撤销连接级代理记忆：连接级失败可以在请求墙钟内重新解析/
// 拨号；握手/隧道拒绝与代理配置不可用是请求内终态，必须保留，否则同一请求
// 的后续重扫会再次真实出站。可恢复判定读取 Kind，不再依赖展示文案（T332）。
func TestClearRecoverableProxyDispatchFailuresKeepsTerminalMemory(t *testing.T) {
	keys := map[string]ProxyDispatchFailure{
		"profile:connect":    proxyFailureOf(ProxyFailureConnect, ProxyFailureScopeProxy),
		"profile:handshake":  proxyFailureOf(ProxyFailureHandshake, ProxyFailureScopeProxy),
		"profile:tunnel":     proxyFailureOf(ProxyFailureTunnel, ProxyFailureScopeProxy),
		"profile:configured": {Reason: "代理配置不可用", Kind: ProxyFailureNone},
	}
	clearRecoverableProxyDispatchFailures(keys)
	if _, ok := keys["profile:connect"]; ok {
		t.Fatalf("连接级代理记忆必须在可恢复重扫时撤销, got %v", keys)
	}
	for _, key := range []string{"profile:handshake", "profile:tunnel", "profile:configured"} {
		if _, ok := keys[key]; !ok {
			t.Fatalf("终态代理记忆不得被可恢复重扫清空, missing %s in %v", key, keys)
		}
	}
}

// TestTargetScopedProxyMemoryMatchesSameHostOnly 锁定 T323：代理到目标不可达
// 只跳过同代理 + 同目标 host 的账户，同代理不同上游 host 必须继续尝试。
func TestTargetScopedProxyMemoryMatchesSameHostOnly(t *testing.T) {
	profileID := "proxy-1"
	sameHost := AccountCandidate{ID: "a-1", BaseURL: "https://api.example.com/v1", ProxyProfileID: &profileID}
	otherHost := AccountCandidate{ID: "a-2", BaseURL: "https://other.example.com/v1", ProxyProfileID: &profileID}
	keys := map[string]ProxyDispatchFailure{}
	rememberProxyDispatchFailure(keys, sameHost,
		proxyFailureOf(ProxyFailureTunnel, ProxyFailureScopeTarget), "api.example.com")
	if len(keys) != 1 {
		t.Fatalf("目标级失败必须只写一条记忆, got %v", keys)
	}
	if failure, ok := failedProxyDispatchFailure(keys, sameHost, nil); !ok || failure.Reason != proxyDispatchReasonTarget {
		t.Fatalf("同代理同 host 必须命中记忆, got %+v ok=%v", failure, ok)
	}
	if _, ok := failedProxyDispatchFailure(keys, otherHost, nil); ok {
		t.Fatalf("同代理不同 host 不得命中目标级记忆")
	}
	// 目标 host 缺失时退化为代理级记忆，避免漏跳过。
	noBaseURL := AccountCandidate{ID: "a-3", ProxyProfileID: &profileID}
	rememberProxyDispatchFailure(keys, noBaseURL,
		proxyFailureOf(ProxyFailureTunnel, ProxyFailureScopeTarget), "")
	if failure, ok := failedProxyDispatchFailure(keys, noBaseURL, nil); !ok || failure.Reason != proxyDispatchReasonTarget {
		t.Fatalf("缺失目标 host 必须退化为代理级记忆, got %+v ok=%v", failure, ok)
	}
	// 代理级记忆必须覆盖所有 host。
	rememberProxyDispatchFailure(keys, sameHost,
		proxyFailureOf(ProxyFailureTunnel, ProxyFailureScopeProxy), "")
	if failure, ok := failedProxyDispatchFailure(keys, otherHost, nil); !ok || failure.Reason != proxyDispatchReasonTunnel {
		t.Fatalf("代理级记忆必须覆盖其他目标, got %+v ok=%v", failure, ok)
	}
}

// TestTargetScopedProxyMemoryUsesDriverPlannedHost 锁定 T328：读侧必须用
// 驱动规划的实际出站 host，而不是账户 BaseURL host。volcengine speech/ASR
// 由协议 builder 恒定改写为 openspeech.bytedance.com；写侧用实际拨号 URL，
// 读侧若只看 ark base_url 会漏掉同代理同目标去重。
func TestTargetScopedProxyMemoryUsesDriverPlannedHost(t *testing.T) {
	profileID := "proxy-speech"
	account := AccountCandidate{
		ID:             "a-speech",
		BaseURL:        "https://ark.cn-beijing.volces.com/api/v3",
		ProxyProfileID: &profileID,
	}
	engine := &Engine{Driver: &fakeDriver{urlByAccount: map[string][]string{
		account.ID: {"https://openspeech.bytedance.com/api/v3/tts/create"},
	}}}
	keys := map[string]ProxyDispatchFailure{}
	rememberProxyDispatchFailure(keys, account,
		proxyFailureOf(ProxyFailureTunnel, ProxyFailureScopeTarget), "openspeech.bytedance.com")

	if _, ok := failedProxyDispatchFailure(keys, account, nil); ok {
		t.Fatal("BaseURL host 与写入 host 不同时，读侧不得误命中（回归前提）")
	}
	hosts, ok := engine.proxyDispatchTargetHostsFor(context.Background(), &gatewaypreauth.GatewayRequest{}, account)
	if !ok || len(hosts) != 1 || hosts[0] != "openspeech.bytedance.com" {
		t.Fatalf("驱动规划 host = %v ok=%v, want [openspeech.bytedance.com]", hosts, ok)
	}
	attempt, failure := engine.SkipAccountForFailedProxyDispatch(keys, account, hosts)
	if attempt == nil || failure.Reason != proxyDispatchReasonTarget {
		t.Fatalf("驱动改写 host 后必须命中目标级记忆, attempt=%+v failure=%+v", attempt, failure)
	}
	if !hasTargetScopedProxyFailure(keys, "profile:"+profileID) {
		t.Fatal("目标级条目必须被前缀扫描发现（避免无谓的驱动规划调用）")
	}
}

// TestFailedProxyDispatchMemoryIsBounded 锁定请求级代理记忆的防御上限。
func TestFailedProxyDispatchMemoryIsBounded(t *testing.T) {
	keys := map[string]ProxyDispatchFailure{}
	for index := 0; index < failedProxyDispatchKeysMax+10; index++ {
		profileID := fmt.Sprintf("proxy-%d", index)
		account := AccountCandidate{ID: fmt.Sprintf("a-%d", index), ProxyProfileID: &profileID}
		rememberProxyDispatchFailure(keys, account,
			proxyFailureOf(ProxyFailureTunnel, ProxyFailureScopeProxy), "")
	}
	if len(keys) != failedProxyDispatchKeysMax {
		t.Fatalf("代理记忆必须有界, got %d want %d", len(keys), failedProxyDispatchKeysMax)
	}
}
