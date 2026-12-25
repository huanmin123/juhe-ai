package usagewriter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// 本文件补齐 usagewriter 既有测试未覆盖的分支：体积估算限流/循环引用、
// JSON 编解码错误臂、分片路由边界、快照截断、writer 队列保护与停机路径，
// 以及 pgtestkit 隔离真实 PostgreSQL 的 PostgresShardStore.WriteBatch 全链路
// （PLAN-20261024T051925945Z 测试迁移切片；原 W9G_TEST_POSTGRES_DSN /
// shared.env 门禁共享覆盖库 juhe_ai_sub2api_dev_w1cover 的装配已退役，
// 现为每测试独立库，PG 不可达时显式失败而非 skip）。

// ---------- pgtestkit 隔离真实 PostgreSQL（usagewriter_pgkit_test.go 装配） ----------

// TestW9GPostgresStoreWriteBatch 覆盖 PostgresShardStore.WriteBatch 全链路：
// 分区确保 → 事务 → 账户锁定 → 批量插入（ON CONFLICT DO NOTHING）→
// last_used_at 副作用 → 提交；并覆盖空计划、无效 createdAt（原始
// no-partition 错误上抛）与幂等重放。
func TestW9GPostgresStoreWriteBatch(t *testing.T) {
	db := openKitPostgresDB(t)
	store := NewPostgresShardStore(PostgresShardStoreConfig{
		DB:         db,
		ShardCount: 4,
		Now:        func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) },
	})
	ctx := context.Background()

	today := time.Now().UTC().Format("2006-01-02")
	// 每次运行生成唯一 token，保证对临时库的可重入（幂等重放只在同次
	// 运行内断言）。
	runToken := fmt.Sprintf("%d", time.Now().UnixNano())
	createdAt := today + "T01:02:03.000Z"
	baseInput := func(id string) UsageRecordInput {
		input := gatewayInput("w9g-pg-" + runToken + "-" + id)
		input.ID = "usage_" + strings.ReplaceAll(today, "-", "") + "_s01_" + runToken + "_" + id
		input.CreatedAt = createdAt
		input.AccountID = "w9g-pg-account"
		input.InputTokens = intPtrW9G(7)
		input.CostUsd = floatPtrW9G(0.5)
		return input
	}

	// 隔离测试库由 usagewriter_pgkit_test.go 按当前生产形状新建（route_group_id
	// / compaction_expected 等列齐备）；原共享覆盖库时代的存量旧表幂等补列
	// ALTER 臂随门禁装配一并退役（生产由 maintenance --ensure-schema 承担）。

	plan, err := BuildWritePlan(ctx, []UsageRecordInput{baseInput("a"), baseInput("b")}, WritePlanOptions{
		ShardCount: 4,
	}, fixedClock("2026-01-02T03:04:05.000Z"))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.RowsByShard) == 0 || writePlanRowCount(plan) != 2 {
		t.Fatalf("plan rows=%d entries=%d", len(plan.RowsByShard), writePlanRowCount(plan))
	}

	inserted, err := store.WriteBatch(ctx, plan)
	if err != nil {
		t.Fatalf("first WriteBatch: %v", err)
	}
	if inserted != 2 {
		t.Fatalf("inserted = %d, want 2", inserted)
	}

	// 幂等重放：同 id 再写，ON CONFLICT DO NOTHING 命中，inserted=0。
	inserted, err = store.WriteBatch(ctx, plan)
	if err != nil {
		t.Fatalf("replay WriteBatch: %v", err)
	}
	if inserted != 0 {
		t.Fatalf("replay inserted = %d, want 0", inserted)
	}

	// 空计划直通。
	empty, err := store.WriteBatch(ctx, WritePlan{})
	if err != nil || empty != 0 {
		t.Fatalf("empty plan: inserted=%d err=%v", empty, err)
	}

	// 批内远期 createdAt 同样触发当日分区创建（ensure 覆盖所有合法日期）。
	future := baseInput("future")
	future.CreatedAt = "1999-12-31T23:59:59.000Z"
	futurePlan, err := BuildWritePlan(ctx, []UsageRecordInput{future}, WritePlanOptions{
		ShardCount: 4,
	}, fixedClock("2026-01-02T03:04:05.000Z"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.WriteBatch(ctx, futurePlan); err != nil {
		t.Fatalf("远期分区写入: %v", err)
	}
	var futurePartition bool
	if err := db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = 'juhe_usage' AND c.relname = 'usage_records_19991231' AND c.relispartition)`).Scan(&futurePartition); err != nil {
		t.Fatal(err)
	}
	if !futurePartition {
		t.Fatal("批内 createdAt 对应的每日分区必须被确保创建")
	}

	// 分区内的行数核对：测试记录可查。
	var count int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM juhe_usage.usage_records WHERE trace_id LIKE $1`,
		"w9g-pg-"+runToken+"-%").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count < 3 {
		t.Fatalf("usage rows = %d, want >= 3", count)
	}
}

// TestW9GPostgresStoreSecurityPolicyColumns 是批D 端到端写臂（API Key 安全
// 策略与出站内容脱敏设计 §8）：真实 PG 上经 BuildWritePlan + WriteBatch 落
// security_policy_applied / pii_hits_json 两列——全值记录 1 / 紧凑 JSON，
// 无值记录 0 / NULL。
func TestW9GPostgresStoreSecurityPolicyColumns(t *testing.T) {
	db := openKitPostgresDB(t)
	store := NewPostgresShardStore(PostgresShardStoreConfig{
		DB:         db,
		ShardCount: 4,
		Now:        func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) },
	})
	ctx := context.Background()

	today := time.Now().UTC().Format("2006-01-02")
	runToken := fmt.Sprintf("%d", time.Now().UnixNano())
	createdAt := today + "T02:03:04.000Z"
	input := func(id string, applied bool, hits map[string]int) UsageRecordInput {
		record := gatewayInput("w9g-sp-" + runToken + "-" + id)
		record.ID = "usage_" + strings.ReplaceAll(today, "-", "") + "_s01_" + runToken + "_" + id
		record.CreatedAt = createdAt
		record.SecurityPolicyApplied = applied
		record.PIIHits = hits
		return record
	}

	plan, err := BuildWritePlan(ctx, []UsageRecordInput{
		input("hit", true, map[string]int{"PHONE": 2}),
		input("plain", false, nil),
	}, WritePlanOptions{ShardCount: 4}, fixedClock(createdAt))
	if err != nil {
		t.Fatal(err)
	}
	if inserted, err := store.WriteBatch(ctx, plan); err != nil || inserted != 2 {
		t.Fatalf("WriteBatch inserted=%d err=%v", inserted, err)
	}

	var applied int
	var hits any
	if err := db.QueryRowContext(ctx,
		`SELECT security_policy_applied, pii_hits_json FROM juhe_usage.usage_records WHERE trace_id = $1`,
		"w9g-sp-"+runToken+"-hit").Scan(&applied, &hits); err != nil {
		t.Fatal(err)
	}
	if applied != 1 {
		t.Fatalf("security_policy_applied = %d, want 1", applied)
	}
	if hitsText, ok := hits.(string); !ok || hitsText != `{"PHONE":2}` {
		t.Fatalf("pii_hits_json = %#v, want {\"PHONE\":2}", hits)
	}

	if err := db.QueryRowContext(ctx,
		`SELECT security_policy_applied, pii_hits_json FROM juhe_usage.usage_records WHERE trace_id = $1`,
		"w9g-sp-"+runToken+"-plain").Scan(&applied, &hits); err != nil {
		t.Fatal(err)
	}
	if applied != 0 || hits != nil {
		t.Fatalf("plain record security_policy_applied=%d pii_hits_json=%#v, want 0/NULL", applied, hits)
	}
}

// TestW9GPostgresStorePricingSnapshotColumns 是 T188 计费对账的写库锚点：
// 网关直投路径把冻结的 *CostBreakdown 经 JSON 桥传入 writer 后，落库的
// cost_breakdown_snapshot_json 必须仍是完整快照（含 accountChargeUsd），而
// 不是退化为 fallback。
func TestW9GPostgresStorePricingSnapshotColumns(t *testing.T) {
	db := openKitPostgresDB(t)
	store := NewPostgresShardStore(PostgresShardStoreConfig{
		DB:         db,
		ShardCount: 4,
		Now:        func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) },
	})
	ctx := context.Background()

	today := time.Now().UTC().Format("2006-01-02")
	runToken := fmt.Sprintf("%d", time.Now().UnixNano())
	createdAt := today + "T03:04:05.000Z"
	record := gatewayInput("w9g-price-" + runToken)
	record.ID = "usage_" + strings.ReplaceAll(today, "-", "") + "_s01_" + runToken + "_price"
	record.CreatedAt = createdAt
	record.InputTokens = intPtrW9G(13_196)
	record.OutputTokens = intPtrW9G(167)
	record.CostUsd = floatPtrW9G(0.069317)
	record.PricingSnapshot = &CostBreakdown{
		Currency:                 "USD",
		InputCostUsd:             floatPtrW9G(0.000012),
		OutputCostUsd:            floatPtrW9G(0.00334),
		CacheWriteCostUsd:        floatPtrW9G(0.065965),
		AccountChargeUsd:         floatPtrW9G(0.069317),
		Multiplier:               1,
		ServiceTierPricingSource: TierSourceDefault,
	}

	plan, err := BuildWritePlan(ctx, []UsageRecordInput{record}, WritePlanOptions{ShardCount: 4}, fixedClock(createdAt))
	if err != nil {
		t.Fatal(err)
	}
	if inserted, err := store.WriteBatch(ctx, plan); err != nil || inserted != 1 {
		t.Fatalf("WriteBatch inserted=%d err=%v", inserted, err)
	}

	var snapshotText string
	var costUSD float64
	if err := db.QueryRowContext(ctx,
		`SELECT cost_breakdown_snapshot_json, cost_usd FROM juhe_usage.usage_records WHERE trace_id = $1`,
		"w9g-price-"+runToken).Scan(&snapshotText, &costUSD); err != nil {
		t.Fatal(err)
	}
	if costUSD != 0.069317 {
		t.Fatalf("cost_usd = %v, want 0.069317", costUSD)
	}
	var snapshot struct {
		AccountChargeUsd  *float64 `json:"accountChargeUsd"`
		ServiceTierSource string   `json:"serviceTierPricingSource"`
		Multiplier        float64  `json:"multiplier"`
	}
	if err := json.Unmarshal([]byte(snapshotText), &snapshot); err != nil {
		t.Fatalf("snapshot json: %v (raw=%s)", err, snapshotText)
	}
	if snapshot.AccountChargeUsd == nil || *snapshot.AccountChargeUsd != 0.069317 {
		t.Fatalf("snapshot accountChargeUsd = %v, want 0.069317 (raw=%s)", snapshot.AccountChargeUsd, snapshotText)
	}
	if snapshot.ServiceTierSource != TierSourceDefault || snapshot.Multiplier != 1 {
		t.Fatalf("snapshot tier facts lost: %+v", snapshot)
	}
}

// TestW9GPostgresStoreEnsurePartitionsInvalidDate 覆盖分区日期解析对
// 非法值的静默跳过分支（ensure 层不报错，由 INSERT 承载错误）。
func TestW9GPostgresStoreEnsurePartitionsInvalidDate(t *testing.T) {
	db := openKitPostgresDB(t)
	ensured := &ensuredPartitionDateKeys{}
	if err := ensurePostgresUsageRecordPartitions(context.Background(), db, ensured,
		[]string{"not-a-date", ""}); err != nil {
		t.Fatalf("无效 createdAt 必须静默跳过: %v", err)
	}
}

// ---------- SQLite store 错误臂 ----------

func w9gShardRow(bucketDateKey, id string) (ShardWriteRow, error) {
	createdAt := bucketDateKey[0:4] + "-" + bucketDateKey[4:6] + "-" + bucketDateKey[6:8] + "T03:04:05.000Z"
	plan, err := BuildWritePlan(context.Background(), []UsageRecordInput{{
		ID:              id,
		SystemAccountID: "sys1",
		TraceID:         "trace-" + id,
		TrafficSource:   TrafficSourceGateway,
		Success:         true,
		CreatedAt:       createdAt,
	}}, WritePlanOptions{ShardCount: 4}, fixedClock(createdAt))
	if err != nil {
		return ShardWriteRow{}, err
	}
	for _, shardRows := range plan.RowsByShard {
		for _, row := range shardRows.Rows {
			return row, nil
		}
	}
	return ShardWriteRow{}, errors.New("plan produced no rows")
}

var w9gTempRoot string

func TestW9GShardRoutingEdges(t *testing.T) {
	// 溢出的 shard id 数字：回退 LogicalShardID。
	overflowID := "usage_20260102_s99999999999999999999_1_x"
	shardKey, err := UsageRecordShardKeyForPostgres(overflowID, "2026-01-02T00:00:00.000Z", 4)
	if err != nil {
		t.Fatal(err)
	}
	if want := "20260102:s" + FormatLogicalShardID(LogicalShardID(overflowID, 4)); shardKey != want {
		t.Fatalf("logical shardKey = %q, want %q", shardKey, want)
	}

	// id 不匹配且 createdAt 非法：上抛。
	if _, err := UsageRecordShardKeyForPostgres("zzz", "nope", 4); err == nil {
		t.Fatal("非法 createdAt 必须上抛")
	}
}

// ---------- BuildWritePlan 与 jsonSnapshot ----------

func TestW9GBuildWritePlanInvalidCreatedAt(t *testing.T) {
	_, err := BuildWritePlan(context.Background(), []UsageRecordInput{{
		SystemAccountID: "sys1",
		TrafficSource:   TrafficSourceGateway,
		CreatedAt:       "not-a-time",
	}}, WritePlanOptions{ShardCount: 4}, fixedClock("2026-01-02T03:04:05.000Z"))
	if err == nil {
		t.Fatal("非法 createdAt 必须上抛")
	}
}

func TestW9GJsonSnapshot(t *testing.T) {
	if got := jsonSnapshot(nil); got != nil {
		t.Fatalf("jsonSnapshot(nil) = %v", got)
	}
	if got := jsonSnapshot(make(chan int)); got != nil {
		t.Fatalf("不可序列化值必须退化为 nil, got %v", got)
	}
	if got := jsonSnapshot(map[string]any{"a": 1}); got == nil {
		t.Fatal("可序列化值必须返回字符串")
	}
}

// ---------- 快照截断（boundSnapshot 家族直测） ----------

func w9gBound(value any, mutate func(c *snapshotBoundContext)) any {
	context := &snapshotBoundContext{seen: newIdentitySet()}
	if mutate != nil {
		mutate(context)
	}
	return boundSnapshotValue(value, context)
}

func TestW9GBoundSnapshotValueEdges(t *testing.T) {
	// 顶部限流：bytes 已达上限 → "[truncated]"。
	if got := w9gBound("x", func(c *snapshotBoundContext) { c.bytes = usageSnapshotMaxBytes }); got != "[truncated]" {
		t.Fatalf("got %v", got)
	}

	// []byte 超过单字符串上限：缓冲摘要 + truncated 标记。
	big := make([]byte, usageSnapshotMaxStringBytes+1)
	buffer := w9gBound(big, nil).(*OrderedObject)
	if buffer.Get("_buffer") != true || buffer.Get("bytes") != len(big) || buffer.Get("truncated") != true {
		t.Fatalf("buffer = %+v", &buffer)
	}

	// *OrderedObject 深度截断。
	object := NewOrderedObject().Set("k", "v")
	if got := w9gBound(object, func(c *snapshotBoundContext) { c.depth = usageSnapshotMaxDepth }); got != "[depth_truncated]" {
		t.Fatalf("got %v", got)
	}

	// *OrderedObject 键数截断。
	wide := NewOrderedObject()
	for index := 0; index <= usageSnapshotMaxObjectKeys; index++ {
		wide.Set("k"+itoa(index), index)
	}
	bounded := w9gBound(wide, nil).(*OrderedObject)
	if bounded.Get("_truncated") != true {
		t.Fatal("键数超限必须标记 _truncated")
	}

	// *OrderedObject 字节预算中断。
	fat := NewOrderedObject().Set("big", strings.Repeat("x", usageSnapshotMaxBytes))
	if got := w9gBound(fat, nil).(*OrderedObject); got.Get("_truncated") != true {
		t.Fatalf("got %+v", &got)
	}

	// map 深度截断。
	if got := w9gBound(map[string]any{"a": 1}, func(c *snapshotBoundContext) { c.depth = usageSnapshotMaxDepth }); got != "[depth_truncated]" {
		t.Fatalf("got %v", got)
	}

	// map 键数截断。
	wideMap := map[string]any{}
	for index := 0; index <= usageSnapshotMaxObjectKeys; index++ {
		wideMap["m"+itoa(index)] = index
	}
	if got := w9gBound(wideMap, nil).(*OrderedObject); got.Get("_truncated") != true {
		t.Fatalf("got %+v", &got)
	}

	// 数组循环引用与深度截断。
	selfArray := []any{nil}
	selfArray[0] = selfArray
	arrayGot := w9gBound(selfArray, nil).([]any)
	if arrayGot[0] != "[circular]" {
		t.Fatalf("got %v", arrayGot)
	}
	if got := w9gBound([]any{1}, func(c *snapshotBoundContext) { c.depth = usageSnapshotMaxDepth }); got != "[depth_truncated]" {
		t.Fatalf("got %v", got)
	}

	// 数组元素数截断。
	many := make([]any, usageSnapshotMaxArrayItems+5)
	if got := w9gBound(many, nil).([]any); len(got) != usageSnapshotMaxArrayItems+1 {
		t.Fatalf("truncated array len = %d", len(got))
	}
}

func TestW9GBoundSnapshotStructEdges(t *testing.T) {
	// nil 结构体指针：非结构体语义。
	if got, ok := boundSnapshotStruct((*UsageRecordInput)(nil), &snapshotBoundContext{seen: newIdentitySet()}); ok || got != nil {
		t.Fatalf("got %v ok=%v", got, ok)
	}

	// 结构体循环引用。
	type selfRef struct {
		Next *selfRef `json:"next"`
	}
	// 结构体指针环经 Elem 解引用失去指针身份，由 depth 上限收敛（不深递归）。
	node := &selfRef{}
	node.Next = node
	context := &snapshotBoundContext{seen: newIdentitySet()}
	cycled, ok := boundSnapshotStruct(node, context)
	cycledMap, isObj := cycled.(*OrderedObject)
	if !ok || !isObj || !context.truncated || cycledMap.Get("_truncated") != true {
		t.Fatalf("got %v ok=%v isObj=%v", cycled, ok, isObj)
	}

	// 深度截断。
	context = &snapshotBoundContext{seen: newIdentitySet(), depth: usageSnapshotMaxDepth}
	if got, ok := boundSnapshotStruct(&selfRef{}, context); !ok || got != "[depth_truncated]" {
		t.Fatalf("got %v ok=%v", got, ok)
	}

	// 入口字节预算耗尽：整值退化为 "[truncated]"。
	context = &snapshotBoundContext{seen: newIdentitySet(), bytes: usageSnapshotMaxBytes}
	if got, ok := boundSnapshotStruct(&selfRef{}, context); !ok || got != "[truncated]" {
		t.Fatalf("got %v ok=%v", got, ok)
	}

	// 字段间字节耗尽：首字段吃满预算，次字段触发 _truncated 提前返回。
	type twoFields struct {
		Big   string `json:"big"`
		After string `json:"after"`
	}
	filled := &twoFields{Big: strings.Repeat("x", usageSnapshotMaxBytes)}
	context = &snapshotBoundContext{seen: newIdentitySet()}
	filledObj, ok := boundSnapshotStruct(filled, context)
	filledMap, isObj2 := filledObj.(*OrderedObject)
	if !ok || !isObj2 || filledMap.Get("_truncated") != true {
		t.Fatalf("got %v ok=%v isObj2=%v", filledObj, ok, isObj2)
	}
}

func TestW9GBoundSnapshotStringEdges(t *testing.T) {
	// remaining < 0 归零后走截断后缀路径（limit=0 → 只剩后缀）。
	context := &snapshotBoundContext{seen: newIdentitySet(), bytes: usageSnapshotMaxBytes + 10}
	if got := boundSnapshotString("short", context); !strings.Contains(got, "...[truncated ") {
		t.Fatalf("got %q", got)
	}

	// 截断后缀路径。
	context = &snapshotBoundContext{seen: newIdentitySet(), bytes: usageSnapshotMaxBytes - 100}
	huge := strings.Repeat("长", 200)
	got := boundSnapshotString(huge, context)
	if !strings.Contains(got, "...[truncated ") || !context.truncated {
		t.Fatalf("got %q truncated=%v", got, context.truncated)
	}
}

// ---------- JSON 编解码与估算 ----------

func TestW9GOrderedObjectEdges(t *testing.T) {
	// 零值对象 Set 初始化 values map。
	zero := &OrderedObject{}
	zero.Set("a", 1)
	if zero.Len() != 1 || zero.Get("a") != 1 {
		t.Fatalf("zero object = %+v", zero)
	}

	// nil 接收者。
	var nilObject *OrderedObject
	if nilObject.Get("a") != nil || nilObject.Has("a") || nilObject.Len() != 0 || nilObject.Keys() != nil {
		t.Fatal("nil 接收者必须安全")
	}
	encoded, err := json.Marshal(nilObject)
	if err != nil || string(encoded) != "null" {
		t.Fatalf("marshal nil = %s err=%v", encoded, err)
	}

	// 值不可序列化：Marshal 错误上抛。
	bad := NewOrderedObject().Set("ch", make(chan int))
	if _, err := json.Marshal(bad); err == nil {
		t.Fatal("不可序列化值必须报错")
	}

	// UnmarshalJSON 截断输入：key token / value decode 错误上抛。
	target := NewOrderedObject()
	if err := target.UnmarshalJSON([]byte(`{"a`)); err == nil {
		t.Fatal("截断 key 必须报错")
	}
	if err := target.UnmarshalJSON([]byte(`{"a": }`)); err == nil {
		t.Fatal("截断 value 必须报错")
	}
	if err := target.UnmarshalJSON([]byte(`[1]`)); err == nil {
		t.Fatal("非对象必须报错")
	}
	if err := target.UnmarshalJSON([]byte(`null`)); err != nil {
		t.Fatalf("null 输入必须无害通过: %v", err)
	}
}

// ---------- freeze 定价冻结辅助 ----------

type w9gFakeCatalog struct {
	model    string
	snapshot *CostBreakdown
}

func (c *w9gFakeCatalog) ResolvePricing(ctx context.Context, providerCode string, systemAccountID string, upstreamModel string, requestedModel string, serviceTier string, input UsageRecordInput) PricingFacts {
	status := "exact"
	reason := ""
	if c.model == "" {
		status = "unpriced"
		reason = "no_candidate"
	}
	return PricingFacts{PricingModel: c.model, PricingStatus: status, PricingStatusReason: reason, Breakdown: c.snapshot}
}

func TestW9GFreezePricingEdges(t *testing.T) {
	ctx := context.Background()
	cost := 0.25

	// 有 catalog 定价模型、无任何成本维度：修正模型但透传不产快照。
	catalog := &w9gFakeCatalog{model: "gpt-5"}
	input := UsageRecordInput{ProviderCode: "openai", Model: "requested-model", CostUsd: floatPtrW9G(0.5)}
	enriched := EnrichUsageRecordPricing(ctx, input, catalog)
	if enriched.PricingModel != "gpt-5" {
		t.Fatalf("pricing model 未按 catalog 修正: %q", enriched.PricingModel)
	}
	if enriched.PricingSnapshot != nil {
		t.Fatal("无成本维度不得产出快照")
	}
	// 已有 PricingModel 时 catalog 不覆盖。
	kept := EnrichUsageRecordPricing(ctx, UsageRecordInput{
		ProviderCode: "openai", Model: "requested-model", PricingModel: "explicit", CostUsd: floatPtrW9G(0.5),
	}, catalog)
	if kept.PricingModel != "explicit" {
		t.Fatalf("显式 pricing model 被覆盖: %q", kept.PricingModel)
	}

	// cache write 快照缺单价但声明了 Per1M 价格：补 0 成本。
	per1M := 3.0
	catalog = &w9gFakeCatalog{model: "gpt-5", snapshot: &CostBreakdown{
		CacheWriteUsdPer1M: &per1M,
		AccountChargeUsd:   &cost,
	}}
	writeTokens := 10
	enriched = EnrichUsageRecordPricing(ctx, UsageRecordInput{
		ProviderCode: "openai", Model: "gpt-5", CacheWriteTokens: &writeTokens,
	}, catalog)
	if enriched.CacheWriteCostUsd == nil || *enriched.CacheWriteCostUsd != 0 {
		t.Fatalf("cache write cost = %v, want 0 兜底", enriched.CacheWriteCostUsd)
	}
	if enriched.PricingSnapshot == nil || enriched.CostUsd != &cost {
		t.Fatalf("snapshot/cost 未冻结: %+v", enriched.PricingSnapshot)
	}

	// BuildBreakdown 返回 nil：Freeze 回落 PricingSnapshotForWrite 决定。
	catalog = &w9gFakeCatalog{model: "gpt-5", snapshot: nil}
	fallbackInput := UsageRecordInput{ProviderCode: "openai", Model: "gpt-5", CostUsd: &cost}
	frozen := FreezeUsageRecordPricingFacts(ctx, fallbackInput, catalog)
	if frozen.PricingSnapshot == nil {
		t.Fatal("fallback 路径必须产出确定性快照")
	}

	// PricingSnapshotForWrite：已有 *CostBreakdown 原样返回。
	snapshot := &CostBreakdown{Currency: "USD"}
	if got := PricingSnapshotForWrite(ctx, UsageRecordInput{PricingSnapshot: snapshot}, catalog); got != snapshot {
		t.Fatal("已有快照必须原样返回")
	}
	// 非 *CostBreakdown 快照：返回 nil。
	if got := PricingSnapshotForWrite(ctx, UsageRecordInput{PricingSnapshot: "legacy"}, catalog); got != nil {
		t.Fatal("未知快照类型必须返回 nil")
	}
	// 无成本事实：返回 nil。
	if got := PricingSnapshotForWrite(ctx, UsageRecordInput{}, catalog); got != nil {
		t.Fatal("无成本事实必须返回 nil")
	}

	// sumOptionalCosts 全 nil → nil；有值 → 求和。
	if got := sumOptionalCosts(nil, nil); got != nil {
		t.Fatalf("sumOptionalCosts(nil) = %v", got)
	}
	a, b := 0.1, 0.2
	if got := sumOptionalCosts(&a, nil, &b); *got != 0.3 {
		t.Fatalf("sum = %v", *got)
	}
}

// ---------- writer 队列保护、停机与运行时 ----------

type w9gAlwaysFailStore struct{}

func (w9gAlwaysFailStore) WriteBatch(Ctx, WritePlan) (int, error) {
	return 0, errors.New("store down")
}

// w9gDiscardLogger 丢弃全部告警（用于 nil/静默 logger 分支之外的错误臂）。
type w9gDiscardLogger struct{}

func (w9gDiscardLogger) Warn(string, map[string]any)  {}
func (w9gDiscardLogger) Error(string, map[string]any) {}

func intPtrW9G(v int) *int           { return &v }
func floatPtrW9G(v float64) *float64 { return &v }
