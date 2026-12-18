package accounts

// w13g 余额草稿完整流补测。（原"归还授权完整流"臂随授权大简化退役删除：
// accounts 自面的 ReturnAuthorizationInstance 读链与
// SetAuthorizationGrantReturner 端口已卸载，归还契约由 authz 域
// my-authorization-sources/{sourceId}/return 路由承载，w13g2 路由测试钉值。）

import (
	"context"
	"strings"
	"testing"
)

func TestW13GPrepareBalanceDraftFullFlow(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	access := AccessScope{ViewerID: adminID}

	// API Key 草稿：唯一连接由 vendor 默认 preset 派生；supportedModels 混合
	// 数组只保留非空字符串；草稿池-only，无直接代理指针。
	row, err := env.store.prepareBalanceDraft(context.Background(), map[string]any{
		"groupId": "grp-default-" + adminID, "providerCode": "gpt",
		"credentials":     map[string]any{"api_key": "sk-w13g-x", "base_url": "https://api.openai.com/v1"},
		"supportedModels": []any{"gpt-4o-mini", " ", 1},
	}, access)
	if err != nil || row == nil {
		t.Fatalf("API Key 草稿：%v %v", row, err)
	}
	if len(row.supportedModels) != 1 || row.supportedModels[0] != "gpt-4o-mini" {
		t.Fatalf("草稿支持模型归一：%+v", row.supportedModels)
	}
	if row.credentials["base_url"] != "https://api.openai.com/v1" {
		t.Fatalf("草稿 base_url：%v", row.credentials["base_url"])
	}
	if row.proxyProfileID != nil {
		t.Fatalf("无池草稿不应有直接代理指针：%v", row.proxyProfileID)
	}
	// 已退役的直接代理入参（含 null）显式定制拒绝。
	if _, err := env.store.prepareBalanceDraft(context.Background(), map[string]any{
		"groupId": "grp-default-" + adminID, "providerCode": "gpt",
		"credentials":    map[string]any{"api_key": "sk-w13g-x", "base_url": "https://api.openai.com/v1"},
		"proxyProfileId": "proxy-w13g-x",
	}, access); err == nil || !strings.Contains(err.Error(), "账户仅支持绑定代理池（proxyPoolId）") {
		t.Fatalf("proxyProfileId 应被定制拒绝：%v", err)
	}
	// api_key 坏凭据传播。
	if _, err := env.store.prepareBalanceDraft(context.Background(), map[string]any{
		"groupId": "grp-default-" + adminID, "providerCode": "gpt",
		"credentials": map[string]any{"api_key": " ", "base_url": "https://api.example.com"},
	}, access); err == nil || !strings.Contains(err.Error(), "API Key不能为空") {
		t.Fatalf("坏凭据：%v", err)
	}
}
