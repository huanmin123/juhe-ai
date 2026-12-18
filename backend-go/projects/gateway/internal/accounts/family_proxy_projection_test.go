package accounts

// T358：父行列表与父详情的代理名称投影单测（纯函数臂）。父行绑定存在
// canonical shared_config（JSON，池-only），池名/启用态由 listFamilyCandidates /
// loadFamilyDetailRow 的 proxy_pools JOIN 取数（与子行同一取数途径）；本文件
// 锁定投影语义：名称可得 → 回显池字段；绑定指向已删除池（JOIN 落空）→ 名称
// 字段缺席、ID 保留、不崩溃；未绑定 → 不写任何名称字段；已退役的直连代理
// 旧键不回显任何字段。

import (
	"testing"
)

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
	})

	t.Run("旧直连代理 shared 键不再投影", func(t *testing.T) {
		row := base
		row.sharedConfig = `{"proxyProfileId":"proxy-t358"}`

		item := buildFamilyListItem(&row)
		if item.ProxyTargetType != nil || item.ProxyPoolID != nil || item.ProxyPoolName != nil ||
			item.ProxyPoolEnabled != nil {
			t.Fatalf("旧直连丙键不应投影池目标：%v", item.ProxyTargetType)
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
		if item.ProxyTargetType != nil || item.ProxyPoolID != nil {
			t.Fatalf("未绑定不应写代理目标：%v", item.ProxyTargetType)
		}
		if item.ProxyPoolName != nil {
			t.Fatalf("未绑定不应写名称：%v", item.ProxyPoolName)
		}
	})
}

func TestFamilyDetailProxyNameProjection(t *testing.T) {
	t.Run("shared 带旧直连代理 ID 时不回显任何字段", func(t *testing.T) {
		row := &familyPatchParent{
			id: "fam-t358", name: "父账户", providerCode: "gpt",
			protocolFamily: "openai", capabilityDomain: "chat",
			configRevision: 2,
			sharedConfig:   `{"proxyProfileId":"proxy-t358"}`,
		}

		detail := buildFamilyDetail(row, 2)
		if detail.Shared.ProxyPoolName != nil || detail.Shared.ProxyPoolID != "" {
			t.Fatalf("旧直连键不应回显池字段：%v / %q", detail.Shared.ProxyPoolName, detail.Shared.ProxyPoolID)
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
		if detail.Shared.ProxyPoolName != nil || detail.Shared.ProxyPoolID != "" {
			t.Fatalf("未绑定时名称应缺席：%v / %q", detail.Shared.ProxyPoolName, detail.Shared.ProxyPoolID)
		}
	})
}
