package accounts

// B4 ⑨：账户列表供应商显示面切 vendors（设计 §9.11/§8）。
//
// fresh DDL 无 providers 表，旧 `LEFT JOIN providers ON code = provider_code`
// 在 fresh 库直接 no such table（列表故障面）。供应商解耦后账户身份列只剩
// vendor_code：JOIN 键、过滤列与排序键统一走 `COALESCE(accounts.vendor_code,'')`。
//
// 2026-12-02 账户去供应商化后列表不再返回 providerName，也不再 JOIN
// vendors/source_vendors；本用例改为钉「无 vendors 目录行也能列表成功」的
// 健壮性分支。2026-12-08 vendor_code 列退役（账户列表模型系列筛选与
// vendor_code 退役设计 §4.1）后行身份键换轨 driverCode（值 =
// connection_driver_code，与原 vendor_code 恒等），未知目录行仍按原值回显。

import (
	"context"
	"testing"
)

func TestB4ListVendorCodeWithoutProviderName(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	now := "2026-09-17T00:00:00.000Z"

	sealed := func(t *testing.T, id string) string {
		t.Helper()
		value, err := EncryptJSON(testSecret, Credentials{"api_key": "sk-b4-" + id})
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	seed := func(t *testing.T, id, name string, driver string) {
		t.Helper()
		checkModelID := env.seedSupportItem(t, id, "gpt-4o-mini")
		env.exec(t, `INSERT INTO accounts (id, system_account_id, connection_driver_code,
			name, account_type, status,
			credentials_encrypted, credential_mask, health_check_supported_model_id, created_at, updated_at)
			VALUES (?, ?, ?, ?, 'api_key', 'active', ?, 'sk-see***', ?, ?, ?)`,
			id, adminID, driver, name, sealed(t, id), checkModelID, now, now)
	}
	seed(t, "acc-b4-vendor", "b4-vendor", "gpt")
	seed(t, "acc-b4-orphan", "b4-orphan", "legacy-vendor")

	page, err := env.store.ListPage(context.Background(), scope, ListOptions{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("列表查询应成功（不得因 vendors 目录缺失或 JOIN 失败而报错）：%v", err)
	}
	byID := map[string]ListItem{}
	for _, item := range page.Items {
		byID[item.ID] = item
	}
	known := byID["acc-b4-vendor"]
	if known.ID == "" {
		t.Fatal("registry 注册驱动行应在列表中")
	}
	if known.DriverCode != "gpt" {
		t.Fatalf("registry 注册驱动行 driverCode 应取 connection_driver_code：%q", known.DriverCode)
	}
	orphan := byID["acc-b4-orphan"]
	if orphan.ID == "" {
		t.Fatal("目录外驱动行应在列表中")
	}
	if orphan.DriverCode != "legacy-vendor" {
		t.Fatalf("目录外驱动行 driverCode 应原值回显 connection_driver_code：%q", orphan.DriverCode)
	}
}
