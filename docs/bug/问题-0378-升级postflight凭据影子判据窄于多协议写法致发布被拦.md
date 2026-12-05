# 问题-0378 升级 postflight 凭据影子判据窄于多协议写法致发布被拦

- 日期：2026-12-05（发布 v2026.12.05-3 首跑 postflight 被拦；同日修正，代码未提交未发布）
- 影响面：`maintenance upgrade` 的 postflight（`verifyAllSteps` 对全部已注册步骤跑 `Verify`）中，revision 41 步骤 `account-single-protocol` 的 Verify / Apply 仍按 2026-12-01「每账户一个协议」语义判据，与 2026-12-02 多协议支持上线后的运行时写链不一致——①运行时合法的同族多协议账户（连接整替换后影子为并集）会在下一次升级 postflight 被误拦，阻断发布；②Verify 被拦后按提示重跑 Apply 会把多协议账户的连接 mode 收窄为测试协议面能力集，静默删除账户已声明的协议；③授权实例行（`protocol_face` / 检查形态为开通时拷贝、不随来源回写）在来源事后收窄协议后被误拦。业务请求链路不受影响（判据只在升级期运行）。
- 等级：P2（发布链路误拦 + 重跑 Apply 的潜在声明丢失；运行时零影响）。

## 现象

2026-12-05 发布 v2026.12.05-3（schema 42→43），`deploy.sh upgrade` 首跑在 postflight 被 `account-single-protocol` 拦下：生产 1005 个账户（gpt 1001、deepseek 3、xai 1）`protocol_face=responses`、连接声明 4 个 mode（chat 对 + responses 对），凭据影子 `supported_endpoint_modes` 却是 Chat 对 `[chat_json, chat_sse]`；旧判据要求「影子 == 测试协议面能力集」。发布时把 1005 个影子修复为测试协议面能力集（未改 endpoint mode）后续跑通过（实录见 [待办与阻塞事项](../待办与阻塞事项.md) T299）。同批复核确认：即便数据修复后，判据本身仍窄于运行时合法写法，且 Apply 仍会收窄。

## 根因

1. **步骤实现未随契约演化**：revision 41 步骤（2026-12-01）在单协议语义下实现——Apply 把连接 mode 重写为测试协议面能力集、Verify 要求影子恒等于测试协议面能力集。2026-12-02 多协议支持上线（[供应商与上游协议面重构设计](../functions/供应商与上游协议面重构设计.md) §2.3）后账户可声明同族多协议，运行时写链产生两种合法影子形态，步骤实现没有同步。Verify 在每次升级 postflight 对全库复核，判据必须是运行时写链合法写法的上界，而不是某一种写法。
2. **运行时两种写法**（gateway 写链实测 + 源码核对，由契约测试钉住）：
   - 连接整替换链（`accounts/patch.go` 条件 `protocolEditRequested || genericBaseURLOnly`；创建、克隆、导入同链）：影子 = 测试协议所属连接的 mode 集，同族多协议即并集；
   - 不带连接整替换的凭据 / Base URL 变更 PATCH 与批量编辑凭据配置：影子 = `accountscore.CredentialShadowModes` = 测试协议面能力集。
3. **实例行语义**：授权实例的 `protocol_face` 与检查形态在开通时从来源拷贝、之后不随来源回写（`authz/instance_provision.go`，设计 §2.3「读取」）；旧 Verify 却要求实例测试协议 ∈ 来源当前支持协议集合。
4. **生产 1005 账户的形态来源（推断，未留档）**：全部创建于 2026-11-30 前，约 906 个自 11 月及更早未被任何写链更新（`updated_at` / `config_revision` 未变）；现行 gateway / maintenance 写链都无法产生「`face=responses` + 4 mode + Chat 对影子」，推断为 2026-12-01 revision 41 收窄后一次未留档的手工数据恢复（未同步加密影子）。

## 修复（2026-12-05，代码在工作区未提交）

`backend-go/projects/maintenance/internal/accountsingleprotocol/single_protocol.go`：

- **Verify 改为区间判据**（集合语义）：`ProtocolFaceModes(preset, 测试协议) ⊆ 影子 ⊆ 账户已声明 mode`；非实例行测试协议 ∈ 连接 mode 派生的支持协议集合；连接 mode 全部属于 preset 词表（词表外残留阻断）；检查形态 ∈ 测试协议面能力集。授权实例行不要求测试协议仍属于来源当前支持集合；来源已无连接声明该面时跳过其检查形态与影子判据。
- **Apply 不再收窄**：只删除 preset 词表外 mode、补齐测试协议面能力集（只增不删）、把越界影子改写为测试协议面能力集、检查形态回落到测试协议 SSE 形态。新终态集合是旧实现的超集：旧 Apply 的收敛结果全部落在现行终态内，已执行库无需重跑。
- **步骤 Title 与 ImplVersion 均不变**：Title 是账本 checksum 载体，改动会使下次升级被 `verifyLedgerChecksums` 判 blocked；ImplVersion 保持 1 见[升级兼容与迁移账本设计](../functions/升级兼容与迁移账本设计.md) §7.4 的就地修正说明（提升会联动 `(revision, step_id, implVersion)` golden 与 `SchemaRevision` 空号递增，并使 expand 相 blocked，属发布节奏决策）。同批修复了账本守卫对「已执行破坏性步骤提升 ImplVersion 重求值」的拒绝缺陷（`MarkAdopted` / `MarkRunning` 冲突守卫不再比较被状态机清除的 `destructive` 列），真实 PG 用例 `TestRunReevaluatesAppliedDestructiveStepOnImplBump` 覆盖 adopt / 重跑 Apply / 篡改仍 blocked。

配套：

- gateway 新增契约测试 `TestCredentialShadowWriteContract`（`internal/accounts/credential_shadow_contract_test.go`）：逐步钉住各写路径的影子形态，并在每一步之后复核 maintenance 的区间判据；运行时写链若新增影子写法而 maintenance 未同步，测试失败。
- gateway 三处注释（`accountscore/capabilityallowed.go` 的 `CredentialShadowModes`、`patch.go`、`accountstransfer/batch.go`）原称「影子与连接面同源」，对多协议账户不成立，已改准。
- maintenance 演练测试 `TestUpgradeRehearsalEndToEnd` 的过期断言顺带修正：`0c3d99922d`（12-02 加 rev42）改了总数与文案却漏改 `len(seen) != 27`，该测试自 12-02 起在 HEAD 上恒失败。

## 验证记录

均在 `backend-go/projects/maintenance`（M）或 `backend-go/projects/gateway`（G）目录执行，2026-12-05。

| 验证类型 | 验证内容 | 命令 | 预期结果 | 实际结果 | 状态 |
| --- | --- | --- | --- | --- | --- |
| 判据矩阵 | 两种影子写法、通用中转同族多协议与跨协议族、实例测试协议异于来源均通过；影子缺测试协议面 mode、影子越界、测试协议无声明、词表外 mode、实例检查形态越界分别阻断并由 Apply 只做对应修复；来源收窄协议后实例不阻断；二次 Apply 零写入 | M：`JUHE_AI_TEST_EXTERNAL=1 go test ./cmd/juhe-ai-maintenance/ -run 'TestRev41MultiProtocolVerifyAndApply' -count=1` | PASS | PASS | 已执行 |
| 存量回填回归 | NULL 面回填、实例继承、词表外删除 1 / 补齐 1、影子改写 1、检查形态回落 3、约束重建与 SET NOT NULL、二次 Apply 零写入；多协议面账户的 4 mode 保留 | M：`JUHE_AI_TEST_EXTERNAL=1 go test ./cmd/juhe-ai-maintenance/ -run 'TestRev41AccountSingleProtocol' -count=1` | PASS | PASS | 已执行 |
| 注册表冻结 | `(revision, step_id, implVersion)` golden 不变；rev41 Title 原文不得改写 | M：`go test ./cmd/juhe-ai-maintenance/ -run 'TestUpgradeSteps' -count=1` | PASS | PASS | 已执行 |
| 端到端演练 | 真实三二进制：fresh 库 → `upgrade` → 服务健康（含 rev41 新 Apply/Verify） | M：`JUHE_AI_TEST_EXTERNAL=1 go test ./cmd/juhe-ai-maintenance/ -run 'TestUpgradeRehearsalEndToEnd' -count=1` | PASS | 修正过期断言前 FAIL（`len(seen) != 27`，既有缺陷）；修正后 PASS | 已执行 |
| 管线 / 夹具 / rev40 | 全新库管线、HEAD 自夹具矩阵、rev40 协议面列 | M：`JUHE_AI_TEST_EXTERNAL=1 go test ./cmd/juhe-ai-maintenance/ -run 'TestUpgradeFreshDatabasePipeline\|TestUpgradeMatrix\|TestRev40AccountProtocolFaceColumn' -count=1` | PASS | 三项 PASS；`TestUpgradeMatrixFromArchivedTags` 未设 `JUHE_AI_UPGRADE_MATRIX_TAGS` 按设计 SKIP | 已执行 |
| 写链契约 | 创建、协议编辑、仅改优先级、换 Key、批量编辑凭据配置、显式与缺省克隆、通用中转同族 / 跨协议族、通用账户改测试协议与 Base URL 的影子形态，逐步复核区间判据 | G：`JUHE_AI_TEST_EXTERNAL=1 go test ./internal/accounts/ -run 'TestCredentialShadowWriteContract' -count=1` | PASS | PASS（「通用中转仅改 Base URL」按源码走连接整替换链，影子为并集，断言已按实测修正） | 已执行 |
| gateway 既有回归 | 协议面 / 通用中转 / 影子相关用例 | G：`JUHE_AI_TEST_EXTERNAL=1 go test ./internal/accounts/ ./internal/accounts/accountscore/ -run 'TestCredentialShadow\|TestProtocolFace\|TestGeneric\|TestResolveCreateConnection\|CredentialShadow\|Shadow' -count=1` | 全绿 | 全绿 | 已执行 |
| 静态检查 | gofmt / vet | M：`gofmt -l` 与 `go vet`（`internal/accountsingleprotocol`、`cmd/juhe-ai-maintenance`、`internal/schema`）；G：同（`internal/accounts`、`accountscore`、`accountstransfer`） | 改动文件无输出 | 本次改动文件无输出、vet 通过（gateway 包内若干既有文件本就未 gofmt，不属本次改动） | 已执行 |
| 生产验证 | 下次发布 `upgrade` postflight 以区间判据复核全库 | 发布后查 `--report-out` 的 postflight 结果与 `schema_migrations` rev41 行 | 28/28 ok、rev41 行仍为 applied / impl_version 1 | 未执行：修正未发布，生产现役 v2026.12.05-3 的 maintenance 镜像内仍是修正前判据 | 待发布 |

修正前红灯未单独实跑：生产首跑 postflight 被拦即真实红灯；按旧判据「影子 == 测试协议面能力集」，矩阵用例基线的并集影子账户必然被拦属源码推演。

## 遗留与关联

- 关联 #T299（同次发布实录与回滚口径）；账本守卫缺陷（已执行破坏性步骤提升 ImplVersion 后重求值被拒）已同批修复，证据见[升级兼容与迁移账本设计](../functions/升级兼容与迁移账本设计.md) §7.4「守卫修正」与 `TestRunReevaluatesAppliedDestructiveStepOnImplBump`。
- **下次发布的 maintenance 镜像必须携带本修正**：现役镜像的判据仍要求影子 == 测试协议面能力集；若发布前有账户被编辑为同族多协议（影子为并集），缺本修正的镜像会在 `upgrade` postflight 再次被拦。
- 生产 1005 个账户影子形态的成因是推断，未找到留档记录；如需追查另行立项。
