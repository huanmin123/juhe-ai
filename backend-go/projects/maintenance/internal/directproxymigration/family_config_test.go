package directproxymigration

import (
	"strings"
	"testing"
)

func TestInspectFamilySharedConfig(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want familySharedInfo
	}{
		{
			name: "nonempty profile and absent pool",
			raw:  `{"protocols":["chat_completions"],"proxyProfileId":"prof_1"}`,
			want: familySharedInfo{HasProfileKey: true, ProfileID: "prof_1"},
		},
		{
			name: "empty profile string",
			raw:  `{"proxyProfileId":""}`,
			want: familySharedInfo{HasProfileKey: true, ProfileEmpty: true},
		},
		{
			name: "null profile",
			raw:  `{"proxyProfileId":null}`,
			want: familySharedInfo{HasProfileKey: true, ProfileEmpty: true},
		},
		{
			name: "whitespace profile treated empty",
			raw:  `{"proxyProfileId":"   "}`,
			want: familySharedInfo{HasProfileKey: true, ProfileEmpty: true},
		},
		{
			name: "dual keys",
			raw:  `{"proxyProfileId":"prof_1","proxyPoolId":"pool_1"}`,
			want: familySharedInfo{HasProfileKey: true, ProfileID: "prof_1", HasPoolKey: true, PoolID: "pool_1"},
		},
		{
			name: "pool only",
			raw:  `{"proxyPoolId":"pool_1"}`,
			want: familySharedInfo{HasPoolKey: true, PoolID: "pool_1"},
		},
		{
			name: "empty pool",
			raw:  `{"proxyPoolId":""}`,
			want: familySharedInfo{HasPoolKey: true},
		},
		{
			name: "invalid profile type",
			raw:  `{"proxyProfileId":123}`,
			want: familySharedInfo{HasProfileKey: true, ProfileInvalid: true},
		},
		{
			name: "invalid pool type",
			raw:  `{"proxyPoolId":["x"]}`,
			want: familySharedInfo{HasPoolKey: true, PoolInvalid: true},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := inspectFamilySharedConfig(tc.raw)
			if err != nil {
				t.Fatalf("inspect err: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
	if _, err := inspectFamilySharedConfig(`[]`); err == nil {
		t.Fatal("非对象 shared_config 应报错")
	}
}

func TestRewriteFamilySharedConfigCanonicalOrderAndMapping(t *testing.T) {
	raw := `{
		"tags":["b","a"],
		"serviceTierOverride":"priority",
		"protocols":["chat_completions"],
		"proxyProfileId":"prof_mapped",
		"healthCheckModel":"gpt-5-mini",
		"backgroundProbeEnabled":false,
		"availabilitySchedule":{"enabled":true},
		"testProtocol":"chat_completions",
		"unknownLegacyKey":{"keep":true}
	}`
	got, err := rewriteFamilySharedConfig(raw, "proxy_pool_new", true)
	if err != nil {
		t.Fatalf("rewrite err: %v", err)
	}
	if strings.Contains(got, familySharedProxyProfileKey) {
		t.Fatalf("改写后仍含旧直连键: %s", got)
	}
	// canonical 键序：protocols, testProtocol, supportedModels(空省略),
	// healthCheckModel, proxyPoolId, tags, availabilitySchedule,
	// backgroundProbeEnabled, ... 未知键末尾。
	expected := `{"protocols":["chat_completions"],"testProtocol":"chat_completions","healthCheckModel":"gpt-5-mini","proxyPoolId":"proxy_pool_new","tags":["b","a"],"availabilitySchedule":{"enabled":true},"backgroundProbeEnabled":false,"serviceTierOverride":"priority","unknownLegacyKey":{"keep":true}}`
	if got != expected {
		t.Fatalf("canonical 输出不符:\n got = %s\nwant = %s", got, expected)
	}
	if !strings.Contains(got, `"proxyPoolId":"proxy_pool_new"`) {
		t.Fatal("映射后应写入 proxyPoolId")
	}
}

func TestRewriteFamilySharedConfigEmptyKeyDeletesWithoutMapping(t *testing.T) {
	for name, raw := range map[string]string{
		"empty": `{"protocols":["chat_completions"],"proxyProfileId":"","proxyPoolId":"pool_keep"}`,
		"null":  `{"proxyProfileId":null,"tags":["t"],"proxyPoolId":"pool_keep"}`,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := rewriteFamilySharedConfig(raw, "", false)
			if err != nil {
				t.Fatalf("rewrite err: %v", err)
			}
			if strings.Contains(got, familySharedProxyProfileKey) {
				t.Fatalf("空值旧键应被删除: %s", got)
			}
			if !strings.Contains(got, `"proxyPoolId":"pool_keep"`) {
				t.Fatalf("既有池键应保留: %s", got)
			}
		})
	}
	// 空值 poolId 按 omitempty 语义省略。
	got, err := rewriteFamilySharedConfig(`{"proxyProfileId":null,"proxyPoolId":""}`, "", false)
	if err != nil {
		t.Fatalf("rewrite err: %v", err)
	}
	if got != "{}" {
		t.Fatalf("空旧键+空池键 canonical 应为 {}，got %s", got)
	}
}

func TestRewriteFamilySharedConfigOmitsEmptyKnownFields(t *testing.T) {
	raw := `{"protocols":[],"testProtocol":"","supportedModels":null,"tags":[],"availabilitySchedule":null,"backgroundProbeEnabled":null,"errorPolicyRules":[],"proxyProfileId":"p"}`
	got, err := rewriteFamilySharedConfig(raw, "pool_x", true)
	if err != nil {
		t.Fatalf("rewrite err: %v", err)
	}
	if got != `{"proxyPoolId":"pool_x"}` {
		t.Fatalf("空字段应被省略，got %s", got)
	}
	// 指针布尔 false 非 nil，必须保留。
	got, err = rewriteFamilySharedConfig(`{"proxyProfileId":"p","backgroundProbeEnabled":false}`, "pool_x", true)
	if err != nil {
		t.Fatalf("rewrite err: %v", err)
	}
	if got != `{"proxyPoolId":"pool_x","backgroundProbeEnabled":false}` {
		t.Fatalf("false 指针布尔应保留，got %s", got)
	}
	// availabilitySchedule 标量 false 也保留（any 非 nil）。
	got, err = rewriteFamilySharedConfig(`{"proxyProfileId":"p","availabilitySchedule":false}`, "pool_x", true)
	if err != nil {
		t.Fatalf("rewrite err: %v", err)
	}
	if got != `{"proxyPoolId":"pool_x","availabilitySchedule":false}` {
		t.Fatalf("availabilitySchedule=false 应保留，got %s", got)
	}
}

func TestRewriteFamilySharedConfigRejectsInvalidProfileKey(t *testing.T) {
	if _, err := rewriteFamilySharedConfig(`{"proxyProfileId":{"x":1}}`, "pool", true); err == nil {
		t.Fatal("非字符串/非 null 旧键应拒绝改写")
	}
	if _, err := rewriteFamilySharedConfig(`{"proxyProfileId":"p"}`, "", true); err == nil {
		t.Fatal("映射到空池 ID 应报错")
	}
}
