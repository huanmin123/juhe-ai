# D-053 版本与发布规约：semver、生产发布打 tag 与升级文档两版滚动窗口

## 基本信息

- 日期：2026-12-23
- 状态：已实施
- 范围：发布版本命名、git tag / 镜像 tag 纪律、升级与迁移文档的历史保留策略、CHANGELOG 退役
- 关联契约：[升级兼容与迁移账本设计](../functions/升级兼容与迁移账本设计.md) §6.1、§6.4、§13、§16；[部署指南](../deploy/部署指南.md) §9；`docker/single-server/README.md` 与 `docs/deploy/linux/README.md` 升级章节；`docker/single-server/deploy.sh` 构建身份
- 关联计划 / 储备：[PLAN-20261222T100413130Z](../plans/计划-20261222T100413130Z-定时检查两档间隔与连续不达标处罚.md) 第二轮增补
- 取代关系：取代账本 §6.1 v2 的「CalVer 日期 tag + 干净树自动打 tag」与 §16 的「CHANGELOG 固定结构发布契约」；不改变引擎侧 SchemaRevision / 步骤注册表 / 启动门禁 / golden 的任何机制
- 复核条件：版本映射表与实际 tag 脱节、发布披露四要素（停写 / 备份 / 升级 / 回滚）在部署指南缺漏、或两版窗口外又出现历史条目回积

## 背景与证据

- 此前版本号是 CalVer 日期 tag（`vYYYY.MM.DD`，同日追加 `-2/-3`），由 `deploy.sh` 在干净树的生产部署时自动打本地 tag；一个发布批次常产生多个 tag，回溯「上次生产到底发了什么」要靠比对多个日期 tag。
- `CHANGELOG.md` 承担发布披露（Breaking / Upgrade notes / Rollback / Pre-1.0 notes），并按账本 §16 把「历史升级披露迁入 CHANGELOG」；实际效果是部署文档与 CHANGELOG 双份维护，且历史批次条目（revision 13 起）在部署文档里长期累积，维护成本高。
- 引擎侧 `SchemaRevision` 整数（账本行、`schema_state`、启动门禁、golden、升级矩阵）是升级系统的主键空间，全部步骤注册在代码里且 postflight 每次升级重评全部历史步骤——这层不可改名、不可删步骤。

## 备选方案

| 方案 | 优点 | 代价与结论 |
| --- | --- | --- |
| 引擎 revision 改名 semver | 名字统一 | 放弃。要重写账本行 / 门禁 / golden / 矩阵夹具，风险大且无功能收益 |
| 只裁文档、保留 CalVer 自动 tag | 改动小 | 放弃。日期 tag 多且乱，与「对比上个 tag 规划下批」的工作流不匹配 |
| semver 发布版本 + 显式打 tag + 文档两版滚动窗口 + CHANGELOG 退役 | 零引擎改动；发布锚点唯一；文档长期保持两版体量 | 采用 |
| 保留 CHANGELOG 只换标题格式 | 历史连续 | 放弃（用户裁决：没啥用）。披露职责并入部署指南当前版本节 |

## 决定

1. **发布版本走 semver `v<主>.<次>.<补>`**：`v1.0.0` = revision 52（即日期 tag `v2026.12.21-2` 那一批，只作映射、不回填 tag）；`v1.1.0` = revision 53 批；`v1.2.0` = revision 53 功能批（无 schema 变更）。递增规则：含 schema revision 递增或功能批 → 次 +1；纯修复发布 → 补 +1；1.x 内不引入大版本。
2. **tag 纪律**：只在生产发布时打一个 tag，打在发布 commit，只打正式版（不带 `-rc` 等预发布标识）。由发布者在发布时显式给参 `JUHE_AI_RELEASE_VERSION`（deploy.sh 校验 semver 格式，用作构建身份、镜像 tag 并打本地 tag）；干净树**不再自动打日期 tag**；脏树拒绝发布版本注入（`ALLOW_DIRTY_BUILD=1` 豁免并追加 `-dirty`，仅限演练）；无版本参的干净树按 `dev-<sha>` 注入并告警。push tag 属对外动作，须维护者单独授权。历史日期 tag 一律不改动。不变量：一个版本号只对应一个发布 commit，tag 不可变；tag 在发布流程 [1/6]（构建身份）即打、早于预检与升级，发布中止后本地 tag 保留，重跑规则见部署指南 §9.2。
3. **版本 ↔ revision 映射**：引擎整数不变；映射表维护在部署指南 §9.2 顶部与账本 §6.4 顶部，当前为 `v1.1.0 = revision 53`、`v1.2.0 = revision 53`（功能批，无 schema 变更），随发布滚动。
4. **升级文档两版滚动窗口**：部署文档只保留「当前版本怎么升（上一发布 → 当前发布）+ 当前版本验证/回滚」。滚动执行记录：v1.1.0 批删除 revision 50/51/52 的迁移过程（代理池批）与 revision 49 及更早的全部条目；v1.2.0 批删除账本 §6.4 revision 50–52 条目。每个版本上线完成后即删其迁移过程细节，只保留落成后的状态事实（列 / 约束 / 契约现状）。代码里的全量步骤注册表不删——引擎按它求值，文档删的是操作指引不是机制。
5. **CHANGELOG 退役**：删除 `CHANGELOG.md`。原四段职责移交：停写 / 备份 / 升级步骤 / 回滚 → 部署指南当前版本节（**每批发布前必须在部署指南写清这四要素，这是 D-053 后的发布披露纪律**）；Breaking 事实 → 对应设计 / 契约文档；「下批范围」→ `git diff v<上个tag>..HEAD` + `upgrade --dry-run`。删除前已核对发布脚本（deploy.sh / verify-release.sh / assert-release-source.sh / package-release.sh / validate-release-package.mjs）均不读取 CHANGELOG。
6. 升级矩阵夹具 tag 随新规约使用 semver（如 `JUHE_AI_UPGRADE_MATRIX_TAGS=v1.1.0`）。

## 理由与后果

- 理由：引擎 revision 是升级系统主键空间，改名成本高且无功能收益；发布锚点唯一（一个 semver tag 对应一个发布 commit）后，下批规划只需 `git diff v<上个tag>..HEAD` + dry-run；文档收敛到两版体量后不再随批次累积。
- 后果：老批次（revision ≤49）的升级操作指引只存在于 git 历史；发布窗忘给版本参时镜像为 `dev-<sha>`（可发布但不可按版本回滚）；历史日期 tag 与 CHANGELOG 从当批起停用。

## 影响

- 下批发布的规划输入 = 上个 semver tag 到 HEAD 的全部差异 + `upgrade --dry-run` + 部署指南当前版本节；不再有 CHANGELOG 与多日期 tag 可对照。
- 发布窗的操作者必须显式给版本号，忘给时镜像为 `dev-<sha>`（有 WARN，不阻断）；需要按版本回滚时以本地 tag 为锚。
- 部署文档历史条目删除后，老批次（revision ≤49）的升级操作指引只存在于 git 历史；按账本「放弃历史途经兼容」的既有边界，这不是可用性损失。

## 关联

- [D-060 相邻发布升级窗口](D-060-相邻发布升级窗口.md)：两版滚动窗口是「只做相邻两版兼容」在文档层的落实。
- [升级兼容与迁移账本设计](../functions/升级兼容与迁移账本设计.md) §6.1 / §16：本决策重写这两节的版本命名与发布契约。
