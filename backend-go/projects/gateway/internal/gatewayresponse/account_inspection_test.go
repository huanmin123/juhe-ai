package gatewayresponse

import (
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

func accountInspectionInput(stream bool, id string, raw any) HandleUpstreamResponseInput {
	body := `{"id":"c1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"你好"},"finish_reason":"stop"}]}`
	contentType := "application/json"
	if stream {
		body = chatDeltaChunk + chatFinishChunk + chatDoneChunk
		contentType = "text/event-stream"
	}
	input, _ := newInputFixture(NewSliceUpstreamBody([]byte(body)), 200, map[string]string{"Content-Type": contentType})
	account := gatewayAccountFixtureValue()
	account.ID = id
	account.Credentials = map[string]any{"response_inspection_rules": raw}
	input.Account = OpenAIAccountView{Account: account}
	input.ClientStrategy = &ClientStrategyView{ClientProfile: "generic_openai", RetryPreCommitProtocolError: true}
	input.Deps = &FinalizationDeps{UsageRecords: &mockUsageRecords{}, AccountEffects: &mockAccountEffects{}, NowMs: func() int64 { return 1000 }}
	return input
}

func TestAccountInspectionByAttempt(t *testing.T) {
	rule := func(enabled bool, profile string) any {
		return map[string]any{
			"enabled": enabled, "name": "账户检查", "priority": float64(20), "action": "retry_next_account", "notes": "仅当前账户",
			"match": map[string]any{"outputTextIncludes": []any{"你好"}, "clientProfiles": []any{profile}},
		}
	}
	disabled := rule(false, "generic_openai")
	active := []any{disabled, rule(true, "generic_openai")}
	management := []gatewayruntimecache.ResponseInspectionPolicySummary{
		inspectionPolicyFixture("shared", "retry_next_account", gatewayruntimecache.ResponseInspectionPolicyMatch{OutputTextIncludes: []string{"你好"}}),
	}
	for _, transport := range []string{"json", "sse"} {
		for _, tc := range []struct {
			name, id string
			rules    any
			shared   []gatewayruntimecache.ResponseInspectionPolicySummary
			want     string
		}{
			{"only_account", "a", active, nil, "account_rule_2"},
			{"account_first", "a", active, management, "account_rule_2"},
			{"other_account", "b", nil, management, "shared"},
			{"disabled", "a", []any{disabled}, management, "shared"},
			{"profile_mismatch", "a", []any{rule(true, "codex")}, management, "shared"},
			{"disabled_only", "a", []any{disabled}, nil, ""},
			{"empty", "b", []any{}, nil, ""},
		} {
			t.Run(transport+"/"+tc.name, func(t *testing.T) {
				input := accountInspectionInput(transport == "sse", tc.id, tc.rules)
				input.ResponseInspectionPolicies = tc.shared
				handle := HandleNonStreamUpstreamResponse
				if transport == "sse" {
					handle = HandleStreamUpstreamResponse
				}
				result, err := handle(input)
				if err != nil {
					t.Fatal(err)
				}
				if tc.want == "" {
					if result.ResponseInspection != nil || result.RetryUpstream || result.ErrorPayload.Code != "" {
						t.Fatalf("unexpected interception: %+v", result)
					}
					return
				}
				decision := result.ResponseInspection
				if !result.RetryUpstream || !result.ExcludeCurrentAccount || decision == nil || decision.PolicyID != tc.want {
					t.Fatalf("want retry by %s, got retry=%v decision=%+v", tc.want, result.RetryUpstream, decision)
				}
				if tc.want != "shared" && (decision.PolicySource != PolicySourceAccount || decision.PolicyName != "账户检查" || decision.PolicyProtocolCode != "openai") {
					t.Fatalf("wrong account metadata: %+v", decision)
				}
			})
		}
	}
}

func TestAccountInspectionInvalidRulesCloseBody(t *testing.T) {
	for _, stream := range []bool{false, true} {
		input := accountInspectionInput(stream, "a", []any{map[string]any{"enabled": true, "match": "private-rule-text"}})
		body := newCountingBody(input.UpstreamResponse.Body)
		input.UpstreamResponse.Body = body
		handle := HandleNonStreamUpstreamResponse
		if stream {
			handle = HandleStreamUpstreamResponse
		}
		_, err := handle(input)
		if err == nil || strings.Contains(err.Error(), "private-rule-text") {
			t.Fatalf("stream=%v expected sanitized configuration error", stream)
		}
		body.assertReleasedExactlyOnce(t, "invalid response inspection rule")
	}
}

func TestAccountInspectionBufferGate(t *testing.T) {
	rule := map[string]any{
		"enabled": true, "name": "错误文案", "priority": float64(1), "action": "observe",
		"match": map[string]any{"errorMessageIncludes": []any{"overloaded"}},
	}
	for _, enabled := range []bool{true, false} {
		rule["enabled"] = enabled
		input := accountInspectionInput(false, "a", []any{rule})
		if err := input.loadAccountInspectionRules(); err != nil {
			t.Fatal(err)
		}
		if shouldBufferNonStreamJSONResponse(input) != enabled {
			t.Fatalf("incorrect buffering for enabled=%v", enabled)
		}
		if enabled && strings.Join(input.accountRules[0].Match.ErrorMessagesIncludes, ",") != "overloaded" {
			t.Fatal("errorMessageIncludes lost during projection")
		}
	}
}

func TestAccountInspectionRejectsInvalidStorage(t *testing.T) {
	rule := func(action string, match any) any {
		return map[string]any{"enabled": true, "name": "检查", "priority": float64(1), "match": match, "action": action}
	}
	for _, raw := range []any{
		"private-rule-text", make([]any, 21), []any{nil},
		[]any{rule("observe", nil)},
		[]any{rule("observe", map[string]any{"outputTextIncludes": []any{nil}})},
		[]any{rule("observe", map[string]any{"private-rule-text": []any{"x"}})},
		[]any{rule("unknown", map[string]any{"errorCodes": []any{"x"}})},
	} {
		input := accountInspectionInput(false, "a", raw)
		if err := input.loadAccountInspectionRules(); err == nil || strings.Contains(err.Error(), "private-rule-text") {
			t.Fatal("expected sanitized configuration error")
		}
	}
}
