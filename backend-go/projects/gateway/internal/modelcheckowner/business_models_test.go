package modelcheckowner

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprofile"
)

// TestResolveConfiguredUpstreamModelMappingPreservesFamilies 锁定 7 pair 矩阵
// 唯一跨族形态：Gemini native 档案下 stream_generate_content → generate_content
// 流式归一保持 source/upstream family 投影（协议等价，rank 0 同权）。
func TestResolveConfiguredUpstreamModelMappingPreservesFamilies(t *testing.T) {
	db := newModelMappingDatabase(t)
	defer db.Close()
	profile, ok := modelcheckprofile.Find("gemini", "profile_gemini_native_v1beta")
	if !ok {
		t.Fatal("Gemini native profile is required")
	}
	seedMappingSupported(t, db, "acct-1", "gemini-3.1-pro-preview")
	seedMappingEntry(t, db, "acct-1", "gemini-3.5-flash", "stream_generate_content", "gemini-3.1-pro-preview", "generate_content")
	resolved, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", profile, "gemini-3.5-flash")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.UpstreamModel != "gemini-3.1-pro-preview" || resolved.SourceEndpointFamily != modelcheckprofile.EndpointStreamGenerate || resolved.UpstreamEndpointFamily != modelcheckprofile.EndpointGenerateContent {
		t.Fatalf("resolution=%+v", resolved)
	}
}

// TestResolveConfiguredUpstreamModelMappingSkipsUnsupportedCrossFamily 锁定
// v27 收敛语义：越出协议等价 pair 的映射行（responses → messages）由
// accountmodel 按不可准入行跳过，解析收敛为未命中（零值 nil fail closed），
// 不再产生独立的 "unsupported" 转换错误。
func TestResolveConfiguredUpstreamModelMappingSkipsUnsupportedCrossFamily(t *testing.T) {
	db := newModelMappingDatabase(t)
	defer db.Close()
	profile, ok := modelcheckprofile.Find("gpt", "profile_gpt_openai_v1")
	if !ok {
		t.Fatal("OpenAI Responses profile is required")
	}
	seedMappingSupported(t, db, "acct-1", "gpt-5.6-terra")
	seedMappingEntry(t, db, "acct-1", "gpt-5.6-sol", "responses", "gpt-5.6-terra", "messages")
	resolved, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", profile, "gpt-5.6-sol")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.UpstreamModel != "" || resolved.SourceEndpointFamily != "" || resolved.UpstreamEndpointFamily != "" {
		t.Fatalf("unsupported cross-family mapping row must fail closed to a miss: %+v", resolved)
	}
}

// TestResolveConfiguredUpstreamModelMappingSkipsRetiredResponsesToChat 锁定
// 2026-11-07 退役边界：responses → chat_completions 桥接映射在 J3b 健康检查
// 读路径不再可执行，行为与其它越界族对一致——跳过该行、fail closed 为未命中。
func TestResolveConfiguredUpstreamModelMappingSkipsRetiredResponsesToChat(t *testing.T) {
	db := newModelMappingDatabase(t)
	defer db.Close()
	profile, ok := modelcheckprofile.Find("gpt", "profile_gpt_openai_v1")
	if !ok {
		t.Fatal("OpenAI Responses profile is required")
	}
	seedMappingSupported(t, db, "acct-1", "gpt-5.6-terra")
	seedMappingEntry(t, db, "acct-1", "gpt-5.6-sol", "responses", "gpt-5.6-terra", "chat_completions")
	resolved, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", profile, "gpt-5.6-sol")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.UpstreamModel != "" {
		t.Fatalf("retired responses->chat mapping must fail closed, got %+v", resolved)
	}
}

func TestResolveConfiguredUpstreamModelMappingAcceptsSameFamily(t *testing.T) {
	db := newModelMappingDatabase(t)
	defer db.Close()
	profile, ok := modelcheckprofile.Find("gpt", "profile_gpt_openai_v1")
	if !ok {
		t.Fatal("OpenAI Responses profile is required")
	}
	seedMappingSupported(t, db, "acct-1", "gpt-5.6-terra")
	seedMappingEntry(t, db, "acct-1", "gpt-5.6-sol", "responses", "gpt-5.6-terra", "responses")
	resolved, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", profile, "gpt-5.6-sol")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.UpstreamModel != "gpt-5.6-terra" || resolved.SourceEndpointFamily != modelcheckprofile.EndpointResponses || resolved.UpstreamEndpointFamily != modelcheckprofile.EndpointResponses {
		t.Fatalf("resolution=%+v", resolved)
	}
}

// TestResolveConfiguredUpstreamModelMappingAppliesWhenSourceIsUndeclared 锁定
// v27 语义：映射源是自由字符串（不必是支持项），请求模型没有直接支持项时
// 仍可经映射解析出目标支持项的上游名。
func TestResolveConfiguredUpstreamModelMappingAppliesWhenSourceIsUndeclared(t *testing.T) {
	db := newModelMappingDatabase(t)
	defer db.Close()
	profile, ok := modelcheckprofile.Find("gpt", "profile_gpt_openai_v1")
	if !ok {
		t.Fatal("OpenAI Responses profile is required")
	}
	seedMappingEntry(t, db, "acct-1", "gpt-5.6-sol", "responses", "gpt-5.6-terra", "responses")
	resolved, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", profile, "gpt-5.6-sol")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.UpstreamModel != "gpt-5.6-terra" || resolved.UpstreamEndpointFamily != modelcheckprofile.EndpointResponses {
		t.Fatalf("mapping must apply when the source model has no direct support item: %+v", resolved)
	}
}

// TestResolveConfiguredUpstreamModelMappingDirectSupportPrecedesMapping 锁定
// v27 解析顺序（§6.4）：exact 支持项直连先于 exact 映射——同一请求名同时是
// 支持项与映射源时，出站名是请求名本身，不走映射改写。
func TestResolveConfiguredUpstreamModelMappingDirectSupportPrecedesMapping(t *testing.T) {
	db := newModelMappingDatabase(t)
	defer db.Close()
	profile, ok := modelcheckprofile.Find("gpt", "profile_gpt_openai_v1")
	if !ok {
		t.Fatal("OpenAI Responses profile is required")
	}
	seedMappingSupported(t, db, "acct-1", "gpt-5.6-sol")
	seedMappingSupported(t, db, "acct-1", "gpt-5.6-terra")
	seedMappingEntry(t, db, "acct-1", "gpt-5.6-sol", "responses", "gpt-5.6-terra", "responses")
	resolved, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", profile, "gpt-5.6-sol")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.UpstreamModel != "gpt-5.6-sol" || resolved.UpstreamEndpointFamily != modelcheckprofile.EndpointResponses {
		t.Fatalf("exact direct support must precede mapping: %+v", resolved)
	}
}

func TestResolveConfiguredUpstreamModelMappingAdmitsAccountSupportedCatalogExternalModel(t *testing.T) {
	db := newModelMappingDatabase(t)
	defer db.Close()
	profile, ok := modelcheckprofile.Find("gpt", "profile_gpt_openai_v1")
	if !ok {
		t.Fatal("OpenAI Responses profile is required")
	}
	seedMappingSupported(t, db, "acct-1", "deepseek-v4.1-flash")
	resolved, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", profile, "deepseek-v4.1-flash")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.UpstreamModel != "deepseek-v4.1-flash" || resolved.SourceEndpointFamily != modelcheckprofile.EndpointResponses || resolved.UpstreamEndpointFamily != modelcheckprofile.EndpointResponses {
		t.Fatalf("account-supported catalog-external model must resolve directly: %+v", resolved)
	}
}

// TestResolveConfiguredUpstreamModelMappingStillRejectsUnsupportedCatalogExternalModel
// 锁定未声明 fail closed：目录内外模型只要没有支持项/映射命中即零值 nil。
func TestResolveConfiguredUpstreamModelMappingStillRejectsUnsupportedCatalogExternalModel(t *testing.T) {
	db := newModelMappingDatabase(t)
	defer db.Close()
	profile, ok := modelcheckprofile.Find("gpt", "profile_gpt_openai_v1")
	if !ok {
		t.Fatal("OpenAI Responses profile is required")
	}
	seedMappingSupported(t, db, "acct-1", "gpt-5.6-terra")
	resolved, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", profile, "deepseek-v4.1-flash")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.UpstreamModel != "" {
		t.Fatalf("catalog-external model outside account restriction must stay rejected: %+v", resolved)
	}
}

// TestResolveConfiguredUpstreamModelMappingFailsClosedWithoutAnyDeclaration
// 锁定空账户（无支持项、无映射）对目录内模型同样 fail closed：v27 里目录
// 门槛不再是准入条件。
func TestResolveConfiguredUpstreamModelMappingFailsClosedWithoutAnyDeclaration(t *testing.T) {
	db := newModelMappingDatabase(t)
	defer db.Close()
	profile, ok := modelcheckprofile.Find("gpt", "profile_gpt_openai_v1")
	if !ok {
		t.Fatal("OpenAI Responses profile is required")
	}
	resolved, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", profile, "gpt-5.6-sol")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.UpstreamModel != "" {
		t.Fatalf("catalog model without account declaration must fail closed: %+v", resolved)
	}
}

// TestResolveConfiguredUpstreamModelMappingFailsClosedForPrefixOnlyAccount
// 锁定 v27 数据契约门：每个资源账户至少一个 exact 锚点，纯 prefix（通配）
// 账户属数据异常，即使请求名命中 prefix 模式也整体 fail closed。
func TestResolveConfiguredUpstreamModelMappingFailsClosedForPrefixOnlyAccount(t *testing.T) {
	db := newModelMappingDatabase(t)
	defer db.Close()
	profile, ok := modelcheckprofile.Find("gpt", "profile_gpt_openai_v1")
	if !ok {
		t.Fatal("OpenAI Responses profile is required")
	}
	seedMappingPrefixSupported(t, db, "acct-1", "glm-5-*")
	// 请求名 'glm-5-air' 命中前缀体（后缀非空）：若没有 exact 锚点门，这里
	// 本应 prefix 直连命中——用可命中的请求名钉住“门本身”是失败原因。
	resolved, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", profile, "glm-5-air")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.UpstreamModel != "" || resolved.SourceEndpointFamily != "" || resolved.UpstreamEndpointFamily != "" {
		t.Fatalf("prefix-only account must fail closed: %+v", resolved)
	}
}

// TestResolveConfiguredUpstreamModelMappingEmptyFamilyProfileFallsBackToExactDirect
// 锁定空 family 兜底（旧语义保留）：SourceEndpointFamilies 为空的未知画像
// 用空 family 直探一次——exact 直连仍可解析；映射行源族为空被
// accountmodel 行准入拒绝（fail closed），不会经映射改写。
func TestResolveConfiguredUpstreamModelMappingEmptyFamilyProfileFallsBackToExactDirect(t *testing.T) {
	db := newModelMappingDatabase(t)
	defer db.Close()
	unknownProfile := modelcheckprofile.ProtocolProfile{ID: "w11e-unknown", Protocol: "unknown_protocol"}
	if families := modelcheckprofile.SourceEndpointFamilies(unknownProfile); len(families) != 0 {
		t.Fatalf("未知画像必须产生空源族表: %v", families)
	}
	seedMappingSupported(t, db, "acct-1", "gpt-5.6-sol")
	resolved, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", unknownProfile, "gpt-5.6-sol")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.UpstreamModel != "gpt-5.6-sol" || resolved.SourceEndpointFamily != "" || resolved.UpstreamEndpointFamily != "" {
		t.Fatalf("empty-family fallback must resolve via exact direct hit: %+v", resolved)
	}
}

// TestResolveConfiguredUpstreamModelMappingPrefixMappingRewritesOutboundName
// 锁定 prefix 映射替换出站名：源 prefix 模式命中请求时，非空后缀拼接到目标
// prefix 支持项的模式体，产出具体出站名；family 投影取映射行两族。账户按
// v27 数据契约先带一个 exact 锚点。
func TestResolveConfiguredUpstreamModelMappingPrefixMappingRewritesOutboundName(t *testing.T) {
	db := newModelMappingDatabase(t)
	defer db.Close()
	profile, ok := modelcheckprofile.Find("gpt", "profile_gpt_openai_v1")
	if !ok {
		t.Fatal("OpenAI Responses profile is required")
	}
	seedMappingSupported(t, db, "acct-1", "gpt-5.6-sol")
	seedMappingPrefixSupported(t, db, "acct-1", "gpt-5.6-terra-*")
	seedPrefixMappingEntry(t, db, "acct-1", "glm-5-*", "responses", "gpt-5.6-terra-*", "responses")
	resolved, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", profile, "glm-5-air")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.UpstreamModel != "gpt-5.6-terra-air" || resolved.SourceEndpointFamily != modelcheckprofile.EndpointResponses || resolved.UpstreamEndpointFamily != modelcheckprofile.EndpointResponses {
		t.Fatalf("prefix mapping must splice the suffix onto the target pattern body: %+v", resolved)
	}
}

// TestResolveConfiguredUpstreamModelMappingPrefixSupportDirectHit 锁定 prefix
// 支持项直连：请求名命中前缀体且有非空后缀时出站名就是请求名本身（账户带
// exact 锚点满足数据契约）。
func TestResolveConfiguredUpstreamModelMappingPrefixSupportDirectHit(t *testing.T) {
	db := newModelMappingDatabase(t)
	defer db.Close()
	profile, ok := modelcheckprofile.Find("gpt", "profile_gpt_openai_v1")
	if !ok {
		t.Fatal("OpenAI Responses profile is required")
	}
	seedMappingSupported(t, db, "acct-1", "gpt-5.6-sol")
	seedMappingPrefixSupported(t, db, "acct-1", "glm-5-*")
	resolved, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", profile, "glm-5-air")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.UpstreamModel != "glm-5-air" || resolved.SourceEndpointFamily != modelcheckprofile.EndpointResponses {
		t.Fatalf("prefix support direct hit must keep the requested name: %+v", resolved)
	}
}

// TestResolveConfiguredUpstreamModelMappingAppliesMappingForCatalogExternalModel
// 锁定映射目标必须落在本账户支持项上：目标支持项被删除后，映射行经复合
// 外键 JOIN 落空，解析收敛为未命中（fail closed）。
func TestResolveConfiguredUpstreamModelMappingAppliesMappingForCatalogExternalModel(t *testing.T) {
	db := newModelMappingDatabase(t)
	defer db.Close()
	profile, ok := modelcheckprofile.Find("gpt", "profile_gpt_openai_v1")
	if !ok {
		t.Fatal("OpenAI Responses profile is required")
	}
	// v27：exact 直连优先于映射，源名自身不是支持项时映射才可达（直连优先
	// 语义由 DirectSupportPrecedesMapping 单独钉住）；锚点满足账户数据契约，
	// 源 glm-5.2 为目录外名。
	seedMappingSupported(t, db, "acct-1", "gpt-5.6-sol")
	seedMappingEntry(t, db, "acct-1", "glm-5.2", "responses", "gpt-5.6-terra", "responses")
	resolved, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", profile, "glm-5.2")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.UpstreamModel != "gpt-5.6-terra" || resolved.UpstreamEndpointFamily != modelcheckprofile.EndpointResponses {
		t.Fatalf("configured mapping must apply to catalog-external source model: %+v", resolved)
	}
	// 目标支持项删除（复合外键目标消失）：映射行 JOIN 落空 → 未命中。
	if _, err := db.Exec(`DELETE FROM account_supported_models WHERE account_id='acct-1' AND id=?`, supportedModelID("gpt-5.6-terra")); err != nil {
		t.Fatal(err)
	}
	restricted, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", profile, "glm-5.2")
	if err != nil {
		t.Fatal(err)
	}
	if restricted.UpstreamModel != "" {
		t.Fatalf("mapping whose target support item disappeared must fail closed: %+v", restricted)
	}
}

// supportedModelID 派生账户支持项行 id（夹具内确定性命名，供映射
// target_supported_model_id 外键与定点 DELETE 使用）。
func supportedModelID(name string) string {
	return "asm-" + strings.NewReplacer(".", "-", "_", "-", "*", "-star").Replace(name)
}

// seedMappingSupported 写入一条 exact 账户支持项（v27 契约：支持项自持
// upstream_model/match_mode，不再经 model_id 外键解析模型名）；同键幂等。
func seedMappingSupported(t *testing.T, db *sql.DB, accountID, name string) {
	t.Helper()
	seedSupportRow(t, db, accountID, name, "exact")
}

// seedMappingPrefixSupported 写入一条 prefix 账户支持项（upstream_model 为带
// 末尾单星的完整模式）；同键幂等。
func seedMappingPrefixSupported(t *testing.T, db *sql.DB, accountID, pattern string) {
	t.Helper()
	seedSupportRow(t, db, accountID, pattern, "prefix")
}

// seedSupportRow 是支持项种子底层：INSERT ... WHERE NOT EXISTS 保证在带或不
// 带主键约束的夹具上都幂等。
func seedSupportRow(t *testing.T, db *sql.DB, accountID, name, mode string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO account_supported_models (account_id,id,upstream_model,match_mode) SELECT ?,?,?,? WHERE NOT EXISTS (SELECT 1 FROM account_supported_models WHERE account_id=? AND id=?)`,
		accountID, supportedModelID(name), name, mode, accountID, supportedModelID(name)); err != nil {
		t.Fatal(err)
	}
}

// seedMappingEntry 写入一条账户入口映射（v27 契约）：目标经
// target_supported_model_id 复合外键指向本账户 exact 支持项，目标支持项按需
// 补种；upstreamFamily 即映射行的 target_endpoint_family（退役跨族行也用它
// 显式落族）。
func seedMappingEntry(t *testing.T, db *sql.DB, accountID, sourceModel, sourceFamily, upstreamModel, upstreamFamily string) {
	t.Helper()
	seedSupportRow(t, db, accountID, upstreamModel, "exact")
	if _, err := db.Exec(`INSERT INTO account_entry_mappings (id,account_id,source_model,source_match_mode,source_endpoint_family,target_connection_id,target_supported_model_id,target_endpoint_family,enabled) VALUES (?,? ,?, 'exact', ?, 'conn-'||?, ?, ?, 1)`,
		"map-"+accountID+"-"+sourceModel+"-"+sourceFamily, accountID, sourceModel, sourceFamily, accountID, supportedModelID(upstreamModel), upstreamFamily); err != nil {
		t.Fatal(err)
	}
}

// seedPrefixMappingEntry 写入一条源 prefix 模式的映射行，目标为 prefix 支持
// 项（出站名 = 目标模式体 + 请求非空后缀）。
func seedPrefixMappingEntry(t *testing.T, db *sql.DB, accountID, sourcePattern, sourceFamily, targetPattern, upstreamFamily string) {
	t.Helper()
	seedMappingPrefixSupported(t, db, accountID, targetPattern)
	if _, err := db.Exec(`INSERT INTO account_entry_mappings (id,account_id,source_model,source_match_mode,source_endpoint_family,target_connection_id,target_supported_model_id,target_endpoint_family,enabled) VALUES (?,?,?,'prefix',?,'conn-'||?, ?, ?, 1)`,
		"map-"+accountID+"-"+sourcePattern+"-"+sourceFamily, accountID, sourcePattern, sourceFamily, accountID, supportedModelID(targetPattern), upstreamFamily); err != nil {
		t.Fatal(err)
	}
}

func newModelMappingDatabase(t *testing.T) *sql.DB {
	t.Helper()
	db, err := openPGTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	for _, ddl := range []string{
		`CREATE TABLE account_supported_models (account_id TEXT,id TEXT,upstream_model TEXT,match_mode TEXT,PRIMARY KEY (account_id, id))`,
		`CREATE TABLE account_entry_mappings (id TEXT PRIMARY KEY,account_id TEXT,source_model TEXT,source_match_mode TEXT,source_endpoint_family TEXT,target_connection_id TEXT,target_supported_model_id TEXT,target_endpoint_family TEXT,enabled INTEGER)`,
	} {
		if _, err := db.Exec(ddl); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
	}
	return db
}

// ---- PG 分支录制驱动（对齐 jobs wfix_balance_due_fence_test 的 fenceRecorder
// 模式）：不依赖真实 PostgreSQL，锁定 postgres=true 实际发送的 SQL 文本。----

type modelMappingStatement struct {
	query string
	args  []driver.Value
}

type modelMappingRecorder struct {
	mu         sync.Mutex
	statements []modelMappingStatement
}

func (r *modelMappingRecorder) capture(query string, args []driver.NamedValue) {
	values := make([]driver.Value, 0, len(args))
	for _, arg := range args {
		values = append(values, arg.Value)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statements = append(r.statements, modelMappingStatement{query: query, args: values})
}

func (r *modelMappingRecorder) all() []modelMappingStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]modelMappingStatement{}, r.statements...)
}

type modelMappingConnector struct{ rec *modelMappingRecorder }

func (c modelMappingConnector) Connect(context.Context) (driver.Conn, error) {
	return &modelMappingConn{rec: c.rec}, nil
}

func (c modelMappingConnector) Driver() driver.Driver { return modelMappingDriver{} }

type modelMappingDriver struct{}

func (modelMappingDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("recorder: Open 不应被调用（走 sql.OpenDB）")
}

type modelMappingConn struct{ rec *modelMappingRecorder }

func (c *modelMappingConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("recorder: Prepare 不应被调用（走 QueryerContext/ExecerContext）")
}

func (c *modelMappingConn) Close() error { return nil }

func (c *modelMappingConn) Begin() (driver.Tx, error) {
	return modelMappingTx{}, nil
}

// BeginTx 让 database/sql 接受 target fence 的 ReadOnly 事务（CheckContract
// 与 readTargetFence 都以只读事务打开，缺省 Begin() 路径会报不支持）。
func (c *modelMappingConn) BeginTx(_ context.Context, _ driver.TxOptions) (driver.Tx, error) {
	return c.Begin()
}

type modelMappingTx struct{}

func (modelMappingTx) Commit() error   { return nil }
func (modelMappingTx) Rollback() error { return nil }

func (c *modelMappingConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.rec.capture(query, args)
	if strings.Contains(query, "account_entry_mappings") {
		return &modelMappingEmptyRows{columns: []string{"source_model", "source_match_mode", "source_endpoint_family", "upstream_model", "match_mode", "target_endpoint_family", "enabled"}}, nil
	}
	if strings.Contains(query, "match_mode='exact'") {
		// supportedModels / accountSupportedCheckModels 的 exact-only 单列读。
		return &modelMappingSingleRowRows{columns: []string{"upstream_model"}, values: []driver.Value{"gpt-5.6-sol"}}, nil
	}
	if strings.Contains(query, "account_supported_models") {
		// 解析器与 target fence 的双列读（upstream_model, match_mode）。
		return &modelMappingSingleRowRows{columns: []string{"upstream_model", "match_mode"}, values: []driver.Value{"gpt-5.6-sol", "exact"}}, nil
	}
	return &modelMappingEmptyRows{columns: []string{"value"}}, nil
}

func (c *modelMappingConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.rec.capture(query, args)
	return driver.RowsAffected(0), nil
}

func (c *modelMappingConn) CheckNamedValue(value *driver.NamedValue) error {
	switch value.Value.(type) {
	case nil, int64, float64, bool, []byte, string:
		return nil
	default:
		return driver.ErrSkip
	}
}

type modelMappingEmptyRows struct{ columns []string }

func (r *modelMappingEmptyRows) Columns() []string         { return r.columns }
func (r *modelMappingEmptyRows) Close() error              { return nil }
func (r *modelMappingEmptyRows) Next([]driver.Value) error { return io.EOF }

type modelMappingSingleRowRows struct {
	columns []string
	values  []driver.Value
	sent    bool
}

func (r *modelMappingSingleRowRows) Columns() []string { return r.columns }
func (r *modelMappingSingleRowRows) Close() error      { return nil }
func (r *modelMappingSingleRowRows) Next(dest []driver.Value) error {
	if r.sent {
		return io.EOF
	}
	r.sent = true
	copy(dest, r.values)
	return nil
}

// oldColumnPatterns 是 v27 读路径必须消失的旧列词（\b 保证
// target_supported_model_id / health_check_supported_model_id 不被误伤）。
var oldColumnPatterns = []*regexp.Regexp{
	regexp.MustCompile(`public_model`),
	regexp.MustCompile(`\bmodel_id\b`),
	regexp.MustCompile(`\btarget_model_id\b`),
	regexp.MustCompile(`\bhealth_check_model\b`),
}

func assertNoOldColumns(t *testing.T, label, query string) {
	t.Helper()
	for _, pattern := range oldColumnPatterns {
		if pattern.MatchString(query) {
			t.Fatalf("%s 查询包含旧列 %q: %s", label, pattern.String(), query)
		}
	}
}

// TestResolveConfiguredUpstreamModelMappingPostgresQueryUsesIntegerEnabledLiteral
// 锁定 PG 模式映射查询的字面量契约（BUG-0205）：enabled 为 integer 列，SQL
// 文本必须使用整数字面量 1；布尔字面量 TRUE 触发 42883。同时锁定
// juhe_business. 前缀、$N 占位符、支持项 JOIN 的 v27 形状，以及解析读路径
// 不再引用任何旧列（public_model/model_id/target_model_id）。
func TestResolveConfiguredUpstreamModelMappingPostgresQueryUsesIntegerEnabledLiteral(t *testing.T) {
	profile, ok := modelcheckprofile.Find("gpt", "profile_gpt_openai_v1")
	if !ok {
		t.Fatal("OpenAI Responses profile is required")
	}
	rec := &modelMappingRecorder{}
	db := sql.OpenDB(modelMappingConnector{rec})
	defer func() { _ = db.Close() }()
	resolved, err := resolveConfiguredUpstreamModelMapping(context.Background(), db, "acct-1", profile, "gpt-5.6-sol")
	if err != nil {
		t.Fatal(err)
	}
	// 录制驱动的支持项单行（gpt-5.6-sol, exact）必须直连命中。
	if resolved.UpstreamModel != "gpt-5.6-sol" || resolved.SourceEndpointFamily != modelcheckprofile.EndpointResponses || resolved.UpstreamEndpointFamily != modelcheckprofile.EndpointResponses {
		t.Fatalf("recorder direct-hit resolution=%+v", resolved)
	}
	mapping := ""
	for _, statement := range rec.all() {
		assertNoOldColumns(t, "解析", statement.query)
		if strings.Contains(statement.query, "account_entry_mappings") {
			mapping = statement.query
		}
	}
	if mapping == "" {
		t.Fatal("postgres 模式必须发送 account_entry_mappings 查询")
	}
	for _, want := range []string{"juhe_business.account_entry_mappings", "juhe_business.account_supported_models", "sm.id=aem.target_supported_model_id", "$1", "enabled=1"} {
		if !strings.Contains(mapping, want) {
			t.Fatalf("postgres 映射查询缺少 %q: %s", want, mapping)
		}
	}
	if strings.Contains(mapping, "TRUE") {
		t.Fatalf("integer 列禁止布尔字面量 TRUE: %s", mapping)
	}
}


// TestBusinessReadPathsContainNoLegacyModelColumns 锁定 v27 读路径契约：解析
// 器、supportedModels、target fence 与 Business 双方 CheckContract 的
// account_supported_models / account_entry_mappings / accounts 查询都不得
// 再引用 public_model / model_id / target_model_id / health_check_model 旧列。
func TestBusinessReadPathsContainNoLegacyModelColumns(t *testing.T) {
	rec := &modelMappingRecorder{}
	db := sql.OpenDB(modelMappingConnector{rec})
	defer func() { _ = db.Close() }()
	source := &BusinessTargetSource{db: db}
	if _, err := source.supportedModels(context.Background(), "acct-1"); err != nil {
		t.Fatal(err)
	}
	target := Target{CredentialSourceAccountID: "acct-1"}
	if _, err := source.readTargetFence(context.Background(), "sys-1", "acct-1", target); err != nil {
		t.Fatal(err)
	}
	if err := source.CheckContract(context.Background()); err != nil {
		t.Fatal(err)
	}
	scheduler := &BusinessSchedulerSource{Business: db}
	if err := scheduler.CheckContract(context.Background()); err != nil {
		t.Fatal(err)
	}
	supportedSeen, mappingSeen := false, false
	for _, statement := range rec.all() {
		// 旧列禁令只作用于 v27 三张关键表；models 目录表的契约探针
		// （public_model 仅余目录元数据）不在读路径禁令范围内。
		if strings.Contains(statement.query, "account_supported_models") || strings.Contains(statement.query, "account_entry_mappings") || strings.Contains(statement.query, "FROM juhe_business.accounts") {
			assertNoOldColumns(t, "读路径", statement.query)
		}
		if strings.Contains(statement.query, "FROM juhe_business.account_supported_models") && !strings.Contains(statement.query, "account_entry_mappings") {
			if strings.Contains(statement.query, "LIMIT 0") {
				continue // CheckContract 探针只验证列存在
			}
			supportedSeen = true
			// 双列读（解析器/fence）必须自持 match_mode；单列读
			// （supportedModels/options 候选）必须 exact-only。
			if !strings.Contains(statement.query, "upstream_model,match_mode") && !strings.Contains(statement.query, "match_mode='exact'") {
				t.Fatalf("支持项查询既非双列自持也非 exact-only: %s", statement.query)
			}
			if strings.Contains(statement.query, "SELECT upstream_model FROM") && !strings.Contains(statement.query, "match_mode='exact'") {
				t.Fatalf("单列支持项读必须只取 exact: %s", statement.query)
			}
		}
		if strings.Contains(statement.query, "account_entry_mappings") && strings.Contains(statement.query, "ORDER BY") {
			mappingSeen = true
			for _, want := range []string{"sm.upstream_model", "sm.match_mode", "aem.target_endpoint_family", "aem.enabled"} {
				if !strings.Contains(statement.query, want) {
					t.Fatalf("fence 映射查询缺少 %q: %s", want, statement.query)
				}
			}
		}
		if strings.Contains(statement.query, "FROM juhe_business.accounts") && strings.Contains(statement.query, "LIMIT 0") {
			if strings.Contains(statement.query, "health_check_supported_model_id") {
				continue
			}
			if strings.Contains(statement.query, "schedulable") || strings.Contains(statement.query, "vendor_code") {
				t.Fatalf("CheckContract 账户契约必须引用 health_check_supported_model_id: %s", statement.query)
			}
		}
	}
	if !supportedSeen || !mappingSeen {
		t.Fatalf("必须捕获到支持项与映射查询: supported=%t mapping=%t", supportedSeen, mappingSeen)
	}
}
