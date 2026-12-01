package accountstransfer

// P2b2（自定义模型与模型映射设计 §11.5 + AI账户导入协议）v27 wire 定向回归：
// 导入 v1/v2 双版本解析（支持项对象/字符串、映射 v27 键与 v1 遗留键）、批量映射
// 归一（仅 v27 键）、v27 canonical diff 等价、导出协议版本常量与
// supportedModels JSON 形状。纯函数臂离线运行；端到端往返/缺省回填/整份不可
// 确认臂见 accounts 包 p2b2_transfer_roundtrip_test.go（PG 门）。

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

func TestP2B2ImportModelMappingsFieldV2AndV1(t *testing.T) {
	// v2：sourceMatchMode + targetSupportedModel/targetEndpointFamily + enabled；
	// 目标连接由写侧按账户唯一启用连接解析，条目不携带连接键；恒等条目丢弃。
	v2 := []any{
		map[string]any{
			"sourceModel": "alias-a", "sourceMatchMode": "prefix",
			"sourceEndpointFamily": "chat_completions",
			"targetSupportedModel": "gpt-4.1", "targetEndpointFamily": "chat_completions",
			"enabled": false,
		},
		map[string]any{
			"sourceModel": "same", "sourceEndpointFamily": "chat_completions",
			"targetSupportedModel": "same", "targetEndpointFamily": "chat_completions",
		},
		map[string]any{
			"sourceModel":          "alias-b",
			"sourceEndpointFamily": "chat_completions",
			"targetSupportedModel": "gpt-4o-mini", "targetEndpointFamily": "chat_completions",
		},
	}
	messages := []string{}
	mappings := ImportModelMappingsField(map[string]any{"modelMappings": v2}, "modelMappings", "账户 modelMappings", &messages, 2)
	if len(messages) != 0 {
		t.Fatalf("v2 解析不应有消息：%v", messages)
	}
	if len(mappings) != 2 {
		t.Fatalf("恒等条目应丢弃：%+v", mappings)
	}
	if mappings[0].SourceModel != "alias-a" || mappings[0].SourceMatchMode != "prefix" ||
		mappings[0].TargetSupportedModel != "gpt-4.1" || mappings[0].TargetEndpointFamily != "chat_completions" {
		t.Fatalf("v2 条目字段应逐字映射：%+v", mappings[0])
	}
	if mappings[0].Enabled == nil || *mappings[0].Enabled {
		t.Fatalf("v2 enabled=false 应保留：%+v", mappings[0].Enabled)
	}
	if mappings[1].SourceMatchMode != "" {
		t.Fatalf("v2 sourceMatchMode 省略应保持空串（写面默认 exact）：%q", mappings[1].SourceMatchMode)
	}

	// v2 缺必填键 → message。
	broken := []any{map[string]any{"sourceModel": "x", "sourceEndpointFamily": "chat_completions"}}
	messages = []string{}
	if got := ImportModelMappingsField(map[string]any{"modelMappings": broken}, "modelMappings", "账户 modelMappings", &messages, 2); got != nil {
		t.Fatalf("缺目标键应拒绝：%+v", got)
	}
	if len(messages) != 1 || !strings.Contains(messages[0], "targetSupportedModel") {
		t.Fatalf("缺目标键文案应点名 targetSupportedModel：%v", messages)
	}

	// v1：upstreamModel/upstreamEndpointFamily 字面视为支持项原名与目标族，
	// 读取时改写 TargetSupportedModel/TargetEndpointFamily。
	v1 := []any{map[string]any{
		"sourceModel": "old-alias", "sourceEndpointFamily": "chat_completions",
		"upstreamModel": "gpt-4o-mini", "upstreamEndpointFamily": "chat_completions",
	}}
	messages = []string{}
	mappings = ImportModelMappingsField(map[string]any{"modelMappings": v1}, "modelMappings", "账户 modelMappings", &messages, 1)
	if len(messages) != 0 || len(mappings) != 1 {
		t.Fatalf("v1 解析失败：%v %+v", messages, mappings)
	}
	if mappings[0].TargetSupportedModel != "gpt-4o-mini" || mappings[0].TargetEndpointFamily != "chat_completions" {
		t.Fatalf("v1 目标应按字面解析为支持项名字：%+v", mappings[0])
	}
	if mappings[0].UpstreamModel != "" && mappings[0].UpstreamModel != "gpt-4o-mini" {
		t.Fatalf("v1 遗留字段不再承载目标：%+v", mappings[0])
	}

	// v2 缺源键同样拒绝（文案点名 sourceModel）。
	brokenSource := []any{map[string]any{"targetSupportedModel": "y", "targetEndpointFamily": "chat_completions"}}
	messages = []string{}
	if got := ImportModelMappingsField(map[string]any{"modelMappings": brokenSource}, "modelMappings", "账户 modelMappings", &messages, 2); got != nil {
		t.Fatalf("缺源键应拒绝：%+v", got)
	}
	if len(messages) != 1 || !strings.Contains(messages[0], "sourceModel") {
		t.Fatalf("缺源键文案应点名 sourceModel：%v", messages)
	}
}

func TestP2B2ImportOptionalSupportModelItemsField(t *testing.T) {
	messages := []string{}
	items := ImportOptionalSupportModelItemsField(map[string]any{
		"supportedModels": []any{
			map[string]any{"model": "gpt-4.1"},
			map[string]any{"model": "gpt-4*", "matchMode": "prefix"},
		},
	}, "supportedModels", "账户 supportedModels", &messages)
	if len(messages) != 0 {
		t.Fatalf("v2 解析不应有消息：%v", messages)
	}
	if len(items) != 2 || items[0].MatchMode != "exact" || items[1].MatchMode != "prefix" || items[1].Model != "gpt-4*" {
		t.Fatalf("matchMode 省略默认 exact、prefix 保留星名：%+v", items)
	}

	messages = []string{}
	if got := ImportOptionalSupportModelItemsField(map[string]any{
		"supportedModels": []any{map[string]any{"model": "m", "matchMode": "bogus"}},
	}, "supportedModels", "账户 supportedModels", &messages); got != nil {
		t.Fatalf("非法 matchMode 应拒绝：%+v", got)
	}
	if len(messages) != 1 || !strings.Contains(messages[0], "exact 或 prefix") {
		t.Fatalf("非法 matchMode 文案：%v", messages)
	}

	messages = []string{}
	if got := ImportOptionalSupportModelItemsField(map[string]any{
		"supportedModels": []any{"legacy-string"},
	}, "supportedModels", "账户 supportedModels", &messages); got != nil {
		t.Fatalf("v2 不接受裸字符串条目：%+v", got)
	}
	if len(messages) != 1 {
		t.Fatalf("裸字符串拒绝文案：%v", messages)
	}

	// 缺省（键不存在）→ nil（由 registry 默认回填臂处理）。
	if got := ImportOptionalSupportModelItemsField(map[string]any{}, "supportedModels", "账户 supportedModels", &[]string{}); got != nil {
		t.Fatalf("缺省应返回 nil：%+v", got)
	}
}

func TestP2B2NormalizeBatchModelMappingsV27Keys(t *testing.T) {
	// v27 键：sourceMatchMode/targetSupportedModel/targetEndpointFamily；
	// 目标连接在写侧按账户唯一启用连接解析，条目不接受连接键。
	value := []any{map[string]any{
		"sourceModel": "batch-alias", "sourceMatchMode": "prefix",
		"sourceEndpointFamily": "chat_completions",
		"targetSupportedModel": "gpt-4.1", "targetEndpointFamily": "chat_completions",
		"enabled": false,
	}}
	mappings, err := NormalizeBatchModelMappings(value)
	if err != nil {
		t.Fatal(err)
	}
	if len(mappings) != 1 || mappings[0].TargetSupportedModel != "gpt-4.1" ||
		mappings[0].SourceMatchMode != "prefix" || *mappings[0].Enabled {
		t.Fatalf("v27 键解析：%+v err=%v", mappings, err)
	}

	// 退役/未知键一律拒绝，不做目标侧兜底。
	for name, record := range map[string]map[string]any{
		"遗留 upstreamModel": func() map[string]any {
			return map[string]any{
				"sourceModel": "old", "sourceEndpointFamily": "chat_completions",
				"upstreamModel": "gpt-4o-mini", "upstreamEndpointFamily": "chat_completions",
			}
		}(),
		"退役 targetConnectionPresetCode": {
			"sourceModel": "old", "sourceEndpointFamily": "chat_completions",
			"targetSupportedModel": "gpt-4o-mini", "targetEndpointFamily": "chat_completions",
			"targetConnectionPresetCode": "gpt_openai_v1",
		},
	} {
		if _, err := NormalizeBatchModelMappings([]any{record}); err == nil ||
			!strings.Contains(err.Error(), "未知字段") {
			t.Fatalf("%s 应拒绝：%v", name, err)
		}
	}

	// 无连接键仍可解析；缺目标键拒绝。
	_, err = NormalizeBatchModelMappings([]any{map[string]any{
		"sourceModel": "np", "sourceEndpointFamily": "chat_completions",
		"targetSupportedModel": "gpt-4.1", "targetEndpointFamily": "chat_completions",
	}})
	if err != nil {
		t.Fatalf("不带连接键应通过：%v", err)
	}
	_, err = NormalizeBatchModelMappings([]any{map[string]any{
		"sourceModel": "np", "sourceEndpointFamily": "chat_completions",
	}})
	if err == nil || !strings.Contains(err.Error(), "targetSupportedModel") {
		t.Fatalf("缺目标键应拒绝并点名：%v", err)
	}
}

func TestP2B2ModelMappingsEqualV27Canonical(t *testing.T) {
	enabled := true
	disabled := false
	left := []accountscore.ModelMapping{{
		SourceModel: "a", SourceEndpointFamily: "chat_completions",
		TargetSupportedModel: "gpt-4.1", TargetEndpointFamily: "chat_completions",
		Enabled: &enabled,
	}}
	// 旧字段形状（Upstream* 兜底）与 v27 字段形状等价（canonical 键一致）。
	right := []accountscore.ModelMapping{{
		SourceModel: "a", SourceEndpointFamily: "chat_completions",
		UpstreamModel: "gpt-4.1", UpstreamEndpointFamily: "chat_completions",
		Enabled: &enabled,
	}}
	if !ModelMappingsEqual(left, right) {
		t.Fatal("legacy 与 v27 字段形状应在 canonical 键下等价")
	}
	// enabled 差异 → 不等价。
	right[0].Enabled = &disabled
	if ModelMappingsEqual(left, right) {
		t.Fatal("enabled 差异必须判定为不等价")
	}
	right[0].Enabled = &enabled
	// sourceMatchMode 参与键（缺省 exact 归一）。
	prefixLeft := []accountscore.ModelMapping{{
		SourceModel: "a", SourceMatchMode: "prefix", SourceEndpointFamily: "chat_completions",
		TargetSupportedModel: "gpt-4.1", TargetEndpointFamily: "chat_completions",
		Enabled: &enabled,
	}}
	if ModelMappingsEqual(left, prefixLeft) {
		t.Fatal("sourceMatchMode 差异必须判定为不等价")
	}
}

func TestP2B2ExportV4Shapes(t *testing.T) {
	// v4 协议：账户行携带 protocolFamily + protocolFace（一个账户恰好一个协议）
	// + baseUrl（唯一连接），OAuth/连接集合/账户类型维度已退役；支持项对象数组
	// 形状与 v2 一致。
	if AccountImportProtocolVersion != 4 {
		t.Fatalf("导出协议版本应为 4：%d", AccountImportProtocolVersion)
	}
	exported := ExportAccount{
		ProtocolFace: "chat_completions",
		SupportedModels: []accountscore.SupportedModelInput{
			{Model: "gpt-4.1", MatchMode: "exact"},
			{Model: "gpt-4*", MatchMode: "prefix"},
		},
	}
	raw, err := json.Marshal(exported)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	models, ok := decoded["supportedModels"].([]any)
	if !ok || len(models) != 2 {
		t.Fatalf("supportedModels 应为对象数组：%v", decoded["supportedModels"])
	}
	first, _ := models[0].(map[string]any)
	if first["model"] != "gpt-4.1" || first["matchMode"] != "exact" {
		t.Fatalf("v2 支持项形状应为 {model, matchMode}：%v", first)
	}
	second, _ := models[1].(map[string]any)
	if second["matchMode"] != "prefix" || second["model"] != "gpt-4*" {
		t.Fatalf("prefix 项应带星原名原样导出：%v", second)
	}
	// protocolFace 是 v4 必带键（无 omitempty：协议是账户不可变事实）。
	if decoded["protocolFace"] != "chat_completions" {
		t.Fatalf("v4 账户行必须携带 protocolFace：%v", decoded)
	}
	// 缺协议的行序列化后 protocolFace 为空串（导入侧必填校验拒绝）。
	withoutFace, err := json.Marshal(ExportAccount{SupportedModels: []accountscore.SupportedModelInput{}})
	if err != nil {
		t.Fatal(err)
	}
	var decodedWithout map[string]any
	if err := json.Unmarshal(withoutFace, &decodedWithout); err != nil {
		t.Fatal(err)
	}
	if face, exists := decodedWithout["protocolFace"]; !exists || face != "" {
		t.Fatalf("protocolFace 不得省略键：%v", decodedWithout)
	}
}
