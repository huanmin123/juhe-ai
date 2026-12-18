package accounts

// 父子账户 P2b 定向 PG 回归：族创建内核（父容器 + 成员同事务、失败整族
// 回滚）、v5 嵌套导入、v5 嵌套导出与跨环境 round-trip。真实 PG 门控沿
// pgtestkit（JUHE_AI_TEST_EXTERNAL=1），日常回归默认跳过。

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

func familyCreateTestInput(ownerID, name string, keys []string) accountscore.FamilyCreateInput {
	face := "chat_completions"
	health := "gpt-4o-mini"
	members := make([]accountscore.CreateInput, 0, len(keys))
	for index, key := range keys {
		members = append(members, accountscore.CreateInput{
			ProviderCode:   "gpt",
			Name:           name + "-" + string(rune('1'+index)),
			ProtocolFamily: "openai",
			ProtocolFace:   &face,
			Credentials:    accountscore.Credentials{"api_key": key},
			SupportedModelItems: []accountscore.SupportedModelInput{
				{Model: "gpt-4o-mini", MatchMode: accountscore.SupportMatchModeExact},
			},
			HealthCheckModel: &health,
			Status:           accountscore.AccountCreationStatusInput("active"),
			CapabilityDomain: "chat",
		})
	}
	return accountscore.FamilyCreateInput{
		Name:             name,
		BaseURL:          "https://api.openai.com/v1",
		GroupID:          "grp-default-" + ownerID,
		ProviderCode:     "gpt",
		ProtocolFamily:   "openai",
		CapabilityDomain: "chat",
		SharedConfig:     `{}`,
		Members:          members,
	}
}

func TestCreateFamilyPG(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}

	result, err := env.store.CreateFamily(context.Background(),
		familyCreateTestInput(adminID, "测试族", []string{"sk-family-a", "sk-family-b"}), scope)
	if err != nil {
		t.Fatalf("CreateFamily 失败：%v", err)
	}
	if result.FamilyID == "" || len(result.Members) != 2 {
		t.Fatalf("族创建结果不完整：%+v", result)
	}
	if got := env.count(t, `SELECT count(*) FROM juhe_business.accounts WHERE family_id = ?`, result.FamilyID); got != 2 {
		t.Fatalf("族成员数 = %d，want 2", got)
	}
	if got := env.count(t, `SELECT count(*) FROM juhe_business.account_families WHERE id = ?`, result.FamilyID); got != 1 {
		t.Fatalf("父容器行数 = %d，want 1", got)
	}
	for _, member := range result.Members {
		if got := env.queryCell(t, `SELECT family_id FROM juhe_business.accounts WHERE id = ?`, member.ID); got != result.FamilyID {
			t.Fatalf("成员 %s family_id = %q，want %q", member.ID, got, result.FamilyID)
		}
	}
	if got := env.queryCell(t, `SELECT shared_config FROM juhe_business.account_families WHERE id = ?`, result.FamilyID); got != "{}" {
		t.Fatalf("空共享配置 canonical = %q，want {}", got)
	}

	// 父名与已有账户名冲突（跨表唯一）。
	preset := familyCreateTestInput(adminID, "账户名冲突", []string{"sk-name-preset"})
	presetMember := preset.Members[0]
	presetMember.Name = "账户名冲突族"
	presetMember.BaseURL = preset.BaseURL
	presetMember.GroupID = &preset.GroupID
	if _, err := env.store.Create(context.Background(), presetMember, scope); err != nil {
		t.Fatalf("预置同名账户失败：%v", err)
	}
	if _, err := env.store.CreateFamily(context.Background(),
		familyCreateTestInput(adminID, "账户名冲突族", []string{"sk-name-family"}), scope); err == nil ||
		!strings.Contains(err.Error(), "账户名称已存在") {
		t.Fatalf("父名与账户名冲突应拒绝：%v", err)
	}

	// 同族重复 Key / 重复成员名在写内核拒绝。
	dupKey := familyCreateTestInput(adminID, "重复Key族", []string{"sk-same", "sk-same"})
	if _, err := env.store.CreateFamily(context.Background(), dupKey, scope); err == nil ||
		!strings.Contains(err.Error(), "同一族内 API Key 不能重复") {
		t.Fatalf("同族重复 Key 应拒绝：%v", err)
	}
	dupName := familyCreateTestInput(adminID, "重复名族", []string{"sk-dupname-1", "sk-dupname-2"})
	dupName.Members[1].Name = dupName.Members[0].Name
	if _, err := env.store.CreateFamily(context.Background(), dupName, scope); err == nil ||
		!strings.Contains(err.Error(), "同一族内子账户名称不能重复") {
		t.Fatalf("同族重复成员名应拒绝：%v", err)
	}

	// 成员重名：整族回滚，不留下空父容器或部分成员。
	bad := familyCreateTestInput(adminID, "回滚族", []string{"sk-rollback-a", "sk-family-a"})
	bad.Members[1].Name = "测试族-1"
	if _, err := env.store.CreateFamily(context.Background(), bad, scope); err == nil {
		t.Fatal("成员重名必须让整族失败")
	}
	if got := env.count(t, `SELECT count(*) FROM juhe_business.account_families WHERE name = ?`, "回滚族"); got != 0 {
		t.Fatalf("回滚后仍有父容器：%d", got)
	}
	if got := env.count(t, `SELECT count(*) FROM juhe_business.accounts WHERE name = ?`, "回滚族-1"); got != 0 {
		t.Fatalf("回滚后仍有成员：%d", got)
	}

	// 父名冲突：与已有族名重复必须拒绝。
	if _, err := env.store.CreateFamily(context.Background(),
		familyCreateTestInput(adminID, "测试族", []string{"sk-dup-a"}), scope); err == nil ||
		!strings.Contains(err.Error(), "族名称已存在") {
		t.Fatalf("父名冲突应拒绝：%v", err)
	}
}

func familyV5ImportDoc(familyName, groupName string, keys []string) map[string]any {
	members := make([]any, 0, len(keys))
	for index, key := range keys {
		members = append(members, map[string]any{
			"ref":    "m" + string(rune('1'+index)),
			"status": "active",
			"credentials": map[string]any{
				"api_key": key,
			},
			"priority": float64(10 + index),
		})
	}
	return map[string]any{
		"type":    accountImportProtocolType,
		"version": float64(accountImportProtocolVersionFamily),
		"families": []any{
			map[string]any{
				"ref":        "family-" + familyName,
				"name":       familyName,
				"baseUrl":    "https://api.openai.com/v1",
				"groupName":  groupName,
				"familyTier": float64(2),
				"shared": map[string]any{
					"providerCode":     "gpt",
					"protocolFamily":   "openai",
					"capabilityDomain": "chat",
					"protocols":        []any{"chat_completions"},
					"testProtocol":     "chat_completions",
					"supportedModels": []any{
						map[string]any{"model": "gpt-4o-mini", "matchMode": "exact"},
					},
					"healthCheckModel": "gpt-4o-mini",
					"tags":             []any{"导入"},
					"errorPolicyRules": []any{},
				},
				"members": members,
			},
		},
	}
}

func TestV5ImportExportRoundTripPG(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}

	doc := familyV5ImportDoc("导入族", "导入分组", []string{"sk-v5-a", "sk-v5-b"})
	result, err := env.store.ExecuteImport(context.Background(), doc, "", ImportOptions{}, scope)
	if err != nil {
		t.Fatalf("v5 导入失败：%v", err)
	}
	if !result.Imported || len(result.Families) != 1 {
		t.Fatalf("v5 导入结果不完整：%+v", result)
	}
	family := result.Families[0]
	if family.Action != importActionCreate || family.FamilyID == nil || len(family.Members) != 2 {
		t.Fatalf("v5 族结果不一致：%+v", family)
	}
	if result.Summary.Families == nil || result.Summary.Families.Create != 1 ||
		result.Summary.Accounts.Total != 2 || result.Summary.Accounts.Create != 2 {
		t.Fatalf("v5 汇总不一致：%+v", result.Summary)
	}
	familyID := *family.FamilyID
	if got := env.count(t, `SELECT count(*) FROM juhe_business.accounts WHERE family_id = ?`, familyID); got != 2 {
		t.Fatalf("导入族成员数 = %d，want 2", got)
	}

	exported, err := env.store.ExportAccounts(context.Background(), ExportOptions{FamilyIDs: []string{familyID}}, scope)
	if err != nil {
		t.Fatalf("v5 导出失败：%v", err)
	}
	if exported.Document.Version != accountImportProtocolVersionFamily ||
		len(exported.Document.Families) != 1 ||
		len(exported.Document.Families[0].Members) != 2 {
		t.Fatalf("v5 导出文档不一致：%+v", exported.Document)
	}
	if exported.Document.Families[0].Shared.ProviderCode != "gpt" ||
		exported.Document.Families[0].Shared.TestProtocol == nil ||
		*exported.Document.Families[0].Shared.TestProtocol != "chat_completions" {
		t.Fatalf("v5 导出 shared 不一致：%+v", exported.Document.Families[0].Shared)
	}
	if exported.Summary.Accounts != 2 || exported.Summary.Families != 1 {
		t.Fatalf("v5 导出汇总不一致：%+v", exported.Summary)
	}

	raw, err := json.Marshal(exported.Document)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}

	// 跨环境 round-trip：第二个隔离库重新导入导出的 v5 文件。
	target := newTestEnv(t)
	targetAdminID := target.login(t, "root", "root-pass", "super_admin")
	target.seedProviderAndDefaultGroup(t, targetAdminID)
	targetScope := AccessScope{ViewerID: targetAdminID, IsAdmin: true}
	reimported, err := target.store.ExecuteImport(context.Background(), wire, "", ImportOptions{}, targetScope)
	if err != nil {
		t.Fatalf("v5 导出文件重导入失败：%v", err)
	}
	if !reimported.Imported || len(reimported.Families) != 1 || reimported.Families[0].Action != importActionCreate {
		t.Fatalf("v5 重导入结果不一致：%+v", reimported)
	}
	if reimported.Summary.Accounts.Create != 2 || reimported.Summary.Families.Create != 1 {
		t.Fatalf("v5 重导入汇总不一致：%+v", reimported.Summary)
	}
}

// TestV5ImportMixedAndFamilyIsolationPG 覆盖 v5 混选导入（独立账户 +
// families[]）与逐族失败隔离：某族成员与存量账户重名时仅该族失败，独立
// 账户与其他族照常落地；超 20 成员的族在计划期整族失败且不写库。
func TestV5ImportMixedAndFamilyIsolationPG(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}

	// 预置账户名与“冲突族”的首个成员自动命名（父名-1）相同。
	preset := familyCreateTestInput(adminID, "预置", []string{"sk-preset"})
	presetMember := preset.Members[0]
	presetMember.Name = "冲突族-1"
	presetMember.BaseURL = preset.BaseURL
	presetMember.GroupID = &preset.GroupID
	if _, err := env.store.Create(context.Background(), presetMember, scope); err != nil {
		t.Fatalf("预置账户失败：%v", err)
	}

	familyFrom := func(name string, keys []string) map[string]any {
		document := familyV5ImportDoc(name, "导入分组", keys)
		return document["families"].([]any)[0].(map[string]any)
	}
	standalone := map[string]any{
		"name":             "独立账户",
		"providerCode":     "gpt",
		"protocolFamily":   "openai",
		"protocolFace":     "chat_completions",
		"capabilityDomain": "chat",
		"baseUrl":          "https://api.openai.com/v1",
		"status":           "active",
		"credentials":      map[string]any{"api_key": "sk-independent"},
		"supportedModels": []any{
			map[string]any{"model": "gpt-4o-mini", "matchMode": "exact"},
		},
		"healthCheckModel": "gpt-4o-mini",
		"groupName":        "导入分组",
	}
	document := map[string]any{
		"type":    accountImportProtocolType,
		"version": float64(accountImportProtocolVersionFamily),
		"accounts": []any{
			standalone,
		},
		"families": []any{
			familyFrom("成功族", []string{"sk-mixed-good"}),
			familyFrom("冲突族", []string{"sk-mixed-bad"}),
		},
	}
	result, err := env.store.ExecuteImport(context.Background(), document, "", ImportOptions{}, scope)
	if err != nil {
		t.Fatalf("v5 混选导入失败：%v", err)
	}
	if !result.Imported || len(result.Accounts) != 1 || len(result.Families) != 2 {
		t.Fatalf("混选导入结果不完整：%+v", result)
	}
	if result.Summary.Families == nil || result.Summary.Families.Create != 1 ||
		result.Summary.Families.Failed != 1 ||
		result.Summary.Accounts.Create != 2 || result.Summary.Accounts.Failed != 1 {
		t.Fatalf("混选导入汇总不一致：%+v", result.Summary)
	}
	// result.Families 与文档顺序一致：成功族在前，冲突族在后。
	success := result.Families[0]
	if success.Action != importActionCreate || success.FamilyID == nil {
		t.Fatalf("成功族应创建：%+v", success)
	}
	failed := result.Families[1]
	if failed.Action != importActionFailed || failed.FamilyID != nil || len(failed.Messages) == 0 {
		t.Fatalf("冲突族应整族失败：%+v", failed)
	}
	if got := env.count(t, `SELECT count(*) FROM juhe_business.account_families WHERE name = ?`, "冲突族"); got != 0 {
		t.Fatalf("冲突族不应留下父容器：%d", got)
	}
	if got := env.count(t, `SELECT count(*) FROM juhe_business.accounts WHERE name = ?`, "独立账户"); got != 1 {
		t.Fatalf("独立账户未导入：%d", got)
	}
	if got := env.count(t, `SELECT count(*) FROM juhe_business.accounts WHERE family_id = ?`, *success.FamilyID); got != 1 {
		t.Fatalf("成功族成员数 = %d，want 1", got)
	}

	// 21 个成员超出单族上限：计划期整族失败，CanImport=false，不写父容器。
	oversized := familyV5ImportDoc("超大族", "导入分组", nil)
	oversizedFamily := oversized["families"].([]any)[0].(map[string]any)
	oversizedMembers := make([]any, 0, 21)
	for index := 0; index < 21; index++ {
		oversizedMembers = append(oversizedMembers, map[string]any{
			"status":      "active",
			"credentials": map[string]any{"api_key": "sk-oversized-" + string(rune('a'+index))},
		})
	}
	oversizedFamily["members"] = oversizedMembers
	oversizedResult, err := env.store.ExecuteImport(context.Background(), oversized, "", ImportOptions{}, scope)
	if err != nil {
		t.Fatalf("超大族导入返回错误：%v", err)
	}
	if oversizedResult.CanImport || len(oversizedResult.Families) != 1 ||
		oversizedResult.Families[0].Action != importActionFailed ||
		!strings.Contains(strings.Join(oversizedResult.Families[0].Messages, "；"), "族最多 20 个子账户") {
		t.Fatalf("21 成员族应计划期失败：%+v", oversizedResult)
	}
	if got := env.count(t, `SELECT count(*) FROM juhe_business.account_families WHERE name = ?`, "超大族"); got != 0 {
		t.Fatalf("超大族不应写父容器：%d", got)
	}
}

// TestV5FamilyCanonicalAndExportGuardsPG 覆盖 P2b 复审修正：非对象成员整族
// 失败（M1）、同次新建代理进入 canonical（B1）、探针字段下发（M3）、
// protocolFace-only shared 可重导入（M4）、CreateFamily 共享配置白名单（M5）、
// 子账户不按独立账户导出（M2）。
func TestV5FamilyCanonicalAndExportGuardsPG(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	ctx := context.Background()

	// M1：members 混入非对象条目，整族计划失败，不写父容器。
	invalid := familyV5ImportDoc("坏成员族", "导入分组", []string{"sk-invalid"})
	invalidFamily := invalid["families"].([]any)[0].(map[string]any)
	invalidFamily["members"] = append([]any{"not-an-object"}, invalidFamily["members"].([]any)...)
	invalidResult, err := env.store.ExecuteImport(ctx, invalid, "", ImportOptions{}, scope)
	if err != nil {
		t.Fatalf("非对象成员导入返回错误：%v", err)
	}
	if invalidResult.CanImport || len(invalidResult.Families) != 1 ||
		invalidResult.Families[0].Action != importActionFailed ||
		!strings.Contains(strings.Join(invalidResult.Families[0].Messages, "；"), "子账户必须是对象") {
		t.Fatalf("非对象成员应整族失败：%+v", invalidResult)
	}
	if got := env.count(t, `SELECT count(*) FROM juhe_business.account_families WHERE name = ?`, "坏成员族"); got != 0 {
		t.Fatalf("非对象成员不应留下父容器：%d", got)
	}

	// 五域族 shared 携带协议字段：计划期整族失败、canImport=false、零写入；
	// 不能只加消息不置 failed，否则用户确认后才在执行期失败。
	imageDoc := familyV5ImportDoc("五域协议族", "导入分组", []string{"sk-image-protocol"})
	imageFamily := imageDoc["families"].([]any)[0].(map[string]any)
	imageShared := imageFamily["shared"].(map[string]any)
	imageShared["capabilityDomain"] = "image"
	imageShared["testProtocol"] = "image"
	delete(imageShared, "protocols")
	imageResult, err := env.store.ExecuteImport(ctx, imageDoc, "", ImportOptions{}, scope)
	if err != nil {
		t.Fatalf("五域协议族导入返回错误：%v", err)
	}
	if imageResult.CanImport || len(imageResult.Families) != 1 ||
		imageResult.Families[0].Action != importActionFailed ||
		!strings.Contains(strings.Join(imageResult.Families[0].Messages, "；"), "非对话域") {
		t.Fatalf("五域协议族应在预览期整族失败：%+v", imageResult)
	}
	if got := env.count(t, `SELECT count(*) FROM juhe_business.account_families WHERE name = ?`, "五域协议族"); got != 0 {
		t.Fatalf("五域协议族不应留下父容器：%d", got)
	}

	// B1/M3/M4：池引用 + protocolFace-only shared + 关闭持续探测。
	seedProxyPoolFixture(t, env, adminID, "prof-b1", "B1 代理", true, "", "pool-b1", "B1 池", "round_robin", true, true, 0, 1)
	doc := map[string]any{
		"type":    accountImportProtocolType,
		"version": float64(accountImportProtocolVersionFamily),
		"families": []any{
			map[string]any{
				"name": "代理族", "baseUrl": "https://api.openai.com/v1", "groupName": "导入分组",
				"shared": map[string]any{
					"providerCode":     "gpt",
					"protocolFamily":   "openai",
					"capabilityDomain": "chat",
					"protocolFace":     "chat_completions",
					"supportedModels": []any{
						map[string]any{"model": "gpt-4o-mini", "matchMode": "exact"},
					},
					"healthCheckModel": "gpt-4o-mini",
					"proxyPoolRef":     "proxy-pool-pool-b1",
					"temporaryUnavailableContinuousProbeEnabled": false,
				},
				"members": []any{
					map[string]any{"status": "active", "credentials": map[string]any{"api_key": "sk-canonical-1"}},
				},
			},
		},
	}
	result, err := env.store.ExecuteImport(ctx, doc, "", ImportOptions{}, scope)
	if err != nil {
		t.Fatalf("canonical 族导入失败：%v", err)
	}
	if !result.Imported || len(result.Families) != 1 || result.Families[0].FamilyID == nil {
		t.Fatalf("canonical 族导入结果不完整：%+v", result)
	}
	familyID := *result.Families[0].FamilyID
	shared := env.queryCell(t, `SELECT shared_config FROM juhe_business.account_families WHERE id = ?`, familyID)
	if strings.Contains(shared, "providerCode") || strings.Contains(shared, "protocolFamily") ||
		strings.Contains(shared, "capabilityDomain") {
		t.Fatalf("canonical 不应包含连接身份：%s", shared)
	}
	if !strings.Contains(shared, "proxyPoolId") || !strings.Contains(shared, "chat_completions") {
		t.Fatalf("canonical 缺池或测试协议：%s", shared)
	}
	memberPoolID := env.queryCell(t, `SELECT proxy_pool_id FROM juhe_business.accounts WHERE family_id = ?`, familyID)
	if memberPoolID != "pool-b1" || !strings.Contains(shared, memberPoolID) {
		t.Fatalf("父表 canonical 未包含池绑定：shared=%s memberPool=%q", shared, memberPoolID)
	}
	if got := env.queryCell(t, `SELECT temporary_unavailable_continuous_probe_enabled FROM juhe_business.accounts WHERE family_id = ?`, familyID); got != "0" {
		t.Fatalf("成员持续探测开关 = %q，want 0", got)
	}

	// M5：连接身份/凭据/名称类键不得进入 canonical。
	bad := familyCreateTestInput(adminID, "非法共享族", []string{"sk-bad-shared"})
	bad.SharedConfig = `{"providerCode":"gpt"}`
	if _, err := env.store.CreateFamily(ctx, bad, scope); err == nil ||
		!strings.Contains(err.Error(), "未知字段") {
		t.Fatalf("共享配置含连接身份应拒绝：%v", err)
	}

	// M2：子账户 ID 不能按独立账户导出；与父容器混选时只导出父容器。
	childID := env.queryCell(t, `SELECT id FROM juhe_business.accounts WHERE family_id = ? LIMIT 1`, familyID)
	if _, err := env.store.ExportAccounts(ctx, ExportOptions{AccountIDs: []string{childID}}, scope); err == nil ||
		!strings.Contains(err.Error(), "子账户请通过父账户导出") {
		t.Fatalf("子账户单独导出应拒绝：%v", err)
	}
	exported, err := env.store.ExportAccounts(ctx, ExportOptions{
		AccountIDs: []string{childID}, FamilyIDs: []string{familyID},
	}, scope)
	if err != nil {
		t.Fatalf("父子混选导出失败：%v", err)
	}
	if len(exported.Document.Accounts) != 0 || len(exported.Document.Families) != 1 ||
		exported.Summary.SkippedAccounts != 1 {
		t.Fatalf("子账户不应平铺导出：%+v", exported)
	}
	if exported.Document.Families[0].Shared.ProxyPoolRef == nil ||
		*exported.Document.Families[0].Shared.ProxyPoolRef != "proxy-pool-pool-b1" ||
		exported.Document.Families[0].Shared.TemporaryUnavailableContinuousProbeEnabled == nil ||
		*exported.Document.Families[0].Shared.TemporaryUnavailableContinuousProbeEnabled {
		t.Fatalf("导出 shared 未保留池引用/探针开关：%+v", exported.Document.Families[0].Shared)
	}
	if len(exported.Document.Proxies) != 0 {
		t.Fatalf("导出恒不产出 proxies[]：%+v", exported.Document.Proxies)
	}

	// M4：protocolFace-only shared 导出后可跨环境重导入。
	raw, err := json.Marshal(exported.Document)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	target := newTestEnv(t)
	targetAdminID := target.login(t, "root", "root-pass", "super_admin")
	target.seedProviderAndDefaultGroup(t, targetAdminID)
	// 池引用只复用已存在池：目标环境需具备同 ID 的池。
	seedProxyPoolFixture(t, target, targetAdminID, "prof-b1-target", "B1 目标代理", true, "",
		"pool-b1", "B1 目标池", "round_robin", true, true, 0, 1)
	targetScope := AccessScope{ViewerID: targetAdminID, IsAdmin: true}
	reimported, err := target.store.ExecuteImport(ctx, wire, "", ImportOptions{}, targetScope)
	if err != nil || !reimported.Imported || len(reimported.Families) != 1 ||
		reimported.Families[0].Action != importActionCreate {
		t.Fatalf("protocolFace-only 导出重导入失败：err=%v result=%+v", err, reimported)
	}
}
