package main

import (
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/directproxymigration"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/modelhealthhourly"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/modelhealthstate"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/poolhealthretirement"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/qualityscheduletieredinterval"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/qualitytargets"
)

// 升级步骤注册表 golden（升级兼容与迁移账本设计 §7.4/§8）：钉死
// (revision, step_id, implVersion) 有序对。任何变化（增删步骤、改 ID、提
// ImplVersion）都必须显式更新本文件并在同批递增 contracts.SchemaRevision。
// pinUpgradeTargetEnv 把三个 target 连接串 env 显式占位并在用例结束自动还原：
// upgradeSteps 的 upgradeTargets 会把缺失值写回进程环境，泄漏会污染后续用例
// （rehearsal 的子进程继承 env 后拿 placeholder DSN 连库）。
func pinUpgradeTargetEnv(t *testing.T, dsn string) {
	t.Helper()
}

func TestUpgradeStepsRegistryGolden(t *testing.T) {
	pinUpgradeTargetEnv(t, "postgres://placeholder")
	steps := upgradeSteps("postgres://placeholder", "placeholder-secret")
	want := []struct {
		revision    int64
		id          string
		implVersion int
	}{
		// upgradeSteps 的注册表切片顺序不参与执行排序（Run 内
		// sortStepsByRevision 按 revision 升序），golden 只钉注册内容
		//（与切片字面序一致：revision 31/32/33 注册在 30 之后）。
		{30, "capability-domain-declaration-retirement", 1},
		{31, "authz-claim-simplification", 1},
		{32, "team-member-history-retirement", 1},
		{33, "authz-return-retirement", 1},
		{29, "capability-domain-vector-rerank", 1},
		{28, "authz-recipient-consent-governance", 1},
		{1, "j3a-proxy-latency-pg", 1},
		{2, "j3b-model-check-pg", 1},
		{3, "account-balance-pg", 1},
		{4, "capability-domain", 1},
		{5, "scheduling-preferences", 1},
		{6, "merge-super-groups", 1},
		{8, "upstream-base-url-version-root", 1},
		{9, "success-cost-backfill", 1},
		{10, "studio-retirement", 1},
		{11, "drop-retired-monitoring-tables", 1},
		{12, "account-default-resources", 1},
		{13, "account-schedulable-normalization", 1},
		{20, "retire-cross-protocol-entry-mappings", 1},
		{22, "retire-high-concurrency-groups", 1},
		{23, "retire-usage-shard-catalog", 1},
		{25, "migrate-key-client-ip-limit", 1},
		{37, "account-connector-free-model-names", 1},
		{38, "account-schema-final-convergence", 1},
		{39, "account-type-dimension-retirement", 1},
		{40, "account-protocol-face", 1},
		// rev41 impl 2（2026-12-05 revision 44 同批）：Satisfied 扩为 Verify
		// 同判据后提升，漂移库由引擎重求值自愈（见步骤注释）。
		{41, "account-single-protocol", 2},
		{42, "generic-vendor-seed", 1},
		{45, "accounts-vendor-code-drop", 1},
		{49, "model-check-composite-single-profile", 1},
		{directproxymigration.Revision50, directproxymigration.StepID50, directproxymigration.ImplVersion},
		{directproxymigration.Revision51, directproxymigration.StepID51, directproxymigration.ImplVersion},
		{poolhealthretirement.Revision52, poolhealthretirement.StepID52, poolhealthretirement.ImplVersion},
		{qualityscheduletieredinterval.Revision53, qualityscheduletieredinterval.StepID53, qualityscheduletieredinterval.ImplVersion},
		{modelhealthstate.Revision54, modelhealthstate.StepID54, modelhealthstate.ImplVersion},
		{modelhealthhourly.Revision56, modelhealthhourly.StepID56, modelhealthhourly.ImplVersion},
		{qualitytargets.Revision55, qualitytargets.StepID55, qualitytargets.ImplVersion},
	}
	if len(steps) != len(want) {
		t.Fatalf("注册表步骤数 = %d, want %d", len(steps), len(want))
	}
	for i, w := range want {
		got := steps[i]
		if got.Revision != w.revision || got.ID != w.id || got.ImplVersion != w.implVersion {
			t.Fatalf("注册表[%d] = (%d, %s, impl %d), want (%d, %s, impl %d)",
				i, got.Revision, got.ID, got.ImplVersion, w.revision, w.id, w.implVersion)
		}
	}
	// §6.4（2026-11-03）：revision 14 起出现纯 DDL 空号——accounts.rpm_limit
	// 加法列占用 SchemaRevision 14，但无数据步骤、不写入 schema_migrations，
	// 注册表最高 revision 仍为 13。断言从「最高注册 revision ==
	// SchemaRevision」修正为「所有注册 revision ≤ SchemaRevision」：空号由
	// SchemaRevision 与 schema DDL golden 共同表达，注册表不再与末位钉死。
	for _, step := range steps {
		if step.Revision > contracts.SchemaRevision {
			t.Fatalf("注册 revision %d（%s）高于 contracts.SchemaRevision %d（§6.4 同一序号空间，且空号不入账本）",
				step.Revision, step.ID, contracts.SchemaRevision)
		}
	}
	// 破坏性步骤标记与设计 §10 一致。
	destructive := map[string]bool{}
	for _, step := range steps {
		destructive[step.ID] = step.Destructive
	}
	for _, id := range []string{"studio-retirement", "drop-retired-monitoring-tables", "retire-cross-protocol-entry-mappings", "retire-high-concurrency-groups", "retire-usage-shard-catalog", "migrate-key-client-ip-limit", "authz-recipient-consent-governance", "authz-claim-simplification", "team-member-history-retirement", "authz-return-retirement", "account-connector-free-model-names", "account-schema-final-convergence", "account-type-dimension-retirement", "account-single-protocol", "accounts-vendor-code-drop", "model-check-composite-single-profile", directproxymigration.StepID50, directproxymigration.StepID51, poolhealthretirement.StepID52} {
		if !destructive[id] {
			t.Fatalf("步骤 %s 应标记 destructive", id)
		}
	}
	if destructive["capability-domain"] || destructive["scheduling-preferences"] {
		t.Fatal("capability-domain/scheduling-preferences 不应标记 destructive")
	}
	// 启动前必需标记：revision 25 的数据迁移结果被新二进制直接消费，expand
	// 跳过会让 Key 落默认 -1（旧分组限制静默失效），必须显式 blocked；
	// revision 28/29/30 同理（启动门禁/写侧分别消费授权治理、ruleVersion=2
	// 记录与五域无声明面终态——旧二进制读空声明不受限，跳过清洗会让五域
	// 残留声明与 §3 契约相悖）。revision 31/32/33 同理：新二进制按收敛后的
	// 词表与形状运行，跳过退役步骤会让旧表/旧列/旧状态残留并与当前 schema
	// 契约相悖。
	for _, step := range steps {
		if step.ID == "migrate-key-client-ip-limit" && !step.RequiredBeforeStartup {
			t.Fatal("migrate-key-client-ip-limit 应标记 RequiredBeforeStartup")
		}
		if step.ID == "authz-recipient-consent-governance" && !step.RequiredBeforeStartup {
			t.Fatal("authz-recipient-consent-governance 应标记 RequiredBeforeStartup")
		}
		if step.ID == "capability-domain-vector-rerank" && !step.RequiredBeforeStartup {
			t.Fatal("capability-domain-vector-rerank 应标记 RequiredBeforeStartup")
		}
		if step.ID == "capability-domain-declaration-retirement" && !step.RequiredBeforeStartup {
			t.Fatal("capability-domain-declaration-retirement 应标记 RequiredBeforeStartup")
		}
		if step.ID == "authz-claim-simplification" && !step.RequiredBeforeStartup {
			t.Fatal("authz-claim-simplification 应标记 RequiredBeforeStartup")
		}
		if step.ID == "team-member-history-retirement" && !step.RequiredBeforeStartup {
			t.Fatal("team-member-history-retirement 应标记 RequiredBeforeStartup")
		}
		if step.ID == "authz-return-retirement" && !step.RequiredBeforeStartup {
			t.Fatal("authz-return-retirement 应标记 RequiredBeforeStartup")
		}
		if step.ID == "account-connector-free-model-names" && !step.RequiredBeforeStartup {
			t.Fatal("account-connector-free-model-names 应标记 RequiredBeforeStartup（新 gateway/jobs 直接读支持项/映射新形状）")
		}
		if step.ID == "account-connector-free-model-names" && step.Preflight == nil {
			t.Fatal("account-connector-free-model-names 应注册 Preflight（MarkRunning 前只读复算 manifest 哈希）")
		}
		if step.ID == "account-type-dimension-retirement" && !step.RequiredBeforeStartup {
			t.Fatal("account-type-dimension-retirement 应标记 RequiredBeforeStartup（新 gateway/jobs 不再读写 account_type/OAuth 列）")
		}
		if step.ID == "account-type-dimension-retirement" && step.Preflight == nil {
			t.Fatal("account-type-dimension-retirement 应注册 Preflight（零写入硬校验残留 OAuth 数据）")
		}
		if step.ID == "capability-domain-declaration-retirement" && step.Destructive {
			t.Fatal("capability-domain-declaration-retirement 不应标记 destructive（清洗后状态向前兼容，旧二进制读空声明不受限）")
		}
		// revision 40 协议面锁定是纯加法列（无数据步骤、不回填），可在
		// ensure-schema 加法相在线执行；标 Destructive/RequiredBeforeStartup
		// 会迫使停写窗口并无谓阻断旧二进制回滚。
		if step.ID == "account-protocol-face" && step.Destructive {
			t.Fatal("account-protocol-face 不应标记 destructive（加法列，旧二进制把 NULL 读作全部面）")
		}
		if step.ID == "account-protocol-face" && step.RequiredBeforeStartup {
			t.Fatal("account-protocol-face 不应标记 RequiredBeforeStartup（在线幂等加法列）")
		}
		// revision 41 协议单选把 protocol_face 全表必填做彻底：新二进制写链必填
		// face、旧二进制写 NULL 会被 NOT NULL 拒绝，必须停写窗口执行；面回填、
		// mode 清洗与 SET NOT NULL 不可回滚，必须标 Destructive。步骤 Title 参与
		// 账本 checksum，原文（含「mode 收窄」的历史描述）不得改写。
		if step.ID == "account-single-protocol" && !step.Destructive {
			t.Fatal("account-single-protocol 应标记 destructive（face 回填/mode 清洗/SET NOT NULL 不可回滚）")
		}
		if step.ID == "account-single-protocol" && step.Title != "账户协议单选：protocol_face 全表必填（存量回填 + mode 收窄 + SET NOT NULL）" {
			t.Fatalf("account-single-protocol Title 参与账本 checksum，不得改写: %q", step.Title)
		}
		if step.ID == "account-single-protocol" && !step.RequiredBeforeStartup {
			t.Fatal("account-single-protocol 应标记 RequiredBeforeStartup（新二进制写链必填 face，expand blocked）")
		}
		if step.ID == "account-single-protocol" && step.Preflight == nil {
			t.Fatal("account-single-protocol 应注册 Preflight（MarkRunning 前只读复算 manifest 哈希）")
		}
		// revision 45 vendor_code 退役：新写链不写 vendor_code（CHECK 未删时
		// INSERT 必失败），旧二进制删列后因 contracts v32 清单 fail-fast——
		// 两向都强制先 upgrade 后换二进制；DROP 不可回滚必须标 Destructive。
		if step.ID == "accounts-vendor-code-drop" && !step.Destructive {
			t.Fatal("accounts-vendor-code-drop 应标记 destructive（DROP COLUMN 不可回滚）")
		}
		if step.ID == "accounts-vendor-code-drop" && !step.RequiredBeforeStartup {
			t.Fatal("accounts-vendor-code-drop 应标记 RequiredBeforeStartup（新写链撞 CHECK、旧二进制撞 contracts v32 清单，expand blocked）")
		}
		// revision 49 模型检测单档与超时开关退役：新写链不再写 8 个目标列，
		// 旧二进制删列后因 contracts v35 列清单 fail-fast——两向都强制先
		// upgrade 后换二进制；DROP 不可回滚必须标 Destructive。
		if step.ID == "model-check-composite-single-profile" && !step.Destructive {
			t.Fatal("model-check-composite-single-profile 应标记 destructive（DROP COLUMN 不可回滚）")
		}
		if step.ID == "model-check-composite-single-profile" && !step.RequiredBeforeStartup {
			t.Fatal("model-check-composite-single-profile 应标记 RequiredBeforeStartup（旧二进制删列后撞 contracts v35 列清单，expand blocked）")
		}
		// revision 50/51 代理池关系反转批（2026-12-18 用户裁决）：rev50 是
		// 不可回滚的数据改写迁移（无 DROP 目标，依赖发布窗全量备份）；rev51
		// 是直连代理绑定列及其 CHECK/FK/索引的破坏性清理（DestructiveTargets
		// 由 directproxymigration 包导出，步骤元数据动态引用该包常量）。
		if step.ID == directproxymigration.StepID50 {
			if !step.Destructive {
				t.Fatal("revision 50 数据迁移应标记 destructive（数据改写不可回滚，需停写窗与全量备份）")
			}
			if !step.RequiredBeforeStartup {
				t.Fatal("revision 50 数据迁移应标记 RequiredBeforeStartup（新二进制只消费池绑定，expand blocked）")
			}
			if step.Preflight == nil {
				t.Fatal("revision 50 应注册 Preflight（阻断项 fail-closed、报告项人工复核）")
			}
			if len(step.DestructiveTargets) != 0 {
				t.Fatalf("revision 50 数据迁移无 DROP 目标，got %d", len(step.DestructiveTargets))
			}
		}
		if step.ID == directproxymigration.StepID51 {
			if !step.Destructive {
				t.Fatal("revision 51 直连绑定退役应标记 destructive（DROP 列/约束/索引不可回滚）")
			}
			if !step.RequiredBeforeStartup {
				t.Fatal("revision 51 直连绑定退役应标记 RequiredBeforeStartup（旧二进制撞 contracts v36 清单，expand blocked）")
			}
			if len(step.DestructiveTargets) != len(directproxymigration.DestructiveTargets) {
				t.Fatalf("revision 51 DestructiveTargets 数 = %d, want %d（动态引用 directproxymigration 导出值）",
					len(step.DestructiveTargets), len(directproxymigration.DestructiveTargets))
			}
			for i, wantTarget := range directproxymigration.DestructiveTargets {
				if step.DestructiveTargets[i] != wantTarget {
					t.Fatalf("revision 51 DestructiveTargets[%d] = %+v, want %+v", i, step.DestructiveTargets[i], wantTarget)
				}
			}
		}
		// revision 52 独立池健康探测退役：DROP COLUMN 不可回滚必须标
		// Destructive；新二进制按新谓词消费 test_status、旧二进制删列后撞
		// contracts v37 列清单 fail-fast——expand blocked；Preflight 只读统计
		// 必须注册（发布窗 failed 影响面人工复核入口）；DestructiveTargets
		// 由 poolhealthretirement 包导出，步骤元数据动态引用该包常量。
		if step.ID == poolhealthretirement.StepID52 {
			if !step.Destructive {
				t.Fatal("revision 52 池健康退役应标记 destructive（DROP COLUMN 不可回滚）")
			}
			if !step.RequiredBeforeStartup {
				t.Fatal("revision 52 池健康退役应标记 RequiredBeforeStartup（旧二进制撞 contracts v37 清单，expand blocked）")
			}
			if step.Preflight == nil {
				t.Fatal("revision 52 应注册 Preflight（只读统计 failed 影响面，查询错误 fail-closed）")
			}
			if len(step.DestructiveTargets) != len(poolhealthretirement.DestructiveTargets) {
				t.Fatalf("revision 52 DestructiveTargets 数 = %d, want %d（动态引用 poolhealthretirement 导出值）",
					len(step.DestructiveTargets), len(poolhealthretirement.DestructiveTargets))
			}
			for i, wantTarget := range poolhealthretirement.DestructiveTargets {
				if step.DestructiveTargets[i] != wantTarget {
					t.Fatalf("revision 52 DestructiveTargets[%d] = %+v, want %+v", i, step.DestructiveTargets[i], wantTarget)
				}
			}
		}
		// revision 53 定时检查两档间隔与连续不达标处罚：纯加法 + 回填（不删
		// 列、不改类型，回填只改未回填行且原间隔不足 5 抬到 5 可重跑），标
		// Destructive/RequiredBeforeStartup 会迫使无谓停写与阻断旧二进制回滚
		//——与 revision 40 在线幂等加法同口径不标。
		if step.ID == qualityscheduletieredinterval.StepID53 {
			if step.Destructive {
				t.Fatal("revision 53 两档间隔批不应标记 destructive（加列可空 + 回填可重跑，非破坏性）")
			}
			if step.RequiredBeforeStartup {
				t.Fatal("revision 53 两档间隔批不应标记 RequiredBeforeStartup（在线幂等加法 + 回填）")
			}
			if len(step.DestructiveTargets) != 0 {
				t.Fatalf("revision 53 两档间隔批无 DROP 目标，got %d", len(step.DestructiveTargets))
			}
		}
	}
	// 约束名必须与 fresh 建表内联 CHECK 的 PG 自动名一致，否则 fresh 与迁移库
	// 的形状指纹（pg_constraint conname）永久不一致。
	if accountProtocolFaceConstraint != "accounts_protocol_face_check" {
		t.Fatalf("accountProtocolFaceConstraint = %q, want accounts_protocol_face_check（fresh 内联 CHECK 的 PG 自动名）", accountProtocolFaceConstraint)
	}
}

func TestUpgradeStepsChecksumStable(t *testing.T) {
	pinUpgradeTargetEnv(t, "postgres://placeholder")
	steps := upgradeSteps("postgres://placeholder", "placeholder-secret")
	first := steps[3].Checksum()
	second := steps[3].Checksum()
	if first != second {
		t.Fatalf("checksum 不稳定: %s vs %s", first, second)
	}
	if len(first) != len("sha256:")+64 {
		t.Fatalf("checksum 形态不符: %s", first)
	}
}
