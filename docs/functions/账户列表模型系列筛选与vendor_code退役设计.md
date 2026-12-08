# 账户列表模型系列筛选与 vendor_code 退役设计

> **本文定义**：AI 账户列表「模型系列」筛选（支持模型前缀匹配）的新契约，以及 `accounts.vendor_code` 列彻底退役的 schema、消费方处置与验收标准。替代《核心功能设计》账户列表一节中「2026-12-02 走查裁决：列表筛选恢复供应商下拉」的既有口径。

> **裁决记录**：2026-12-08 用户裁决——①账户维度供应商彻底下掉，包括筛选，底层 `accounts.vendor_code` 列删除（schema 迁移 + 全部消费方改造）；②筛选走支持模型前缀匹配：自由输入 + 内置厂商前缀下拉，前缀已定死不再细分（如 `deepseek-v4.1-flash` 前缀就是 `deepseek`），只要账户支持模型里有匹配的模型名就命中。

## 1. 背景

- 2026-12-02 账户去供应商化后，新建账户一律 `vendor_code = 'generic'`（通用中转），而列表「供应商」筛选按 `accounts.vendor_code` 等值匹配——通用中转账户支持 deepseek 系模型时，在「deepseek」筛选下不可见，筛选语义与账户实际模型能力脱节。
- 结构事实：`accounts` 表同时有 `vendor_code`（NOT NULL，FK→vendors）与 `connection_driver_code text NOT NULL`，CHECK `accounts_vendor_driver_consistency_check` 强制两者恒等（2026-12-08 终审 O2 勘误：HEAD DDL 的 CHECK 含 `vendor_code IS NOT NULL`，列非空，「可空」为笔误）。删除 `vendor_code` 后，一切"连接厂商身份"消费方换轨到 `connection_driver_code` 即零行为变化；供应商继续作为模型广场 / 模型目录 / 计价的模型域概念存在。

## 2. 目标与非目标

**目标**：
1. 账户列表（桌面 / 移动端 / 导出 / options 面 / 公开面）筛选改为「模型系列」前缀匹配，generic 账户按其支持模型命中厂商系列。
2. `accounts.vendor_code` 列、其 CHECK 约束与 FK 随 revision 45 删除；账户域（DTO、筛选、排序、计数端点）不再暴露供应商维度。
3. 全部 vendor_code 消费方按处置表改造，连接身份类行为零变化。

**非目标**：
- `vendors` 表与 seed、`models.vendor_code`、registry preset/driver、计价推断、模型广场厂商分类不变。
- 网关派发链模型解析（`gatewayrouting/modelfilter.go` §6.4）不变。
- 账户测试候选模型匹配、健康入队白名单、克隆、编辑回显的**语义**不变（仅数据源列换轨）。
- 使用记录 `record.providerCode`（usage 域快照）不在本批。

## 3. 模型系列筛选契约

### 3.1 参数

- **参数名 `modelPrefix`**，统一用于：`GET /accounts`、`GET /my-accounts`、`GET /accounts/options`、`GET /my-accounts/options`、导出 `POST /accounts/export` 与 `POST /my-accounts/export` 的 body filters、公开面 `GET /__aipublic__/account/list`。
- 空 / `all` = 不过滤；长度界 **3..60**（非空且非 `all` 值按字符数计，越界 400）。**下界 3（2026-12-08 用户裁决）**：十家厂商 code 与 `vendorinfer` 展开前缀最短均为 3 字（`gpt`/`xai`/`glm`/`kimi-`…），更短前缀只产生超宽匹配噪声，无真实筛选语义；管理面列表 / options / 导出与公开面四面同口径。**三面参数错误口径（2026-12-08 终审 S3 精确化）**：管理面列表 / options 显式空值与旧键 `providerCode` 均按「未知/空可选查询键」既有语义**静默忽略**（不过滤，不报 400）；导出 body filters 走严格键集 + 统一 400；公开面严格键集校验下旧键报 400、显式空值按 min 3 报 400（契约变更，见 §6 文档同步）。导出 body filters 的 `providerCode` 键同步换为 `modelPrefix`（`AccountExportFilters` 同步换字段，导出与列表同口径）。

### 3.2 值语义（后端唯一真源）

- 值 ∈ 十家厂商 code（`gpt` / `xai` / `anthropic` / `gemini` / `deepseek` / `glm` / `minimax` / `volcengine` / `qwen` / `moonshot`）→ 展开为该厂商在 `vendorinfer` 静态前缀表的全部前缀（任一命中即匹配；如 `volcengine` → `doubao` / `seedance` / `seedream` / `volc`，`moonshot` → `kimi-` / `moonshot-`）。`generic` 无前缀，下拉不提供。
- 其他值按**字面前缀**匹配（如输入 `deep` 命中所有 `deep*` 模型）。
- 匹配大小写不敏感（lower 双侧，与 `vendorinfer` resolve、`normalizeProviderToken` 口径一致）。

### 3.3 SQL 谓词

`listFilters` 与 `ListOptionSummaries` 两处同型；公开面经 `accounts.ListPage` 自动同口径：

```sql
EXISTS (
  SELECT 1 FROM juhe_business.account_supported_models m
  WHERE m.account_id = accounts.id
    AND (
      -- exact 支持项：模型名以 P 开头
      SUBSTR(LOWER(m.upstream_model), 1, LENGTH(P)) = LOWER(P)
      -- prefix 支持项：模式体 B（去尾 *），仅当 P 是 B 的前缀才算命中；
      -- B 是 P 的真前缀不算（账户只承诺支持 B 系，不承诺 P 系）
      OR (m.match_mode = 'prefix'
          AND SUBSTR(LOWER(SUBSTR(m.upstream_model, 1, LENGTH(m.upstream_model) - 1)), 1, LENGTH(P)) = LOWER(P))
    )
)
```

- 刻意不用 LIKE（`%`/`_` 不得获得通配语义），沿派发候选窗口 `chain_accounts.go` 的 SUBSTR/LENGTH 惯例；P 以绑定参数下推，长度在 Go 侧计算。
- 无支持模型的账户不命中任何前缀筛选（与派发 `invalidModelConstraint` 语义呼应）。
- 索引维持现状（`idx_account_supported_models_upstream_account`），不新增。

### 3.4 前端控件与状态

- 桌面筛选抽屉与移动端筛选各一个 `a-auto-complete`：自由输入 + 下拉建议；建议项复用既有懒加载 `providers/list`，**value 与 label 均为小写厂商 code**（2026-12-08 用户裁决：建议项显示小写前缀本身，不显示中文名——筛选语义就是模型名前缀，code 即前缀；停用厂商显示 `code（停用）`）。**`providers/list` 自 rev42 起含 generic（vendors 正式行），建议项由前端 `modelPrefixOptions` 显式过滤 generic**（generic 无前缀语义，选中只会得到空结果集——2026-12-08 终审 S1 按文档回正代码）；placeholder「模型前缀，至少 3 字，如 deepseek」。自由输入逐键触发 `update:value`，`useAccountFilterInteractions.handleModelPrefixFilterChange` 以 **300ms 防抖**合并请求窗口（值即时落 `filters.modelPrefix`，角标计数即时反映；仅列表请求延迟，2026-12-08 独立复审裁决项落地——旧 `providerCode` 下拉是选中才触发，自由输入不防抖会放大请求量）。**长度下界 3 的前端配合（2026-12-08 用户裁决）**：1-2 字的输入中间态只更新本地值、不触发列表请求（取消 pending 防抖）——自由输入逐键会经过 1-2 字，放行会让列表在 400 报错间闪烁并放大无意义请求量；输入到 ≥3 字或清空才发起请求。
- `AccountFilters.providerCode` → `modelPrefix: string`（空串 = 不过滤）；`usePageStateCache` version 8 → 9 已落地，旧快照失效。
- `ProviderSelect` 组件在账户域失去全部消费面（response-inspection 两处为同名局部函数，非该组件）→ 组件退役删除，《通用组件规范》§3.6 同步退役标注。
- 筛选角标计数、重置、身份切换、导出筛选（`AccountExportFilters`）同步换字段。

## 4. vendor_code 退役

### 4.1 消费方处置表

| 消费方 | 处置 |
| --- | --- |
| 列表/options 筛选（`accounts/list.go` listFilters、ListOptionSummaries） | 替换为 §3.3 前缀谓词 |
| 排序键 `providerCode`（list.go sortKeys + `accountscore/listoptions.go` 白名单） | 删除 |
| 行投影 `ListItem.ProviderCode`、`OptionSummary.ProviderCode`、edit-basic、chat_lookup、aipublic mock | 删除供应商字段；新增投影 **`driverCode`**（json 键 `driverCode`，值 = `accounts.connection_driver_code`，连接身份语义）供功能内部派生 |
| edit-basic generic 特判（`list.go` editBaseURL） | 改判 `driverCode == "generic"`，行为不变 |
| provider-counts 端点（`accounts/provider_counts.go` CountByProvider） | 端点整体删除（前端已不调用，供应商维度计数面） |
| 账户测试候选模型匹配（`accountstest/options_service.go`） | 账户侧来源 `vendor_code` → `connection_driver_code`，语义零变化 |
| 余额摘要 digest（`accountsbalance/balance.go`） | digest 输入 provider_code → connection_driver_code：DB CHECK 一直强制 `vendor_code` 恒等且非空（`connection_driver_code = vendor_code`），换列后 digest 输入值逐字节不变、digest 输出不变——**零失效、无需重查**（2026-12-08 实测修正，取代早期「digest 一次性失效 → 各账户余额重查一次」的保守表述） |
| 健康入队白名单（jobs `accountops/healthfanout.go`） | `vendor_code IN (九厂商)` → `connection_driver_code IN (同集)`，零变化 |
| 导入推断与文件协议（`accountstransfer/import_source.go` 等） | **导入/导出文件协议 v4 字段保留不变**（2026-12-08 最终裁决，取代原「移除/兼容读取」表述）：export 的 provider 字段水合源 `vendor_code` → `connection_driver_code`（值恒等），import 继续读取该字段（仅兼容展示，域/厂商判定走模型推断）；推断逻辑保留（选 preset 仍需厂商），不再写 accounts.vendor_code |
| 克隆（`accounts/clone.go`）、删除 tombstone（`accounts/delete.go`） | 换轨 connection_driver_code |
| 克隆上下文读通道（`clone.go` CloneContext） | json 键 `providerCode` → **`driverCode`**（前端 `AccountCloneContext.driverCode` 同名消费；SQL 水合源已换 `connection_driver_code`） |
| 批量编辑上下文读通道（`accountstransfer/batch.go` BatchEditContextItem） | json 键 `providerCode` → **`driverCode`**（前端 `AccountBatchEditContextItem.driverCode` 同名消费） |
| 测试任务/结果读通道（`accountstest/store.go` RunView 等） | json 键 `providerCode` **保留**（测试任务域快照，前后端一致、值已是连接驱动；终审 O5 明示） |
| aipublic | 入参 providerCode → modelPrefix（严格键集校验同步）；`PublicAccountSummary.ProviderCode` → `DriverCode`；`providerProtocolProfileId` 恢复厂商无关 400（未注册档案 `contracts.PresetForProfileID` 校验，文案不带厂商），单独提交档案 ID / 单独提交 `targetGroupName` 由 400 变 200 为 providerCode 退役后的必要放宽（契约矩阵 §580） |
| 写链身份校验（`accounts/write.go` realVendorCodes、`accountscore/writeinput.go`） | 值域不变（= driver 词表），语义命名改为「连接驱动身份」 |
| mediajobsadmin、modelcheckowner、circuitstore、worker_health_usage、hourly_strip 等投影 | 换轨 connection_driver_code 或删字段（逐个核对其消费方） |
| gateway runtime cache / chain_accounts 装载 | 换轨或删字段；派发行为不得改变 |

### 4.2 schema 与契约版本

- **revision 45**（步骤 ID `accounts-vendor-code-drop`，`upgradepipeline.Step`，ImplVersion=1）：`Destructive: true` + `RequiredBeforeStartup: true`——新写链不再写 `vendor_code`，若新二进制先于步骤启动，INSERT 将被 CHECK（`vendor_code IS NOT NULL`）拒绝；旧二进制在删列后因 contracts `business-postgres-gateway-v32` 清单 fail-fast。**两向都强制先 upgrade 后换二进制**，必须 `--phase=all` 停写窗口执行并先完成可恢复备份（升级顺序不变：先 ensure/upgrade 后起新版）。**rev45 定向备份覆盖（2026-12-08 扩展处置终审 K1）**：rev45 的 DROP 位于升级步骤内、不在 ensure DDL 清单中；2026-12-08 起 `upgradepipeline.Step.DestructiveTargets` 声明式登记步骤型 DROP 目标，`print-destructive-targets` 合并披露（ensure 清单 + 步骤声明），rev44 生产库上输出 `juhe_business accounts vendor_code` → deploy.sh 自动对 `accounts` 表做定向整表备份（列数据随表转储，`pg_restore -l` 核验）；`--dsn` 对列级目标改按 `information_schema.columns` 判列存在性（已删列库零目标，不再白备份整表）。发布窗仍可选 `JUHE_AI_DEPLOY_FULL_BACKUP=1` 全量加固。
  - Satisfied = `accounts.vendor_code` 列不存在（fresh 空库表缺席按未满足处理）；Apply 单事务 = `DROP CONSTRAINT accounts_vendor_driver_consistency_check` → `ALTER TABLE accounts DROP COLUMN vendor_code`（FK 随列删）→ 以 fresh 单源重装 **`account-list-projection-pg-dirty-triggers` 语句组**（DROP 列后旧函数体 ROW() 变更检测引用 `vendor_code` 会让下一次账户 UPDATE 报 42703，revision 39 同款；形状自适应语句按删列后形状安装 revision 45 臂文本）；全部语句 IF EXISTS / CREATE OR REPLACE 幂等，重跑零变化。Verify（postflight）为三向复核：`vendor_code` 列不存在 + 一致性 CHECK 不存在 + dirty 触发器函数源码不含 `vendor_code`（`verifyAccountsVendorCodeDrop`），比 Satisfied 的单列判据更严。
  - fresh DDL（`pg_schema_business_tables.go` accounts 建表）同步删列、删 CHECK、删 FK，dirty 触发器语句组按删列后形状同步——fresh 库直接得到终态形状（沿 revision 41 fresh/upgrade 双轨先例）。
- **contracts**：`business_schema.go` accounts 列清单与 FK spec 移除 vendor_code；`BusinessSchemaVersion` `business-postgres-gateway-v31` → **`business-postgres-gateway-v32`**（新注释说明删列版本）；`SchemaRevision` 44 → **45**、`MinRequiredRevision` 随动 = 45；gateway 启动列校验随清单自动收敛。
- **vendorinfer**：新增导出 `VendorPrefixes(vendor string) []string`（静态前缀表按厂商展开、稳定序）；现有 API 不动。

## 5. 明确保留

`vendors` 表、models 目录、registry、计价、广场聚合是模型/目录域的厂商概念，保留不动。账户的连接身份 `connection_driver_code` 是协议族结构事实（驱动与 preset 决定连接形态），保留；「供应商」作为账户属性、筛选维度、展示维度、排序键、计数端点全部退场。

## 6. 验收标准与文档同步

1. `rg -n "vendor_code" backend-go --glob "*.go" --glob "!*_test.go"` 残留仅限 vendors/models 域、registry 注释与 schema 历史注释——accounts 域零残留。
2. 定向测试：generic 账户配 `deepseek-v4.1-flash` 经 `modelPrefix=deepseek` 命中；自由前缀 `deep` 命中；`volcengine` 展开命中 `doubao-*`；prefix 支持项臂判定正确；无支持模型不命中；导出 / options / 公开面同口径。
3. 换轨等价性：accountstest 候选、healthfanout 白名单、clone、edit-baseURL generic 特判定向用例证明零行为变化。
4. revision 45 在 `JUHE_AI_TEST_EXTERNAL=1` PG 集成门通过（upgrade + fresh 双轨）。
5. 前端 `vue-tsc` 通过；改写后的回归脚本通过；dev 走查（§3 契约逐条 + 测试弹窗候选不回归）。
6. 文档同步：`docs/functions/核心功能设计.md`（账户列表筛选段）、`docs/architecture/frontend/样式规范.md`（:189/:244）、`docs/architecture/frontend/通用组件规范.md`（§3.6/§10.4）、`docs/functions/接口契约与权限矩阵.md`（provider-counts 行、账户列表参数行、公开面 DTO）、`frontend/public/help/docs/admin/admin-02-accounts.md`、`docker/single-server/README.md` 与 `docs/deploy/部署指南.md`（revision 45 + contracts v32，部署变更文档同步条款）。


## 7. 实施记录（2026-12-08）

- 实施按计划 `计划-20261208T025611Z` 六批并行完成；dev 库（`juhe_ai_sub2api_dev`）已按正规门收敛到 revision 45（29 步台账、postflight 全绿），升级前置：accounts 全表 22 行定向 CSV 备份（`.local/project-resources/dev/database/backups/`，`.local` 不入库）。生产 DROP 未执行，须发布窗授权。
- 独立复审（glm_5.4_high）blocker 处置：B1 克隆/批量上下文读通道 json 键 `providerCode` → `driverCode`（§4.1 已补行，测试断言与"无退役键"检查同步补强）；B2 公开面 `providerProtocolProfileId` 恢复厂商无关 400（§4.1 aipublic 行已补，两处放宽写入矩阵 §580）；B4 `modelPrefix` 长度界 1..60 补齐管理面列表 / options / 导出三处（与公开面同口径）；B6 Verify 判据措辞改为三向复核。B3（rev8/rev6 升级 runner 补 `upgradeManifestTempPath`）为 HEAD 既有断裂的根治修复（两 CLI 自 2026-12-06 强制 `--manifest-out`，runner 传空串会让 revision 8 步骤在任何存量库升级必失败，阻断本批 revision 45 升级轨），经裁决留在本批，随四个外部 PG 升级用例验证；同根因修复 `upstreambaseurlmigration` 读列换轨。前端自由输入 300ms 防抖为复审裁决项落地（§3.4）。
- 走查证据（dev）：`modelPrefix=deepseek/deep/deepseek-v4.1/DEEPSEEK` 命中、`qwen` 反向为 0、大小写不敏感；UI 抽屉筛选 + 刷新按钮端到端命中；「更多」按钮角标重置后正确隐藏（antd scroll-number 隐藏残留非缺陷）。
- 终审（glm_5.4_max）处置：K1——rev45 的 DROP 不在 `DestructiveTargets()` 定向最小备份枚举内（rev44 生产库零备份放行），四处部署文档与 T330 已补事实修正，**发布窗备份路径与是否扩展 `print-destructive-targets` 为用户裁决项**；S1——`providers/list` 自 rev42 含 generic，前端建议项显式过滤 generic（按文档回正代码 + 回归断言），两处文档错误前提修正；S2——升级账本 §6.4 补 rev45 登记、架构总览两处换轨、供应商协议面设计加退役标注；S3——§3.1 与矩阵三面参数口径精确化；S4——61 字符三面用例补齐；S5——manifest tmpfs 复核口径并入 T331（生产 rev6/rev8 已满足不触发 Apply，风险低）；O2/O3/O5/O6 勘误。终审确认 B1/B2/B4 修复契约闭环完整、无新代码 blocker。
- 复查（2026-12-08 用户要求二次核对边界与功能影响）：①边界——改动目录全部落在设计声明的消费方（账户域、跨域投影换轨、升级/迁移、前端筛选、文档与部署说明），删除仅 `provider_counts` 两文件 + `ProviderSelect.vue`，新增仅设计/计划/测试三文件，`models`/`vendors` 域未动（`proberepo`、`ipstats`、`authz/instance_provision`、`statreads/accountusage` 等抽查均为删列必要换轨，值恒等）；②功能——dev 运行时复测编辑保存（「账户已更新」，说明字段 round-trip 还原）、克隆创建（上下文回显完整 → 「账户已创建」新行出现）、删除克隆（「账户已删除」还原），写链 `providerCode` 入参 → `connection_driver_code` 落库闭环成立；③修正 `proberepo/reader.go` 三处过时注释（原写「投影自 accounts.vendor_code」，SQL 已换轨 connection_driver_code，删列后注释失实），构建与 gofmt 干净。
- 生产发布（2026-12-08 用户授权发布窗，`v2026.12.08-2`，commit `2b5669bd8`）：`deploy.sh upgrade` 因 SSH 瞬断与定向备份阶段瞬时故障两次中断后，以远端续跑脚本完成——rev45 步骤 applied（135ms），台账 29 步，postflight 29 项全 ok，`schema_state` `45|v2026.12.08-2`，五容器 healthy，公网 200，verify-release PASS。备份双保险：手工转储 accounts（796K，1394 行恒等性 0 差异）+ 停写窗定向备份（797K，新版 `print-destructive-targets` 披露 `juhe_business accounts vendor_code`）。生产验证码开启，UI 级「模型系列」筛选走查由维护者登录自查（dev 已全面走查，代码/架构同源）。过程记录见 `.local/project-resources/prod/runbooks/国内单机Docker部署与运维.md` 发布记录。
