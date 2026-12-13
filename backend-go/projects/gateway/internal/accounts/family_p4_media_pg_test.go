package accounts

// 父子账户 P4 非对话域父编辑定向 PG 回归（AI账户父子账户与多Key容器设计
// §7.1/§7.2）：image 域父编辑 shared 不携带协议字段（canonical shared 中
// protocols/testProtocol 保持为空，由父表 capabilityDomain+connection_preset_code
// 唯一决定），其余共享字段照常 fan-out；shared 出现非空协议值按 400 拒绝且零写入。

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

func TestFamilyP4MediaPatchPG(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	ctx := context.Background()

	// image 域族：gpt 供应商 + openai 协议族；成员不设 ProtocolFace/TestProtocol
	//（五域协议由能力域唯一决定）。支持模型用夹具模型名 gpt-4o-mini
	//（seedFixtureModels 已按九厂商 + 全值域 endpoint modes 落 models 行）。
	health := "gpt-4o-mini"
	members := make([]accountscore.CreateInput, 0, 2)
	for index, key := range []string{"sk-p4m-a", "sk-p4m-b"} {
		members = append(members, accountscore.CreateInput{
			ProviderCode:   "gpt",
			Name:           "P4媒体族-" + string(rune('1'+index)),
			ProtocolFamily: "openai",
			Credentials:    accountscore.Credentials{"api_key": key},
			SupportedModelItems: []accountscore.SupportedModelInput{
				{Model: "gpt-4o-mini", MatchMode: accountscore.SupportMatchModeExact},
			},
			HealthCheckModel: &health,
			Status:           accountscore.AccountCreationStatusInput("active"),
			CapabilityDomain: "image",
		})
	}
	created, err := env.store.CreateFamily(ctx, accountscore.FamilyCreateInput{
		Name:             "P4媒体族",
		BaseURL:          "https://api.openai.com/v1",
		GroupID:          "grp-default-" + adminID,
		ProviderCode:     "gpt",
		ProtocolFamily:   "openai",
		CapabilityDomain: "image",
		SharedConfig:     `{}`,
		Members:          members,
	}, scope)
	if err != nil {
		t.Fatalf("CreateFamily(image) 失败：%v", err)
	}
	familyID := created.FamilyID

	detail, err := env.store.GetFamilyDetail(ctx, scope, familyID)
	if err != nil {
		t.Fatalf("GetFamilyDetail 失败：%v", err)
	}
	if detail.CapabilityDomain != "image" || detail.MemberCount != 2 {
		t.Fatalf("父详情域/成员数不符：%+v", detail)
	}

	memberRevisions := map[string]int64{}
	rows, err := env.db.Query(`SELECT id, config_revision, protocol_face FROM juhe_business.accounts WHERE family_id = $1`, familyID)
	if err != nil {
		t.Fatalf("读取成员失败：%v", err)
	}
	for rows.Next() {
		var id, protocolFace string
		var revision int64
		if err := rows.Scan(&id, &revision, &protocolFace); err != nil {
			rows.Close()
			t.Fatalf("扫描成员失败：%v", err)
		}
		if protocolFace != "image" {
			t.Fatalf("子账户 %s protocol_face = %q，want image", id, protocolFace)
		}
		memberRevisions[id] = revision
	}
	rows.Close()
	if len(memberRevisions) != 2 {
		t.Fatalf("成员数 = %d，want 2", len(memberRevisions))
	}

	// image 域父编辑：shared 协议键显式空值（与前端恒提交空值同形），其余共享
	// 字段整包覆盖；支持模型/检查模型换成 gpt-4o，确保 fan-out 断言有区分度。
	shared := map[string]any{
		"protocols":            []string{},
		"testProtocol":         "",
		"supportedModels":      []map[string]any{{"model": "gpt-4o", "matchMode": "exact"}},
		"healthCheckModel":     "gpt-4o",
		"proxyProfileId":       nil,
		"proxyPoolId":          nil,
		"tags":                 []string{"媒体标签"},
		"availabilitySchedule": nil,
		"temporaryUnavailableContinuousProbeEnabled": true,
		"backgroundProbeEnabled":                     true,
		"modelMappings":                              []any{},
		"errorPolicyRules":                           []any{},
		"errorHandlingRuleOverrides":                 []any{},
		"responseInspectionRules":                    []any{},
	}
	raw, marshalErr := json.Marshal(shared)
	if marshalErr != nil {
		t.Fatalf("序列化 shared 失败：%v", marshalErr)
	}
	result, err := env.store.PatchFamily(ctx, scope, familyID, FamilyPatchInput{
		ExpectedConfigRevision: detail.ConfigRevision,
		SharedRaw:              ptrString(string(raw)),
	})
	if err != nil {
		t.Fatalf("PatchFamily(image shared) 失败：%v", err)
	}
	if !containsString(result.ChangedFields, "shared") || len(result.ChangedMemberIDs) != 2 {
		t.Fatalf("changedFields=%v changedMembers=%v，want shared + 2 个子账户", result.ChangedFields, result.ChangedMemberIDs)
	}
	if result.Detail.CapabilityDomain != "image" || len(result.Detail.Shared.Protocols) != 0 ||
		result.Detail.Shared.TestProtocol != "" {
		t.Fatalf("父 canonical shared 不应携带协议字段：%+v", result.Detail.Shared.FamilySharedConfig)
	}
	if got := result.Detail.Shared.HealthCheckModel; got != "gpt-4o" {
		t.Fatalf("父检查模型 = %q，want gpt-4o", got)
	}
	foundExact := false
	for _, item := range result.Detail.Shared.SupportedModels {
		if item.Model == "gpt-4o" && item.MatchMode == accountscore.SupportMatchModeExact {
			foundExact = true
		}
	}
	if !foundExact {
		t.Fatalf("父支持模型缺少精确 gpt-4o：%+v", result.Detail.Shared.SupportedModels)
	}
	if len(result.Detail.Shared.Tags) != 1 || result.Detail.Shared.Tags[0] != "媒体标签" {
		t.Fatalf("父标签 = %v，want [媒体标签]", result.Detail.Shared.Tags)
	}
	// wire 契约：canonical 空协议字段必须继续被 omitempty 省略，前端按缺省补空。
	detailWire, marshalErr := json.Marshal(result.Detail)
	if marshalErr != nil {
		t.Fatalf("序列化父详情失败：%v", marshalErr)
	}
	if strings.Contains(string(detailWire), `"protocols"`) || strings.Contains(string(detailWire), `"testProtocol"`) {
		t.Fatalf("父详情 wire 不应出现空协议键：%s", detailWire)
	}

	// 子账户 fan-out：修订号推进、protocol_face 保持 image、检查模型锚点落子账户
	//（检查模型存 health_check_supported_model_id，指向支持项行）。
	for id, before := range memberRevisions {
		var revision int64
		var protocolFace, healthModel string
		if err := env.db.QueryRow(`SELECT a.config_revision, a.protocol_face, COALESCE(m.upstream_model, '')
			FROM juhe_business.accounts a
			LEFT JOIN juhe_business.account_supported_models m ON m.id = a.health_check_supported_model_id
			WHERE a.id = $1`, id).
			Scan(&revision, &protocolFace, &healthModel); err != nil {
			t.Fatalf("读取子账户 %s 失败：%v", id, err)
		}
		if revision == before {
			t.Fatalf("子账户 %s 修订号未推进", id)
		}
		if protocolFace != "image" {
			t.Fatalf("子账户 %s protocol_face = %q，want image", id, protocolFace)
		}
		if healthModel != "gpt-4o" {
			t.Fatalf("子账户 %s 检查模型 = %q，want gpt-4o", id, healthModel)
		}
	}
	if got := env.count(t, `SELECT count(*) FROM juhe_business.account_supported_models
		WHERE account_id IN (SELECT id FROM juhe_business.accounts WHERE family_id = ?)
		AND upstream_model = ? AND match_mode = ?`, familyID, "gpt-4o", "exact"); got != 2 {
		t.Fatalf("子账户支持模型行数 = %d，want 2", got)
	}
	if got := env.count(t, `SELECT count(*) FROM juhe_business.account_supported_models
		WHERE account_id IN (SELECT id FROM juhe_business.accounts WHERE family_id = ?)
		AND upstream_model = ?`, familyID, "gpt-4o-mini"); got != 0 {
		t.Fatalf("fan-out 后旧支持模型行数 = %d，want 0", got)
	}
	if got := env.count(t, `SELECT count(*) FROM juhe_business.account_tag_bindings b
		JOIN juhe_business.account_tags t ON t.id = b.tag_id
		WHERE t.name = '媒体标签' AND b.account_id IN
			(SELECT id FROM juhe_business.accounts WHERE family_id = ?)`, familyID); got != 2 {
		t.Fatalf("父 shared 标签未 fan-out 到 2 个子账户：%d", got)
	}

	// 非 chat 域 shared 携带非空协议值：400 且父/子零写入。
	patchRevision := result.Detail.ConfigRevision
	rejected := map[string]any{
		"protocols":        []string{"images_json"},
		"testProtocol":     "images_json",
		"supportedModels":  []map[string]any{{"model": "gpt-4o-mini", "matchMode": "exact"}},
		"healthCheckModel": "gpt-4o-mini",
	}
	rejectedRaw, marshalErr := json.Marshal(rejected)
	if marshalErr != nil {
		t.Fatalf("序列化拒绝载荷失败：%v", marshalErr)
	}
	_, err = env.store.PatchFamily(ctx, scope, familyID, FamilyPatchInput{
		ExpectedConfigRevision: patchRevision,
		SharedRaw:              ptrString(string(rejectedRaw)),
	})
	var validation *ValidationError
	if err == nil || !errors.As(err, &validation) || !strings.Contains(err.Error(), "非对话域") {
		t.Fatalf("image 域 shared 携带协议应返回非对话域 ValidationError：%v", err)
	}
	var parentRevision int64
	var parentShared string
	if err := env.db.QueryRow(`SELECT config_revision, shared_config
		FROM juhe_business.account_families WHERE id = $1`, familyID).
		Scan(&parentRevision, &parentShared); err != nil {
		t.Fatalf("读取父行失败：%v", err)
	}
	if parentRevision != patchRevision || strings.Contains(parentShared, "images_json") {
		t.Fatalf("拒绝后父行被写入：revision=%d shared=%s", parentRevision, parentShared)
	}
	for id, before := range memberRevisions {
		var revision int64
		if err := env.db.QueryRow(`SELECT config_revision FROM juhe_business.accounts WHERE id = $1`, id).
			Scan(&revision); err != nil {
			t.Fatalf("读取子账户 %s 失败：%v", id, err)
		}
		if revision != before+1 {
			t.Fatalf("拒绝后子账户 %s 修订号被推进：%d", id, revision)
		}
	}
}
