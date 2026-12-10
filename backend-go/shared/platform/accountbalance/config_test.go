package accountbalance

import (
	"strings"
	"testing"
)

func TestNormalizeConfigStrictDefaultsAndCustom(t *testing.T) {
	config, err := NormalizeConfig(map[string]any{"adapter": "builtin", "preferredBuiltinAdapter": "sub2api"})
	if err != nil {
		t.Fatal(err)
	}
	if config.IntervalMinutes != 5 || config.PreferredBuiltinAdapter != AdapterSub2API {
		t.Fatalf("unexpected builtin config: %#v", config)
	}
	custom, err := NormalizeConfig(map[string]any{
		"adapter":         "custom",
		"intervalMinutes": float64(10),
		"custom":          map[string]any{"path": "/balance", "remainingPointer": "/data/left~1balance", "divisor": "7.2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if custom.Custom == nil || custom.Custom.Path != "/balance" || custom.Custom.Divisor != "7.2" {
		t.Fatalf("unexpected custom config: %#v", custom)
	}
}

func TestNormalizeConfigRejectsAmbiguousOrUnknownFields(t *testing.T) {
	cases := []map[string]any{
		{"adapter": "builtin", "custom": map[string]any{}},
		{"adapter": "custom", "custom": map[string]any{"path": "/x", "remainingPointer": "/a", "totalPointer": "/b", "usedPointer": "/c"}},
		{"adapter": "custom", "custom": map[string]any{"path": "https://example.com/x", "remainingPointer": "/a"}},
		{"adapter": "custom", "custom": map[string]any{"path": "/x", "auth": "x-api-key", "remainingPointer": "/a"}},
		{"adapter": "builtin", "unexpected": true},
	}
	for _, input := range cases {
		if _, err := NormalizeConfig(input); err == nil {
			t.Fatalf("config must fail closed: %#v", input)
		}
	}
}

func TestValidateCapabilitySingleKey(t *testing.T) {
	// 账户多 key 退役（2026-12-10）：api_keys 池键不再是凭据契约的一部分
	// （原「多 Key 自动停用余额查询」分支删除），余额查询按账户唯一
	// api_key 判定。OAuth 账户拒绝臂已随账户类型维度退场删除
	//（PLAN-20261130T030430596Z）：只剩 API Key 一种账户形态。
	if keys := EffectiveAPIKeys(map[string]any{"api_keys": []any{"first", "second", "first"}}); len(keys) != 0 {
		t.Fatalf("池键必须被忽略: %#v", keys)
	}
	if _, err := ValidateCapability(CapabilityInput{Credentials: map[string]any{"api_keys": []any{"first", "second"}}}, true); err == nil || !strings.Contains(err.Error(), "一个有效的 API Key") {
		t.Fatalf("池键凭据必须按缺 Key 拒绝: %v", err)
	}
	decision, err := ValidateCapability(CapabilityInput{Credentials: map[string]any{"api_key": " solo "}}, true)
	if err != nil || !decision.Enabled {
		t.Fatalf("单 key 凭据必须启用: %#v %v", decision, err)
	}
}
