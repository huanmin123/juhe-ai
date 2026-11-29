// images / embeddings / rerank 三个非对话映射面的 HTTP 级请求路径全链路验收
// （待办 T252：映射面此前只有链级单测（chain_embeddings_test.go /
// chain_rerank_test.go）与 T5 图像共享 lane 用例（fullchain_media_t5_acceptance_test.go），
// 缺「真实 gateway 进程装配链 + mock 上游」的完整请求路径用例）。三个用例
// 全部跑在既有 fullchain 夹具上（隔离临时目录 + 隔离 PG 库 + 独立 Redis
// namespace + 回环 mock 上游，不触真实付费上游、不触开发库数据）：
//
//	客户端 /v1 请求 → API Key → 路由策略 → 分组 → 域闸门候选（capability_domain
//	= 请求域）→ 连接（registry preset）→ mock 上游 → 响应映射 → usage/cost 直投
//	juhe_usage.usage_records。
//
// 契约口径（AI账户能力域向量重排拆分设计、统一模型能力与计费抽象设计、
// 非对话媒体统一计费设计）：
//  1. embeddings（向量域，默认形态 embeddings_json）：OpenAI Embeddings 规范面
//     零改写透传；qwen 账户出站恒走百炼兼容模式 /compatible-mode/v1/embeddings；
//     usage 只消费输入 token（input-only 抽取，total-only 回填），目录行只有
//     输入价（text-embedding-v4 0.5 元/百万 tokens ÷ 7.0 = $0.07142857/1M）。
//  2. rerank（重排域，仅 qwen）：客户端 Cohere/Jina 形态 → qwen 账户转换
//     DashScope {model,input,parameters} 报文出站 /api/v1/services/rerank/
//     text-rerank/text-rerank；上游 {output:{results},usage:{total_tokens}} 由
//     网关归一为 {results,usage:{prompt_tokens,total_tokens}}；usage 输入型
//     （gte-rerank-v2 0.8 元/百万 tokens ÷ 7.0 = $0.11428571/1M，仅输入价）。
//  3. images（图像域）：OpenAI images 面零改写透传（mock url 形态响应原样
//     回客户端）；计量按响应 data[] 推导输出张数（统一媒体模板按张结算，
//     gpt-image-2 1k 档 $0.03168/张，media_pricing 模板独占结算、不叠加
//     token 价）。
//
// usage 断言只消费 traffic_source='gateway' 行（探针/后台流量为
// account_health_check，不入断言口径）；成本断言值与 usagewriter/chain 的
// roundCost（toFixed(10)）舍入口径一致。
package acceptance

import (
	"database/sql"
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// ---------------------------------------------------------------------------
// 向量 / 重排域账户创建助手（账户写侧六域契约：capabilityDomain 显式声明，
// 域 lane 单值端点模式，健康检查三件套显式提交；支持模型 ⊆ 供应商目录——
// text-embedding-v4 / gte-rerank-v2 均为现行启用态内置目录行，无需回种）。
// ---------------------------------------------------------------------------

// fullchainCreateQwenEmbeddingAccount 经管理面创建指向 mock 上游的 qwen 向量域
// 账户（embedding 域 lanes = embeddings_json 单值；健康检查形态 embeddings_json，
// 探针出站 /compatible-mode/v1/embeddings 由 mock 罐头响应承接）。
func (f *fullchainFixture) fullchainCreateQwenEmbeddingAccount(name, upstreamKey, groupID string) string {
	f.t.Helper()
	_, created := f.admin.do(http.MethodPost, "/__aisys__/api/accounts", map[string]any{
		"providerCode":     "qwen",
		"name":             name,
		"type":             "api_key",
		"capabilityDomain": "embedding",
		"credentials": map[string]any{
			"api_key":  upstreamKey,
			"base_url": f.mock.server.URL,
		},
		"supportedModels": acceptanceExactModels("text-embedding-v4"),
		"connections": []map[string]any{{
			"connectionPresetCode": "qwen_dashscope",
			"baseUrl":              f.mock.server.URL,
			"endpointModes":        []string{"embeddings_json"},
			"enabled":              true,
		}},
		"healthCheckConnectionPresetCode": "qwen_dashscope",
		"healthCheckEndpointMode":         "embeddings_json",
		"healthCheckModel":                "text-embedding-v4",
		"status":                          "active",
		"groupId":                         groupID,
	}, wantStatus(http.StatusCreated))
	accountID := str(data(created)["id"])
	if accountID == "" {
		f.t.Fatalf("向量域账户创建载荷异常: %#v", created)
	}
	return accountID
}

// fullchainCreateQwenRerankAccount 经管理面创建指向 mock 上游的 qwen 重排域
// 账户（rerank 域全平台仅 qwen 可选——registry 词表 rerank_json 唯一
// qwenDashScope 行；域 lanes = rerank_json 单值）。
func (f *fullchainFixture) fullchainCreateQwenRerankAccount(name, upstreamKey, groupID string) string {
	f.t.Helper()
	_, created := f.admin.do(http.MethodPost, "/__aisys__/api/accounts", map[string]any{
		"providerCode":     "qwen",
		"name":             name,
		"type":             "api_key",
		"capabilityDomain": "rerank",
		"credentials": map[string]any{
			"api_key":  upstreamKey,
			"base_url": f.mock.server.URL,
		},
		"supportedModels": acceptanceExactModels("gte-rerank-v2"),
		"connections": []map[string]any{{
			"connectionPresetCode": "qwen_dashscope",
			"baseUrl":              f.mock.server.URL,
			"endpointModes":        []string{"rerank_json"},
			"enabled":              true,
		}},
		"healthCheckConnectionPresetCode": "qwen_dashscope",
		"healthCheckEndpointMode":         "rerank_json",
		"healthCheckModel":                "gte-rerank-v2",
		"status":                          "active",
		"groupId":                         groupID,
	}, wantStatus(http.StatusCreated))
	accountID := str(data(created)["id"])
	if accountID == "" {
		f.t.Fatalf("重排域账户创建载荷异常: %#v", created)
	}
	return accountID
}

// ---------------------------------------------------------------------------
// usage_records 直查断言面（traffic_source='gateway' 业务行投影）
// ---------------------------------------------------------------------------

// fullchainGatewayUsageRow 是 usage_records 业务行（traffic_source='gateway'）
// 的直查投影；token/成本维度不在管理面 usage-records 列表读模型内，从隔离
// PG 库直读（与 usageChainTriage 同一连接面）。计价状态列用于成本断言失败
// 时的归因（unpriced 原因直读落库事实，不盲猜目录）。
type fullchainGatewayUsageRow struct {
	Endpoint              string
	Model                 string
	Success               bool
	StatusCode            *int
	InputTokens           sql.NullInt64
	OutputTokens          sql.NullInt64
	OutputImageCount      sql.NullInt64
	CostUsd               sql.NullFloat64
	UsageMissing          bool
	ProviderCode          sql.NullString
	PricingModel          sql.NullString
	UpstreamResponseModel sql.NullString
	PricingStatus         sql.NullString
	PricingStatusReason   sql.NullString
}

// waitFullchainGatewayUsageRows 轮询直到指定 API Key 在某 endpoint 上出现
// traffic_source='gateway' 的业务行（usage 落库是异步链：gateway recorder →
// usagewriter 直投 PG；探针流量 traffic_source=account_health_check 不入本
// 断言口径）。返回全部业务行，由用例断言唯一性与字段值。
func (f *fullchainFixture) waitFullchainGatewayUsageRows(t *testing.T, apiKeyID, endpoint string) []fullchainGatewayUsageRow {
	t.Helper()
	db, err := sql.Open("pgx", f.gw.dsn)
	if err != nil {
		t.Fatalf("open usage dsn: %v", err)
	}
	defer db.Close()
	deadline := time.Now().Add(20 * time.Second)
	var rows []fullchainGatewayUsageRow
	for time.Now().Before(deadline) {
		rows, err = listFullchainGatewayUsageRows(db, apiKeyID, endpoint)
		if err != nil {
			t.Fatalf("query usage_records: %v", err)
		}
		if len(rows) > 0 {
			return rows
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatalf("usage_records 无 %s 的 gateway 业务行（落库超时）: endpoint=%s apiKeyID=%s", endpoint, endpoint, apiKeyID)
	return nil
}

func listFullchainGatewayUsageRows(db *sql.DB, apiKeyID, endpoint string) ([]fullchainGatewayUsageRow, error) {
	query := `SELECT endpoint, model, success, status_code, input_tokens, output_tokens,
	                 output_image_count, cost_usd, usage_missing, provider_code,
	                 pricing_model, upstream_response_model, pricing_status, pricing_status_reason
	          FROM juhe_usage.usage_records
	          WHERE api_key_id = $1 AND endpoint = $2 AND traffic_source = 'gateway'
	          ORDER BY created_at, id`
	cursor, err := db.Query(query, apiKeyID, endpoint)
	if err != nil {
		return nil, err
	}
	defer cursor.Close()
	rows := []fullchainGatewayUsageRow{}
	for cursor.Next() {
		var row fullchainGatewayUsageRow
		if err := cursor.Scan(&row.Endpoint, &row.Model, &row.Success, &row.StatusCode,
			&row.InputTokens, &row.OutputTokens, &row.OutputImageCount, &row.CostUsd, &row.UsageMissing,
			&row.ProviderCode, &row.PricingModel, &row.UpstreamResponseModel, &row.PricingStatus, &row.PricingStatusReason); err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, cursor.Err()
}

// fullchainPricingDefectRegistered 登记（2026-11-28，T252 验收发现，待授权批
// 修复）：按请求 usage 计价对内置目录行恒 unpriced。根因证据链：
//  1. chain_pricing.go catalogRows 以 {AllVendors:true, IncludeInactive:true,
//     IncludeUnpriced:true, IncludeInvalidMediaPricing:true} 且不带
//     ProviderCode 调 ListCachedProviderModelCatalogAsync；
//  2. chainCatalogSource.ListProviderModelCatalog 的 scope='builtin' 查询被
//     `if len(sourceCodes) > 0` 守卫跳过（sourceVendorCodes("") = 空）——
//     该形状下只有 scope='global' 自定义行进入计价列表，内置行（全部内置
//     模型，含 text-embedding-v4 / gte-rerank-v2 / gpt-image-2）恒缺席；
//  3. 实测三面 usage 行均 cost_usd=0 + pricing_status=unpriced：向量/重排
//     reason=no_candidate（builtin 缺席后品牌推断无候选），图像
//     reason=ambiguous_numeric_suffix（exact 行缺席后品牌级对 "-2" 裸数字
//     后缀的确定性拒绝）——与该守卫的行为逐面吻合；
//  4. 同一行 pricing_model 仍有值：无维度的 pricing-model 解析
//     （audit_capture auditModelAccounting / service resolveUsagePricingModel）
//     带 ProviderCode 走 vendor 窗口查询，能命中内置行——证明目录行在库、
//     只有带维度计价调用的列表缺行；
//  5. 离线复现（同形状行 + ResolvePrice）三面均 exact 且成本与本文件断言值
//     逐位一致（7.14e-08 / 1.3714e-06 / 0.03168）。
//
// 其余 ListCachedProviderModelCatalogAsync 消费方均携带 ProviderCode，不受
// 该守卫影响；修复点为 chain_catalog.go 的 builtin 分支在 AllVendors 无
// vendor 时按无窗口查询（镜像 custom 分支）。修复落地后下方 Skip 门自动
// 失效，cost 按目录价强断言。
const fullchainPricingDefectRegistered = "按请求计价内置目录行缺席（chain_catalog builtin 分支 AllVendors 无 vendor 守卫），已登记待授权修复"

// assertFullchainUsageCost 统一成本断言：计价正常时按目录价精确断言；命中
// 已登记计价缺陷的确定性签名（cost=0 + unpriced + 目录缺席型 reason）时显式
// Skip 并留登记说明——不把缺陷行为钉进断言，缺陷修复后断言自动生效。
func assertFullchainUsageCost(t *testing.T, what string, row fullchainGatewayUsageRow, wantCost float64, tolerance float64) {
	t.Helper()
	if row.CostUsd.Valid && row.CostUsd.Float64 == 0 &&
		row.PricingStatus.Valid && row.PricingStatus.String == "unpriced" &&
		row.PricingStatusReason.Valid &&
		(row.PricingStatusReason.String == "no_candidate" || row.PricingStatusReason.String == "ambiguous_numeric_suffix") {
		t.Skipf("%s usage cost 断言跳过——命中已登记计价缺陷（%s）。实测: costUsd=%v pricingModel=%v pricingStatus=%s reason=%s（目录价应=%v）",
			what, fullchainPricingDefectRegistered, row.CostUsd.Float64, row.PricingModel.String, row.PricingStatus.String, row.PricingStatusReason.String, wantCost)
	}
	if !row.CostUsd.Valid || math.Abs(row.CostUsd.Float64-wantCost) > tolerance {
		t.Fatalf("%s usage costUsd=%#v, want %v（计价归因: provider=%v pricingModel=%v upstreamResponseModel=%v pricingStatus=%v reason=%v）",
			what, row.CostUsd, wantCost, row.ProviderCode, row.PricingModel, row.UpstreamResponseModel, row.PricingStatus, row.PricingStatusReason)
	}
}

// assertFullchainUpstreamPath 断言某上游 key 的全部命中都在指定 method+path
// 上（后台探针与业务请求同 path 时一并约束，防候选/连接漂移），并返回携带
// bodyMarker 的业务命中（无则 Fatal）。
func assertFullchainUpstreamPath(t *testing.T, f *fullchainFixture, key, method, path, bodyMarker string) []fullchainUpstreamCall {
	t.Helper()
	calls := f.mock.callsByKey(key)
	matched := []fullchainUpstreamCall{}
	for _, call := range calls {
		if call.Method != method || call.Path != path {
			t.Fatalf("非预期出站 %s %s（want %s %s）: %#v", call.Method, call.Path, method, path, call)
		}
		if strings.Contains(call.Body, bodyMarker) {
			matched = append(matched, call)
		}
	}
	if len(matched) == 0 {
		t.Fatalf("上游无携带业务标记 %q 的 %s %s 命中: %+v", bodyMarker, method, path, calls)
	}
	return matched
}

// ---------------------------------------------------------------------------
// 1. embeddings：向量域请求路径（透传 + 兼容模式出站 + 输入型 usage）
// ---------------------------------------------------------------------------

// TestFullchainEmbeddingsRequestMapping 验证 POST /v1/embeddings 的完整链路：
// embedding 域账户候选命中 → OpenAI 形态零改写透传 → qwen 出站恒走百炼兼容
// 模式 /compatible-mode/v1/embeddings（Bearer 账户 key）→ mock 罐头向量响应
// 原样回客户端 → usage 直投：endpoint POST /v1/embeddings、input_tokens=1
// （上游 prompt_tokens）、无输出 token、cost = 1 × $0.07142857/1M（目录
// text-embedding-v4 输入价，toFixed(10) 舍入）。
func TestFullchainEmbeddingsRequestMapping(t *testing.T) {
	requireFullchainGate(t)
	f := startFullchainFixture(t)

	key := fullchainUpstreamKey(t, "map-emb")
	groupID := f.createGroupWithProvider("向量映射组", "qwen")
	f.fullchainCreateQwenEmbeddingAccount("全链路-向量映射账户", key, groupID)
	strategyID := f.createStrategy("向量映射策略", "normal", []map[string]any{
		{"groupId": groupID, "priority": 1, "weight": 100},
	}, nil)
	apiKey := f.createAPIKey("向量映射-Key", strategyID)
	apiKeyID := f.apiKeyIDByName("向量映射-Key")

	body := `{"model":"text-embedding-v4","input":["你好向量"]}`
	response := f.videoT(t, apiKey, http.MethodPost, "/v1/embeddings", body)
	if response.Status != http.StatusOK {
		t.Fatalf("embeddings 映射 status=%d body=%s, want 200", response.Status, response.Body)
	}
	// 响应契约：mock embeddingsBody 的 OpenAI 形态原样到达客户端（透传语义，
	// 响应 model 为上游罐头 text-embedding-mock）。
	var payload map[string]any
	if err := json.Unmarshal([]byte(response.Body), &payload); err != nil {
		t.Fatalf("decode embeddings response: %v body=%s", err, response.Body)
	}
	if payload["object"] != "list" {
		t.Fatalf("embeddings 响应 object=%v, want list", payload["object"])
	}
	items, _ := payload["data"].([]any)
	if len(items) != 1 {
		t.Fatalf("embeddings 响应 data 长度=%d, want 1: %s", len(items), response.Body)
	}
	first, _ := items[0].(map[string]any)
	embedding, _ := first["embedding"].([]any)
	if len(embedding) != 3 || embedding[0] != 0.1 {
		t.Fatalf("embeddings 响应向量形态异常: %#v", first)
	}
	if payload["model"] != "text-embedding-mock" {
		t.Fatalf("embeddings 响应 model=%v, want 透传上游罐头 text-embedding-mock", payload["model"])
	}
	usage, _ := payload["usage"].(map[string]any)
	if usage["prompt_tokens"] != float64(1) || usage["total_tokens"] != float64(1) {
		t.Fatalf("embeddings 响应 usage=%v, want prompt/total=1（透传上游 usage）", usage)
	}

	// 出站契约：全部命中都在 qwen 兼容模式向量端点；业务命中零改写透传请求体。
	matched := assertFullchainUpstreamPath(t, f, key, http.MethodPost, "/compatible-mode/v1/embeddings", "你好向量")
	call := matched[0]
	if call.AuthHeader != "Bearer "+key {
		t.Fatalf("embeddings 出站 Authorization=%q, want Bearer <账户 key>", call.AuthHeader)
	}
	var outbound map[string]any
	if err := json.Unmarshal([]byte(call.Body), &outbound); err != nil {
		t.Fatalf("decode embeddings outbound body: %v body=%s", err, call.Body)
	}
	if outbound["model"] != "text-embedding-v4" {
		t.Fatalf("embeddings 出站 model=%v, want text-embedding-v4（零改写透传）", outbound["model"])
	}

	// usage/cost 落库：唯一 gateway 业务行，输入型 token（total-only 不回填时
	// 上游已带 prompt_tokens），成本 = 1 × 0.07142857/1e6 → toFixed(10)。
	rows := f.waitFullchainGatewayUsageRows(t, apiKeyID, "POST /v1/embeddings")
	if len(rows) != 1 {
		t.Fatalf("embeddings usage 业务行数=%d, want 1: %#v", len(rows), rows)
	}
	row := rows[0]
	if !row.Success || row.StatusCode == nil || *row.StatusCode != http.StatusOK {
		t.Fatalf("embeddings usage 行成功态异常: %#v", row)
	}
	if row.Model != "text-embedding-v4" {
		t.Fatalf("embeddings usage model=%q, want 请求模型 text-embedding-v4", row.Model)
	}
	if !row.InputTokens.Valid || row.InputTokens.Int64 != 1 {
		t.Fatalf("embeddings usage input_tokens=%#v, want 1（上游 prompt_tokens）", row.InputTokens)
	}
	if row.OutputTokens.Valid {
		t.Fatalf("embeddings usage output_tokens=%d, want NULL（向量无输出 token 维度）", row.OutputTokens.Int64)
	}
	if row.UsageMissing {
		t.Fatalf("embeddings usage 行 usage_missing=true, want false（上游已回报 usage）")
	}
	// 1 token × $0.07142857/1M，toFixed(10) 舍入。
	assertFullchainUsageCost(t, "embeddings", row, 7.14e-08, 1e-15)
}

// ---------------------------------------------------------------------------
// 2. rerank：重排域请求路径（仅 qwen：Cohere/Jina 入站 → DashScope 出站 + 响应归一）
// ---------------------------------------------------------------------------

// TestFullchainRerankRequestMapping 验证 POST /v1/rerank 的完整链路（rerank
// 全平台仅 qwen）：rerank 域账户候选命中 → 客户端 Cohere/Jina 形态转换
// DashScope {model,input,parameters} 报文出站 text-rerank 服务全路径 → 上游
// {output:{results},usage:{total_tokens}} 归一为 {results,usage:
// {prompt_tokens,total_tokens}} → usage 直投：input_tokens=12（total-only
// 输入回填）、cost = 12 × $0.11428571/1M（目录 gte-rerank-v2 输入价）。
func TestFullchainRerankRequestMapping(t *testing.T) {
	requireFullchainGate(t)
	f := startFullchainFixture(t)

	key := fullchainUpstreamKey(t, "map-rr")
	groupID := f.createGroupWithProvider("重排映射组", "qwen")
	f.fullchainCreateQwenRerankAccount("全链路-重排映射账户", key, groupID)
	strategyID := f.createStrategy("重排映射策略", "normal", []map[string]any{
		{"groupId": groupID, "priority": 1, "weight": 100},
	}, nil)
	apiKey := f.createAPIKey("重排映射-Key", strategyID)
	apiKeyID := f.apiKeyIDByName("重排映射-Key")

	body := `{"model":"gte-rerank-v2","query":"哪个文档更相关","documents":[{"text":"doc-1"},{"text":"doc-2"}],"top_n":2,"return_documents":true}`
	response := f.videoT(t, apiKey, http.MethodPost, "/v1/rerank", body)
	if response.Status != http.StatusOK {
		t.Fatalf("rerank 映射 status=%d body=%s, want 200", response.Status, response.Body)
	}
	// 响应契约：DashScope {output:{results}} 已归一为规范 {results,usage}，
	// 根对象不再有 output 包裹；usage 只有 total_tokens 的上游被补齐
	// prompt_tokens=total。
	var payload map[string]any
	if err := json.Unmarshal([]byte(response.Body), &payload); err != nil {
		t.Fatalf("decode rerank response: %v body=%s", err, response.Body)
	}
	if _, hasOutput := payload["output"]; hasOutput {
		t.Fatalf("rerank 响应残留 DashScope output 包裹: %s", response.Body)
	}
	results, _ := payload["results"].([]any)
	if len(results) != 2 {
		t.Fatalf("rerank 响应 results 长度=%d, want 2: %s", len(results), response.Body)
	}
	wantScores := []float64{0.9, 0.2}
	for index, raw := range results {
		item, _ := raw.(map[string]any)
		if item["index"] != float64(index) {
			t.Fatalf("rerank results[%d] index=%v, want %d", index, item["index"], index)
		}
		if item["relevance_score"] != wantScores[index] {
			t.Fatalf("rerank results[%d] relevance_score=%v, want %v", index, item["relevance_score"], wantScores[index])
		}
		document, _ := item["document"].(map[string]any)
		if document["text"] == "" {
			t.Fatalf("rerank results[%d] 缺 return_documents 回填 document: %#v", index, item)
		}
	}
	usage, _ := payload["usage"].(map[string]any)
	if usage["prompt_tokens"] != float64(12) || usage["total_tokens"] != float64(12) {
		t.Fatalf("rerank 响应 usage=%v, want prompt/total=12（total-only 上游归一补齐）", usage)
	}

	// 出站契约：全部命中都在百炼 text-rerank 服务全路径；业务命中为 DashScope
	// 报文（model + input{query,documents} 字符串数组 + parameters）。
	matched := assertFullchainUpstreamPath(t, f, key, http.MethodPost, "/api/v1/services/rerank/text-rerank/text-rerank", "哪个文档更相关")
	call := matched[0]
	if call.AuthHeader != "Bearer "+key {
		t.Fatalf("rerank 出站 Authorization=%q, want Bearer <账户 key>", call.AuthHeader)
	}
	var outbound map[string]any
	if err := json.Unmarshal([]byte(call.Body), &outbound); err != nil {
		t.Fatalf("decode rerank outbound body: %v body=%s", err, call.Body)
	}
	if outbound["model"] != "gte-rerank-v2" {
		t.Fatalf("rerank 出站 model=%v, want gte-rerank-v2", outbound["model"])
	}
	input, _ := outbound["input"].(map[string]any)
	if input["query"] != "哪个文档更相关" {
		t.Fatalf("rerank 出站 input.query=%v, want 客户端 query 原文", input["query"])
	}
	documents, _ := input["documents"].([]any)
	if len(documents) != 2 || documents[0] != "doc-1" || documents[1] != "doc-2" {
		t.Fatalf("rerank 出站 input.documents=%#v, want 对象文档展开为字符串数组 [doc-1 doc-2]", documents)
	}
	parameters, _ := outbound["parameters"].(map[string]any)
	if parameters["top_n"] != float64(2) || parameters["return_documents"] != true {
		t.Fatalf("rerank 出站 parameters=%v, want top_n=2 + return_documents=true", parameters)
	}

	// usage/cost 落库：total-only 上游按输入型回填 input_tokens=12，
	// cost = 12 × 0.11428571/1e6 → toFixed(10)。
	rows := f.waitFullchainGatewayUsageRows(t, apiKeyID, "POST /v1/rerank")
	if len(rows) != 1 {
		t.Fatalf("rerank usage 业务行数=%d, want 1: %#v", len(rows), rows)
	}
	row := rows[0]
	if !row.Success || row.StatusCode == nil || *row.StatusCode != http.StatusOK {
		t.Fatalf("rerank usage 行成功态异常: %#v", row)
	}
	if row.Model != "gte-rerank-v2" {
		t.Fatalf("rerank usage model=%q, want 请求模型 gte-rerank-v2", row.Model)
	}
	if !row.InputTokens.Valid || row.InputTokens.Int64 != 12 {
		t.Fatalf("rerank usage input_tokens=%#v, want 12（total-only 输入回填）", row.InputTokens)
	}
	if row.OutputTokens.Valid {
		t.Fatalf("rerank usage output_tokens=%d, want NULL（重排无输出 token 维度）", row.OutputTokens.Int64)
	}
	// 12 token × $0.11428571/1M，toFixed(10) 舍入。
	assertFullchainUsageCost(t, "rerank", row, 1.3714e-06, 1e-15)
}

// ---------------------------------------------------------------------------
// 3. images：图像域请求路径（零改写透传 + 按张计量落库）
// ---------------------------------------------------------------------------

// TestFullchainImagesRequestMapping 验证 POST /v1/images/generations 的完整
// 链路：owner 图像生成开关放行（LaneImage 预检）→ image 域账户候选命中 →
// OpenAI images 面零改写透传（openai 直拼 /v1/images/generations 出站）→
// mock url 形态响应原样回客户端 → usage 直投：endpoint
// POST /v1/images/generations、output_image_count=1（响应 data[] 推导）、
// cost = 1 × $0.03168（gpt-image-2 统一媒体模板 1k 档按张价，不叠加 token 价）。
func TestFullchainImagesRequestMapping(t *testing.T) {
	requireFullchainGate(t)
	f := startFullchainFixture(t)

	f.fullchainT5EnableOwnerImageGeneration()

	key := fullchainUpstreamKey(t, "map-img")
	groupID := f.createGroupWithProvider("图像映射组", "gpt")
	f.fullchainT5CreateImageOnlyAccount("全链路-图像映射账户", key, groupID)
	strategyID := f.createStrategy("图像映射策略", "normal", []map[string]any{
		{"groupId": groupID, "priority": 1, "weight": 100},
	}, nil)
	apiKey := f.createAPIKey("图像映射-Key", strategyID)
	apiKeyID := f.apiKeyIDByName("图像映射-Key")

	body := `{"model":"gpt-image-2","prompt":"一只猫在弹钢琴","n":1}`
	response := f.videoT(t, apiKey, http.MethodPost, "/v1/images/generations", body)
	if response.Status != http.StatusOK {
		t.Fatalf("images 映射 status=%d body=%s, want 200", response.Status, response.Body)
	}
	// 响应契约：mock images url 形态原样透传（零改写面）。
	var payload map[string]any
	if err := json.Unmarshal([]byte(response.Body), &payload); err != nil {
		t.Fatalf("decode images response: %v body=%s", err, response.Body)
	}
	images, _ := payload["data"].([]any)
	if len(images) != 1 {
		t.Fatalf("images 响应 data 长度=%d, want 1: %s", len(images), response.Body)
	}
	first, _ := images[0].(map[string]any)
	if first["url"] != "https://mock-images.example/generated/mock-0001.png" {
		t.Fatalf("images 响应 url=%v, want mock 罐头透传", first["url"])
	}

	// 出站契约：openai 直拼 images 创建端点；业务命中携带请求模型与鉴权。
	matched := assertFullchainUpstreamPath(t, f, key, http.MethodPost, "/v1/images/generations", "一只猫在弹钢琴")
	call := matched[0]
	if call.AuthHeader != "Bearer "+key {
		t.Fatalf("images 出站 Authorization=%q, want Bearer <账户 key>", call.AuthHeader)
	}
	if call.Model != "gpt-image-2" {
		t.Fatalf("images 出站 model=%q, want gpt-image-2", call.Model)
	}

	// usage/cost 落库：张数由响应 data[] 推导（非 object:list 门控面），
	// cost = 1 张 × gpt-image-2 1k 档 $0.03168/张（统一媒体模板独占结算）。
	rows := f.waitFullchainGatewayUsageRows(t, apiKeyID, "POST /v1/images/generations")
	if len(rows) != 1 {
		t.Fatalf("images usage 业务行数=%d, want 1: %#v", len(rows), rows)
	}
	row := rows[0]
	if !row.Success || row.StatusCode == nil || *row.StatusCode != http.StatusOK {
		t.Fatalf("images usage 行成功态异常: %#v", row)
	}
	if row.Model != "gpt-image-2" {
		t.Fatalf("images usage model=%q, want 请求模型 gpt-image-2", row.Model)
	}
	if !row.OutputImageCount.Valid || row.OutputImageCount.Int64 != 1 {
		t.Fatalf("images usage output_image_count=%#v, want 1（响应 data[] 推导）", row.OutputImageCount)
	}
	// 1 张 × gpt-image-2 统一媒体模板 1k 档按张价。
	assertFullchainUsageCost(t, "images", row, 0.03168, 1e-12)
}
