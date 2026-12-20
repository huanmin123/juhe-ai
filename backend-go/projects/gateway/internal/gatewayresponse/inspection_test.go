package gatewayresponse

import (
	"encoding/json"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

func TestInspectionProtocolErrorCodes(t *testing.T) {
	input := HandleUpstreamResponseInput{
		ClientStrategy: &ClientStrategyView{InterpretSemantics: true},
		ResponseInspectionPolicies: []gatewayruntimecache.ResponseInspectionPolicySummary{
			{ID: "default_gpt_cyber_policy", DefaultRule: true, Enabled: true, Priority: 6, ProtocolCode: "openai",
				Match: gatewayruntimecache.ResponseInspectionPolicyMatch{ErrorCodes: []string{"cyber_policy"}}, Action: "retry_no_avoidance"},
			{ID: "custom", Enabled: true, Priority: 99, ProtocolCode: "openai",
				Match: gatewayruntimecache.ResponseInspectionPolicyMatch{ErrorCodes: []string{"custom_error"}}, Action: "retry_next_account"},
		},
	}
	for _, vendor := range []string{"generic", "gpt", "deepseek", ""} {
		input.Account = OpenAIAccountView{Account: gatewayruntimecache.OpenAIAccountSecret{ProtocolCode: "openai", VendorCode: vendor}}
		policies := input.effectiveInspectionPolicies()
		for code, want := range map[string]string{"custom_error": "custom", "cyber_policy": "default_gpt_cyber_policy", "other_cyber_policy": ""} {
			match := MatchRuntimeResponseInspectionPolicy(gatewayproto.SemanticFrame{FrameType: gatewayproto.FrameTypeError, ErrorCode: code}, policies, nil)
			if (want == "" && match != nil) || (want != "" && (match == nil || match.Policy.ID != want)) {
				t.Fatalf("vendor=%q code=%q want=%q match=%+v", vendor, code, want, match)
			}
		}
	}
}

func TestResolveRuntimeResponseInspectionPoliciesOrdering(t *testing.T) {
	policies := ResolveRuntimeResponseInspectionPolicies("openai",
		[]AccountResponseInspectionRule{
			{Name: "account-rule", Enabled: true, Priority: 5, Action: "retry_next_account"},
		},
		[]gatewayruntimecache.ResponseInspectionPolicySummary{
			{ID: "mgmt_b", Enabled: true, Priority: 1, ProtocolCode: "openai", Action: "retry_next_account"},
			{ID: "mgmt_a", Enabled: true, Priority: 1, ProtocolCode: "openai", Action: "retry_next_account"},
			{ID: "mgmt_other_protocol", Enabled: true, ProtocolCode: "anthropic", Action: "retry_next_account"},
		},
	)
	if len(policies) != 3 {
		t.Fatalf("policies = %+v", policies)
	}
	// 账户规则优先，同优先级管理策略按 ID 升序。
	if policies[0].ID != "account_rule_1" || policies[1].ID != "mgmt_a" || policies[2].ID != "mgmt_b" {
		t.Fatalf("order = %v %v %v", policies[0].ID, policies[1].ID, policies[2].ID)
	}
	if policies[0].Source != PolicySourceAccount || policies[1].Source != PolicySourceManagement {
		t.Fatalf("sources = %q %q", policies[0].Source, policies[1].Source)
	}
	if policies[0].ExecutionMode != "enforce" || policies[0].AccountSwitch != "request_next_account" || !policies[0].RetryEnabled {
		t.Fatalf("account runtime = %+v", policies[0])
	}
}

// TestResolvePolicyRuntimeActions 对齐 Node responseInspectionPolicyActionRuntime
// 的六值 switch（repository.ts:930-950，词面映射：intercept→enforce、
// none→零值、pass→passthrough）与 default 回退。
func TestResolvePolicyRuntimeActions(t *testing.T) {
	cases := []struct {
		name   string
		action string
		want   PolicyRuntime
	}{
		{"observe", "observe", PolicyRuntime{ExecutionMode: "dry_run", DataHandling: "passthrough"}},
		{"drop_event", "drop_event", PolicyRuntime{ExecutionMode: "enforce", DataHandling: "discard_event"}},
		{"retry_no_avoidance", "retry_no_avoidance", PolicyRuntime{ExecutionMode: "enforce", DataHandling: "replace_with_failure", RetryEnabled: true}},
		{"retry_next_account", "retry_next_account", PolicyRuntime{ExecutionMode: "enforce", DataHandling: "replace_with_failure", RetryEnabled: true, AccountSwitch: "request_next_account"}},
		{"avoid_account_ttl", "avoid_account_ttl", PolicyRuntime{ExecutionMode: "enforce", DataHandling: "replace_with_failure", RetryEnabled: true, AccountSwitch: "avoid_account_ttl"}},
		{"avoid_upstream_bucket_ttl", "avoid_upstream_bucket_ttl", PolicyRuntime{ExecutionMode: "enforce", DataHandling: "replace_with_failure", RetryEnabled: true, AccountSwitch: "avoid_upstream_bucket_ttl"}},
		{"runtime_avoidance (Go 扩展动作)", "runtime_avoidance", PolicyRuntime{ExecutionMode: "enforce", DataHandling: "replace_with_failure", RetryEnabled: true, AccountState: "runtime_avoidance"}},
		{"unknown 回退 enforce/replace_with_failure", "mystery", PolicyRuntime{ExecutionMode: "enforce", DataHandling: "replace_with_failure"}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := ResolvePolicyRuntime(testCase.action)
			if got != testCase.want {
				t.Fatalf("ResolvePolicyRuntime(%q) = %+v, want %+v", testCase.action, got, testCase.want)
			}
		})
	}
}

// TestResolveRuntimeResponseInspectionPoliciesNewActions 验证 drop_event /
// retry_no_avoidance 经账户规则与管理策略两个调用点展开为新运行时字段。
func TestResolveRuntimeResponseInspectionPoliciesNewActions(t *testing.T) {
	policies := ResolveRuntimeResponseInspectionPolicies("openai",
		[]AccountResponseInspectionRule{
			{Name: "丢弃事件", Enabled: true, Priority: 1, Action: "drop_event"},
			{Name: "仅重试不规避", Enabled: true, Priority: 2, Action: "retry_no_avoidance"},
		},
		[]gatewayruntimecache.ResponseInspectionPolicySummary{
			{ID: "mgmt_drop", Enabled: true, Priority: 1, ProtocolCode: "openai", Action: "drop_event"},
		},
	)
	if len(policies) != 3 {
		t.Fatalf("policies = %+v", policies)
	}
	drop := policies[0]
	if drop.ID != "account_rule_1" || drop.Action != "drop_event" {
		t.Fatalf("drop policy = %+v", drop)
	}
	if drop.ExecutionMode != "enforce" || drop.DataHandling != "discard_event" ||
		drop.RetryEnabled || drop.AccountSwitch != "" || drop.AccountState != "" {
		t.Fatalf("drop_event runtime = %+v", drop)
	}
	retry := policies[1]
	if retry.ID != "account_rule_2" || retry.Action != "retry_no_avoidance" {
		t.Fatalf("retry policy = %+v", retry)
	}
	if retry.ExecutionMode != "enforce" || retry.DataHandling != "replace_with_failure" ||
		!retry.RetryEnabled || retry.AccountSwitch != "" || retry.AccountState != "" {
		t.Fatalf("retry_no_avoidance runtime = %+v", retry)
	}
	management := policies[2]
	if management.ID != "mgmt_drop" || management.Source != PolicySourceManagement ||
		management.DataHandling != "discard_event" || management.RetryEnabled {
		t.Fatalf("management drop_event runtime = %+v", management)
	}
}

func TestInspectResponseSemanticFramesActions(t *testing.T) {
	policy := RuntimeResponseInspectionPolicy{
		ID: "policy_1", Source: PolicySourceManagement, Name: "禁词", Enabled: true,
		ExecutionMode: "enforce", DataHandling: "replace_with_failure", RetryEnabled: false,
		Match: gatewayruntimecache.ResponseInspectionPolicyMatch{OutputTextIncludes: []string{"机密"}},
	}
	frames := []gatewayproto.SemanticFrame{
		{FrameType: gatewayproto.FrameTypeOutputTextDone, Transport: gatewayproto.TransportSSE,
			EndpointFamily: gatewayproto.EndpointFamilyChatCompletions, Text: "包含机密内容", VisibleOutput: true},
	}
	result := InspectResponseSemanticFrames(frames, []RuntimeResponseInspectionPolicy{policy}, false, "sse", nil)
	if result.Decision == nil {
		t.Fatal("expected decision")
	}
	if result.Decision.Action != "replace_with_failure" || result.Decision.TriggerPhase != "before_downstream_write" {
		t.Fatalf("decision = %+v", result.Decision)
	}
	if result.Decision.RewriteMessage != "响应命中检查策略：禁词" {
		t.Fatalf("rewrite message = %q（Node 取 frame.errorMessage ?? 命中提示）", result.Decision.RewriteMessage)
	}
	if result.Decision.MatchedField != "outputTextIncludes" || result.Decision.MatchedValue != "机密" {
		t.Fatalf("match = %+v", result.Decision)
	}

	// dry_run → 仅观察。
	policy.ExecutionMode = "dry_run"
	result = InspectResponseSemanticFrames(frames, []RuntimeResponseInspectionPolicy{policy}, false, "sse", nil)
	if result.Decision != nil || len(result.Observations) != 1 {
		t.Fatalf("dry_run result = %+v", result)
	}

	// discard_event 仅对 SSE 生效；JSON 传输降级 dry_run。
	policy.ExecutionMode = "enforce"
	policy.DataHandling = "discard_event"
	sseResult := InspectResponseSemanticFrames(frames, []RuntimeResponseInspectionPolicy{policy}, false, "sse", nil)
	if sseResult.Decision == nil || sseResult.Decision.Action != "discard_event" {
		t.Fatalf("sse discard result = %+v", sseResult)
	}
	// Node：discard_event 在 JSON 传输降级为 dry_run action；由于
	// executionMode 仍为 enforce，决策按拦截路径返回。
	jsonResult := InspectResponseSemanticFrames(frames, []RuntimeResponseInspectionPolicy{policy}, true, "json", nil)
	if jsonResult.Decision == nil || jsonResult.Decision.Action != "dry_run" {
		t.Fatalf("json discard-downgrade result = %+v", jsonResult)
	}
	if jsonResult.Decision.TriggerPhase != "after_downstream_write" {
		t.Fatalf("trigger phase = %q", jsonResult.Decision.TriggerPhase)
	}
	// dry_run executionMode 才是纯观察路径。
	observePolicy := policy
	observePolicy.ExecutionMode = "dry_run"
	observeResult := InspectResponseSemanticFrames(frames, []RuntimeResponseInspectionPolicy{observePolicy}, true, "json", nil)
	if observeResult.Decision != nil || len(observeResult.Observations) != 1 {
		t.Fatalf("observe result = %+v", observeResult)
	}
}

func TestInspectResponseSemanticFramesErrorMatch(t *testing.T) {
	policy := RuntimeResponseInspectionPolicy{
		ID: "default_openai_context_window_error", Source: PolicySourceSystemDefault, Name: "上下文超限",
		Enabled: true, ExecutionMode: "enforce", DataHandling: "replace_with_failure", RetryEnabled: true,
		AccountSwitch: "request_next_account",
		Match:         gatewayruntimecache.ResponseInspectionPolicyMatch{ErrorCodes: []string{"context_length_exceeded"}},
	}
	frames := []gatewayproto.SemanticFrame{
		{FrameType: gatewayproto.FrameTypeError, Transport: gatewayproto.TransportJSON,
			EndpointFamily: gatewayproto.EndpointFamilyChatCompletions,
			ErrorCode:      "context_length_exceeded", ErrorMessage: "上下文过长"},
	}
	result := InspectResponseSemanticFrames(frames, []RuntimeResponseInspectionPolicy{policy}, false, "json", &ResponseInspectionRuntimeContext{ClientProfile: "codex"})
	if result.Decision == nil {
		t.Fatal("expected decision")
	}
	if result.Decision.ReplayAuthority != "system_default_retry_next_account" {
		t.Fatalf("replay authority = %q", result.Decision.ReplayAuthority)
	}
	if result.Decision.Reason != "before_downstream_write_response_failure" {
		t.Fatalf("system default reason = %q", result.Decision.Reason)
	}
	payload := ResponseInspectionFailurePayloadForDecision(result.Decision, true)
	if payload.ErrorCode != gatewaypreauthRetryCode() || payload.Message != GatewayStreamClientRetryMessage {
		t.Fatalf("failure payload = %+v", payload)
	}
	payload = ResponseInspectionFailurePayloadForDecision(result.Decision, false)
	if payload.ErrorCode != "context_length_exceeded" {
		t.Fatalf("no-retry payload = %+v", payload)
	}
}

func gatewaypreauthRetryCode() string { return "upstream_retryable_error" }

func TestMatchRuntimeResponseInspectionPolicyCodexContractProvenance(t *testing.T) {
	policy := RuntimeResponseInspectionPolicy{
		ID: CodexCompactionContractPolicyID, Source: PolicySourceSystemDefault, Enabled: true,
		ExecutionMode: "enforce", DataHandling: "replace_with_failure",
		Match: gatewayruntimecache.ResponseInspectionPolicyMatch{ErrorCodes: []string{CodexCompactionContractMismatchErrorCode}},
	}
	contractFrame := gatewayproto.SemanticFrame{
		FrameType: gatewayproto.FrameTypeRawJSONPath,
		ErrorCode: CodexCompactionContractMismatchErrorCode,
	}
	if MatchRuntimeResponseInspectionPolicy(contractFrame, []RuntimeResponseInspectionPolicy{policy}, nil) == nil {
		t.Fatal("contract frame matches compaction policy")
	}
	plainFrame := gatewayproto.SemanticFrame{FrameType: gatewayproto.FrameTypeError, ErrorCode: CodexCompactionContractMismatchErrorCode}
	if MatchRuntimeResponseInspectionPolicy(plainFrame, []RuntimeResponseInspectionPolicy{policy}, nil) != nil {
		t.Fatal("non-contract frame must not match compaction policy")
	}
}

func TestJSONPathExists(t *testing.T) {
	var value any
	if err := json.Unmarshal([]byte(`{"output":[{"type":"compaction"}],"tool":{"enabled":true},"empty":{}}`), &value); err != nil {
		t.Fatal(err)
	}
	if !jsonPathExists(value, "output.0.type") {
		t.Fatal("nested array path exists")
	}
	if !jsonPathExists(value, "tool.enabled") {
		t.Fatal("bool true counts as meaningful")
	}
	if jsonPathExists(value, "output.5.type") {
		t.Fatal("out of range index")
	}
	if jsonPathExists(value, "missing.path") {
		t.Fatal("missing path")
	}
	if jsonPathExists(value, "") {
		t.Fatal("empty path")
	}
	if jsonPathExists(value, "empty") {
		t.Fatal("empty object has no meaningful value")
	}
}

func TestSnippetAround(t *testing.T) {
	snippet := snippetAround("前文上下文，这里是机密信息，这里是后文长内容补充补充补充", "机密")
	if snippet == "" || !containsString(snippet, "机密") {
		t.Fatalf("snippet = %q", snippet)
	}
	long := make([]rune, 300)
	for i := range long {
		long[i] = rune('字')
	}
	trimmed := snippetAround(string(long), "没有")
	if len([]rune(trimmed)) != textMatchSnippetChars {
		t.Fatalf("fallback snippet length = %d", len([]rune(trimmed)))
	}
}

// OpenAI 过载规则保留原 ID 和瞬态重试资格，其他协议不能命中。
func TestGptUpstreamErrorTypeRule(t *testing.T) {
	// 系统默认规则经运行时缓存合并后由 managementPolicies 传入；构造与本规则
	// 同上下文的清单（含通用 error 对象兜底，priority 2 靠后）。
	priority := 0
	priority2 := 2
	management := []gatewayruntimecache.ResponseInspectionPolicySummary{
		{ID: "default_gpt_upstream_error", DefaultRule: true, Enabled: true, Priority: priority,
			ProtocolCode: "openai",
			Match: gatewayruntimecache.ResponseInspectionPolicyMatch{
				ErrorTypes:            []string{"upstream_error", "server_error"},
				ErrorMessagesIncludes: []string{"overloaded"},
			},
			Action: "retry_no_avoidance"},
		{ID: "default_openai_error_object", DefaultRule: true, Enabled: true, Priority: priority2,
			ProtocolCode: "openai",
			Match:        gatewayruntimecache.ResponseInspectionPolicyMatch{JSONPathsExists: []string{"error"}},
			Action:       "retry_no_avoidance"},
	}
	frame := gatewayproto.SemanticFrame{
		FrameType:    gatewayproto.FrameTypeError,
		ErrorType:    "upstream_error",
		ErrorMessage: "Our servers are currently overloaded. Please try again later.",
	}
	policies := ResolveRuntimeResponseInspectionPolicies("openai", nil, management)
	matched := MatchRuntimeResponseInspectionPolicy(frame, policies, nil)
	if matched == nil || matched.Policy.ID != "default_gpt_upstream_error" {
		t.Fatalf("expected default_gpt_upstream_error, got %+v", matched)
	}
	decision := buildPolicyDecision(matched, false, matched.Policy.Action, nil)
	if !IsTransientPrecommitUpstreamFailureDecision(&decision) {
		t.Fatalf("decision 应获得原地重试资格: %+v", decision)
	}
	// 直连 OpenAI 官方账户：官方原生过载 type=server_error + 同文案 → 命中。
	official := gatewayproto.SemanticFrame{
		FrameType:    gatewayproto.FrameTypeError,
		ErrorType:    "server_error",
		ErrorMessage: "Our servers are currently overloaded. Please try again later.",
	}
	if hit := MatchRuntimeResponseInspectionPolicy(official, policies, nil); hit == nil || hit.Policy.ID != "default_gpt_upstream_error" {
		t.Fatalf("直连官方 server_error 过载应命中: %+v", hit)
	}
	// 官方原生 server_error 但非过载文案（真正内部错误）→ 不命中，避免误杀。
	otherOfficial := gatewayproto.SemanticFrame{
		FrameType:    gatewayproto.FrameTypeError,
		ErrorType:    "server_error",
		ErrorMessage: "The server had an error while processing your request.",
	}
	if hit := MatchRuntimeResponseInspectionPolicy(otherOfficial, policies, nil); hit != nil && hit.Policy.ID == "default_gpt_upstream_error" {
		t.Fatalf("官方非过载 server_error 不得命中: %+v", hit)
	}
	// 误杀防护：同为 upstream_error 但非过载文案（如配额/审核类）不命中本
	// 规则，落通用 error 对象兜底交客户端。
	nonOverload := gatewayproto.SemanticFrame{
		FrameType:    gatewayproto.FrameTypeError,
		ErrorType:    "upstream_error",
		ErrorMessage: "Insufficient quota",
	}
	if hit := MatchRuntimeResponseInspectionPolicy(nonOverload, policies, nil); hit != nil && hit.Policy.ID == "default_gpt_upstream_error" {
		t.Fatalf("非过载文案不得命中 gpt 过载规则: %+v", hit)
	}
	// 官方原生形态（直连官方账户）：type=server_error 无 code，命中 protocol
	// 级 errorTypes 瞬态规则（default_openai_transient_precommit_error_type）。
	officialFrame := gatewayproto.SemanticFrame{FrameType: gatewayproto.FrameTypeError, ErrorType: "server_error"}
	officialPolicies := ResolveRuntimeResponseInspectionPolicies("openai", nil, []gatewayruntimecache.ResponseInspectionPolicySummary{
		{ID: "default_openai_transient_precommit_error_type", DefaultRule: true, Enabled: true, Priority: priority,
			ProtocolCode: "openai",
			Match:        gatewayruntimecache.ResponseInspectionPolicyMatch{ClientProfiles: []string{"generic_openai"}, ErrorTypes: []string{"server_error"}},
			Action:       "retry_next_account"},
	})
	openAIProfileContext := &ResponseInspectionRuntimeContext{ClientProfile: "generic_openai"}
	officialMatched := MatchRuntimeResponseInspectionPolicy(officialFrame, officialPolicies, openAIProfileContext)
	if officialMatched == nil || officialMatched.Policy.ID != "default_openai_transient_precommit_error_type" {
		t.Fatalf("官方原生 server_error 应命中 errorTypes 瞬态规则: %+v", officialMatched)
	}
	// 两条规则同优先级，过载规则的 ID 排在通用 server_error 之前。
	gptMixed := ResolveRuntimeResponseInspectionPolicies("openai", nil, append(management, gatewayruntimecache.ResponseInspectionPolicySummary{
		ID: "default_openai_transient_precommit_error_type", DefaultRule: true, Enabled: true, Priority: priority,
		ProtocolCode: "openai",
		Match:        gatewayruntimecache.ResponseInspectionPolicyMatch{ClientProfiles: []string{"generic_openai"}, ErrorTypes: []string{"server_error"}},
		Action:       "retry_next_account"}))
	gptMixedMatched := MatchRuntimeResponseInspectionPolicy(official, gptMixed, openAIProfileContext)
	if gptMixedMatched == nil || gptMixedMatched.Policy.ID != "default_gpt_upstream_error" {
		t.Fatalf("OpenAI 过载帧应继续命中过载规则（原地重试）: %+v", gptMixedMatched)
	}
	otherPolicies := ResolveRuntimeResponseInspectionPolicies("anthropic", nil, management)
	otherMatched := MatchRuntimeResponseInspectionPolicy(frame, otherPolicies, nil)
	if otherMatched != nil && otherMatched.Policy.ID == "default_gpt_upstream_error" {
		t.Fatalf("其他协议不应命中 OpenAI 规则: %+v", otherMatched)
	}
}
