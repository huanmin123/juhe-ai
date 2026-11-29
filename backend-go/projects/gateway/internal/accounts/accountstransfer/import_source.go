package accountstransfer

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	"github.com/huanminabc/juhe-ai/backend-go-platform/vendorinfer"
)

// Import source adapters mirror account-import-source-adapters.ts: the
// third-party shapes (Sub2API exports, NewAPI/One-API channel dumps and
// CLIProxyAPI configs) are rewritten into the native import document before
// planning. CLIProxyAPI string input decodes through YAML (JSON is a YAML
// subset) via ParseCpaInput in import_source_yaml.go.

const (
	ImportSourceNative  = "native"
	ImportSourceSub2Api = "sub2api"
	ImportSourceNewAPI  = "newapi"
	ImportSourceCPA     = "cpa"
	ImportSourceOneAPI  = "oneapi"
)

var ImportSourceModes = map[string]bool{
	ImportSourceNative: true, ImportSourceSub2Api: true, ImportSourceNewAPI: true,
	ImportSourceCPA: true, ImportSourceOneAPI: true,
}

// ImportSourceSummary mirrors AccountImportSourceSummary.
type ImportSourceSummary struct {
	Mode          string   `json:"mode"`
	Records       int      `json:"records"`
	Accepted      int      `json:"accepted"`
	Skipped       int      `json:"skipped"`
	IgnoredFields int      `json:"ignoredFields"`
	Messages      []string `json:"messages"`
}

// SourceLabel mirrors SourceLabel.
func SourceLabel(mode string) string {
	if mode == ImportSourceNewAPI {
		return "NewAPI"
	}
	return "One-API"
}

const (
	MaxImportedAccounts      = 50
	MaxImportedProxies       = 20
	DefaultOpenAIBaseURL     = "https://api.openai.com/v1"
	importSourceMessageLimit = 8
	gptVendorCode            = accountscore.GptVendorCode
	GptOpenAIV1ProfileID     = "profile_gpt_openai_v1"
)

// sourceAdapterEntries 是来源适配器的推断目录：适配器不读库，目录恒空，
// vendorinfer 只走静态模型名前缀表（gpt-/claude/gemini/grok/deepseek/glm/
// qwen/doubao/minimax 等）。
var sourceAdapterCatalog = vendorinfer.NewCatalog(nil)

// sourceVendorTarget 是一次来源 API Key 账户的厂商推断结果。
type sourceVendorTarget struct {
	Vendor    string
	Preset    string
	ProfileID string
}

// sourceModelSample 归一模型样本（最多 5 个）用于跳过报告。
func sourceModelSample(models []string) string {
	sample := make([]string, 0, 5)
	for _, model := range models {
		trimmed := strings.TrimSpace(model)
		if trimmed == "" {
			continue
		}
		sample = append(sample, trimmed)
		if len(sample) == 5 {
			break
		}
	}
	if len(sample) == 0 {
		return "（空）"
	}
	return strings.Join(sample, "、")
}

// sourcePresetProfileID 返回 registry preset 对应的档案字面量；映射只在
// shared/contracts 维护一份。
func sourcePresetProfileID(preset string) string {
	profileID, _ := contracts.PresetProfileID(preset)
	return profileID
}

// resolveSourceVendor 解析来源账户的厂商并选 openai_v1 协议面的连接 preset。
// vendorHint 非空表示来源形态本身已显式声明厂商（如 CLIProxyAPI 的 codex-api-key
// 条目 = gpt），否则按来源模型列表经 vendorinfer 推断。返回 (target, "") 表示
// 可导入，返回 (zero, reason) 表示必须跳过并把原因（含模型样本）写入来源报告：
// 所有模型必须命中同一厂商，且该厂商在 openai_v1 面有可承载 chat 的 preset，
// 否则跳过，绝不回落通用连接器。
func resolveSourceVendor(vendorHint string, models []string) (sourceVendorTarget, string) {
	vendor := strings.TrimSpace(vendorHint)
	if vendor == "" {
		if len(models) == 0 {
			return sourceVendorTarget{}, "来源账户缺少模型列表，无法按模型名推断厂商"
		}
		result := sourceAdapterCatalog.Infer(models)
		if !result.OK {
			if len(result.Conflicts) > 0 {
				return sourceVendorTarget{}, "来源模型厂商冲突，无法确定唯一厂商（模型样本：" + sourceModelSample(result.Conflicts) + "）"
			}
			return sourceVendorTarget{}, "来源模型无法推断厂商（模型样本：" + sourceModelSample(models) + "）"
		}
		vendor = result.Vendor
	}
	preset, ok := vendorinfer.ConnectionPreset(vendor, contracts.SurfaceOpenAIV1)
	if !ok {
		return sourceVendorTarget{}, "厂商 " + vendor + " 没有 openai_v1 协议面的连接预设"
	}
	modes := contracts.AllowedModes(contracts.DomainChat, preset, contracts.AccountTypeAPIKey, "")
	if !containsSourceString(modes, "chat_sse") || !containsSourceString(modes, "chat_json") {
		return sourceVendorTarget{}, "厂商 " + vendor + " 的连接预设 " + preset + " 不承载对话请求"
	}
	profileID := sourcePresetProfileID(preset)
	if profileID == "" {
		return sourceVendorTarget{}, "厂商 " + vendor + " 缺少可用的协议档案"
	}
	return sourceVendorTarget{Vendor: vendor, Preset: preset, ProfileID: profileID}, ""
}

func containsSourceString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// AdaptImportSource mirrors adaptAccountImportSource. Native data passes
// through untouched; every other mode rewrites into the native document. The
// assertSafeUpstream port carries the facade upstream base-URL policy
// (upstream_base_url.go assertSafeUpstreamBaseURL).
func AdaptImportSource(data any, mode string, assertSafeUpstream func(string) error) (any, ImportSourceSummary) {
	if mode == ImportSourceNative {
		return data, EmptySourceSummary(mode)
	}
	state := &AdapterState{Source: EmptySourceSummary(mode), assertSafeUpstream: assertSafeUpstream}
	switch mode {
	case ImportSourceSub2Api:
		AdaptSub2API(data, state)
	case ImportSourceNewAPI, ImportSourceOneAPI:
		AdaptChannelSource(data, mode, state)
	default:
		AdaptCLIProxyAPI(data, state)
	}
	if state.Source.Records == 0 && len(state.Source.Messages) == 0 {
		addSourceMessage(state, "未识别到可导入的来源账户记录")
	}
	if state.Source.Skipped > importSourceMessageLimit {
		addSourceMessage(state, fmt.Sprintf("另有 %d 条来源记录未逐项展开", state.Source.Skipped-importSourceMessageLimit))
	}
	// 适配器合成文档钉在协议版本 1（§11.5）：合成记录的 supportedModels 是
	// 字符串数组、映射（如有）是 v1 遗留键，读取按 v1 逐项 exact 解释；缺省
	// 回填由导入计划按 registry 默认具体名承载，适配器不感知版本 2 对象形状。
	document := map[string]any{
		"type":    AccountImportProtocolType,
		"version": float64(1),
	}
	proxies := state.proxies
	if proxies == nil {
		proxies = []any{}
	}
	accounts := state.accounts
	if accounts == nil {
		accounts = []any{}
	}
	document["proxies"] = proxies
	document["accounts"] = accounts
	return document, state.Source
}

func EmptySourceSummary(mode string) ImportSourceSummary {
	return ImportSourceSummary{Mode: mode, Messages: []string{}}
}

// AdapterState carries the shared rewrite state across the source adapters;
// assertSafeUpstream is the facade upstream base-URL policy port (set by
// AdaptImportSource and by the facade test forwards via
// SetAdapterStateUpstreamPolicy).
type AdapterState struct {
	Source               ImportSourceSummary
	accounts             []any
	proxies              []any
	proxyRefByKey        map[string]string
	unavailableProxyKeys map[string]bool
	assertSafeUpstream   func(string) error
}

// SetAdapterStateUpstreamPolicy wires the facade upstream base-URL policy port
// on an externally constructed adapter state (facade test forwards).
func SetAdapterStateUpstreamPolicy(state *AdapterState, assert func(string) error) {
	state.assertSafeUpstream = assert
}

func addSourceMessage(state *AdapterState, message string) {
	for _, existing := range state.Source.Messages {
		if existing == message {
			return
		}
	}
	state.Source.Messages = append(state.Source.Messages, message)
}

func skipSourceRecord(state *AdapterState, index int, reason string) {
	state.Source.Skipped++
	if state.Source.Skipped <= importSourceMessageLimit {
		addSourceMessage(state, fmt.Sprintf("第 %d 条来源记录已跳过：%s", index, reason))
	}
}

func countIgnoredRecordKeys(record map[string]any, acceptedKeys map[string]bool, state *AdapterState) {
	for key := range record {
		if !acceptedKeys[key] {
			state.Source.IgnoredFields++
		}
	}
}

func acceptAccount(state *AdapterState, index int, account map[string]any) {
	if len(state.accounts) >= MaxImportedAccounts {
		skipSourceRecord(state, index, fmt.Sprintf("超过单次最多 %d 条账户的限制", MaxImportedAccounts))
		return
	}
	state.accounts = append(state.accounts, account)
	state.Source.Accepted++
}

// ParseSourceJSON mirrors parseJsonInput: string inputs must decode as JSON.
func ParseSourceJSON(value any, label string) (any, error) {
	if text, ok := value.(string); ok {
		var parsed any
		if err := json.Unmarshal([]byte(text), &parsed); err != nil {
			return nil, fmt.Errorf("%s 导入内容必须是 JSON", label)
		}
		return parsed, nil
	}
	return value, nil
}

func AdaptSub2API(input any, state *AdapterState) {
	state.proxyRefByKey = map[string]string{}
	state.unavailableProxyKeys = map[string]bool{}
	parsed, err := ParseSourceJSON(input, "Sub2API")
	if err != nil {
		addSourceMessage(state, err.Error())
		return
	}
	root, ok := parsed.(map[string]any)
	if !ok {
		addSourceMessage(state, "来源导入内容必须是对象")
		return
	}
	data := root
	if inner, ok := root["data"].(map[string]any); ok {
		data = inner
	}
	countIgnoredRecordKeys(data, map[string]bool{
		"type": true, "version": true, "exported_at": true, "proxies": true,
		"accounts": true, "skipped_shadows": true,
	}, state)

	proxies, _ := data["proxies"].([]any)
	for index, value := range proxies {
		AdaptSub2APIProxy(value, index+1, state)
	}
	accounts, _ := data["accounts"].([]any)
	if len(accounts) == 0 {
		addSourceMessage(state, "Sub2API 数据未包含 accounts 数组")
		return
	}
	for index, value := range accounts {
		AdaptSub2APIAccount(value, index+1, state)
	}
}

func AdaptSub2APIProxy(value any, index int, state *AdapterState) {
	record, ok := value.(map[string]any)
	if !ok {
		state.Source.IgnoredFields++
		return
	}
	countIgnoredRecordKeys(record, map[string]bool{
		"proxy_key": true, "name": true, "protocol": true, "host": true, "port": true,
		"username": true, "password": true, "status": true,
	}, state)
	proxyKey := sourceText(record["proxy_key"])
	protocol := normalizeSourceProxyType(record["protocol"])
	host := sourceText(record["host"])
	port := positiveInteger(record["port"])
	active := normalizeSourceStatus(record["status"]) != "disabled"
	if proxyKey == "" || protocol == "" || host == "" || port == 0 || !active {
		if proxyKey != "" {
			if state.unavailableProxyKeys == nil {
				state.unavailableProxyKeys = map[string]bool{}
			}
			state.unavailableProxyKeys[proxyKey] = true
		}
		return
	}
	if len(state.proxies) >= MaxImportedProxies {
		state.unavailableProxyKeys[proxyKey] = true
		return
	}
	ref := fmt.Sprintf("sub2api-proxy-%d", index)
	state.proxyRefByKey[proxyKey] = ref
	entry := map[string]any{
		"ref": ref, "type": protocol, "host": host, "port": float64(port), "enabled": true,
	}
	if name := sourceText(record["name"]); name != "" {
		entry["name"] = name
	} else {
		entry["name"] = fmt.Sprintf("Sub2API 代理 %d", index)
	}
	if username := sourceText(record["username"]); username != "" {
		entry["username"] = username
	}
	if password := sourceText(record["password"]); password != "" {
		entry["password"] = password
	}
	state.proxies = append(state.proxies, entry)
}

func AdaptSub2APIAccount(value any, index int, state *AdapterState) {
	state.Source.Records++
	record, ok := value.(map[string]any)
	if !ok {
		skipSourceRecord(state, index, "账户不是对象")
		return
	}
	countIgnoredRecordKeys(record, map[string]bool{
		"name": true, "notes": true, "platform": true, "type": true, "credentials": true,
		"proxy_key": true, "concurrency": true, "rpm": true, "priority": true, "expires_at": true,
		"supportedModels": true, "healthCheckModel": true, "healthCheckEndpointMode": true,
		"modelMappings": true,
	}, state)
	if !isOpenAISourcePlatform(record["platform"]) {
		skipSourceRecord(state, index, "只支持 OpenAI 平台账户")
		return
	}
	sourceType := normalizeSub2APIAccountType(record["type"])
	if sourceType == "" {
		skipSourceRecord(state, index, "账户类型不是可导入的 API Key 或 OAuth")
		return
	}
	credentials, ok := record["credentials"].(map[string]any)
	if !ok {
		skipSourceRecord(state, index, "缺少 credentials")
		return
	}
	proxyRef, proceed := resolveSub2APIProxyRef(record["proxy_key"], index, state)
	if !proceed {
		return
	}
	input := adaptedAccountInput{
		credentials:    credentials,
		groupName:      "Sub2API 导入",
		status:         "active",
		proxyRef:       proxyRef,
		concurrency:    positiveInteger(record["concurrency"]),
		rpm:            positiveInteger(record["rpm"]),
		priority:       nonNegativeInteger(record["priority"]),
		notes:          sourceText(record["notes"]),
		accountExpires: isoDateString(record["expires_at"]),
		models:         sourceModelStrings(record["supportedModels"]),
	}
	if name := sourceText(record["name"]); name != "" {
		input.name = name
	} else {
		input.name = fmt.Sprintf("Sub2API %s %d", map[string]string{"api_key": "API Key", "oauth": "OAuth"}[sourceType], index)
	}
	var account map[string]any
	skipReason := "缺少可用 OAuth 凭据或 Base URL"
	if sourceType == "api_key" {
		account, skipReason = adaptAPIKeyAccount(input, state)
	} else {
		account = adaptOAuthAccount(input, state)
	}
	if account == nil {
		skipSourceRecord(state, index, skipReason)
		return
	}
	passthroughSub2APIModelFields(account, record)
	acceptAccount(state, index, account)
}

// passthroughSub2APIModelFields 把 Sub2API 导出账户的模型字段透传到转换后的
// native 导入文档记录（export.go ExportAccount 的同名键；键名与 JSON 形态
// 保持原样，由 import.go 的 ImportOptionalStringArrayField /
// ImportModelMappingsField 等解析器按 native 文档同一形态解析）。键缺失或
// 值为空时不写入，保持回退供应商默认支持模型的现状路径。supportedModels
// 例外：73b1cb8b1 起来源记录可为 v2 {model, matchMode} 对象数组，而合成
// 文档钉在协议版本 1（§11.5，字符串支持项逐项 exact），对象原样透传会被
// v1 读取器拒绝——统一按名字投影为字符串数组（matchMode 随 v1 语义取 exact）。
func passthroughSub2APIModelFields(account map[string]any, record map[string]any) {
	if value, exists := record["supportedModels"]; exists && sourceNonEmptyValue(value) {
		if names := sourceModelStrings(value); len(names) > 0 {
			list := make([]any, 0, len(names))
			for _, name := range names {
				list = append(list, name)
			}
			account["supportedModels"] = list
		}
	}
	for _, key := range []string{"healthCheckModel", "healthCheckEndpointMode", "modelMappings"} {
		if value, exists := record[key]; exists && sourceNonEmptyValue(value) {
			account[key] = value
		}
	}
}

// cpaModelsShaped 判定 CPA 的 models/supportedModels 键是否为合法模型列表形态
// （string 或 []any）：合法形态由适配器读取用于厂商推断，不再计入 ignoredFields；
// 非法形态保持原计数语义。
func cpaModelsShaped(value any) bool {
	switch value.(type) {
	case string, []any:
		return true
	default:
		return false
	}
}

// sourceNonEmptyValue 判定透传值是否存在且非空：nil、空白字符串与空数组视
// 为空；其余形态原样放行，非法形态交给导入计划层的字段解析器报错。
func sourceNonEmptyValue(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(typed) != ""
	case []any:
		return len(typed) > 0
	default:
		return true
	}
}

// resolveSub2APIProxyRef mirrors resolveSub2ApiProxyRef: (ref, true) when the
// account may continue, (nil, false)/(ref, false) when it must stop.
func resolveSub2APIProxyRef(value any, index int, state *AdapterState) (string, bool) {
	proxyKey := sourceText(value)
	if proxyKey == "" {
		return "", true
	}
	if ref, ok := state.proxyRefByKey[proxyKey]; ok {
		return ref, true
	}
	if state.unavailableProxyKeys[proxyKey] {
		skipSourceRecord(state, index, "引用的来源代理不可用或超过本次导入上限")
		return "", false
	}
	skipSourceRecord(state, index, "引用的来源代理不存在")
	return "", false
}

func AdaptChannelSource(input any, mode string, state *AdapterState) {
	parsed, err := ParseSourceJSON(input, SourceLabel(mode))
	if err != nil {
		addSourceMessage(state, err.Error())
		return
	}
	records := extractChannelRecords(parsed)
	if len(records) == 0 {
		addSourceMessage(state, fmt.Sprintf("%s 数据未包含 Channel 记录", SourceLabel(mode)))
		return
	}
	for index, value := range records {
		state.Source.Records++
		record, ok := value.(map[string]any)
		if !ok {
			skipSourceRecord(state, index+1, "Channel 不是对象")
			continue
		}
		// models 不进静态白名单：由手工逻辑映射为 supportedModels。形态合法
		// （string 或 []any，含归一后为空）时豁免计数；形态非法（数字、布尔、
		// 对象等）时保持不在白名单，恢复按非核心字段计入 ignoredFields 的既有
		// 语义，同时避免手工逻辑与计数遍历双重计数。
		countIgnoredRecordKeys(record, map[string]bool{
			"id": true, "type": true, "key": true, "base_url": true, "name": true,
			"group": true, "status": true,
			"models": isSourceModelsShaped(record["models"]),
		}, state)
		if !isOpenAIChannel(record["type"], mode) {
			skipSourceRecord(state, index+1, "Channel 不是该来源定义的 OpenAI 类型")
			continue
		}
		apiKeys := sourceAPIKeyList(record["key"])
		if len(apiKeys) == 0 || len(apiKeys) > 10 {
			if len(apiKeys) == 0 {
				skipSourceRecord(state, index+1, "Channel 缺少 API Key")
			} else {
				skipSourceRecord(state, index+1, "Channel API Key 数量超过 10 条")
			}
			continue
		}
		baseURL := sourceText(record["base_url"])
		if baseURL == "" {
			baseURL = DefaultOpenAIBaseURL
		}
		if !SafeSourceBaseURL(baseURL, state) {
			skipSourceRecord(state, index+1, "Channel Base URL 不符合上游地址策略")
			continue
		}
		name := sourceText(record["name"])
		if name == "" {
			name = fmt.Sprintf("%s Channel %d", SourceLabel(mode), index+1)
		}
		channelModels := sourceModelStrings(record["models"])
		account, skipReason := buildSourceAPIKeyAccount(apiKeys, baseURL, name,
			sourceGroupName(record["group"], fmt.Sprintf("%s 导入", SourceLabel(mode))),
			normalizeChannelStatus(record["status"]), "", 0, 0, -1, "", "", channelModels, "")
		if account == nil {
			skipSourceRecord(state, index+1, skipReason)
			continue
		}
		// channel 的 models 列表映射为 native 文档的 supportedModels（TrimSpace、
		// 丢空、首次出现顺序去重）；models 键缺失时不写入；空串、空数组等形态
		// 合法但归一后为空的输入不写入也不计数，保持回退供应商默认支持模型。
		// 数字、布尔、对象等非法形态不写入、不跳过记录，由白名单计数遍历按
		// 非核心字段计入 ignoredFields（见上方 countIgnoredRecordKeys 的形态
		// 豁免）。model_mapping 字段不在白名单内，维持计入 ignoredFields。
		if models := sourceModelList(record["models"]); len(models) > 0 {
			account["supportedModels"] = models
		}
		acceptAccount(state, index+1, account)
	}
}

func AdaptCLIProxyAPI(input any, state *AdapterState) {
	parsed, ok := ParseCpaInput(input, state)
	if !ok {
		return
	}
	root, recordOK := parsed.(map[string]any)
	if !recordOK {
		addSourceMessage(state, "来源导入内容必须是对象")
		return
	}
	sourceType := strings.ToLower(firstSourceText(root["type"], recordField(root, "metadata", "type"), root["provider"]))
	if sourceType == "codex" {
		AdaptCPACodexAuthFile(root, state)
		return
	}
	countIgnoredRecordKeys(root, map[string]bool{
		"codex-api-key": true, "codex_api_key": true,
		"openai-compatibility": true, "openai_compatibility": true,
	}, state)
	if state.proxyRefByKey == nil {
		state.proxyRefByKey = map[string]string{}
		state.unavailableProxyKeys = map[string]bool{}
	}
	codexEntries, _ := firstPresentList(root, "codex-api-key", "codex_api_key")
	for index, value := range codexEntries {
		// codex-api-key 条目是显式 Codex（gpt）凭据：来源类型本身确定厂商，
		// 不依赖模型列表。
		AdaptCPAAPIKeyEntry(value, index+1, "CLIProxyAPI Codex API Key", "CLIProxyAPI 导入", "", nil, gptVendorCode, state)
	}
	providers, _ := firstPresentList(root, "openai-compatibility", "openai_compatibility")
	for providerIndex, value := range providers {
		provider, ok := value.(map[string]any)
		if !ok {
			state.Source.IgnoredFields++
			continue
		}
		countIgnoredRecordKeys(provider, map[string]bool{
			"name": true, "base-url": true, "base_url": true,
			"api-key-entries": true, "api_key_entries": true,
			"models": cpaModelsShaped(provider["models"]), "supportedModels": cpaModelsShaped(provider["supportedModels"]),
		}, state)
		providerName := sourceText(provider["name"])
		if providerName == "" {
			providerName = fmt.Sprintf("CLIProxyAPI OpenAI Provider %d", providerIndex+1)
		}
		providerBaseURL := firstSourceText(provider["base-url"], provider["base_url"])
		providerModels := sourceModelStrings(firstPresent(provider, "models", "supportedModels"))
		entries, _ := firstPresentList(provider, "api-key-entries", "api_key_entries")
		for entryIndex, entry := range entries {
			entryRecord, _ := entry.(map[string]any)
			entryModels := providerModels
			if own := sourceModelStrings(firstPresent(entryRecord, "models", "supportedModels")); len(own) > 0 {
				entryModels = own
			}
			AdaptCPAAPIKeyEntry(entry, entryIndex+1, providerName, "CLIProxyAPI 导入", providerBaseURL, entryModels, "", state)
		}
	}
	if state.Source.Records == 0 {
		addSourceMessage(state, "CLIProxyAPI 配置未包含 codex-api-key 或 openai-compatibility API Key")
	}
}

func AdaptCPAAPIKeyEntry(value any, index int, label, groupName, baseURL string, models []string, vendorHint string, state *AdapterState) {
	state.Source.Records++
	record, _ := value.(map[string]any)
	if record != nil {
		countIgnoredRecordKeys(record, map[string]bool{
			"api-key": true, "api_key": true, "key": true, "base-url": true, "base_url": true,
			"models": cpaModelsShaped(record["models"]), "supportedModels": cpaModelsShaped(record["supportedModels"]),
		}, state)
	}
	var keyValue any = value
	if record != nil {
		keyValue = firstPresent(record, "api-key", "api_key", "key")
	}
	apiKeys := sourceAPIKeyList(keyValue)
	if len(apiKeys) == 0 || len(apiKeys) > 10 {
		if len(apiKeys) == 0 {
			skipSourceRecord(state, index, "缺少 API Key")
		} else {
			skipSourceRecord(state, index, "API Key 数量超过 10 条")
		}
		return
	}
	// record may be a nil map: reads stay nil-safe and firstSourceText skips
	// the blank results (mirror of firstText(record?.['base-url'], ...)).
	resolved := firstSourceText(record["base-url"], record["base_url"], baseURL)
	if resolved == "" {
		resolved = DefaultOpenAIBaseURL
	}
	if !SafeSourceBaseURL(resolved, state) {
		skipSourceRecord(state, index, "API Key Base URL 不符合上游地址策略")
		return
	}
	account, skipReason := buildSourceAPIKeyAccount(apiKeys, resolved,
		fmt.Sprintf("%s %d", label, index), groupName, "active", "", 0, 0, -1, "", "", models, vendorHint)
	if account == nil {
		skipSourceRecord(state, index, skipReason)
		return
	}
	acceptAccount(state, index, account)
}

func AdaptCPACodexAuthFile(root map[string]any, state *AdapterState) {
	state.Source.Records++
	tokens := root
	if tokenData, ok := root["token_data"].(map[string]any); ok {
		merged := map[string]any{}
		for key, value := range tokenData {
			merged[key] = value
		}
		for key, value := range root {
			merged[key] = value
		}
		tokens = merged
	}
	countIgnoredRecordKeys(root, map[string]bool{
		"type": true, "provider": true, "metadata": true, "token_data": true,
		"access_token": true, "accessToken": true, "refresh_token": true, "refreshToken": true,
		"id_token": true, "idToken": true, "email": true, "account_id": true, "accountId": true,
		"chatgpt_account_id": true, "expires_at": true, "expiresAt": true, "name": true, "id": true,
	}, state)
	credentials := sourceOAuthCredentials(tokens, state)
	if credentials == nil {
		skipSourceRecord(state, 1, "Codex auth-file 缺少可用 OAuth 凭据")
		return
	}
	name := firstSourceText(tokens["email"], root["email"], root["name"], root["id"])
	if name == "" {
		name = "CLIProxyAPI Codex OAuth"
	}
	codexAccount := map[string]any{
		"name":                      name,
		"providerCode":              gptVendorCode,
		"providerProtocolProfileId": GptOpenAIV1ProfileID,
		"type":                      "oauth",
		"status":                    "active",
		"groupName":                 "CLIProxyAPI 导入",
		"credentials":               credentials,
	}
	applySourceConnections(codexAccount, contracts.PresetDefaultBaseURL(contracts.PresetGPTOpenAIV1), contracts.PresetGPTOpenAIV1, true)
	acceptAccount(state, 1, codexAccount)
}

// adaptedAccountInput is the shared shape for the sub2api adapters.
type adaptedAccountInput struct {
	credentials map[string]any
	name        string
	groupName   string
	status      string
	proxyRef    string
	concurrency int
	// rpm 是来源记录的每分钟请求上限（AI账户每分钟请求上限设计 §6.4）：>0 才写
	// native 文档的 rpmLimit，0（源无该键）省略，导入缺省落 0。
	rpm            int
	priority       int
	notes          string
	accountExpires string
	// models 是来源账户声明的模型列表（Sub2API supportedModels / Channel
	// models）。API Key 通道据此推断唯一厂商；OAuth 通道不用。
	models []string
}

func adaptAPIKeyAccount(input adaptedAccountInput, state *AdapterState) (map[string]any, string) {
	countIgnoredRecordKeys(input.credentials, map[string]bool{
		"api_key": true, "api_keys": true, "key": true, "base_url": true,
	}, state)
	apiKeys := sourceAPIKeyList(firstPresent(input.credentials, "api_key", "api_keys", "key"))
	if len(apiKeys) == 0 || len(apiKeys) > 10 {
		return nil, "缺少可用 API Key"
	}
	baseURL := sourceText(input.credentials["base_url"])
	if baseURL != "" && !SafeSourceBaseURL(baseURL, state) {
		return nil, "Base URL 不符合上游地址策略"
	}
	return buildSourceAPIKeyAccount(apiKeys, baseURL, input.name, input.groupName, input.status,
		input.proxyRef, input.concurrency, input.rpm, input.priority, input.notes, input.accountExpires,
		input.models, "")
}

func adaptOAuthAccount(input adaptedAccountInput, state *AdapterState) map[string]any {
	credentials := sourceOAuthCredentials(input.credentials, state)
	if credentials == nil {
		return nil
	}
	account := map[string]any{
		"name":                      input.name,
		"providerCode":              gptVendorCode,
		"providerProtocolProfileId": GptOpenAIV1ProfileID,
		"type":                      "oauth",
		"status":                    input.status,
		"groupName":                 input.groupName,
		"credentials":               credentials,
	}
	applySourceConnections(account, contracts.PresetDefaultBaseURL(contracts.PresetGPTOpenAIV1), contracts.PresetGPTOpenAIV1, true)
	if input.proxyRef != "" {
		account["proxyRef"] = input.proxyRef
	}
	if input.concurrency > 0 {
		account["concurrencyLimit"] = float64(input.concurrency)
	}
	// 每分钟请求上限（设计 §6.4）：源记录带 rpm 且 >0 才写 native 文档的
	// rpmLimit，源无该键（哨兵 0）省略，导入缺省落 0。
	if input.rpm > 0 {
		account["rpmLimit"] = float64(input.rpm)
	}
	if input.priority >= 0 {
		account["priority"] = float64(input.priority)
	}
	if input.accountExpires != "" {
		account["accountExpiresAt"] = input.accountExpires
	}
	if input.notes != "" {
		account["notes"] = input.notes
	}
	return account
}

// applySourceConnections 是来源适配器合成的 §8 连接集合（B1 断点批，设计 §8
// wire schema）：连接 preset 由来源模型推断出的厂商决定（openai_v1 协议面），
// OAuth 通道固定 gpt_openai_v1（gpt OAuth 收窄词表 responses 双形态）；健康检查
// 连接维度随连接写入，模型维度由导入计划在 supportedModels 终值化后按非原生
// 来源契约补齐（适配器不读库，无法预知供应商默认支持模型）。
// 形态顺序与检查形态均流式优先（AI账户检查模型与人工测试设计 2026-10-19
// 定案）：非原生导入的检查形态缺省取 connections[0].EndpointModes 首个可检查
// 形态（import.go），故 endpointModes 自身必须 _sse 在前。
func applySourceConnections(account map[string]any, baseURL, preset string, oauth bool) {
	modes := []any{"chat_sse", "chat_json"}
	healthMode := "chat_sse"
	if oauth {
		modes = []any{"responses_sse", "responses_json"}
		healthMode = "responses_sse"
	}
	if baseURL == "" {
		baseURL = contracts.PresetDefaultBaseURL(preset)
	}
	account["connections"] = []any{map[string]any{
		"connectionPresetCode": preset,
		"baseUrl":              baseURL,
		"endpointModes":        modes,
		"enabled":              true,
	}}
	account["healthCheckConnectionPresetCode"] = preset
	account["healthCheckEndpointMode"] = healthMode
}

// buildSourceAPIKeyAccount mirrors buildApiKeyAccount: absent numeric fields
// use the -1 sentinel and stay out of the document. rpm 走 0 哨兵（>0 才写
// rpmLimit，见 AI账户每分钟请求上限设计 §6.4）。
//
// 供应商身份不再固定 openai：按来源模型列表经 vendorinfer 推断九家真实厂商，
// 用 registry 的 openai_v1 preset 与对应档案字面量落 providerCode /
// providerProtocolProfileId；无法确定、跨厂商冲突或无兼容 preset 时返回
// (nil, reason)，调用方跳过该条来源记录并把原因写入报告（含模型样本）。
func buildSourceAPIKeyAccount(apiKeys []string, baseURL, name, groupName, status, proxyRef string, concurrency, rpm, priority int, notes, accountExpires string, models []string, vendorHint string) (map[string]any, string) {
	target, skipReason := resolveSourceVendor(vendorHint, models)
	if skipReason != "" {
		return nil, skipReason
	}
	if baseURL == "" {
		baseURL = contracts.PresetDefaultBaseURL(target.Preset)
	}
	if baseURL == "" {
		return nil, "厂商 " + target.Vendor + " 的预设缺少默认上游地址"
	}
	account := map[string]any{
		"name":                      name,
		"providerCode":              target.Vendor,
		"providerProtocolProfileId": target.ProfileID,
		"type":                      "api_key",
		"status":                    status,
		"groupName":                 groupName,
		"credentials": map[string]any{
			"api_key":  apiKeys[0],
			"base_url": baseURL,
		},
	}
	applySourceConnections(account, baseURL, target.Preset, false)
	if len(apiKeys) > 1 {
		list := make([]any, 0, len(apiKeys))
		for _, key := range apiKeys {
			list = append(list, key)
		}
		account["credentials"].(map[string]any)["api_keys"] = list
		account["credentials"].(map[string]any)["api_key_strategy"] = "failover"
	}
	if proxyRef != "" {
		account["proxyRef"] = proxyRef
	}
	if concurrency > 0 {
		account["concurrencyLimit"] = float64(concurrency)
	}
	// 每分钟请求上限（设计 §6.4）：来源通道携带 rpm 且 >0 才写 rpmLimit；Channel
	// /CPA 通道不携带（哨兵 0）省略，导入缺省落 0。
	if rpm > 0 {
		account["rpmLimit"] = float64(rpm)
	}
	if priority >= 0 {
		account["priority"] = float64(priority)
	}
	if accountExpires != "" {
		account["accountExpiresAt"] = accountExpires
	}
	if notes != "" {
		account["notes"] = notes
	}
	return account, ""
}

// sourceOAuthCredentials mirrors oauthCredentials.
func sourceOAuthCredentials(value map[string]any, state *AdapterState) map[string]any {
	countIgnoredRecordKeys(value, map[string]bool{
		"access_token": true, "accessToken": true, "refresh_token": true, "refreshToken": true,
		"expires_at": true, "expiresAt": true, "client_id": true, "clientId": true,
		"id_token": true, "idToken": true, "token_type": true, "tokenType": true, "scope": true,
		"email": true, "account_id": true, "accountId": true, "chatgpt_account_id": true,
		"chatgptAccountId": true, "chatgpt_user_id": true, "chatgptUserId": true,
		"plan_type": true, "planType": true, "organization_id": true, "organizationId": true,
		"base_url": true,
	}, state)
	refreshToken := firstSourceText(value["refresh_token"], value["refreshToken"])
	accessToken := firstSourceText(value["access_token"], value["accessToken"])
	accountID := firstSourceText(value["account_id"], value["accountId"], value["chatgpt_account_id"], value["chatgptAccountId"])
	if refreshToken == "" && accessToken == "" {
		return nil
	}
	if accessToken != "" && accountID == "" && refreshToken != "" {
		accessToken = ""
		state.Source.IgnoredFields++
	}
	if accessToken != "" && accountID == "" {
		return nil
	}
	baseURL := sourceText(value["base_url"])
	if baseURL == "" {
		baseURL = DefaultOpenAIBaseURL
	}
	if !SafeSourceBaseURL(baseURL, state) {
		return nil
	}
	credentials := map[string]any{"base_url": baseURL}
	if refreshToken != "" {
		credentials["refresh_token"] = refreshToken
	}
	if accessToken != "" {
		credentials["access_token"] = accessToken
	}
	if text := isoDateString(firstPresent(value, "expires_at", "expiresAt")); text != "" {
		credentials["expires_at"] = text
	}
	if text := firstSourceText(value["client_id"], value["clientId"]); text != "" {
		credentials["client_id"] = text
	}
	if text := firstSourceText(value["id_token"], value["idToken"]); text != "" {
		credentials["id_token"] = text
	}
	if text := firstSourceText(value["token_type"], value["tokenType"]); text != "" {
		credentials["token_type"] = text
	}
	if text := sourceText(value["scope"]); text != "" {
		credentials["scope"] = text
	}
	if text := sourceText(value["email"]); text != "" {
		credentials["email"] = text
	}
	if accountID != "" {
		credentials["account_id"] = accountID
	}
	if text := firstSourceText(value["organization_id"], value["organizationId"]); text != "" {
		credentials["organization_id"] = text
	}
	if text := firstSourceText(value["chatgpt_user_id"], value["chatgptUserId"]); text != "" {
		credentials["chatgpt_user_id"] = text
	}
	if text := firstSourceText(value["plan_type"], value["planType"]); text != "" {
		credentials["plan_type"] = text
	}
	return credentials
}

func extractChannelRecords(value any) []any {
	if list, ok := value.([]any); ok {
		return list
	}
	record, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	if list, ok := record["items"].([]any); ok {
		return list
	}
	if list, ok := record["channels"].([]any); ok {
		return list
	}
	if inner, ok := record["data"]; ok {
		return extractChannelRecords(inner)
	}
	return []any{value}
}

func recordField(record map[string]any, container, key string) any {
	if record == nil {
		return nil
	}
	if inner, ok := record[container].(map[string]any); ok {
		return inner[key]
	}
	return nil
}

// firstPresent returns the first present value among the keys.
func firstPresent(record map[string]any, keys ...string) any {
	for _, key := range keys {
		if value, exists := record[key]; exists && value != nil {
			return value
		}
	}
	return nil
}

// firstPresentList returns the first key that holds an array.
func firstPresentList(record map[string]any, keys ...string) ([]any, bool) {
	for _, key := range keys {
		if list, ok := record[key].([]any); ok {
			return list, true
		}
	}
	return nil, false
}

func sourceText(value any) string {
	if text, ok := value.(string); ok {
		return strings.TrimSpace(text)
	}
	return ""
}

func firstSourceText(values ...any) string {
	for _, value := range values {
		if text := sourceText(value); text != "" {
			return text
		}
	}
	return ""
}

func positiveInteger(value any) int {
	number, ok := value.(float64)
	if !ok || number != float64(int(number)) || int(number) <= 0 {
		return 0
	}
	return int(number)
}

func nonNegativeInteger(value any) int {
	number, ok := value.(float64)
	if !ok || number != float64(int(number)) || int(number) < 0 {
		return -1
	}
	return int(number)
}

func isOpenAISourcePlatform(value any) bool {
	normalized := strings.ToLower(sourceText(value))
	return normalized == "openai" || normalized == "gpt" || normalized == "chatgpt"
}

func isOpenAIChannel(value any, mode string) bool {
	if mode != ImportSourceOneAPI && value == float64(1) {
		return true
	}
	if mode == ImportSourceOneAPI && value == float64(1) {
		return true
	}
	normalized := strings.ToLower(sourceText(value))
	normalized = strings.NewReplacer(" ", "", "_", "", "-", "").Replace(normalized)
	return normalized == "openai" || normalized == "openaicompatible"
}

func normalizeSourceStatus(value any) string {
	if value == float64(0) || value == false {
		return "disabled"
	}
	normalized := strings.ToLower(sourceText(value))
	if normalized == "disabled" || normalized == "inactive" || normalized == "banned" {
		return "disabled"
	}
	return "active"
}

func normalizeChannelStatus(value any) string {
	if value == float64(1) {
		return "active"
	}
	normalized := strings.ToLower(sourceText(value))
	if normalized == "1" || normalized == "active" || normalized == "enabled" {
		return "active"
	}
	return "disabled"
}

func normalizeSourceProxyType(value any) string {
	normalized := strings.ToLower(sourceText(value))
	switch normalized {
	case "http", "https", "socks5", "socks5h":
		return normalized
	default:
		return ""
	}
}

func normalizeSub2APIAccountType(value any) string {
	normalized := strings.ToLower(sourceText(value))
	if normalized == "apikey" || normalized == "api_key" {
		return "api_key"
	}
	if normalized == "oauth" {
		return "oauth"
	}
	return ""
}

func sourceGroupName(value any, fallback string) string {
	normalized := sourceText(value)
	if normalized == "" || strings.ContainsAny(normalized, ",;\n\r") {
		return fallback
	}
	return normalized
}

// isoDateString mirrors the adapter isoDate: strings pass through, epoch
// numbers (seconds or milliseconds) render as ISO.
func isoDateString(value any) string {
	switch typed := value.(type) {
	case string:
		trimmed := strings.TrimSpace(typed)
		return trimmed
	case float64:
		timestamp := int64(typed)
		if timestamp <= 10_000_000_000 {
			timestamp *= 1000
		}
		return time.UnixMilli(timestamp).UTC().Format("2006-01-02T15:04:05.000") + "Z"
	default:
		return ""
	}
}

// sourceAPIKeyList mirrors apiKeyList: nested JSON arrays, newline splits,
// masked keys dropped, duplicates collapsed.
func sourceAPIKeyList(value any) []string {
	input, ok := value.([]any)
	if !ok {
		input = []any{value}
	}
	out := []string{}
	seen := map[string]bool{}
	var addKey func(string)
	addKey = func(raw string) {
		key := strings.TrimSpace(raw)
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, key)
	}
	for _, item := range input {
		text, ok := item.(string)
		if !ok {
			continue
		}
		raw := strings.TrimSpace(text)
		if raw == "" || isMaskedAPIKey(raw) {
			continue
		}
		if strings.HasPrefix(raw, "[") {
			var nested any
			if err := json.Unmarshal([]byte(raw), &nested); err == nil {
				for _, key := range sourceAPIKeyList(nested) {
					addKey(key)
				}
				continue
			}
		}
		for _, line := range strings.Split(raw, "\r\n") {
			for _, piece := range strings.Split(line, "\n") {
				addKey(piece)
			}
		}
	}
	return out
}

func isMaskedAPIKey(value string) bool {
	normalized := strings.ToLower(value)
	return strings.Contains(normalized, "***") ||
		strings.Contains(normalized, "…") ||
		strings.Contains(normalized, "...") ||
		normalized == "<redacted>" || normalized == "[redacted]" || normalized == "masked"
}

// isSourceModelsShaped 判定 channel models 字段的形态是否合法：仅接受 string
// （含空串）与 []any（含空数组、非字符串元素），两者归一为空时由调用方回退
// 供应商默认支持模型；数字、布尔、对象等非法形态不写入 supportedModels、不
// 跳过记录，由 countIgnoredRecordKeys 按非核心字段计入 ignoredFields。
func isSourceModelsShaped(value any) bool {
	switch value.(type) {
	case string, []any:
		return true
	default:
		return false
	}
}

// sourceModelList 把 channel 的 models 字段归一为模型列表：字符串输入按 ASCII
// 逗号、中文逗号、分号（含中文分号）与换行拆分，数组输入取字符串元素与
// {model, matchMode} 对象条目的名字投影（73b1cb8b1 起 supportedModels 为 v2
// 对象数组，来源适配器按名字推断厂商并投影为 v1 合成文档；matchMode 不参与
// 来源推断）；每项 TrimSpace、丢弃空串并按首次出现顺序去重，空结果返回 nil
// （调用方据此不写入 supportedModels）。
func sourceModelList(value any) []any {
	var items []string
	switch typed := value.(type) {
	case string:
		items = strings.FieldsFunc(typed, func(r rune) bool {
			return r == ',' || r == '，' || r == ';' || r == '；' || r == '\n' || r == '\r'
		})
	case []any:
		for _, item := range typed {
			if text, ok := item.(string); ok {
				items = append(items, text)
				continue
			}
			if object, ok := item.(map[string]any); ok {
				if text, ok := object["model"].(string); ok {
					items = append(items, text)
				}
			}
		}
	default:
		return nil
	}
	out := []any{}
	seen := map[string]bool{}
	for _, item := range items {
		model := strings.TrimSpace(item)
		if model == "" || seen[model] {
			continue
		}
		seen[model] = true
		out = append(out, model)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// sourceModelStrings 是 sourceModelList 的 []string 投影（推断输入用；保持
// TrimSpace 去空去重与首次出现顺序）。
func sourceModelStrings(value any) []string {
	items := sourceModelList(value)
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

// safeSourceBaseURL mirrors the safeBaseUrl adapter hook
// (account-import-source-adapters.ts:580-588): the full write-path upstream
// security policy (assertSafeUpstreamBaseUrl → assertSafeUpstreamBaseURL,
// upstream_base_url.go) rejects loopback/private/reserved targets unless the
// runtime config allows or allowlists the origin, and every rejection counts
// one ignored field before the caller skips the record.
// SafeSourceBaseURL mirrors the safeBaseUrl adapter hook
// (account-import-source-adapters.ts:580-588): every rejection counts one
// ignored field before the caller skips the record.
func SafeSourceBaseURL(value string, state *AdapterState) bool {
	if err := state.assertSafeUpstream(value); err != nil {
		state.Source.IgnoredFields++
		return false
	}
	return true
}
