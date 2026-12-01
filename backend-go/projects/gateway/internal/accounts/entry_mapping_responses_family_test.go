package accounts

// responses→responses 同族改名映射回归（2026-11-02 生产缺陷）。
//
// 生产现象：编辑 AI 账户时把「账号模型别名」的上游协议选成 Responses，保存
// 恒 400「请求参数无效」（账户 api.zeekai.cc-v44hst，2026-11-02 14:09-14:12
// 连续 4 次）。根因是写侧 §5.2 矩阵 entryMappingPairTargetModes 漏了
// responses→responses——前端 accountModelMappingProtocolMatrix 把它当同族
// 改名放行、运行时 IsAdmissibleModelMapping 的 source==upstream 分支也放行，
// 只有写侧校验拒绝；且生产库里已有 144 行此类存量映射（导入链直插写入）。
//
// 矩阵外的组合仍必须拒绝，且拒绝文案必须是中文：kernel localize 会把不含
// CJK 的 400 文案改写成「请求参数无效」，原文从响应侧不可见（BUG-0337 口径）。

import (
	"net/http"
	"strings"
	"testing"
)

// TestResponsesIdentityMappingCoexistsWithChatAliases 覆盖生产截图的同族改名
// 载荷（2026-11-02 生产缺陷）：同族改名映射在账户所选协议内必须全部保存；
// 协议单选（2026-12-01）后一个账户恰好一个协议，chat_completions→chat_completions
// 与 responses→responses 不再跨协议共存于同一账户——Chat Completions 账户提交
// Responses 同族改名按目标连接缺 Responses 形态拒绝，且中文可归因。
func TestResponsesIdentityMappingCoexistsWithChatAliases(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	// 缺省协议 = Chat Completions：连接与凭据影子只有 chat 对。
	chatID := w2PatchAccount(t, env, "chat 同族改名")
	if modes := m2AccountModes(t, env, chatID); !unorderedStringListEqual(modes, []string{"chat_json", "chat_sse"}) {
		t.Fatalf("缺省协议（Chat Completions）凭据 modes 应为 chat 对：%v", modes)
	}
	supportedModels := `"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"},{"model":"gpt-4o","matchMode":"exact"}],`
	chatAlias := `{"sourceModel":"chat-alias","sourceEndpointFamily":"chat_completions","targetSupportedModel":"gpt-4o","targetEndpointFamily":"chat_completions"}`
	responsesAlias := `{"sourceModel":"responses-alias","sourceEndpointFamily":"responses","targetSupportedModel":"gpt-4o","targetEndpointFamily":"responses"}`

	code, payload := w2PatchBody(t, env, chatID, supportedModels+`"modelMappings":[`+chatAlias+`]`)
	if code != http.StatusOK {
		t.Fatalf("Chat Completions 同族改名应保存成功：%d %v", code, payload)
	}
	if modes := m2AccountModes(t, env, chatID); !unorderedStringListEqual(modes, []string{"chat_json", "chat_sse"}) {
		t.Fatalf("映射提交不应改写连接同步后的 modes：%v", modes)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = ?
		AND source_endpoint_family = 'chat_completions' AND target_endpoint_family = 'chat_completions'`, chatID); got != 1 {
		t.Fatalf("chat_completions 同族改名映射未落库：%d", got)
	}

	// 跨协议：Chat Completions 账户提交 responses→responses → 400（修复前整批
	// 400 的连带拒绝已不存在，但 Responses 目标形态仍必须真实具备）。
	code, payload = w2PatchBody(t, env, chatID, supportedModels+`"modelMappings":[`+chatAlias+`,`+responsesAlias+`]`)
	if code != http.StatusBadRequest {
		t.Fatalf("Chat Completions 账户的 Responses 同族改名应按目标连接缺 Responses 形态拒绝：%d %v", code, payload)
	}
	if message, _ := payload["message"].(string); !strings.Contains(message, "账号模型别名") || !strings.Contains(message, "Responses") {
		t.Fatalf("拒绝文案应中文点名 Responses 上游形态缺失：%v", payload["message"])
	}

	// Responses 协议账户：responses→responses 同族改名落库。
	responsesCode, responsesPayload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		strings.Replace(createPayload("responses 同族改名"), `"providerCode":"gpt",`, `"providerCode":"gpt","protocolFace":"responses",`, 1))
	if responsesCode != http.StatusCreated {
		t.Fatalf("create responses 账户: %d %v", responsesCode, responsesPayload)
	}
	responsesID := dataMap(t, responsesPayload)["id"].(string)
	code, payload = w2PatchBody(t, env, responsesID, supportedModels+`"modelMappings":[`+responsesAlias+`]`)
	if code != http.StatusOK {
		t.Fatalf("Responses 账户同族改名应保存成功：%d %v", code, payload)
	}
	if modes := m2AccountModes(t, env, responsesID); !unorderedStringListEqual(modes, []string{"responses_json", "responses_sse"}) {
		t.Fatalf("Responses 账户凭据 modes 应为 Responses 对：%v", modes)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = ?
		AND source_endpoint_family = 'responses' AND target_endpoint_family = 'responses'`, responsesID); got != 1 {
		t.Fatalf("responses 同族改名映射未落库：%d", got)
	}
}

// TestResponsesIdentityMappingStillRejectsUnsupportedPairs 锁定矩阵边界：
// responses→responses 放行不能顺带放开其它非法组合，且拒绝文案必须中文可归因。
func TestResponsesIdentityMappingStillRejectsUnsupportedPairs(t *testing.T) {
	cases := []struct {
		name    string
		source  string
		target  string
		message string
	}{
		{
			// chat_completions→responses 由 §5.2 明确禁止：Chat 请求无法合成
			// Responses 的服务端状态、compact 与 hosted tools 语义。
			name: "chat 到 responses", source: "chat_completions", target: "responses",
			message: "Chat Completions 到 Responses",
		},
		{
			name: "responses 到 tts", source: "responses", target: "tts",
			message: "Responses 到 TTS",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateEntryMappingFamilyLinkage(tc.source, tc.target,
				[]string{"chat_json", "chat_sse", "responses_json", "responses_sse", "audio_speech"})
			if err == nil {
				t.Fatalf("%s→%s 应拒绝", tc.source, tc.target)
			}
			// 含 CJK 才不会被 kernel localize 改写（BUG-0337 口径）：断言原文
			// 同时带中文前缀与两端族名，用户可直接归因。
			if !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("拒绝文案应点名协议组合并含中文：%v", err)
			}
			if !strings.Contains(err.Error(), "账号模型别名") {
				t.Fatalf("拒绝文案应含中文前缀（localize 不改写）：%v", err)
			}
		})
	}
}

// TestResponsesIdentityMappingRequiresResponsesModes 锁定 §6.2 联动：放行
// family pair 不等于放行任意账户——目标连接必须真实具备
// responses_json/responses_sse 之一，否则仍 400 且中文可归因。v27 起目标支持
// 项是 identity（不声明 mode），mode 门只对目标连接生效。
func TestResponsesIdentityMappingRequiresResponsesModes(t *testing.T) {
	err := validateEntryMappingFamilyLinkage("responses", "responses",
		[]string{"chat_json", "chat_sse"})
	if err == nil {
		t.Fatal("连接缺 Responses 形态时应拒绝")
	}
	if !strings.Contains(err.Error(), "账号模型别名") || !strings.Contains(err.Error(), "Responses") {
		t.Fatalf("应中文点名 Responses 上游形态缺失：%v", err)
	}

	// 目标连接具备任一可执行形态即放行（不要求形态全等）。
	if err := validateEntryMappingFamilyLinkage("responses", "responses",
		[]string{"responses_json", "responses_sse"}); err != nil {
		t.Fatalf("responses_json/responses_sse 连接应可执行：%v", err)
	}
	if err := validateEntryMappingFamilyLinkage("responses", "responses",
		[]string{"chat_json", "chat_sse", "responses_json"}); err != nil {
		t.Fatalf("混排形态连接应可执行：%v", err)
	}
}
