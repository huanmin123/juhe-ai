package accounts

// TestBug0162ImportSourceBaseURLSSRFMatrix recovered from the multi-key
// retirement batch: the import-source base_url SSRF negative matrix
// (safeSourceBaseURL -> assertSafeUpstreamBaseURL, mirroring the Node
// safeBaseUrl adapter hook) guards retained import behavior. The original
// file bug0162_revalidate_test.go also carried API-key-pool revalidate route
// tests; those were part of the retired multi-key mechanism and are not
// restored here.

import (
	"strings"
	"sync"
	"testing"
)

// TestBug0162ImportSourceBaseURLSSRFMatrix pins the safeSourceBaseURL ->
// assertSafeUpstreamBaseURL handover: loopback, private, link-local, reserved
// and wrong-scheme source base URLs are refused (the Node safeBaseUrl adapter
// hook counts one ignored field and the caller skips the record); the public
// upstream passes.
func TestBug0162ImportSourceBaseURLSSRFMatrix(t *testing.T) {

	// 2026-09-19 决策：默认放行私网上游；本测试验证 opt-in 限制模式，
	// 显式恢复限制并重置惰性缓存。
	t.Setenv("JUHE_AI_ALLOW_PRIVATE_UPSTREAM_BASE_URLS", "false")
	upstreamSecurityOnce = sync.Once{}
	t.Cleanup(func() { upstreamSecurityOnce = sync.Once{} })
	unsafe := []string{
		"http://127.0.0.1:9/v1",
		"http://10.1.2.3/v1",
		"http://172.16.0.9/v1",
		"http://172.31.255.255/v1",
		"http://192.168.1.1/v1",
		"http://169.254.169.254/latest/meta-data",
		"http://0.0.0.0/v1",
		"http://[::1]/v1",
		"http://[::ffff:127.0.0.1]/v1",
		"ftp://api.openai.com/v1",
	}
	for _, value := range unsafe {
		state := &adapterState{Source: emptySourceSummary(importSourceNewAPI)}
		if safeSourceBaseURL(value, state) {
			t.Fatalf("unsafe source base url accepted: %s", value)
		}
		if state.Source.IgnoredFields != 1 {
			t.Fatalf("%s: ignoredFields = %d, want 1", value, state.Source.IgnoredFields)
		}
	}
	state := &adapterState{Source: emptySourceSummary(importSourceNewAPI)}
	if !safeSourceBaseURL(defaultOpenAIBaseURL, state) {
		t.Fatal("public upstream base url must pass")
	}
	if state.Source.IgnoredFields != 0 {
		t.Fatalf("ignoredFields = %d, want 0", state.Source.IgnoredFields)
	}

	// Adapter-level wiring: a NewAPI channel record with a loopback base_url
	// is skipped with the upstream policy message instead of being accepted.
	state = &adapterState{Source: emptySourceSummary(importSourceNewAPI)}
	adaptChannelSource([]any{map[string]any{
		"type":     "openai",
		"key":      "sk-channel-1",
		"base_url": "http://127.0.0.1:9/v1",
		"name":     "loopback",
	}}, importSourceNewAPI, state)
	if state.Source.Accepted != 0 || state.Source.Skipped != 1 {
		t.Fatalf("adapter outcome: accepted=%d skipped=%d", state.Source.Accepted, state.Source.Skipped)
	}
	joined := strings.Join(state.Source.Messages, "\n")
	if !strings.Contains(joined, "不符合上游地址策略") {
		t.Fatalf("skip messages: %v", state.Source.Messages)
	}
}
