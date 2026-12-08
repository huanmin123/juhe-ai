package accounts

// W2a 账户列表「模型系列」筛选验收（账户列表模型系列筛选与 vendor_code 退役
// 设计 §6 验收 2）：generic 账户（写链缺省）按支持模型命中厂商系列、自由前缀
// 大小写不敏感、厂商 code 经 vendorinfer 展开、prefix 支持项臂边界（P 长于模
// 式体不命中 / 模式体是 P 真前缀不算）、多厂商账户双向命中、无支持模型不命中
// 任何前缀且 all/空不过滤；options 面与导出同口径，行身份投影 driverCode。

import (
	"context"
	"net/http"
	"testing"
)

// w2aSeedPrefixSupportItem 为既有账户落一行 prefix 支持项（末尾单星模式）。
func w2aSeedPrefixSupportItem(t *testing.T, env *testEnv, accountID, pattern string) {
	t.Helper()
	env.exec(t, `INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, created_at, updated_at)
		VALUES (?, ?, ?, 'prefix', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		accountID, "supmdl-w2a-"+accountID+"-"+pattern, pattern)
}

func w2aListIDs(t *testing.T, page *ListPageResult) map[string]bool {
	t.Helper()
	ids := map[string]bool{}
	for _, item := range page.Items {
		ids[item.ID] = true
	}
	return ids
}

func w2aFilterIDs(t *testing.T, env *testEnv, scope AccessScope, prefix string) map[string]bool {
	t.Helper()
	page, err := env.store.ListPage(context.Background(), scope, ListOptions{Page: 1, PageSize: 50, ModelPrefix: prefix})
	if err != nil {
		t.Fatalf("modelPrefix=%s 列表查询应成功：%v", prefix, err)
	}
	return w2aListIDs(t, page)
}

// TestW2AModelPrefixGenericWriteChain 验收 2 主链：写链缺省 generic 账户支持
// deepseek-v4.1-flash，modelPrefix=deepseek 命中、gpt 不命中、自由前缀 deep
// 命中（大小写不敏感）；options 面与导出同口径；行身份投影 driverCode（无
// providerCode 键），导出文件协议 v4 的 provider 字段保留（值 = 驱动身份）。
func TestW2AModelPrefixGenericWriteChain(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "generic")

	// 写链缺省（body 不带 providerCode）= generic 账户；支持模型 deepseek-v4.1-flash。
	body := `{"name":"w2a-generic-deepseek","protocolFamily":"openai",
		"baseUrl":"https://relay.example.com/v1",
		"credentials":{"api_key":"sk-w2a-generic","base_url":"https://relay.example.com/v1"},
		"supportedModels":[{"model":"deepseek-v4.1-flash","matchMode":"exact"}],
		"healthCheckModel":"deepseek-v4.1-flash"}`
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", body)
	if code != http.StatusCreated {
		t.Fatalf("generic 写链创建应成功：%d %v", code, payload)
	}
	genericID := dataMap(t, payload)["id"].(string)

	list := func(prefix string) map[string]any {
		t.Helper()
		code, payload := env.do(t, http.MethodGet, "/__aisys__/api/accounts?modelPrefix="+prefix, "")
		if code != http.StatusOK {
			t.Fatalf("modelPrefix=%s 列表应 200：%d %v", prefix, code, payload)
		}
		items := listItems(t, payload)
		if _, exists := items[genericID]; !exists {
			return nil
		}
		return items[genericID]
	}

	if row := list("deepseek"); row == nil {
		t.Fatal("generic 账户支持 deepseek-v4.1-flash，modelPrefix=deepseek 应命中")
	}
	if row := list("deep"); row == nil {
		t.Fatal("自由前缀 deep 应命中同一账户")
	}
	// 大小写不敏感（LOWER 双侧，设计 §3.2）。
	if row := list("DEEPSEEK"); row == nil {
		t.Fatal("DEEPSEEK 大写输入应同样命中（lower 双侧）")
	}
	if row := list("gpt"); row != nil {
		t.Fatal("modelPrefix=gpt 不应命中只支持 deepseek 系的 generic 账户")
	}
	// all / 空 = 不过滤。
	if row := list("all"); row == nil {
		t.Fatal("modelPrefix=all 应不过滤（账户可见）")
	}

	// 列表行身份投影：driverCode 恒有值（generic），providerCode 键退役缺席。
	code, payload = env.do(t, http.MethodGet, "/__aisys__/api/accounts?modelPrefix=deepseek", "")
	items := listItems(t, payload)
	row := items[genericID]
	if row["driverCode"] != "generic" {
		t.Fatalf("列表行 driverCode 应投影 connection_driver_code：%v", row["driverCode"])
	}
	if _, exists := row["providerCode"]; exists {
		t.Fatal("providerCode 键应随 DTO 换轨退役（设计 §4.1）")
	}

	// options 面同口径：仅 generic 账户命中，行投影同形。
	code, payload = env.do(t, http.MethodGet, "/__aisys__/api/accounts/options?modelPrefix=deepseek", "")
	if code != http.StatusOK {
		t.Fatalf("options 模型系列筛选应 200：%d %v", code, payload)
	}
	optionRows, ok := payload["data"].([]any)
	if !ok || len(optionRows) != 1 {
		t.Fatalf("options 应只命中 generic 账户：%v", payload)
	}
	optionRow := optionRows[0].(map[string]any)
	if optionRow["id"] != genericID || optionRow["driverCode"] != "generic" {
		t.Fatalf("options 行身份投影不符：%v", optionRow)
	}

	// 导出同口径：modelPrefix=deepseek 命中导出，v4 provider 字段保留（值 =
	// connection_driver_code）；modelPrefix=gpt 空结果走既有 400 语义。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts/export",
		`{"filters":{"modelPrefix":"deepseek"}}`)
	if code != http.StatusOK {
		t.Fatalf("导出模型系列筛选应 200：%d %v", code, payload)
	}
	document := dataMap(t, payload)["document"].(map[string]any)
	exportRows := document["accounts"].([]any)
	if len(exportRows) != 1 {
		t.Fatalf("导出应只含 generic 账户：%v", document["accounts"])
	}
	exportRow := exportRows[0].(map[string]any)
	if exportRow["ref"] != genericID || exportRow["providerCode"] != "generic" {
		t.Fatalf("导出 v4 provider 字段应保留且取驱动身份（值恒等）：%v", exportRow)
	}
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts/export",
		`{"filters":{"modelPrefix":"gpt"}}`)
	if code != http.StatusBadRequest {
		t.Fatalf("modelPrefix=gpt 无命中应走空结果 400：%d %v", code, payload)
	}
}

// TestW2AModelPrefixMatrixAndPrefixArm 验收 2 矩阵：厂商展开 + prefix 支持项
// 臂边界 + 多厂商 + 无支持模型。夹具账户经 seedAccount（gpt 锚点支持项）构造：
//   - volc 账户：prefix 支持项 doubao-pro-*（volcengine 展开命中 + prefix 臂）；
//   - deep* 账户：prefix 支持项 deep-*（P=deepseek 不命中——模式体是 P 真前缀
//     不算；P=deep / P=de 命中）；
//   - 多厂商账户：deepseek-chat + glm-4.7-flash（deepseek / glm 双向命中）；
//   - 无支持模型账户：删除全部支持项（任何前缀不命中，all/空不过滤）。
func TestW2AModelPrefixMatrixAndPrefixArm(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}

	env.seedAccount(t, "acc-w2a-volc", adminID, "w2a-volc", "active")
	w2aSeedPrefixSupportItem(t, env, "acc-w2a-volc", "doubao-pro-*")
	env.seedAccount(t, "acc-w2a-deepstar", adminID, "w2a-deepstar", "active")
	w2aSeedPrefixSupportItem(t, env, "acc-w2a-deepstar", "deep-*")
	env.seedAccount(t, "acc-w2a-multi", adminID, "w2a-multi", "active")
	env.seedSupportItem(t, "acc-w2a-multi", "deepseek-chat")
	env.seedSupportItem(t, "acc-w2a-multi", "glm-4.7-flash")
	env.seedAccount(t, "acc-w2a-bare", adminID, "w2a-bare", "active")
	// 无支持模型账户：资源账户的支持项可整集删除（守卫触发器只盯检查模型
	// 引用列，不拦支持项删除；夹具无复合外键）。
	env.exec(t, `DELETE FROM account_supported_models WHERE account_id = 'acc-w2a-bare'`)

	// 厂商展开（volcengine → doubao/seedance/seedream/volc）+ prefix 支持项：
	// doubao-pro-*（match_mode='prefix'）两臂均命中。
	if ids := w2aFilterIDs(t, env, scope, "volcengine"); !ids["acc-w2a-volc"] {
		t.Fatalf("modelPrefix=volcengine 应展开命中 doubao-pro-* 账户：%v", ids)
	}
	if ids := w2aFilterIDs(t, env, scope, "doubao"); !ids["acc-w2a-volc"] {
		t.Fatalf("展开成员 doubao 直接命中 prefix 支持项账户：%v", ids)
	}
	if ids := w2aFilterIDs(t, env, scope, "deepseek"); ids["acc-w2a-volc"] {
		t.Fatalf("volc 账户不应命中 deepseek 系列：%v", ids)
	}

	// prefix 臂边界（deep-* 模式体 = deep-）。
	if ids := w2aFilterIDs(t, env, scope, "deepseek"); ids["acc-w2a-deepstar"] {
		t.Fatalf("P 长于模式体（deep- 是 deepseek 真前缀）不应命中：%v", ids)
	}
	for _, prefix := range []string{"deep", "de"} {
		if ids := w2aFilterIDs(t, env, scope, prefix); !ids["acc-w2a-deepstar"] {
			t.Fatalf("P=%s 应命中 deep-* 模式账户：%v", prefix, ids)
		}
	}

	// 多厂商账户（deepseek + glm）两边筛选都命中。
	for _, prefix := range []string{"deepseek", "glm"} {
		if ids := w2aFilterIDs(t, env, scope, prefix); !ids["acc-w2a-multi"] {
			t.Fatalf("多厂商账户应命中 modelPrefix=%s：%v", prefix, ids)
		}
	}

	// 无支持模型账户：任何前缀不命中；all/空不过滤。
	for _, prefix := range []string{"gpt", "deepseek", "volcengine", "w2a"} {
		if ids := w2aFilterIDs(t, env, scope, prefix); ids["acc-w2a-bare"] {
			t.Fatalf("无支持模型账户不应命中 modelPrefix=%s：%v", prefix, ids)
		}
	}
	unfiltered := w2aFilterIDs(t, env, scope, "all")
	if !unfiltered["acc-w2a-bare"] {
		t.Fatalf("modelPrefix=all 不过滤（无支持模型账户可见）：%v", unfiltered)
	}
	if ids := w2aFilterIDs(t, env, scope, ""); !ids["acc-w2a-bare"] || !ids["acc-w2a-volc"] {
		t.Fatalf("空前缀不过滤（全量可见）：%v", ids)
	}
}

// TestW2AModelPrefixLengthBound 终审 S4 + 2026-12-08 用户裁决：modelPrefix
// 长度界 3..60 三面同契约（设计 §3.1）。61 字符值在管理面列表 / options 经
// modelPrefixQueryValue 400，导出 body filters 经 ParseExportBody 统一 400；
// 60 字符放行；1-2 字按下界 400（厂商 code 与展开前缀最短 3 字）、3 字放行。
func TestW2AModelPrefixLengthBound(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	long61 := "m"
	for len(long61) < 61 {
		long61 += "x"
	}
	long60 := long61[:60]

	if code, payload := env.do(t, http.MethodGet, "/__aisys__/api/accounts?modelPrefix="+long61, ""); code != http.StatusBadRequest {
		t.Fatalf("列表 61 字符应 400：%d %v", code, payload)
	}
	if code, payload := env.do(t, http.MethodGet, "/__aisys__/api/accounts?modelPrefix="+long60, ""); code != http.StatusOK {
		t.Fatalf("列表 60 字符应放行：%d %v", code, payload)
	}
	if code, payload := env.do(t, http.MethodGet, "/__aisys__/api/accounts?modelPrefix=ab", ""); code != http.StatusBadRequest {
		t.Fatalf("列表 2 字符应按长度下界 400：%d %v", code, payload)
	}
	if code, payload := env.do(t, http.MethodGet, "/__aisys__/api/accounts?modelPrefix=abc", ""); code != http.StatusOK {
		t.Fatalf("列表 3 字符应放行：%d %v", code, payload)
	}
	if code, payload := env.do(t, http.MethodGet, "/__aisys__/api/accounts/options?modelPrefix="+long61, ""); code != http.StatusBadRequest {
		t.Fatalf("options 61 字符应 400：%d %v", code, payload)
	}
	if code, payload := env.do(t, http.MethodGet, "/__aisys__/api/accounts/options?modelPrefix=ab", ""); code != http.StatusBadRequest {
		t.Fatalf("options 2 字符应按长度下界 400：%d %v", code, payload)
	}
	if code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/export",
		`{"filters":{"modelPrefix":"`+long61+`"}}`); code != http.StatusBadRequest {
		t.Fatalf("导出 61 字符应 400：%d %v", code, payload)
	}
	if code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/export",
		`{"filters":{"modelPrefix":"ab"}}`); code != http.StatusBadRequest {
		t.Fatalf("导出 2 字符应按长度下界 400：%d %v", code, payload)
	}
	if code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/export",
		`{"filters":{"modelPrefix":"`+long60+`"}}`); code != http.StatusOK && code != http.StatusBadRequest {
		t.Fatalf("导出 60 字符不应因长度被拒（空集/命中均为既有语义）：%d %v", code, payload)
	}
}
