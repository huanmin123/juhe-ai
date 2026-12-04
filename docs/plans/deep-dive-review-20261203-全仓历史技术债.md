# 深挖复审台账：全仓历史技术债

- 锚定范围：全仓库（backend-go 三项目 + shared、frontend、docker/scripts、docs）中因长期演进而残留的向后兼容分支、已废弃字段/枚举/配置/路由、无实际作用的代理与包装层、死代码与重复抽象。
- 发起：2026-12-03，用户会话；授权模式：**fix（A 类即修）**——用户明确授予 A 类即修权，范围限零行为影响项（死包、零引用符号、空组件、恒真门禁、文档回正）；B 类逐批过目，C 类只进裁决清单。原 report-only 终报保留为修复前基线。
- 问题记录：`docs/plans/deep-dive-review-20261203-全仓历史技术债-issues.md`（本轮建立后持续追加）。
- 收敛预算：最大 6 轮；单轮攻击角色 ≤8；触顶按中止处理并如实报告覆盖缺口，不声称收敛。
- 需求脉络：
  - 目标：一次性盘清历史债（兼容残留、废弃字段/配置、无效代理/中间层、死代码），形成可执行、可验证、可分批落地的清理清单，降低后续 AI 与开发者的理解成本。
  - 非目标：不删除仍在服务外部集成的公开契约（`/__aipublic__`、`/v1` 协议面）；不处理产品能力本身（多协议、媒体、模型映射）；初始报告阶段不访问生产数据库、不改代码（2026-12-04 用户授权 fix 模式后已修复代码；生产库仅做只读核查，见 T296）。
  - 可见行为：交付分域问题台账 + 证据链 + 分级（建议即删 / 需迁移或契约先行 / 保留）+ 覆盖矩阵与终报。
- 涉及文件：全仓；重点域 = gateway（71 包）、jobs（33 包）、maintenance（20 内部包 + 20+ CLI 命令）、shared/platform（42 包）、frontend/src（699 文件）、docker/single-server、scripts、docs 契约文档。
- 关联契约：
  - `AGENTS.md`：Node 后端清零不得恢复；OAuth 账户 2026-11-30 全量退场；`openai` 兼容/混合供应商/`generic_http` 2026-11-05 退役；账户只支持 API Key；未知厂商一律拒绝。
  - `docs/architecture/功能开发指导.md` §5.1 迁移纪律。
  - `docs/functions/升级兼容与迁移账本设计.md`（一次性命令账本、`maintenance upgrade`）。
  - `docs/functions/供应商与上游协议面重构设计.md` §10/§12（不保留旧字段运行时兼容分支、残留零引用）。
  - `docker/single-server/README.md`（env 契约）、`docs/deploy/部署指南.md`。
  - `docs/functions/接口契约与权限矩阵.md`。
- 项目既有裁决出处：
  - `docs/plans/PLAN-20261029T151306819Z-向后兼容代码大清洗.md`（A-D/E 类盘点基线，W0-W5 执行状态）。
  - `docs/待办与阻塞事项.md`（T80/T81/T83 等清理残留、T264 审计配置漂移、T214 协议面未排期）。
- 代码基线：`f4534132c`（master，工作区 clean，2026-12-03）。
- 工作区边界：基线 `f4534132c` clean；fix 阶段只改本台账认定的 A/B 类与复审确认项并同步必要文档，不主动提交、不推送、不改分支/工作树；批 1-20 随 `36291847c`、批 21 随 `d880226ad` 经用户授权后提交；2026-12-04 审核修复批的 T295 待办措辞已随并发提交 `0c030964f` 进入 HEAD（该提交标题只写 T289），其余复审修复仍未提交。
- 当前阶段 / 当前轮次：R1 八域取证 + 独立验证批完成 → fix 批 1-21 完成并提交；2026-12-04 二次复审确认统计口径与抖动窗口收敛后补正，待用户审阅；剩余项为 C 类裁决/结构债专项与 T298 排期。
- 收敛计数：不适用（R1 后进入 fix，未执行连续无新确认项的收敛轮次）

## 问题条目表（活跃条目）

| ID | 来源 | 假设（一句话） | 关键依据 | 状态 |
| --- | --- | --- | --- | --- |

## 覆盖记录

### R1（维度制·分域）覆盖面

| 域 | 覆盖方式 | 结论 |
| --- | --- | --- |
| gateway 管理面 | `golangci-lint unused` 全量（375 条，非测试 ~120）+ 人工抽查 | 死符号清单见 issues T12；重复字段/门禁见 T17 |
| gateway 主链路 | 零导入包统计 + unused + 人工读包 | 整包死代码 T1/T2；门面桥 T14；jobs/gateway 重复语义待 R2 |
| jobs | unused 全量（140 条，非测试 21）+ 人工抽查 | 死符号见 T16；`runInput` 待确认；任务族未发现整包死代码 |
| maintenance/schema | unused（27 条）+ 退役对象 DDL 扫描 | 无 CREATE 退役表；破坏性 DDL 均为幂等重建/已登记退役；一次性命令口径见 D5 |
| shared/platform | unused（23 条）+ import 计数 + 包对比 | 仅零散死字段/函数；无整包死代码；跨模块重复待 R2 |
| frontend | 零引用 Vue 扫描（仅 1 个）+ 路由/contracts/localStorage 抽查 | T13 空组件；旧目录 DTO 键仍消费 T18；未发现整页死路由 |
| docker/scripts/config | configregistry vs README env 对比 + README 退役章节核对 | README 已系统登记退役 env（正面结论）；`registry 118 / README 121` 差异主要为退役说明，非漂移 |
| docs 契约 | 子代理全文取证（7 文档） | D1-D8：过期待办指针、generic 裁决冲突、SchemaRevision 漂移、CREATE SCHEMA 矛盾、一次性命令口径矛盾、T66 撞号、退役桥被写成现行 |

覆盖缺口（已闭合）：R1 八个分域角色均已返回并登记 issues（A/B/C/D/E/F/G/H）；独立验证批复核 T1/T2/T4/T5/T7 全部 confirmed。R2 消费者契约/交互制与终态复核未执行，故不声称收敛。

## 扩散记录

| 轮次 | 新纳入对象 | 耦合类型 | 理由 |
| --- | --- | --- | --- |

## 修复记录

### 批 1：死包/空组件/文档失同步（2026-12-03）

- 删除 `gateway/internal/openaicompat/openaicompatbridge/`（aliases.go、doc.go、gemini_codeassist_unwrap.go；零导入，24 个未引用符号）。
- 删除 `gateway/internal/recordmaintenance/`（dispatch.go、dispatch_test.go；零导入，生产者面已退役）。
- 删除 `frontend/src/components/RuntimeAvailabilityAlert.vue` 及 `eslint.config.js` 对应白名单。
- 文档回正：`internal/openaicompat/doc.go` 域图；`docs/functions/OpenAI到Anthropic协议桥接设计.md` §11 退役声明；`docs/functions/升级兼容与迁移账本设计.md` SchemaRevision 41→42；`docs/architecture/功能开发指导.md` 与 `docs/functions/README.md` 的 T66 失效指针；`docker/README.md` dev-server 退役说明；`docs/functions/流式提交边界受限重放与异常终局处置设计.md` 桥接消费面退役说明。
- 验证：gateway `go build ./...` 通过；frontend `vue-tsc` 通过（用户环境既有结果）。

### 批 2：NodeWriterStopped 恒真门禁（2026-12-03）

- 删除 8+ 包 `OwnerGate.NodeWriterStopped` 字段与所有生产装配字面量（businessauth、business/settings、session_retention、key_model_runtime、group_dirty_cursor、circuit_runtime、circuit_control_plane、authsys、modelcheckowner、cmd/juhe-ai-gateway），`Ready()` 改为 `Confirmed && SchemaReady`。
- 删除 3 个只断言已退役门禁的 modelcheckowner 测试；61 个测试文件的字段字面量同步清理。
- jobs 侧注释同步：`internal/recordmaintenance/queue.go`、`cmd/juhe-ai-jobs/worker_retention.go` 中「与 gateway 逐字一致 / gateway cleanup POST」改为历史说明（gateway 生产者已退役）。
- 验证：gateway/jobs `go build ./...` 通过；businessauth/settings/session_retention/circuit_runtime/circuit_control_plane/group_dirty_cursor/key_model_runtime/authsys/modelcheckowner 测试通过；cmd 层 Circuit/NodeWriter 相关测试通过。

### 批 3：确认零引用符号（2026-12-03）

- jobs：删 `retryBackoffDelaysMs`/`retryBackoffDelayMs`，注释指向 SQL CASE 唯一口径。
- accountscore：删包内 `profileMatches`/`profileUnpinnedMatches`/`openAIChatEndpointModeSet`（兄弟包同名活符号未动）。
- settings：删 `usageStatsDataTables`/`usageStatsDataExists`/`Store.statsDB`/`SetStatsDatabase` 四符号孤儿链。
- accountstransfer（T6，低危）：删 `leaseMemberProfile` 字段、`supportModelItemsFromBatchStrings`、`anySliceOrNil`（facade 副本；`accounts` 包同名活符号未动）。
- 验证：两项目 `go build ./...` 通过；accountscore/accountstransfer/settings/recordmaintenance 测试通过。

### 批 4：前端死导出与死配置（2026-12-03）

- 删除 `menuIcons.ts` `/system-teams` 死键；`providerProtocol.ts` 的 `isOpenAIProtocolProvider`/`isDeepSeek/Glm/Minimax/Qwen/GeminiProviderCode` 及对应自测；`formatters.formatLocalTime`、`dateRange.isMonthKey`、`useScopedDomainApi.useScopedAccountsApi` 及自测。
- 保留（B 类，非零引用）：`preferredDefaultProvider`（被 `preferredDefaultProviderCode` 内部调用）、`isGatewaySupportedProtocolProfile`（regression 脚本消费）、`clearUsageStatsWindowCache`（regression 隔离工具）。
- 验证：`pnpm typecheck` 通过；受影响 4 个测试文件 158 tests 通过。

### 批 5：部署与脚本残留（2026-12-03）

- 删除：`scripts/assert-migration-version-compatibility.ps1`、`docker/postgres/init/001-extensions.sql`、`resources/images/{admin,aiuser,home,statistics}-page.png`、`gateway/internal/providers/fix_listitem_peak.mjs`。
- 配置：`configregistry` 删已删 env `JUHE_AI_OPENAI_COMPATIBLE_FILES_ROOT`、`JUHE_AI_LOG_DIR` 归属改 gateway；compose jobs 不再注入 `JUHE_AI_LOG_DIR` 并回正 F1 注释；`deploy.sh` 验证标签/分诊文案回正；`docker/README.md`、`deploy/README.md` 同步；根 `package.json` 删悬空 script 与 `main`；`.gitignore` 删 3 条死规则。
- 验证：configregistry 测试通过；`package.json` JSON 解析通过；Docker 隔离回归通过。

### 批 6：注释与文档回正（2026-12-03）

- maintenance：`upgradepipeline` 步骤数 12→28；`mockdata` 删退役 codex context 覆盖点与幽灵 DDL/env 引用；`pg_seed.go` 厂商数 9→10+generic。
- jobs：`worker_config.go` 废弃告警描述与目录族清单；`datadir.go` 目录族；`statsrebuild.go` system metrics 阶段；`worker_settings_crossprocess.go` OAuth 措辞。
- docs：`docs/bug/README.md` BUG-0349 清退状态回正。
- 验证：gateway/jobs/maintenance `go build ./...` 通过。

### 批 7：管理面零散死符号（2026-12-03）

- 删除：`containsStatusChanged` 及自证测试、`multiKeyBalanceQueryMessage`、`authz` 孤儿字段 `reconcileMu`/`reconcileCursor`。
- 简化：`NormalizeRouteStrategyMode` 冗余 switch；`historypreppolicy.go` 删已退役 OAuth 取值表。
- 验证：gateway `go build ./...` 通过。

### 批 8：openaicompatstorage 零装配死包（2026-12-03）

- 删除 `gateway/internal/openaicompat/openaicompatstorage/`（31 个跟踪文件）。R1-B B7 与 R1-E E5 独立确认：包外零 Go import，`Deps.Mount` 无调用方，2026-11-09 已裁决 `/v1/files`、`/v1/containers`、`/v1/vector_stores` 本地运行时不再装配；设计文档已标注退役。
- 同步 `internal/openaicompat/doc.go` 为历史记录。
- 验证：gateway `go build ./...` 通过。

### 批 9：shared/accounts 零散死符号（2026-12-03）

- 删除 `jsonenc.WriteJSON` 与自测；`rediscfg` 的 `DomainCache`/`DomainRouting`/`DomainSpeedFirst` 及测试名单；`accounts.vendorDefaultBaseURL` 与自测；`gatewaydispatch.ModelSkipReasonUnsupportedMapping` 死枚举。
- 验证：gateway build + accounts/gatewaydispatch 测试通过；platform build + jsonenc/rediscfg/configregistry 测试通过。

### 批 10：文档计数/状态回正 + jobs shim（2026-12-03）

- 文档：架构总览 jobregistry 46 条分类计数（2 处）、registry 23 preset/45 组合、functions/README 72 单 mode、供应商设计补 moonshot、升级账本 revision 40 加法步骤、破坏性语句计数动态 2（正文+示例）、一次性命令清单注记、plans/README 多节点/SQLite/账户亲和/Codex OAuth 四条状态、架构总览连接器批 P6 状态。
- 代码：删除 `jobs/internal/schedulejitter` 一行转发 shim，6 个消费方直连 `shared/platform/schedulejitter`；修正 proxylatency glm 默认档案测试漂移（coding→general）。
- 验证：jobs `go build` + accounthealth/proxylatency/cmd 测试通过；文档改动为纯文本。

### 批 11：管理面零散死符号（2026-12-03）

- aipublic 删除 6 个死包装（`assertProviderCodeEnabled`/`emptyGroupTarget`/`ensureCtx`/`jsonMarshal`/`ptrToNullString`/`nullStringText`）及自测。
- 删除 apikeys `gptVendorCode`、routestrategies `hasConfiguredValue`、schedulingpreferences `nullPtrString`、groups `ownedGroupHasAccounts`/`nullableSchedulingJSON` 及自测。
- accounts 清理已删端点 `oauth-reauthorization-context` 的注释与 3 处空转测试。
- 验证：gateway build + aipublic/accounts/apikeys/routestrategies/schedulingpreferences/groups 测试通过。

### 批 12：jobs 非测试 unused 清零（2026-12-03）

- 按 `golangci-lint unused`（非测试文件）逐项复核并删除 19 个死符号：cmd 层 `setLeaderGate`/`proxyMemberProfileID`；accounthealth `runInput`；accountops `outerEntityName`；circuitstore `seedBindingSystemAccountID`/`usageWeekKey`/`usageMonthKey`；cleanuprepo `nowISO`/`mapString`/`mapNumber`/`statsaggRowFromMap`；jobleader `releaseMu`；proxylatency `executionAdmission`；retention 两个批处理方法；retention `statsWriter`；statsagg `quotaHourlyWindowRebuildBatchSize`/`scopeBinding`/`businessDB`。
- 验证：jobs build + accounthealth/accountops/circuitstore/cleanuprepo/jobleader/proxylatency/retention/statsagg/cmd 测试通过；重扫非测试 unused 清零。

### 批 13：gateway 非测试 unused 清零（2026-12-03）

- 按 `golangci-lint unused`（非测试文件）删除 70 个死符号，覆盖 cmd 层 10 项、accounts/accountstest 11 项、authz 11 项、gatewaydispatch 6 项及 gatewayaccounteffects/gatewaybody/gatewaycodex/gatewayopenai/gatewaypreauth/gatewayproxyhealth/gatewayquota/gatewayresponse/gatewayrouting/gatewayruntimecache/gatewaysession/gatewayusage/modelcheckprobe/playground/providers/proxypools 的零散项（含 OAuth codex 死链中的 `openAIResponsesCompactPattern` 单项）。
- 修正 `gatewayproxyhealth` 两个 OAuth 常量桶测试漂移：OAuth 账户退场后按真实 BaseURL 入桶，测试期望改为现行实现。
- 验证：gateway build 通过；cmd/accounts/authz/gatewaydispatch/…/proxypools 定向测试通过；重扫非测试 unused 清零。

### 批 14：maintenance/platform 非测试 unused 清零（2026-12-03）

- maintenance 删除 18 个死符号（accountsingleprotocol 字段、groupspolicymigration helper、mockdata 退役 codex 资产函数簇/字段/helper、schema 两个常量），清理随之失效的 6 个导入。
- platform 删除 7 个死符号（accountquality 两处死字段、mockupstream 两个死字段、billing `toolsByProtocol`、exactkeyprobe 仅含死常量的 `config.go`），并删除该文件。
- 前端 H14 注释回正：`videoSubmissionSnapshot` 只做 JSON 深拷贝，不写 IndexedDB。
- 验证：maintenance/platform build + 定向测试通过；两模块与 contracts 重扫非测试 unused 清零。

### 批 15：OAuth Codex 归一/适配死链与 header policy（2026-12-04）

- 删除 `gatewaydispatch/gatewayoauthcodex/oauthnormalizer.go`（566 行）、`oauthadapter.go`（202 行）、`errors.go`（78 行）、`version_override_outbound_test.go`。
- 新增 `historysanitizer.go` 承载保留的 `SanitizeCodexHistory` hook 类型；`types.go` 承载 GPT 覆盖类型与克隆 helper；`gatewayoauthcodex_bridge.go` 只保留活面（history sanitizer hook、builtin tools、GPT overrides、测试可见 wrapper）。
- 删除 `gatewayupstream/headerpolicy.go` 整文件与 bridge 的 `IncomingHeaders`/`OfficialOAuthClientHeaderProfile`/`CopyOfficialOAuthClientRequestHeaders`/`HeadersToObject`/scoped-header 判定白名单；`gatewaypreauth/errorresponse.go` 删除 Codex 适配器错误分支，只保留 `GatewayRequestValidationError`。
- 注释/测试同步：`chain_driver.go`、`chain_security_policy.go`、`codex_test.go`、`adaptercontract_test.go`、`overrides_hook_test.go`、`oauthnormalizer_overrides*_test.go`、`w14h_preauth_*`。
- 验证：gateway `go build`；`internal/gatewaydispatch/...`、`internal/gatewaypreauth`、`cmd/juhe-ai-gateway` 测试通过；全仓 `go test -run '^$' ./...` 编译通过；`golangci-lint unused` 非测试为 0。

### 批 16：compat 派发链退役（B6，2026-12-04）

- 删除 `chain_openaicompat.go`（compat mux/dispatcher、scope resolver、bearer 提取、`chainCompatFamilies`、404 writer）与 `chain_openaicompat_fallback_test.go`、`dd2_c1_compat401_fix_test.go`、`dd5_c4_compat401_ctx_test.go`、`dd6_s5_compat_async_count_test.go`；`chain_v1.go`/`compose.go` 移除恒 nil compat 装配与 401 预熔断计数；`dd3_compat_scope_infra_fix_test.go` 同步。
- 注释回正：`compose.go`、`gatewaychain.go`、`w1_routing_arms_test.go`、`w2_assembly_tail_test.go`（openai-compatible files/containers/vector_stores 自 2026-11-09 起不装配）。
- 验证：gateway build + cmd 测试通过。

### 批 17：退役列投影收口（B12，2026-12-04）

- `chain_accounts.go` 删除 `ProviderProtocolProfileID`/`ClientCompatibility`（含 `resource_*` 两列）候选窗口投影；`chain_accounts_secret.go` 删除死回退与恒同值分支，协议档案只从 `ConnectionPresetCode` 经 `contracts.PresetProfileID` 派生，账户侧兼容性固定 `openai_standard`。
- 测试同步：`chain_accounts_secret_audio_modes_test.go`、`w1_compose_pure_test.go`、`w1_policy_test.go`、`w2_account_funcs_test.go`。
- 验证：gateway build + cmd 测试通过（含 B12 相关用例）。

### 批 18：RFC3339 单源收敛（E1-E3，2026-12-04）

- 删除 `usagewriter/rfc3339.go` 三个一行转发壳与 `daysInMonth`，`records.go`/`rows.go`/`shards.go` 直连 `timefmt`；`statsagg`/`gatewayanthropic`/`openaicompatcore` 的 `ParseRFC3339Instant` 改为一行委托 `timefmt.ParseRFC3339Instant`。
- 验证：`usagewriter`、`statsagg`、`gatewayanthropic`、`openaicompatcore` 测试通过；四模块测试编译通过。

### 批 19：授权死校验/启动器白名单/注册表不变量（2026-12-04）

- A15：确认 `validateAuthorizationExpiresAtForWrite` 无生产调用（创建走 `validateAuthorizationCreateExpiresAt`，延长/缩短按设计 §5.3/§5.4 内联校验），删除该函数与 `TestW11AExpiryForWriteArms`。
- G17：三份容量白名单移除 `JUHE_AI_USAGE_SPOOL_*` 与 `JUHE_AI_*_WORKER_REPLICAS`；`bash -n` 与 launcher regression 通过。
- M6：`validateRegistry` 增加 step_id 唯一校验 + 红灯测试。
- C10：删除 `taskruns.Store.Mode()`；单值 `StoreMode` 枚举与 mode 门禁保留并登记为 C 类可读性债。
- 验证：gateway `internal/authz` 与 cmd、maintenance `upgradepipeline`、node regression 通过。

### 批 20：文档口径与过期待办指针回正（2026-12-04）

- `generic` 通用中转：`AGENTS.md` 项目定位段、`docs/architecture/架构总览.md` L35/L62/L99/L248/L321 统一为「十家真实厂商 + `generic`（2026-12-02 revision 42）」，`openai`/`hybrid`/`generic_http` 退役与未知厂商拒绝口径不变（D2/D23）。
- 过期待办指针：T253 对应 `protocols`/`protocol_endpoint_families` 已随 revision 38 删除（核心功能设计回正）；T187/T88 并入待办 T296；T233 改为 T298；T84 残余与 T272/T273 并入 T295；T104/T180/T222/T68/T78/T277/T240 改为「原编号已失效，以发布记录为准」；T176/T64/T242 标注已关闭（D1 扩展）。
- 部署指南：当前 revision 41→42、生产发布状态与 revision 说明范围回正。
- 新增待办 T294-T298：C 类口径裁决、结构债/重复实现、生产库只读核实、仓库产物与个人文件、演练场视频集下一版。
- 验证：纯文档变更；新增行真实行尾空白为 0（`git diff --check` 仅余仓库 CRLF 提示）；构建与测试不受影响。

### 批 21（2026-12-04 收尾：T294 口径裁决 / T296 生产只读核实 / T297 仓库产物）

- T9：`configregistry/drift_test.go` 收割从全文正则改为 Go AST（`parser.ParseFile` + `ast.Inspect`，仅 `token.STRING` 字面量），注释中的历史 env 名不再被当成代码字面量；`configregistry.go` 的 `Deprecated`/`RemovedIn` 注明仅用于仍被读取的旧别名，已删除变量不登记。`go test ./shared/platform/configregistry/...` 通过。
- D4：`backend-go/README.md`、`docker/single-server/README.md` 明确「直接调用 `--apply-*` 才需手工 `CREATE SCHEMA`；`upgrade` 对 j3a/j3b/account_balance 自动 `CREATE SCHEMA IF NOT EXISTS`」。
- D5：升级账本 §8.1 明确一次性命令保留/退役由命令自身生命周期决定，不设「保留到下一个 MAJOR」统一期限（旧 PLAN 口径失效）。
- M7：`seed_menu_visibility.go`、用户菜单设计 §11.3、单机 README 补生产执行留档（2026-11-30 收窄谓词后 written=66 / skippedNoUsage=94，重跑 written=0），命令保留为幂等重建工具。
- T297：删除跟踪的 47 张 `gui-test-screenshots/rev33/*.png` 与 2 张 `output/playwright/*.png`；`output/停在六点十分-角色候选/` 4 个个人媒体文件先移入 `.local/repo-artifacts-removed/` 再从工作区删除；保留 `reports/perf-baseline-20260918/README.md`（被性能结论与重构-0008 引用）与其 gitignored `.prof` 证据；`resources/images/qq.png`、`scheduling-engine.svg` 保留。
- C6/B10：`opsjobs`/`accounttest` 两份逐字抖动副本删除，`gatewaycircuit` 的窗口/偏移/延迟算法一并委托 `shared/platform/schedulejitter` 毫秒 API（`WindowMS`/`OffsetMS`/`OffsetWithinWindowMS`/`DelayMS`）；`gatewaycircuit` 旧实现 `min` 先于减法，把正向偏移压成 0→1，收敛时按对称语义修正为 +w 上限并更新 `w9e` 断言（行为修正，低风险）；gatewaycircuit/schedulejitter/opsjobs/accounttest 测试通过。
- 附带清理：删除 `.gitignore` 覆盖的 `openaicompat/data/code-interpreter-tmp` 本机残留（586 个临时目录，3.2MB；无跟踪文件影响）。
- 验证（批 21）：gateway/jobs/maintenance/platform 四模块 `go build ./...` 通过；`configregistry`（含新增注释/raw 字面量收割用例）、`schedulejitter`、`accounttest/...`、`opsjobs`、`gatewaycircuit`、`cleanuprepo`、`accounthealth`、`jobs cmd`、`maintenance cmd`、`upgradepipeline` 测试通过；gateway cmd 测试编译通过；`git diff --check` 无真实空白错误（仅仓库 CRLF 提示）。T297 删除已随 `d880226ad` 提交，不再只在工件区。
- T296 生产只读核实（2026-12-04，`juhe_ai` 库；仅 `SELECT`/目录查询）：
  - D20：`gateway_model_catalog_snapshots` 任意 schema/relkind 均不存在，代码零引用；架构总览改为已退役。
  - C1：`juhe_stats.usage_range_window_requests` 存在但 0 行；删除 `dataretention.go` 空转清理规则，统计指标设计改为「31 天钳制 + 预生成窗口/实时回退，登记表为预留空表」。
  - C9：`juhe_jobs.account_health_outcomes` 17,009 条 `framing_complete_neutral` 历史行（2026-10-30 01:21 ～ 2026-11-05 21:49 +08），处于 35 天保留窗边界附近（最旧行已进入清理判定范围）；保留历史归一分支。
  - C14：`accounts` 未删除行 1,568；`status='active'` 104/104 均 `schedulable=1`，无 active+schedulable=0 legacy 行；recovery-status 豁免改为策略表述，行为不变。
  - M5：BUG-0349 三张派生表、投影索引 `search_index_complete` 列、触发器函数均不存在，清退完成。
  - T187：`juhe_dataset.runtime_logs` / `runtime_log_file_cursors` 不存在，F1 历史索引表已清退。
  - 旧 T88 历史表：`providers`、`provider_protocol_profiles`、`provider_protocol_profile_families`、`protocols`、`protocol_endpoint_families`、`custom_provider_models`、`runtime_logs`、`runtime_log_file_cursors`、`database_storage_snapshots`、`table_storage_snapshots`、`gateway_model_catalog_snapshots` 共 11 张均不存在。
- T294/T296/T297 完成判定达成，从待办删除；T295 仅保留结构债专项，T298 保留排期。
- 提交范围说明：`d880226ad` 标题只写 schedulejitter，实际还包含 T9/D4/D5/M7/T296/T297/C1/C6/B10 与截图文档清理；回滚粒度为整提交，单独回退某一项会连带代码与权威文档。

### 剩余项（结构债与产品排期）

- 结构债：T295 所列门面桥、别名层、跨进程重复实现与防御脚手架；按域单独立项，先补契约/golden 测试再收敛。
- 产品排期：T298 演练场视频集下一版（用户未给实现规格，保留待排期）。
- 已核实保留（不是垃圾）：A3/A6/A8/A9/A16/A17/A18、C10 单值枚举、E13 mockupstream 测试替身、E15 pgcfg 非 `JUHE_AI_*` 读取；C9 历史归一分支在保留窗内继续保留。

## 裁决清单（C 类，持续积累）

> 明细与证据见 issues 文件 R1-A/C/D/G 各节「C 类」条目；除已注明的已回正项外，其余条目待用户逐项裁决。当前优先项：T295 结构债专项（含 C2 Redis 键域）、T298 产品排期；G10、D20、D4、D5、M7、T9 已于 2026-12-04 关闭。A15 已核实为 Node 移植死代码并删除（2026-12-04）；D2/D23 `generic` 口径已按 2026-12-02 裁决回正（2026-12-04）。

| ID | 一句话 | 来源轮次 | 状态（待裁决/已裁决+结论） |
| --- | --- | --- | --- |

2026-12-04 审核复核：A15 延长授权不存在“不晚于账户到期”的设计上限（《授权发送与领取设计》第 213 行（§5.3）仅要求晚于当前时刻，active 另要求晚于现值），删除的 `validateAuthorizationExpiresAtForWrite` 为父提交零调用死代码，不恢复；`UpstreamAdapterContractError` 生产侧无实现方，已并入 T295；`openaicompatcore.ParseRFC3339Instant` 保留毫秒与 Node `Date.parse` 对齐，精度变化已在源代码注释注明。

## 终报（2026-12-03，2026-12-04 增补批 15-21 与复审修复）

> 状态：**fix 阶段已执行（批 1-21）；批 1-20 随 `36291847c`、批 21 随 `d880226ad` 提交；2026-12-04 审核修复批与二次复审补正已随 `96a24e424` 提交推送（用户授权）并随 `dev-0c030964f-dirty` 上线生产；T299 已按用户裁决在组合根注入随机源，随下一发布生效**。R1 八个分域角色与独立验证批均已返回；A 类与可执行的 B 类已收口，剩余 T295 结构债专项与 T298 产品排期，按 skill 判据**不声称收敛**。

### 执行结论

- **A 类已修复（批 1-14）**：2 个整包死代码（openaicompatbridge、gateway recordmaintenance）、1 个零装配垂直（openaicompatstorage，31 文件）、1 个空 Vue 组件、NodeWriterStopped 恒真门禁（8+ 包）、确认零引用符号（T4/T5/T6/T7 + 前端 10 个死导出 + 管理面约 30 个零散死符号）、**jobs 19 个 / gateway 70 个 / maintenance 18 个 / platform 7 个非测试 unused 符号清零**、部署/脚本残留（僵尸脚本、PG init、4 张死截图、codemod 脚本、package.json 悬空项、3 条死 .gitignore 规则）、注释/文档计数与状态回正（含 D3 SchemaRevision 42、D6 T66、D7 桥接退役、D9-D19/D21-D22 计数批）、jobs 侧一行转发 shim。
- **A/B 类已修复（批 15-19 增补）**：OAuth Codex 归一/适配死链（B1-B4，约 850 行 + `gatewayupstream/headerpolicy.go` 整文件）、compat 派发链（B6，`chain_openaicompat.go` 整文件 + 4 个测试）、退役列投影（B12）、RFC3339 四份实现收敛（E1-E3）、授权写路径死校验（A15）、三份启动器容量白名单（G17）、升级注册表 step_id 唯一校验（M6）、`taskruns.Store.Mode()`（C10 部分）、`generic` 通用中转与 AGENTS.md/架构总览口径回正（D2/D23）、过期待办指针与 `CREATE SCHEMA` 等契约指针回正/登记（D1 扩展）。
- **验证**：gateway/jobs/maintenance/shared 四模块 `go build` 全通过；受影响包定向 `go test` 通过（accounts、accountscore、accountstransfer、authz、gatewayruntimecache、gatewaydispatch、settings、business 各包、modelcheckowner、recordmaintenance、statsrebuild、upgradepipeline、mockdata、schema、configregistry、aipublic、apikeys、routestrategies、schedulingpreferences、groups、accounthealth、proxylatency、cmd、accountquality、exactkeyprobe、mockupstream、usagepricing/billing）；四模块 `golangci-lint unused` 非测试文件清零；前端 `pnpm typecheck` 通过，受影响测试文件通过；Docker 隔离回归通过。**增补批 15-19 验证（2026-12-04）**：gateway `go build`、全仓测试编译、`gatewaydispatch/...`、`gatewaypreauth`、`cmd/juhe-ai-gateway`、`internal/authz` 通过；jobs/maintenance/platform/contracts `go build` 与测试编译通过；`upgradepipeline` 测试通过；launcher regression 与 `bash -n deploy/start.sh` 通过；四模块 `unused` 非测试文件仍为 0。
- **提交状态**：批 1-20 已随 `36291847c`、批 21（T9/D4/D5/M7/T296/T297/C1/C6/B10 等）已随 `d880226ad` 提交；2026-12-04 审核修复批的 T295 待办措辞已随并发提交 `0c030964f`（标题只写 T289）提交并推送；审核修复批与二次复审补正已随 `96a24e424` 提交推送（2026-12-04 用户授权），并已随 `dev-0c030964f-dirty` 上线生产；T299 裁决批随后单独提交，暂存区为空。
- **最终冻结快照（2026-12-04）**：HEAD `0c030964f`；`git diff --name-only` 110 个文件，暂存区 0、未跟踪 0（+/- 与 diff 内容哈希见当次终报，避免文档自引用）；gateway/jobs/maintenance/shared platform 四模块 `go build ./...` 通过；定向 `go test`（gateway 的 accountkeystates、gatewayaccounteffects、gatewayproxyhealth、gatewaypreauth、statreads、gatewayresponse、accounts/...、cmd/...；jobs 的 jobsched、speedfirstrepo、accounthealth；maintenance mockdata；platform 的 configregistry、openaicompatcore、schedulejitter、accounttest/proberepo）通过；前端 `pnpm test:account-import-protocol`、`pnpm test:help-content` 通过；`git -c core.whitespace=cr-at-eol diff --check` 无输出；`.local/probe` 命中 `**/.local/` 忽略且 `git ls-files -- .local` 为空。该快照已随 `96a24e424` 提交推送（2026-12-04 用户授权）。
- **二次复审补正（2026-12-04，已随 `96a24e424` 提交）**：被动随机抖动路径的窗口计算收敛到 `schedulejitter.WindowMS`（删除 accountkeystates/gatewayaccounteffects/proberepo/speedfirstrepo 的本地桥接与 gatewayproxyhealth 的档位表副本，jobsched 改用 `WindowMS`）；`gatewaycircuit`/`opsjobs`、`accountquality.DeterministicOffsetMs`、`jobsched.stableOffsetMS` 与 `chain_error_policy` 的确定性错峰是不同算法，保留并注明，不声称“全部抖动窗口收敛”。`RawOffsetWithinWindowMS` 与 jobsched 首轮延迟注释明确 Go 侧零偏移语义，并在《客户端版本自动跟版设计》§9 记录该首轮例外；统计文档回正账户用量摘要/明细按 `usage_stats_daily` 聚合、范围窗口现存读取方按日期边界过滤，并删除 accountusage 中被丢弃的范围窗口查询；账户导入协议文档与前端模板回正 v4 的 `protocols`/`testProtocol` 多协议契约及 `generic` 协议矩阵；`configregistry` 的 `JUHE_AI_INSTANCE_ID`/`JUHE_AI_LOG_MAX_FILES`/`JUHE_AI_LOG_RETENTION_DAYS` 进程归属回正；`docker/cluster` jobs 服务移除无效 logs 卷，部署文档统一 gateway/jobs `data/`、gateway `logs/` 口径；T187 残余“待生产 DROP”注释按只读核查结果回正；修复 D8 过期待办指针与升级账本 §8.3 条件句。生产装配未注入抖动随机源导致 `gatewayproxyhealth` 间隔减半的问题已登记 T299（不属回归，未改生产时序）；T299 已于同日按用户裁决在组合根注入随机源并补装配级测试，另批提交。集群 `verify-cluster.sh` 的 jobs 可写性检查改为只测 `data/` 并删除 jobs 日志文件检查，同步集群 README 自检项与共享目录口径，并回正 cluster gateway 日志注释与监控文档的 jobs 文件日志口径。终审 m1-m6 已修：导入协议 `baseUrl` / `protocolFace` 改为按 vendor 条件必填并补回归断言，关键词筛选改为在业务库 `accounts` 表解析，hosted tools 退役说明补 2026-12-03 删除，集群 maintenance 命令移除 logs 挂载，架构总览区分真实厂商 20 preset/37 组合与 registry 合计 23/45。终审非阻断残留（导入文档单协议措辞、`ConnectorCombo` 真实厂商注释）已回正，`connector_registry.go` 顺带 gofmt。

### 覆盖结论（R1 八域 + 验证批）

- R1-A/B/C/D/E/F/G/H 全部返回，发现已登记 issues（T1-T19、D1-D23、A1-A18、B1-B16、C1-C14、E1-E16、G1-G17、M1-M7）。
- 独立验证批 1：T1/T2/T4/T5/T7 全部 confirmed，零证伪；修正 T1 计数 24、破坏性测试行号等。
- 跨角色交叉确认：openaicompatstorage 零导入由 R1-B 与 R1-E 独立复现；settings 统计探针死代码由 R1-A 与验证批独立复现；openaicompatbridge 死包由 R1-E 与验证批独立复现。

### 未完成与覆盖缺口

- **C 类剩余（T295 专项）**：结构债（T14/T15/B16 门面桥、E7 `openaicompatcore` 死面、E16 `accountmodel` 别名层、A10 四 subdomain bridge、C7 熔断归一化双实现、C8 时间计划 JSON 三镜像、E10/E11 契约零消费簇与 pricing 反推、C2 Redis 键域、C4/C5 防御脚手架、B5/B8/B9 休眠接线、T84 残余、E12/E14 可读性收口）；T298 演练场视频集下一版待排期。T294/T296/T297 已于 2026-12-04 完成并删除。
- **T299 已裁决关闭（2026-12-04）**：按用户授权裁决在组合根注入 `gatewayProxyHealthJitterRandom`（math/rand 全局源，语义同 `gatewaycircuit.defaultRandom`），恢复用户请求限额同步（1000ms）与延迟降级恢复探测（5000ms）的名义间隔 ±window 对称抖动；补装配级锁定测试（随机源非 nil、间隔语义、`chain_runtime.go` 恰两处接线），条目已从待办删除。
- **生产库只读核查（已完成，2026-12-04）**：D20 表不存在、C1 表 0 行、C9 17,009 条历史行（35 天保留窗内）、C14 无 active+schedulable=0 行、M5 BUG-0349 对象全部不存在、T187 runtime 两表不存在、旧 T88 十一张历史表全部不存在；结论已回写 issues 与权威文档。
- **已核实保留（不是垃圾）**：A3/A6/A8/A9/A16/A17/A18、C10 单值枚举、E13 mockupstream 测试替身、E15 pgcfg 非 `JUHE_AI_*` 读取。
- **未做**：R2 消费者契约/交互制、终态复核三轮收敛；复审修复批已提交推送并上线生产（`96a24e424` / `dev-0c030964f-dirty`，2026-12-04 用户授权）；未改分支/工作树。

### 后续建议

1. 复审修复批已随 `96a24e424` 提交推送并随 `dev-0c030964f-dirty` 上线生产（2026-12-04 用户授权）；T299 已按用户裁决注入组合根随机源并补装配级测试，随下一发布生效；批 1-21 已提交内容不需重复审阅。
2. 按 `docs/待办与阻塞事项.md` 的 T295（结构债专项）与 T298（演练场视频集下一版）逐项立项；T294/T296/T297 已完成删除。
3. 结构债单独立项（门面桥拆除、openaicompatcore 死面、多份熔断/时间计划实现收敛），不与本轮清理混提。
