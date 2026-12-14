package accounts

// T358：父行列表与父详情的代理名称投影单测（纯函数臂）。父行绑定存在
// canonical shared_config（JSON），名称/类型/启用态由 listFamilyCandidates /
// loadFamilyDetailRow 的 proxy_pools / proxy_profiles JOIN 取数（与子行同一
// 取数途径，真实 PG 门控见 pgkit_test.go）；本文件锁定投影语义：
// 名称可得 → 与子行同名的名称字段回显；绑定指向已删除池/档案（JOIN 落空）
// → 名称字段缺席、ID 保留、不崩溃；未绑定 → 不写任何名称字段。

import (
	"database/sql"
	"testing"
)

func nullBool(value bool) sql.NullBool { return sql.NullBool{Bool: value, Valid: true} }

func TestFamilyListItemProxyNameProjection(t *testing.T) {
	base := familyListRow{
		id: "fam-t358", name: "父账户", providerCode: "gpt",
		protocolFamily: "openai", capabilityDomain: "chat",
		familyTier: 1, configRevision: 3, systemAccountID: "sys-t358",
	}

	t.Run("绑定代理池时回显池名", func(t *testing.T) {
		row := base
		row.sharedConfig = `{"proxyPoolId":"pool-t358"}`
		poolName := "t358-池"
		row.familyPoolName.String = poolName
		row.familyPoolName.Valid = true
		row.familyPoolEnabled.Bool = true
		row.familyPoolEnabled.Valid = true

		item := buildFamilyListItem(&row)
		if item.ProxyTargetType == nil || *item.ProxyTargetType != "pool" {
			t.Fatalf("池绑定应写 proxyTargetType=pool：%v", item.ProxyTargetType)
		}
		if item.ProxyPoolID == nil || *item.ProxyPoolID != "pool-t358" {
			t.Fatalf("池 ID 应保留：%v", item.ProxyPoolID)
		}
		if item.ProxyPoolName == nil || *item.ProxyPoolName != poolName {
			t.Fatalf("父行应回显池名：%v", item.ProxyPoolName)
		}
		if item.ProxyPoolEnabled == nil || !*item.ProxyPoolEnabled {
			t.Fatalf("父行应回显池启用态：%v", item.ProxyPoolEnabled)
		}
		if item.ProxyProfileName != nil {
			t.Fatalf("池绑定不应写档案名称：%v", item.ProxyProfileName)
		}
	})

	t.Run("绑定代理档案时回显名称与类型", func(t *testing.T) {
		row := base
		row.sharedConfig = `{"proxyProfileId":"proxy-t358"}`
		profileName := "t358-代理"
		row.familyProfileName.String = profileName
		row.familyProfileName.Valid = true
		row.familyProfileType.String = "http"
		row.familyProfileType.Valid = true
		row.familyProfileEnabled.Bool = false
		row.familyProfileEnabled.Valid = true

		item := buildFamilyListItem(&row)
		if item.ProxyTargetType == nil || *item.ProxyTargetType != "profile" {
			t.Fatalf("档案绑定应写 proxyTargetType=profile：%v", item.ProxyTargetType)
		}
		if item.ProxyProfileID == nil || *item.ProxyProfileID != "proxy-t358" {
			t.Fatalf("档案 ID 应保留：%v", item.ProxyProfileID)
		}
		if item.ProxyProfileName == nil || *item.ProxyProfileName != profileName {
			t.Fatalf("父行应回显代理名称：%v", item.ProxyProfileName)
		}
		if item.ProxyProfileType == nil || *item.ProxyProfileType != "http" {
			t.Fatalf("父行应回显代理类型：%v", item.ProxyProfileType)
		}
		if item.ProxyProfileEnabled == nil || *item.ProxyProfileEnabled {
			t.Fatalf("父行应回显代理启用态：%v", item.ProxyProfileEnabled)
		}
		if item.ProxyPoolName != nil {
			t.Fatalf("档案绑定不应写池名：%v", item.ProxyPoolName)
		}
	})

	t.Run("绑定指向已删除池时名称缺席不崩溃", func(t *testing.T) {
		row := base
		row.sharedConfig = `{"proxyPoolId":"pool-gone"}`

		item := buildFamilyListItem(&row)
		if item.ProxyPoolID == nil || *item.ProxyPoolID != "pool-gone" {
			t.Fatalf("池 ID 应保留：%v", item.ProxyPoolID)
		}
		if item.ProxyPoolName != nil || item.ProxyPoolEnabled != nil {
			t.Fatalf("名称不可得时应缺席：%v / %v", item.ProxyPoolName, item.ProxyPoolEnabled)
		}
	})

	t.Run("未绑定时名称字段缺席", func(t *testing.T) {
		row := base
		item := buildFamilyListItem(&row)
		if item.ProxyTargetType != nil || item.ProxyProfileID != nil || item.ProxyPoolID != nil {
			t.Fatalf("未绑定不应写代理目标：%v", item.ProxyTargetType)
		}
		if item.ProxyProfileName != nil || item.ProxyPoolName != nil {
			t.Fatalf("未绑定不应写名称：%v / %v", item.ProxyProfileName, item.ProxyPoolName)
		}
	})
}

func TestFamilyDetailProxyNameProjection(t *testing.T) {
	t.Run("shared 带代理档案 ID 时回显名称", func(t *testing.T) {
		row := &familyPatchParent{
			id: "fam-t358", name: "父账户", providerCode: "gpt",
			protocolFamily: "openai", capabilityDomain: "chat",
			configRevision:       2,
			sharedConfig:         `{"proxyProfileId":"proxy-t358"}`,
			familyProfileName:    nullString("t358-代理"),
			familyProfileType:    nullString("socks5"),
			familyProfileEnabled: nullBool(false),
		}

		detail := buildFamilyDetail(row, 2)
		if detail.Shared.ProxyProfileName == nil || *detail.Shared.ProxyProfileName != "t358-代理" {
			t.Fatalf("父详情应回显代理名称：%v", detail.Shared.ProxyProfileName)
		}
		if detail.Shared.ProxyProfileType == nil || *detail.Shared.ProxyProfileType != "socks5" {
			t.Fatalf("父详情应回显代理类型：%v", detail.Shared.ProxyProfileType)
		}
		if detail.Shared.ProxyProfileEnabled == nil || *detail.Shared.ProxyProfileEnabled {
			t.Fatalf("父详情应回显代理启用态：%v", detail.Shared.ProxyProfileEnabled)
		}
	})

	t.Run("shared 带代理池 ID 时回显池名", func(t *testing.T) {
		row := &familyPatchParent{
			id: "fam-t358", name: "父账户", providerCode: "gpt",
			protocolFamily: "openai", capabilityDomain: "chat",
			configRevision: 2,
			sharedConfig:   `{"proxyPoolId":"pool-t358"}`,
			familyPoolName: nullString("t358-池"),
		}

		detail := buildFamilyDetail(row, 2)
		if detail.Shared.ProxyPoolName == nil || *detail.Shared.ProxyPoolName != "t358-池" {
			t.Fatalf("父详情应回显池名：%v", detail.Shared.ProxyPoolName)
		}
	})

	t.Run("名称不可得时字段为空", func(t *testing.T) {
		row := &familyPatchParent{
			id: "fam-t358", name: "父账户", providerCode: "gpt",
			protocolFamily: "openai", capabilityDomain: "chat",
			configRevision: 2,
			sharedConfig:   `{"proxyPoolId":"pool-gone"}`,
		}

		detail := buildFamilyDetail(row, 2)
		if detail.Shared.ProxyPoolName != nil {
			t.Fatalf("名称不可得时池名应缺席：%v", detail.Shared.ProxyPoolName)
		}
		if detail.Shared.ProxyPoolID != "pool-gone" {
			t.Fatalf("池 ID 应保留：%q", detail.Shared.ProxyPoolID)
		}
	})

	t.Run("未绑定时名称字段为空", func(t *testing.T) {
		row := &familyPatchParent{
			id: "fam-t358", name: "父账户", providerCode: "gpt",
			protocolFamily: "openai", capabilityDomain: "chat",
			configRevision: 2,
		}

		detail := buildFamilyDetail(row, 2)
		if detail.Shared.ProxyProfileName != nil || detail.Shared.ProxyPoolName != nil {
			t.Fatalf("未绑定时名称应缺席：%v / %v", detail.Shared.ProxyProfileName, detail.Shared.ProxyPoolName)
		}
	})
}
