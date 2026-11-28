package accountconnector

// buildPlan / probeWithScanned 的纯内存单测（buildPlan 不触 queryer，db 传
// nil）。覆盖：manifest 哈希稳定、空支持集阻塞与 add_exact_anchor（锚点兼任
// 检查模型锚点）、map_to/set_prefix 校验、自然键 keep_existing/replace_target、
// public≠upstream 生成映射与 family 矩阵、软删/授权实例豁免、检查模型不指向
// 通配、媒体快照 SQL 形态，以及预审修复的四类拒绝路径（授权实例残留 / map_to
// 未解析目标 / 决策引入新阻塞差异 / 锚点遮蔽）。

import (
	"strings"
	"testing"
)

// fixtureScan 构造一个零差异的旧形状扫描事实：acc-1（exact 支持项 gpt-5 +
// 公开名 alias-1 + 一条同目标旧映射，检查模型解析到 gpt-5）、acc-2（exact
// 支持项 anchor-x，检查模型解析到 anchor-x）。作为通过 probeWithScanned 的
// 基线；需要差异的测试在副本上改字段。
func fixtureScan() *scanResult {
	return &scanResult{
		supportRows: []oldSupportRow{
			{AccountID: "acc-1", ModelID: "mdl-1", Upstream: "gpt-5", Public: "alias-1", ModelScope: "global", Status: "active"},
			{AccountID: "acc-2", ModelID: "mdl-2", Upstream: "anchor-x", Public: "", ModelScope: "global", Status: "active"},
		},
		mappingRows: []oldMappingRow{
			{ID: "map-1", AccountID: "acc-1", Source: "alias-1", SourceFamily: "chat_completions",
				TargetConn: "conn-1", TargetModel: "mdl-1", TargetFamily: "chat_completions", Enabled: 1},
		},
		accounts: []accountRow{
			{ID: "acc-1", Domain: "chat", HealthModel: "gpt-5"},
			{ID: "acc-2", Domain: "chat", HealthModel: "anchor-x"},
		},
		connections: map[string][]connectionRow{
			"acc-1": {{ID: "conn-1", Preset: "openai", Modes: []string{"chat_json", "chat_sse"}}},
			"acc-2": {{ID: "conn-2", Preset: "openai", Modes: []string{"chat_json"}}},
		},
	}
}

// emptySupportScan 把 acc-2 的支持项移除并清空检查模型：产出 empty-support +
// health-check 两个阻塞差异的最小夹具。
func emptySupportScan() *scanResult {
	scanned := fixtureScan()
	scanned.supportRows = scanned.supportRows[:1]
	scanned.accounts[1].HealthModel = ""
	return scanned
}

// reportKeys 提取差异键到条目的索引。
func reportKeys(report Report) map[string]DiffItem {
	byKey := map[string]DiffItem{}
	for _, item := range report.Items {
		byKey[item.Key] = item
	}
	return byKey
}

func findDiff(t *testing.T, report Report, key string) DiffItem {
	t.Helper()
	item, has := reportKeys(report)[key]
	if !has {
		t.Fatalf("差异清单缺少键 %s；实际 %v", key, itemKeys(report))
	}
	return item
}

func itemKeys(report Report) []string {
	keys := make([]string, 0, len(report.Items))
	for _, item := range report.Items {
		keys = append(keys, item.Key)
	}
	return keys
}

// TestBuildPlanMappingTargetScopedToAccount：同一 models 行被多个账户引用时，
// 旧映射目标只能解析到本账户的支持项。全局 modelID 索引会让后遍历账户覆盖
// 前者，把 acc-1 的映射指向 acc-2 的支持项；目标态复合外键
// (account_id, target_supported_model_id) 在真实 PG 上会以 23503 失败。
func TestBuildPlanMappingTargetScopedToAccount(t *testing.T) {
	scanned := fixtureScan()
	// acc-2 也引用同一 models 行 mdl-1，但支持项名不同。
	scanned.supportRows = append(scanned.supportRows, oldSupportRow{
		AccountID: "acc-2", ModelID: "mdl-1", Upstream: "shared-upstream",
		Public: "", ModelScope: "global", Status: "active",
	})
	scanned.accounts[1].HealthModel = "anchor-x"

	plan, _, err := buildPlan(t.Context(), nil, scanned, nil)
	if err != nil {
		t.Fatalf("buildPlan: %v", err)
	}
	if len(plan.Mappings) != 1 {
		t.Fatalf("期望 1 条映射，实际 %d：%+v", len(plan.Mappings), plan.Mappings)
	}
	want := SupportItemID("acc-1", "gpt-5")
	if got := plan.Mappings[0].TargetSupportID; got != want {
		t.Fatalf("映射目标必须绑定本账户支持项 %s，实际 %s（跨账户解析）", want, got)
	}
	for _, support := range plan.Supports {
		if SupportItemID(support.AccountID, support.Name) == plan.Mappings[0].TargetSupportID &&
			support.AccountID != "acc-1" {
			t.Fatalf("映射目标落在账户 %s 的支持项 %s", support.AccountID, support.Name)
		}
	}
}

// baselineManifest 以空决策清单构造与基线哈希一致的 manifest。
func baselineManifest(t *testing.T, scanned *scanResult) (Manifest, Report) {
	t.Helper()
	_, report, err := buildPlan(t.Context(), nil, scanned, nil)
	if err != nil {
		t.Fatalf("基线 buildPlan: %v", err)
	}
	return Manifest{Version: ManifestVersion, SchemaRevision: Revision, DiffHash: DiffHashOf(blockingKeys(report))}, report
}

// TestBuildPlanDiffHashStable：同一扫描事实连续两次 buildPlan(nil) 的阻塞键
// 哈希一致（规范化排序 + 只覆盖阻塞键）；信息型差异与键顺序不影响哈希。
func TestBuildPlanDiffHashStable(t *testing.T) {
	scanned := emptySupportScan()
	_, report1, err := buildPlan(t.Context(), nil, scanned, nil)
	if err != nil {
		t.Fatalf("第一次 buildPlan: %v", err)
	}
	_, report2, err := buildPlan(t.Context(), nil, scanned, nil)
	if err != nil {
		t.Fatalf("第二次 buildPlan: %v", err)
	}
	if len(report1.Items) == 0 {
		t.Fatalf("夹具至少含空支持集阻塞差异，实际 %v", itemKeys(report1))
	}
	hash1 := DiffHashOf(blockingKeys(report1))
	if hash1 == "" || hash1 != DiffHashOf(blockingKeys(report2)) {
		t.Fatalf("同库状态两次哈希必须一致且非空: %q vs %q", hash1, DiffHashOf(blockingKeys(report2)))
	}
	keys := blockingKeys(report1)
	if len(keys) > 1 {
		reversed := append([]string(nil), keys...)
		for i, j := 0, len(reversed)-1; i < j; i, j = i+1, j-1 {
			reversed[i], reversed[j] = reversed[j], reversed[i]
		}
		if DiffHashOf(reversed) != hash1 {
			t.Fatal("哈希必须对键排序不敏感")
		}
	}
	withInfo := Report{Items: append(append([]DiffItem(nil), report1.Items...),
		diffItemOf(KindDisabledCatalog, false, "acc-1", "info-extra", "", "", ""))}
	if DiffHashOf(blockingKeys(withInfo)) != hash1 {
		t.Fatal("信息型差异不得影响阻塞哈希")
	}
}

// TestManifestHashStable：Manifest.Hash 对 items 顺序不敏感；DiffHash 变化
// 必须改变 manifest 哈希。
func TestManifestHashStable(t *testing.T) {
	items := []ManifestItem{
		{AccountID: "a", OldKey: "k2", Action: ActionDiscard},
		{AccountID: "a", OldKey: "k1", Action: ActionMapTo, Target: "x"},
		{AccountID: "b", OldKey: "k3", Action: ActionAddExactAnchor, Target: "y"},
	}
	base := Manifest{Version: ManifestVersion, SchemaRevision: Revision, DiffHash: "sha256:h", Items: items}
	if base.Hash() == "" || base.Hash() != base.Hash() {
		t.Fatalf("manifest 哈希必须稳定: %q", base.Hash())
	}
	reordered := base
	reordered.Items = []ManifestItem{items[2], items[0], items[1]}
	if reordered.Hash() != base.Hash() {
		t.Fatal("manifest 哈希必须对 items 排序不敏感")
	}
	changedDiff := base
	changedDiff.DiffHash = "sha256:other"
	if changedDiff.Hash() == base.Hash() {
		t.Fatal("DiffHash 变化必须反映到 manifest 哈希")
	}
}

// TestBuildPlanEmptySupportBlocks：非软删资源账户无 exact 支持项 → 阻塞差异；
// 软删账户豁免；add_exact_anchor 决策后锚点进入计划并兼任检查模型锚点——
// 决策消化基线的 health-check 阻塞差异（决策后阻塞键只减不增）。
func TestBuildPlanEmptySupportBlocks(t *testing.T) {
	scanned := emptySupportScan()
	_, report, err := buildPlan(t.Context(), nil, scanned, nil)
	if err != nil {
		t.Fatalf("buildPlan: %v", err)
	}
	if item := findDiff(t, report, accountKey(KindEmptySupport, "acc-2", "")); !item.Blocking {
		t.Fatal("非软删资源账户空 exact 锚点必须阻塞")
	}
	if item := findDiff(t, report, accountKey(KindHealthCheck, "acc-2", "")); !item.Blocking {
		t.Fatal("非软删资源账户检查模型为空必须阻塞")
	}

	// 软删豁免：empty-support 与 health-check 都降为信息型。
	scannedDeleted := emptySupportScan()
	scannedDeleted.accounts[1].Deleted = true
	_, reportDeleted, err := buildPlan(t.Context(), nil, scannedDeleted, nil)
	if err != nil {
		t.Fatalf("buildPlan(软删): %v", err)
	}
	if item := findDiff(t, reportDeleted, accountKey(KindEmptySupport, "acc-2", "")); item.Blocking {
		t.Fatal("软删账户空支持集必须豁免阻塞")
	}
	if item := findDiff(t, reportDeleted, accountKey(KindHealthCheck, "acc-2", "")); item.Blocking {
		t.Fatal("软删账户检查模型为空必须豁免阻塞")
	}

	// add_exact_anchor：锚点补进计划（确定性 ID）并充当检查模型锚点；基线的
	// health-check 差异被锚点决策合法消化（检查模型解析到锚点支持项）。
	scannedAnchor := emptySupportScan()
	manifest, reportBase := baselineManifest(t, scannedAnchor)
	if _, has := reportKeys(reportBase)[accountKey(KindHealthCheck, "acc-2", "")]; !has {
		t.Fatal("基线必须含 acc-2 的 health-check 差异（锚点未落时检查模型无法解析）")
	}
	manifest.Items = []ManifestItem{{
		AccountID: "acc-2", OldKey: accountKey(KindEmptySupport, "acc-2", ""),
		Action: ActionAddExactAnchor, Target: "fallback-model",
	}}
	plan, reportPost, err := probeWithScanned(scannedAnchor, manifest)
	if err != nil {
		t.Fatalf("锚点决策复验: %v", err)
	}
	found := false
	for _, candidate := range plan.Supports {
		if candidate.AccountID == "acc-2" && candidate.Name == "fallback-model" && candidate.Mode == "exact" && candidate.FromAnchor {
			found = true
		}
	}
	if !found {
		t.Fatalf("锚点 %q 必须出现在计划支持项中", "fallback-model")
	}
	if plan.HealthCheck["acc-2"] != SupportItemID("acc-2", "fallback-model") {
		t.Fatalf("锚点必须兼任检查模型回填目标: %q", plan.HealthCheck["acc-2"])
	}
	if _, has := reportKeys(reportPost)[accountKey(KindHealthCheck, "acc-2", "")]; has {
		t.Fatal("锚点决策后 health-check 差异应被合法消化")
	}
	if reportPost.DiffHash == "" {
		t.Fatal("决策后报告必须带 diffHash（账本留痕）")
	}
}

// TestPreflightAcceptsDryRunManifestWithResolvedDerivative：正式窗口的 manifest
// 由 dry-run 的 blockManifest 生成（每个阻塞键一条 block 项）；锚点决策使派生
// health-check 差异消失后，该 block 项不得被误判为「未知差异键」。
func TestPreflightAcceptsDryRunManifestWithResolvedDerivative(t *testing.T) {
	scanned := emptySupportScan()
	_, report, err := buildPlan(t.Context(), nil, scanned, nil)
	if err != nil {
		t.Fatalf("buildPlan: %v", err)
	}
	report.DiffHash = DiffHashOf(blockingKeys(report))
	manifest := blockManifest(report)
	if len(manifest.Items) < 2 {
		t.Fatalf("夹具应同时含 empty-support 与 health-check 两条阻塞差异，实际 %v", itemKeys(report))
	}
	for i := range manifest.Items {
		if manifest.Items[i].OldKey == accountKey(KindEmptySupport, "acc-2", "") {
			manifest.Items[i].Action = ActionAddExactAnchor
			manifest.Items[i].Target = "fallback-model"
		}
	}
	if _, _, err := probeWithScanned(scanned, manifest); err != nil {
		t.Fatalf("dry-run manifest 经锚点决策后必须通过预检（block 项被派生决策消化）: %v", err)
	}
}

// TestBuildPlanAnchorShadowRejected：add_exact_anchor 目标与本账户 prefix
// 支持项通配重叠 → 明确错误（预审修复 4：锚点遮蔽）。
func TestBuildPlanAnchorShadowRejected(t *testing.T) {
	// acc-2 无支持项（空支持集夹具），追加一个合法 prefix 原名（旧行含末尾
	// 单星 → 必进差异清单）。
	scanned := emptySupportScan()
	scanned.supportRows = append(scanned.supportRows,
		oldSupportRow{AccountID: "acc-2", ModelID: "mdl-3", Upstream: "alias*", Public: "", ModelScope: "global", Status: "active"})
	manifest, reportBase := baselineManifest(t, scanned)
	prefixKey := accountKey(KindSupportName, "acc-2", "mdl-3")
	if item := findDiff(t, reportBase, prefixKey); item.Problem != "prefix" || !item.Blocking {
		t.Fatalf("末尾单星旧名必须产生 prefix 阻塞差异，得到 %+v", item)
	}
	manifest.Items = []ManifestItem{
		{AccountID: "acc-2", OldKey: prefixKey, Action: ActionSetPrefix, Target: "alias*"},
		{AccountID: "acc-2", OldKey: accountKey(KindEmptySupport, "acc-2", ""), Action: ActionAddExactAnchor, Target: "alias-1"},
	}
	_, _, err := probeWithScanned(scanned, manifest)
	if err == nil || !strings.Contains(err.Error(), "重叠") {
		t.Fatalf("锚点目标与 prefix 支持项重叠必须显式报错，得到: %v", err)
	}
}

// TestBuildPlanSupportNamePrefixNeedsDecision：合法 prefix 原名未决策时不得
// 写入目标表（只进差异清单，禁止静默解释为通配或静默丢弃）。
func TestBuildPlanSupportNamePrefixNeedsDecision(t *testing.T) {
	scanned := fixtureScan()
	scanned.supportRows = append(scanned.supportRows,
		oldSupportRow{AccountID: "acc-2", ModelID: "mdl-3", Upstream: "wild*", Public: "", ModelScope: "global", Status: "active"})
	prefixKey := accountKey(KindSupportName, "acc-2", "mdl-3")
	// 未决策：阻塞差异未决策，Apply 拒绝。
	manifest, reportBase := baselineManifest(t, scanned)
	if item := findDiff(t, reportBase, prefixKey); item.Problem != "prefix" || !item.Blocking {
		t.Fatalf("末尾单星旧名必须产生 prefix 阻塞差异，得到 %+v", item)
	}
	if _, _, err := probeWithScanned(scanned, manifest); err == nil || !strings.Contains(err.Error(), "阻塞差异未决策") {
		t.Fatalf("未决策 prefix 差异必须阻塞 Apply: %v", err)
	}
	// set_prefix 决策后写入 prefix 行。
	manifest.Items = []ManifestItem{{
		AccountID: "acc-2", OldKey: prefixKey, Action: ActionSetPrefix, Target: "wild*",
	}}
	plan, _, err := probeWithScanned(scanned, manifest)
	if err != nil {
		t.Fatalf("set_prefix 决策复验: %v", err)
	}
	found := false
	for _, candidate := range plan.Supports {
		if candidate.AccountID == "acc-2" && candidate.Name == "wild*" && candidate.Mode == "prefix" {
			found = true
		}
	}
	if !found {
		t.Fatal("set_prefix 确认后 prefix 支持项必须进入计划")
	}
}

// TestBuildPlanMapToSetPrefixValidation：map_to 非法目标 / set_prefix 改写正文
// 必须报错；非法字符名只能 map_to；决策后阻塞键不增。
func TestBuildPlanMapToSetPrefixValidation(t *testing.T) {
	scanned := fixtureScan()
	scanned.supportRows = append(scanned.supportRows,
		oldSupportRow{AccountID: "acc-2", ModelID: "mdl-3", Upstream: "bad name*", Public: "", ModelScope: "global", Status: "active"})
	manifest, reportBase := baselineManifest(t, scanned)
	key := accountKey(KindSupportName, "acc-2", "mdl-3")
	if item := findDiff(t, reportBase, key); item.Problem != ProblemIllegalChars {
		t.Fatalf("含空格加星旧名应归 illegal-chars，得到 %s", item.Problem)
	}

	// map_to 目标含空格 → 错误。
	bad := manifest
	bad.Items = []ManifestItem{{AccountID: "acc-2", OldKey: key, Action: ActionMapTo, Target: "has space"}}
	if _, _, err := probeWithScanned(scanned, bad); err == nil || !strings.Contains(err.Error(), "合法 exact 名") {
		t.Fatalf("map_to 非法目标必须报错: %v", err)
	}
	// map_to 目标带星 → 错误（目标名字白名单不接受字面量星号）。
	bad = manifest
	bad.Items = []ManifestItem{{AccountID: "acc-2", OldKey: key, Action: ActionMapTo, Target: "wild*"}}
	if _, _, err := probeWithScanned(scanned, bad); err == nil || !strings.Contains(err.Error(), "合法 exact 名") {
		t.Fatalf("map_to 目标带星必须报错: %v", err)
	}
	// set_prefix 改写正文（target != 原名）→ 错误。
	bad = manifest
	bad.Items = []ManifestItem{{AccountID: "acc-2", OldKey: key, Action: ActionSetPrefix, Target: "other*"}}
	if _, _, err := probeWithScanned(scanned, bad); err == nil || !strings.Contains(err.Error(), "set_prefix") {
		t.Fatalf("set_prefix 改写正文必须报错: %v", err)
	}
	// 非法字符名不能 set_prefix（原名不是合法 prefix 原名）→ 只能 map_to。
	bad = manifest
	bad.Items = []ManifestItem{{AccountID: "acc-2", OldKey: key, Action: ActionSetPrefix, Target: "bad name*"}}
	if _, _, err := probeWithScanned(scanned, bad); err == nil || !strings.Contains(err.Error(), "set_prefix") {
		t.Fatalf("非法字符名 set_prefix 必须报错: %v", err)
	}
	// 合法 map_to：具体名写入，决策后阻塞键不增。
	good := manifest
	good.Items = []ManifestItem{{AccountID: "acc-2", OldKey: key, Action: ActionMapTo, Target: "fixed-name"}}
	plan, reportPost, err := probeWithScanned(scanned, good)
	if err != nil {
		t.Fatalf("合法 map_to 复验: %v", err)
	}
	found := false
	for _, candidate := range plan.Supports {
		if candidate.AccountID == "acc-2" && candidate.Name == "fixed-name" && candidate.Mode == "exact" {
			found = true
		}
	}
	if !found {
		t.Fatal("map_to 改名后的支持项必须进入计划")
	}
	if len(blockingKeys(reportPost)) != len(blockingKeys(reportBase)) {
		t.Fatalf("决策后阻塞键数量必须不增: %d -> %d", len(blockingKeys(reportBase)), len(blockingKeys(reportPost)))
	}
}

// TestBuildPlanNaturalKeyKeepReplace：自然键异目标冲突的 keep_existing /
// replace_target 决策、非法动作与未决策拒绝。
func TestBuildPlanNaturalKeyKeepReplace(t *testing.T) {
	scanned := fixtureScan()
	// 公开名清空：去掉 alias-1 的生成映射路径，聚焦旧映射自然键冲突。
	scanned.supportRows[0].Public = ""
	// 第二个支持项 gpt-5-mini 与第二条同源映射（同自然键、异目标）。
	scanned.supportRows = append(scanned.supportRows,
		oldSupportRow{AccountID: "acc-1", ModelID: "mdl-3", Upstream: "gpt-5-mini", Public: "", ModelScope: "global", Status: "active"})
	scanned.mappingRows = append(scanned.mappingRows,
		oldMappingRow{ID: "map-2", AccountID: "acc-1", Source: "alias-1", SourceFamily: "chat_completions",
			TargetConn: "conn-1", TargetModel: "mdl-3", TargetFamily: "chat_completions", Enabled: 1})
	manifest, reportBase := baselineManifest(t, scanned)
	conflictKey := "nk:acc-1:alias-1:chat_completions:" + SupportItemID("acc-1", "gpt-5-mini")
	if item := findDiff(t, reportBase, conflictKey); !item.Blocking {
		t.Fatalf("自然键异目标冲突必须阻塞，得到 %+v", item)
	}

	// keep_existing：后入行丢弃，先入行保留。
	keep := manifest
	keep.Items = []ManifestItem{{AccountID: "acc-1", OldKey: conflictKey, Action: ActionKeepExisting}}
	plan, _, err := probeWithScanned(scanned, keep)
	if err != nil {
		t.Fatalf("keep_existing 复验: %v", err)
	}
	if count := countMappingsBySource(plan, "alias-1"); count != 1 {
		t.Fatalf("keep_existing 后该源应恰 1 行，得到 %d", count)
	}
	for _, mapping := range plan.Mappings {
		if mapping.Source == "alias-1" && mapping.TargetSupportID != SupportItemID("acc-1", "gpt-5") {
			t.Fatalf("keep_existing 必须保留先入行目标 gpt-5: %+v", mapping)
		}
	}
	// replace_target：既有行目标改写为迁移候选目标（gpt-5-mini）。
	replace := manifest
	replace.Items = []ManifestItem{{AccountID: "acc-1", OldKey: conflictKey, Action: ActionReplaceTarget}}
	plan, _, err = probeWithScanned(scanned, replace)
	if err != nil {
		t.Fatalf("replace_target 复验: %v", err)
	}
	if count := countMappingsBySource(plan, "alias-1"); count != 1 {
		t.Fatalf("replace_target 后该源应恰 1 行，得到 %d", count)
	}
	for _, mapping := range plan.Mappings {
		if mapping.Source == "alias-1" && mapping.TargetSupportID != SupportItemID("acc-1", "gpt-5-mini") {
			t.Fatalf("replace_target 必须把既有行目标改写为 gpt-5-mini: %+v", mapping)
		}
	}
	// 非法动作 → 错误。
	wrong := manifest
	wrong.Items = []ManifestItem{{AccountID: "acc-1", OldKey: conflictKey, Action: ActionDiscard}}
	if _, _, err := probeWithScanned(scanned, wrong); err == nil || !strings.Contains(err.Error(), "keep_existing/replace_target") {
		t.Fatalf("自然键冲突只接受 keep_existing/replace_target: %v", err)
	}
	// 未决策 → 阻塞。
	undecided, _ := baselineManifest(t, scanned)
	if _, _, err := probeWithScanned(scanned, undecided); err == nil || !strings.Contains(err.Error(), "阻塞差异未决策") {
		t.Fatalf("自然键冲突未决策必须阻塞: %v", err)
	}
}

func countMappingsBySource(plan *plan, source string) int {
	count := 0
	for _, mapping := range plan.Mappings {
		if mapping.Source == source {
			count++
		}
	}
	return count
}

// TestChooseFamilyMatrix：family 选择矩阵直测（chat 取第一可用族、video 四
// 形态、tts audio_speech、embeddings 无形态要求）与 family pair 矩阵。
func TestChooseFamilyMatrix(t *testing.T) {
	chat := chooseFamily(accountRow{ID: "a", Domain: "chat"}, []connectionRow{
		{ID: "c1", Modes: []string{"responses_json"}},
		{ID: "c2", Modes: []string{"chat_json"}},
	})
	if chat.family != "chat_completions" || chat.connectionID != "c2" {
		t.Fatalf("chat 域应按候选序取第一个具备形态的连接: %+v", chat)
	}
	video := chooseFamily(accountRow{ID: "a", Domain: "video"}, []connectionRow{
		{ID: "c1", Modes: []string{"video_create", "video_get", "video_content"}},
	})
	if video.family != "" {
		t.Fatalf("video 缺 cancel 形态不得选族: %+v", video)
	}
	videoFull := chooseFamily(accountRow{ID: "a", Domain: "video"}, []connectionRow{
		{ID: "c1", Modes: []string{"video_create", "video_get", "video_content", "video_cancel"}},
	})
	if videoFull.family != "video_generation" {
		t.Fatalf("video 四形态齐备应选 video_generation: %+v", videoFull)
	}
	embedding := chooseFamily(accountRow{ID: "a", Domain: "embedding"}, []connectionRow{{ID: "c1"}})
	if embedding.family != "embeddings" {
		t.Fatalf("embedding 五域不要求形态: %+v", embedding)
	}
	audio := chooseFamily(accountRow{ID: "a", Domain: "audio"}, []connectionRow{{ID: "c1", Modes: []string{"audio_speech"}}})
	if audio.family != "tts" {
		t.Fatalf("audio 域要求 audio_speech 形态: %+v", audio)
	}
	// Gemini stream 归一 pair 只允许 stream_generate_content → generate_content。
	if !allowedMappingPairs("stream_generate_content", "generate_content") {
		t.Fatal("Gemini stream 归一 pair 必须允许")
	}
	if allowedMappingPairs("chat_completions", "messages") {
		t.Fatal("跨协议桥接必须拒绝")
	}
}

// TestBuildPlanPublicMapFamilies：public≠upstream 生成映射在无阻塞夹具下落行
// （chat 族、同目标旧映射去重）；连接族缺失登记 skipped-family 信息型；
// embedding 五域不要求连接形态。
func TestBuildPlanPublicMapFamilies(t *testing.T) {
	// 零差异夹具：alias-1 生成映射与旧映射同自然键同目标 → 去重，计划恰 1 行。
	plan, _, err := probeWithScanned(fixtureScan(), Manifest{
		Version: ManifestVersion, SchemaRevision: Revision,
		DiffHash: DiffHashOf(blockingKeys(Report{})),
	})
	if err != nil {
		t.Fatalf("零差异夹具必须通过空决策复验: %v", err)
	}
	if count := countMappingsBySource(plan, "alias-1"); count != 1 {
		t.Fatalf("生成映射与旧映射同目标应去重为 1 行，得到 %d", count)
	}
	for _, mapping := range plan.Mappings {
		if mapping.Source == "alias-1" {
			if mapping.SourceFamily != "chat_completions" || mapping.TargetFamily != "chat_completions" ||
				mapping.TargetConn != "conn-1" || mapping.SourceMode != "exact" {
				t.Fatalf("生成映射形态错误: %+v", mapping)
			}
			// 同自然键同目标的生成映射与旧映射去重，保留旧行 id。
			if mapping.ID != "map-1" {
				t.Fatalf("去重后必须保留旧行 id map-1: %q", mapping.ID)
			}
		}
	}

	// 连接缺 chat 形态：skipped-family 信息型，public≠upstream 行跳过。
	scanned := fixtureScan()
	scanned.connections["acc-1"] = []connectionRow{{ID: "conn-x", Modes: []string{"video_create"}}}
	_, report, err := buildPlan(t.Context(), nil, scanned, nil)
	if err != nil {
		t.Fatalf("buildPlan(无 chat 形态): %v", err)
	}
	if item := findDiff(t, report, accountKey(KindSkippedFamily, "acc-1", "")); item.Blocking {
		t.Fatal("连接族不支持属信息型跳过（设计 §5.2）")
	}

	// 五域无形态要求：embedding 账户只有一条无形态连接也落支持项/生成映射。
	scannedEmbed := fixtureScan()
	scannedEmbed.accounts = []accountRow{{ID: "acc-1", Domain: "embedding", HealthModel: "gpt-5"}}
	scannedEmbed.supportRows = []oldSupportRow{
		{AccountID: "acc-1", ModelID: "mdl-1", Upstream: "gpt-5", Public: "alias-1", ModelScope: "global", Status: "active"}}
	scannedEmbed.mappingRows = nil
	scannedEmbed.connections = map[string][]connectionRow{"acc-1": {{ID: "conn-e"}}}
	planEmbed, _, err := probeWithScanned(scannedEmbed, Manifest{
		Version: ManifestVersion, SchemaRevision: Revision,
		DiffHash: DiffHashOf(blockingKeys(Report{})),
	})
	if err != nil {
		t.Fatalf("embedding 夹具复验: %v", err)
	}
	foundMapping := false
	for _, mapping := range planEmbed.Mappings {
		if mapping.SourceFamily == "embeddings" && mapping.Source == "alias-1" {
			foundMapping = true
		}
	}
	if !foundMapping {
		t.Fatal("embedding 域不要求连接形态，生成映射必须落行")
	}
}

// TestBuildPlanAuthorizedRowsExcluded：授权实例名下的旧支持项/旧映射不产候选
// 不迁移，登记信息型 KindAuthorizedSupport（预审修复 1）。
func TestBuildPlanAuthorizedRowsExcluded(t *testing.T) {
	scanned := fixtureScan()
	scanned.accounts[0].Authorized = true
	_, report, err := buildPlan(t.Context(), nil, scanned, nil)
	if err != nil {
		t.Fatalf("buildPlan: %v", err)
	}
	if item := findDiff(t, report, accountKey(KindAuthorizedSupport, "acc-1", "mdl-1")); item.Blocking {
		t.Fatal("授权实例支持项残留必须是信息型差异")
	}
	if item := findDiff(t, report, accountKey(KindAuthorizedSupport, "acc-1", "map-1")); item.Blocking {
		t.Fatal("授权实例映射残留必须是信息型差异")
	}
	// 残留行不得产生迁移差异，也不参与空支持集/检查模型阻塞。
	for _, key := range []string{
		accountKey(KindSupportName, "acc-1", "mdl-1"),
		accountKey(KindEntryMap, "acc-1", "map-1"),
		accountKey(KindEmptySupport, "acc-1", ""),
		accountKey(KindHealthCheck, "acc-1", ""),
	} {
		if _, has := reportKeys(report)[key]; has {
			t.Fatalf("授权实例不得产生差异 %s", key)
		}
	}
	// 资源账户不受影响：报告只有两条信息型差异。
	if len(report.Items) != 2 {
		t.Fatalf("授权夹具应只有两条信息型差异，实际 %v", itemKeys(report))
	}
}

// TestBuildPlanMapToUnresolvedTargetRejected：map_to 无法修复 target-unresolved
// （多问题行全披露、只接受 discard）——预审修复 2 的拒绝路径。
func TestBuildPlanMapToUnresolvedTargetRejected(t *testing.T) {
	scanned := fixtureScan()
	scanned.mappingRows = []oldMappingRow{{
		ID: "map-bad", AccountID: "acc-1", Source: "bad source", SourceFamily: "chat_completions",
		TargetConn: "conn-1", TargetModel: "mdl-missing", TargetFamily: "chat_completions", Enabled: 1,
	}}
	_, report, err := buildPlan(t.Context(), nil, scanned, nil)
	if err != nil {
		t.Fatalf("基线 buildPlan: %v", err)
	}
	key := accountKey(KindEntryMap, "acc-1", "map-bad")
	item := findDiff(t, report, key)
	if item.Problem != ProblemIllegalChars+","+ProblemTargetUnresolved {
		t.Fatalf("多问题行 Problem 应全量披露，得到 %q", item.Problem)
	}
	if !strings.Contains(item.Detail, "无法解析") || !strings.Contains(item.Detail, ProblemIllegalChars) {
		t.Fatalf("detail 必须同时披露两类问题: %q", item.Detail)
	}
	manifest, _ := baselineManifest(t, scanned)
	// map_to 决策（只修源名）→ 决策无效：target-unresolved 无法由 map_to 修复。
	mapTo := manifest
	mapTo.Items = []ManifestItem{{AccountID: "acc-1", OldKey: key, Action: ActionMapTo, Target: "fixed-name"}}
	if _, _, err := probeWithScanned(scanned, mapTo); err == nil || !strings.Contains(err.Error(), "无法由 map_to 修复") {
		t.Fatalf("map_to 不再放行未解析目标，必须明确报错: %v", err)
	}
	// discard 决策：合法清零。
	discard := manifest
	discard.Items = []ManifestItem{{AccountID: "acc-1", OldKey: key, Action: ActionDiscard}}
	if _, _, err := probeWithScanned(scanned, discard); err != nil {
		t.Fatalf("discard 决策应通过复验: %v", err)
	}
}

// TestBuildPlanFamilyPairOnlyDiscard：family pair 不在允许矩阵内时 map_to 不
// 放行（改名修不了协议族），discard 合法。
func TestBuildPlanFamilyPairOnlyDiscard(t *testing.T) {
	scanned := fixtureScan()
	scanned.mappingRows = []oldMappingRow{{
		ID: "map-x", AccountID: "acc-1", Source: "alias-1", SourceFamily: "chat_completions",
		TargetConn: "conn-1", TargetModel: "mdl-1", TargetFamily: "messages", Enabled: 1,
	}}
	_, report, err := buildPlan(t.Context(), nil, scanned, nil)
	if err != nil {
		t.Fatalf("基线 buildPlan: %v", err)
	}
	key := accountKey(KindEntryMap, "acc-1", "map-x")
	if item := findDiff(t, report, key); item.Problem != ProblemFamilyPair {
		t.Fatalf("基线必须登记 family-pair 差异，得到 %s", item.Problem)
	}
	manifest, _ := baselineManifest(t, scanned)
	mapTo := manifest
	mapTo.Items = []ManifestItem{{AccountID: "acc-1", OldKey: key, Action: ActionMapTo, Target: "fixed-name"}}
	if _, _, err := probeWithScanned(scanned, mapTo); err == nil || !strings.Contains(err.Error(), "无法由 map_to 修复") {
		t.Fatalf("family-pair 问题 map_to 必须报错: %v", err)
	}
	discard := manifest
	discard.Items = []ManifestItem{{AccountID: "acc-1", OldKey: key, Action: ActionDiscard}}
	if _, _, err := probeWithScanned(scanned, discard); err != nil {
		t.Fatalf("discard 决策应通过复验: %v", err)
	}
}

// TestBuildPlanHealthCheckNotToWildcard：检查模型只能解析到 exact 支持项——
// 经 prefix 支持项公开名可解析的检查模型必须进差异清单，不静默指向通配
// （设计 §13「指向通配的进差异清单」）。
func TestBuildPlanHealthCheckNotToWildcard(t *testing.T) {
	scanned := fixtureScan()
	scanned.supportRows[0].Public = ""
	scanned.mappingRows = nil
	scanned.accounts[0].HealthModel = "alias-1"
	scanned.supportRows = append(scanned.supportRows,
		oldSupportRow{AccountID: "acc-1", ModelID: "mdl-2", Upstream: "alias*", Public: "alias-1", ModelScope: "global", Status: "active"})
	_, report, err := buildPlan(t.Context(), nil, scanned, nil)
	if err != nil {
		t.Fatalf("buildPlan: %v", err)
	}
	if item := findDiff(t, report, accountKey(KindHealthCheck, "acc-1", "")); !item.Blocking {
		t.Fatal("检查模型只能解析到 prefix 支持项时必须进阻塞差异")
	}
}

// TestBuildPlanGeneratedSourceShadowRejected：公开名等于另一支持项名 →
// 生成映射源遮蔽直连，登记阻塞差异（§6.2），不静默落行。
func TestBuildPlanGeneratedSourceShadowRejected(t *testing.T) {
	scanned := fixtureScan()
	scanned.mappingRows = nil
	scanned.supportRows = []oldSupportRow{
		{AccountID: "acc-1", ModelID: "mdl-1", Upstream: "gpt-5", Public: "gpt-5-x", ModelScope: "global", Status: "active"},
		{AccountID: "acc-1", ModelID: "mdl-2", Upstream: "gpt-5-x", Public: "", ModelScope: "global", Status: "active"},
	}
	_, report, err := buildPlan(t.Context(), nil, scanned, nil)
	if err != nil {
		t.Fatalf("buildPlan: %v", err)
	}
	item := findDiff(t, report, accountKey(KindPublicMap, "acc-1", "gpt-5-x"))
	if item.Problem != ProblemShadowsSupport || !item.Blocking {
		t.Fatalf("公开名遮蔽支持项必须阻塞登记，得到 %+v", item)
	}
}

// TestProbeWithScannedRejectsNewBlockingDiffs：决策引入新阻塞差异（set_prefix
// 使旧映射源遮蔽新 prefix 支持项）→ 拒绝并要求重跑 dry-run（预审修复 3）。
func TestProbeWithScannedRejectsNewBlockingDiffs(t *testing.T) {
	scanned := fixtureScan()
	scanned.mappingRows = []oldMappingRow{{
		ID: "map-ren", AccountID: "acc-1", Source: "renamed", SourceFamily: "chat_completions",
		TargetConn: "conn-1", TargetModel: "mdl-1", TargetFamily: "chat_completions", Enabled: 1,
	}}
	scanned.supportRows = append(scanned.supportRows,
		oldSupportRow{AccountID: "acc-1", ModelID: "mdl-4", Upstream: "ren*", Public: "", ModelScope: "global", Status: "active"})
	// 基线：prefix 组 pending 不入支持名集合 → 映射源 renamed 无遮蔽；唯一
	// 差异是 prefix 原名待确认。
	manifest, reportBase := baselineManifest(t, scanned)
	baseKeys := blockingKeys(reportBase)
	if len(baseKeys) != 1 || baseKeys[0] != accountKey(KindSupportName, "acc-1", "mdl-4") {
		t.Fatalf("决策前夹具应只有 prefix 待确认差异，实际 %v", itemKeys(reportBase))
	}
	manifest.Items = []ManifestItem{{
		AccountID: "acc-1", OldKey: accountKey(KindSupportName, "acc-1", "mdl-4"),
		Action: ActionSetPrefix, Target: "ren*",
	}}
	_, _, err := probeWithScanned(scanned, manifest)
	if err == nil || !strings.Contains(err.Error(), "决策引入了新的阻塞差异") {
		t.Fatalf("决策引入新阻塞差异必须拒绝并要求重跑 dry-run: %v", err)
	}
}

// TestProbeWithScannedStaleHashAndUndecided：哈希不一致与未决策阻塞的拒绝
// 路径（Preflight 零写入预检）。
func TestProbeWithScannedStaleHashAndUndecided(t *testing.T) {
	scanned := emptySupportScan()
	manifest, _ := baselineManifest(t, scanned)
	stale := manifest
	stale.DiffHash = "sha256:stale"
	if _, _, err := probeWithScanned(scanned, stale); err == nil || !strings.Contains(err.Error(), "不一致") {
		t.Fatalf("陈旧哈希必须拒绝: %v", err)
	}
	noHash := manifest
	noHash.DiffHash = ""
	if _, _, err := probeWithScanned(scanned, noHash); err == nil || !strings.Contains(err.Error(), "diffHash") {
		t.Fatalf("缺 diffHash 必须拒绝: %v", err)
	}
	wrongVersion := manifest
	wrongVersion.Version = 99
	if _, _, err := probeWithScanned(scanned, wrongVersion); err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("version 不符必须拒绝: %v", err)
	}
	// 空决策清单：阻塞差异未决策。
	undecided := manifest
	undecided.Items = nil
	if _, _, err := probeWithScanned(scanned, undecided); err == nil || !strings.Contains(err.Error(), "阻塞差异未决策") {
		t.Fatalf("空决策清单必须报未决策: %v", err)
	}
	// 未知差异键。
	unknown := manifest
	unknown.Items = []ManifestItem{{AccountID: "acc-2", OldKey: "no-such-key", Action: ActionDiscard}}
	if _, _, err := probeWithScanned(scanned, unknown); err == nil || !strings.Contains(err.Error(), "未知差异键") {
		t.Fatalf("未知差异键必须拒绝: %v", err)
	}
}

// TestBuildPlanMediaBackfillAndSQLShape：媒体快照回填计划与回填/扫描 SQL 形态
// （snake_case JSON 键 + 空串防御 + 非终态过滤）。
func TestBuildPlanMediaBackfillAndSQLShape(t *testing.T) {
	scanned := fixtureScan()
	scanned.media = []mediaRow{
		{ID: "job-1", Model: "gpt-5-video"},                      // 缺快照 → 回填 model
		{ID: "job-2", Model: "", TargetUpstreamModel: "already"}, // 已有快照 → 跳过
		{ID: "job-3", Model: "   "},                              // model 也为空 → 阻塞差异
	}
	_, report, err := buildPlan(t.Context(), nil, scanned, nil)
	if err != nil {
		t.Fatalf("buildPlan: %v", err)
	}
	if _, has := reportKeys(report)[accountKey(KindMediaSnapshot, "", "job-3")]; !has {
		t.Fatal("快照与 model 双空的非终态任务必须登记阻塞差异")
	}
	if _, has := reportKeys(report)[accountKey(KindMediaSnapshot, "", "job-1")]; has {
		t.Fatal("可回填任务不得登记差异")
	}
	// SQL 形态：回填语句与扫描语句固定 snake_case 键、空串归一、非终态过滤。
	for _, fragment := range []string{"'{target_upstream_model}'", "COALESCE(NULLIF(request_snapshot_json, ''), '{}')::jsonb", "status IN ('queued', 'in_progress')", "jsonb_set", "to_jsonb($2::text)"} {
		if !strings.Contains(mediaSnapshotBackfillSQL, fragment) {
			t.Fatalf("回填语句缺少片段 %q", fragment)
		}
	}
	for _, fragment := range []string{"->>'target_upstream_model'", "COALESCE(NULLIF(request_snapshot_json, ''), '{}')::jsonb", "status IN ('queued', 'in_progress')"} {
		if !strings.Contains(mediaSnapshotScanQuery, fragment) {
			t.Fatalf("扫描语句缺少片段 %q（与回填语句同形态：snake_case 键 + 空串防御 + 非终态过滤）", fragment)
		}
	}
}
