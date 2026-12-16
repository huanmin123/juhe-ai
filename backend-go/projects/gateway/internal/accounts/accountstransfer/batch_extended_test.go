package accountstransfer

// 批量编辑扩展字段（AI账户批量编辑设计 §4.1/§4.2/§6/§7）纯单测：白名单值
// 校验分支、BatchUpdateBody 跨字段配对约束、buildBatchExtendedUpdate 输入构
// 建、子账户父基线文案映射与 prepareBatchAccount 的覆盖键事务内兜底（最小
// Deps 桩，不触数据库）。PG 集成路径（patch/lock 写链）由门面测试承载。

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

func sqlNullString(value string) sql.NullString {
	return sql.NullString{String: value, Valid: true}
}

func strPtr(value string) *string { return &value }

func TestBatchExtendedValidateValueBranches(t *testing.T) {
	cases := []struct {
		field string
		value any
		want  bool // true = 放行
	}{
		// protocols：非空字符串数组。
		{"protocols", "x", false},
		{"protocols", []any{}, false},
		{"protocols", []any{"chat_completions"}, true},
		{"protocols", []any{"chat_completions", "responses"}, true},
		{"protocols", []any{"chat_completions", 3}, false},
		// testProtocol：字符串。
		{"testProtocol", 3, false},
		{"testProtocol", "responses", true},
		// 探活开关与余额开关：严格布尔。
		{"backgroundProbeEnabled", "true", false},
		{"backgroundProbeEnabled", true, true},
		{"backgroundProbeEnabled", false, true},
		{"temporaryUnavailableContinuousProbeEnabled", 1, false},
		{"temporaryUnavailableContinuousProbeEnabled", true, true},
		{"balanceQueryEnabled", "x", false},
		{"balanceQueryEnabled", false, true},
		// 锁死两键：整数范围 30..3600 / 5..30。
		{"lockDeathTimeoutSeconds", float64(29), false},
		{"lockDeathTimeoutSeconds", float64(30), true},
		{"lockDeathTimeoutSeconds", float64(300), true},
		{"lockDeathTimeoutSeconds", float64(3600), true},
		{"lockDeathTimeoutSeconds", float64(3601), false},
		{"lockDeathTimeoutSeconds", float64(300.5), false},
		{"lockDeathTimeoutSeconds", "300", false},
		{"lockRetryIntervalSeconds", float64(4), false},
		{"lockRetryIntervalSeconds", float64(5), true},
		{"lockRetryIntervalSeconds", float64(30), true},
		{"lockRetryIntervalSeconds", float64(31), false},
		{"lockRetryIntervalSeconds", float64(6.5), false},
		// 错误处理规则覆盖：数组。
		{"errorHandlingRuleOverrides", "x", false},
		{"errorHandlingRuleOverrides", []any{}, true},
		{"errorHandlingRuleOverrides", []any{map[string]any{"action": "delete", "rule_index": float64(0)}}, true},
		// 余额查询配置：对象（形状合法性由写链判定）。
		{"balanceQueryConfig", "x", false},
		{"balanceQueryConfig", []any{}, false},
		{"balanceQueryConfig", map[string]any{"adapter": "builtin"}, true},
	}
	for _, testCase := range cases {
		if got := ValidateBatchUpdateValue(testCase.field, testCase.value) == ""; got != testCase.want {
			t.Fatalf("ValidateBatchUpdateValue(%s, %v)：got %v want %v", testCase.field, testCase.value, got, testCase.want)
		}
	}
}

func TestBatchExtendedBodyCrossFieldArms(t *testing.T) {
	body := func(updates map[string]any) map[string]any {
		return map[string]any{"targets": []any{
			map[string]any{"accountId": "a", "configRevision": float64(1)},
			map[string]any{"accountId": "b", "configRevision": float64(1)},
		}, "updates": updates}
	}
	field := func(value any) map[string]any {
		return map[string]any{"enabled": true, "value": value}
	}
	// 覆盖无专属规则 → 拒绝。
	if _, message := BatchUpdateBody(body(map[string]any{
		"errorHandlingRuleOverrides": field([]any{}),
	})); message != batchOverridesRequireRulesMessage {
		t.Fatalf("覆盖无规则应拒绝：%q", message)
	}
	// 覆盖 + 专属规则（enabled=false 也算未启用）→ 拒绝。
	if _, message := BatchUpdateBody(body(map[string]any{
		"errorHandlingRuleOverrides": field([]any{}),
		"errorHandlingRules":         map[string]any{"enabled": false, "value": []any{}},
	})); message != batchOverridesRequireRulesMessage {
		t.Fatalf("规则未启用应拒绝：%q", message)
	}
	// 余额配置无开关 → 拒绝。
	if _, message := BatchUpdateBody(body(map[string]any{
		"balanceQueryConfig": field(map[string]any{"adapter": "builtin"}),
	})); message != batchBalanceConfigRequiresEnabledMessage {
		t.Fatalf("余额配置无开关应拒绝：%q", message)
	}
	// 余额配置 + 开关 value=false → 拒绝。
	if _, message := BatchUpdateBody(body(map[string]any{
		"balanceQueryConfig":  field(map[string]any{"adapter": "builtin"}),
		"balanceQueryEnabled": field(false),
	})); message != batchBalanceConfigRequiresEnabledMessage {
		t.Fatalf("余额开关未开启应拒绝：%q", message)
	}
	// 同批启用 → 通过，且锁死单键即可通过（配对约束由判别联合天然承载）。
	input, message := BatchUpdateBody(body(map[string]any{
		"errorHandlingRuleOverrides": field([]any{map[string]any{"action": "delete", "rule_index": float64(0)}}),
		"errorHandlingRules":         field([]any{map[string]any{}}),
		"balanceQueryConfig":         field(map[string]any{"adapter": "builtin"}),
		"balanceQueryEnabled":        field(true),
		"lockDeathTimeoutSeconds":    field(float64(300)),
	}))
	if message != "" {
		t.Fatalf("合法扩展批量体应通过：%q", message)
	}
	for _, key := range []string{"errorHandlingRuleOverrides", "errorHandlingRules", "balanceQueryConfig", "balanceQueryEnabled", "lockDeathTimeoutSeconds"} {
		if !input.Updates[key].Enabled {
			t.Fatalf("字段 %s 应处于启用态", key)
		}
	}
}

func TestBuildBatchExtendedUpdate(t *testing.T) {
	if buildBatchExtendedUpdate(map[string]BatchUpdateField{}) != nil {
		t.Fatal("空更新应返回 nil")
	}
	if buildBatchExtendedUpdate(map[string]BatchUpdateField{
		"notes": {Enabled: true, Value: "x"},
	}) != nil {
		t.Fatal("纯原生字段应返回 nil")
	}
	if buildBatchExtendedUpdate(map[string]BatchUpdateField{
		"protocols": {Enabled: false, Value: []any{"chat_completions"}},
	}) != nil {
		t.Fatal("未启用的扩展键不构成扩展输入")
	}
	protocols := []any{" chat_completions ", "responses"}
	testProtocol := " responses "
	probeOff := false
	probeOn := true
	balanceOn := true
	balanceConfig := map[string]any{"adapter": "builtin"}
	timeout := float64(600)
	interval := float64(10)
	input := buildBatchExtendedUpdate(map[string]BatchUpdateField{
		"protocols":              {Enabled: true, Value: protocols},
		"testProtocol":           {Enabled: true, Value: testProtocol},
		"backgroundProbeEnabled": {Enabled: true, Value: probeOn},
		"temporaryUnavailableContinuousProbeEnabled": {Enabled: true, Value: probeOff},
		"balanceQueryEnabled":                        {Enabled: true, Value: balanceOn},
		"balanceQueryConfig":                         {Enabled: true, Value: balanceConfig},
		"lockDeathTimeoutSeconds":                    {Enabled: true, Value: timeout},
		"lockRetryIntervalSeconds":                   {Enabled: true, Value: interval},
	})
	if input == nil {
		t.Fatal("扩展输入不应为 nil")
	}
	if !input.ProtocolsPresent || len(input.Protocols) != 2 || input.Protocols[0] != " chat_completions " || input.Protocols[1] != "responses" {
		t.Fatalf("protocols 投影不一致：%+v", input.Protocols)
	}
	if input.TestProtocol == nil || *input.TestProtocol != "responses" {
		t.Fatalf("testProtocol 投影不一致：%v", input.TestProtocol)
	}
	if input.BackgroundProbeEnabled == nil || !*input.BackgroundProbeEnabled {
		t.Fatal("backgroundProbeEnabled 投影不一致")
	}
	if input.TemporaryUnavailableContinuousProbeEnabled == nil || *input.TemporaryUnavailableContinuousProbeEnabled {
		t.Fatal("temporaryUnavailableContinuousProbeEnabled 投影不一致")
	}
	if input.BalanceQueryEnabled == nil || !*input.BalanceQueryEnabled {
		t.Fatal("balanceQueryEnabled 投影不一致")
	}
	if !input.BalanceQueryConfigPresent || input.BalanceQueryConfig == nil {
		t.Fatal("balanceQueryConfig 投影不一致")
	}
	if input.LockDeathTimeoutSeconds == nil || *input.LockDeathTimeoutSeconds != 600 {
		t.Fatalf("lockDeathTimeoutSeconds 投影不一致：%v", input.LockDeathTimeoutSeconds)
	}
	if input.LockRetryIntervalSeconds == nil || *input.LockRetryIntervalSeconds != 10 {
		t.Fatalf("lockRetryIntervalSeconds 投影不一致：%v", input.LockRetryIntervalSeconds)
	}
}

func TestBatchFamilyBaselineRejection(t *testing.T) {
	child := sqlNullString("fam-1")
	parent := sqlNullString("")
	if batchFamilyBaselineRejection(parent, &ExtendedAccountUpdate{ProtocolsPresent: true}) != "" {
		t.Fatal("非子账户不应拒绝")
	}
	if batchFamilyBaselineRejection(child, nil) != "" {
		t.Fatal("无扩展输入不应拒绝")
	}
	if batchFamilyBaselineRejection(child, &ExtendedAccountUpdate{}) != "" {
		t.Fatal("空扩展输入不应拒绝")
	}
	protocols := &ExtendedAccountUpdate{ProtocolsPresent: true}
	if message := batchFamilyBaselineRejection(child, protocols); message != "子账户协议配置由父账户统一维护，请编辑父账户" {
		t.Fatalf("协议基线文案不一致：%q", message)
	}
	testProtocol := &ExtendedAccountUpdate{TestProtocol: strPtr("responses")}
	if message := batchFamilyBaselineRejection(child, testProtocol); message != "子账户协议配置由父账户统一维护，请编辑父账户" {
		t.Fatalf("检查协议基线文案不一致：%q", message)
	}
	probeOn := true
	probe := &ExtendedAccountUpdate{BackgroundProbeEnabled: &probeOn}
	if message := batchFamilyBaselineRejection(child, probe); message != "子账户探测开关由父账户统一维护，请编辑父账户" {
		t.Fatalf("探测开关基线文案不一致：%q", message)
	}
	continuous := &ExtendedAccountUpdate{TemporaryUnavailableContinuousProbeEnabled: &probeOn}
	if message := batchFamilyBaselineRejection(child, continuous); message != "子账户探测开关由父账户统一维护，请编辑父账户" {
		t.Fatalf("持续探活基线文案不一致：%q", message)
	}
	// 锁死配置与余额查询配置属于子账户可编辑字段（设计 §4.1）。
	timeout := int64(300)
	lockOnly := &ExtendedAccountUpdate{LockDeathTimeoutSeconds: &timeout}
	if batchFamilyBaselineRejection(child, lockOnly) != "" {
		t.Fatal("子账户锁死配置不应拒绝")
	}
	balanceOnly := &ExtendedAccountUpdate{BalanceQueryEnabled: &probeOn, BalanceQueryConfigPresent: true}
	if batchFamilyBaselineRejection(child, balanceOnly) != "" {
		t.Fatal("子账户余额查询配置不应拒绝")
	}
}

// stubTransferStore 是 prepareBatchAccount 桩测试的最小 StoreBase（凭据重封
// 路径只触 Secret/Table/Bind）。
type stubTransferStore struct{}

func (stubTransferStore) DB() *sql.DB                { return nil }
func (stubTransferStore) Secret() string             { return "batch-extended-test-secret" }
func (stubTransferStore) Now() time.Time             { return time.Unix(0, 0).UTC() }
func (stubTransferStore) NewID(prefix string) string { return prefix + "-stub" }
func (stubTransferStore) Table(name string) string   { return "juhe_business." + name }
func (stubTransferStore) Bind(query string) string   { return query }
func (stubTransferStore) BoolTrueLiteral() string    { return "TRUE" }
func (stubTransferStore) BoolFalseLiteral() string   { return "FALSE" }

func TestPrepareBatchAccountOverridesArms(t *testing.T) {
	service := New(stubTransferStore{}, Deps{
		NormalizeErrorHandlingRules: func(value any) ([]any, error) {
			return []any{map[string]any{"match": "x"}, map[string]any{"match": "y"}, map[string]any{"match": "z"}}, nil
		},
		NormalizeErrorHandlingRuleOverrides: func(value any, ruleCount int) ([]any, error) {
			if ruleCount != 3 {
				return nil, &accountscore.ValidationError{Message: "桩收到的规则数不一致"}
			}
			return []any{map[string]any{"action": "delete", "rule_index": float64(1)}}, nil
		},
		NormalizeCredentialsForWrite: func(value accountscore.Credentials, defaults *accountscore.EndpointModeDefaultContext) (accountscore.Credentials, error) {
			return value, nil
		},
	})
	overrides := []any{map[string]any{"action": "delete", "rule_index": float64(1)}}

	// 子账户提交覆盖 → 父基线文案拒绝（prepare 事务内兜底，先于归一化）。
	child := &batchLockedAccount{id: "acc-child", capabilityDomain: "image", familyID: sqlNullString("fam-1")}
	_, err := service.prepareBatchAccount(context.Background(), nil, child, map[string]BatchUpdateField{
		"errorHandlingRuleOverrides": {Enabled: true, Value: overrides},
	}, "", false, "", false)
	if err == nil || !strings.Contains(err.Error(), "子账户服务等级、思考级别与错误/响应规则由父账户统一维护") {
		t.Fatalf("子账户覆盖应按父基线文案拒绝：%v", err)
	}
	// 子账户提交错误规则 / 响应检查规则（不经覆盖分支）同样按父基线文案拒绝：
	// 凭据策略字段共用同一入口判定（复审 P1-1）。
	for _, field := range []string{"errorHandlingRules", "responseInspectionRules", "serviceTierOverride"} {
		_, err = service.prepareBatchAccount(context.Background(), nil, child, map[string]BatchUpdateField{
			field: {Enabled: true, Value: []any{}},
		}, "", false, "", false)
		if err == nil || !strings.Contains(err.Error(), "子账户服务等级、思考级别与错误/响应规则由父账户统一维护") {
			t.Fatalf("子账户 %s 应按父基线文案拒绝：%v", field, err)
		}
	}

	// 非子账户提交覆盖但未同批启用专属规则 → 配对约束兜底拒绝。
	plain := &batchLockedAccount{id: "acc-plain", capabilityDomain: "image"}
	_, err = service.prepareBatchAccount(context.Background(), nil, plain, map[string]BatchUpdateField{
		"errorHandlingRuleOverrides": {Enabled: true, Value: overrides},
	}, "", false, "", false)
	if err == nil || err.Error() != batchOverridesRequireRulesMessage {
		t.Fatalf("覆盖无规则应拒绝：%v", err)
	}

	// 覆盖 + 专属规则同批启用 → 归一化按本次规则数为上界，变更字段同时携带
	// rules 与 overrides，凭据重封进入 sets。
	withRules := &batchLockedAccount{id: "acc-rules", capabilityDomain: "image"}
	prepared, err := service.prepareBatchAccount(context.Background(), nil, withRules, map[string]BatchUpdateField{
		"errorHandlingRules":         {Enabled: true, Value: []any{}},
		"errorHandlingRuleOverrides": {Enabled: true, Value: overrides},
	}, "", false, "", false)
	if err != nil {
		t.Fatalf("覆盖 + 规则同批应成功：%v", err)
	}
	joined := strings.Join(prepared.changedFields, ",")
	if !strings.Contains(joined, "errorHandlingRules") || !strings.Contains(joined, "errorHandlingRuleOverrides") {
		t.Fatalf("变更字段应同时携带规则与覆盖：%v", prepared.changedFields)
	}
	if !prepared.gatewayRuntimeAffected {
		t.Fatal("错误规则覆盖应标记网关运行时受众")
	}
	sealed := false
	for _, assignment := range prepared.sets {
		if strings.Contains(assignment, "credentials_encrypted") {
			sealed = true
		}
	}
	if !sealed {
		t.Fatal("凭据变化应重封 credentials_encrypted")
	}
}
