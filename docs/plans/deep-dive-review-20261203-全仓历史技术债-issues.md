# 深挖复审问题记录：全仓历史技术债（2026-12-03）

> 配套台账：`docs/plans/deep-dive-review-20261203-全仓历史技术债.md`
> 授权模式：fix（A 类即修；2026-12-04 用户追加“全部授权、别留尾巴”，B 类逐批执行并验证；C 类产品/架构裁决仍逐项登记）
> 基线：`f4534132c`，工作区 clean

## 一、工具扫描产出（主代理，待独立验证）

工具：`golangci-lint 2.12.2 --default=none --enable-only unused`（四模块）、全仓 import 计数、`rg` 交叉。unused 只覆盖模块内可达性；shared 导出符号另用 `rg` 复核跨模块引用。

### T1 openaicompatbridge 整包为死代码（高置信）

- 假设：`gateway/internal/openaicompat/openaicompatbridge/` 已无任何包导入，包内 `aliases.go` 的 22 个转发符号全部 unused，`gemini_code_assist_unwrap.go` 的 Code Assist 解包消费方已随 OAuth/Gemini Code Assist 退场删除；整包（3 个文件）可退役。
- 证据：
  - `golangci-lint unused`：`internal\openaicompat\openaicompatbridge\aliases.go` 中 `jsonBodyLimit`、`errUnhandled`、`badRequest`、`notFound`、`bridgeError`、`writeGatewayErrorPayload`、`writeUnhandledError`、`parseJSNumber`、`queryStringParam`、`queryIntegerParam`、`queryIntegerValue`、`queryNumberValue`、`stringValue`、`objectValue`、`readJSONObjectBody`、`parseRFC3339Instant`、`rfc3339InstantMilliseconds`、`openAITimestamp`、`isoMillis`、`expiresAtFromDays`、`randomHex`、`newOpenAICompatibleFileID`、`newOpenAICompatibleVectorStoreID`、`newVectorStoreChunkID` 均 unused。
  - 全仓 `rg -l 'openaicompatbridge' -g '*.go' backend-go` 仅命中包内 3 个文件；`rg 'openaicompatbridge\.'` 零结果（无跨包调用）。
  - `backend-go/projects/gateway/cmd/juhe-ai-gateway/chain_bridge_response.go:15-19` 注释：「2026-11-07 跨协议 Responses↔Chat 桥退役……OAuth / Gemini Code Assist 退场后仅保留重排响应归一」；该文件符号只剩 `chainBridgeResponseTransformer`/`chainBridgeResponseMappingOf`，无 `transformGeminiCodeAssistIfApplicable`。
  - `openaicompatbridge/doc.go:10-13` 仍声称消费方是「chain_bridge_response.go transformGeminiCodeAssistIfApplicable」——该函数已不存在，文档同步失效。
- 状态：**已修复（批 1）**。验证批 1 confirmed：导入面 0 命中（含测试变体），无 build tag / linkname / plugin.Open；包内 24 个未引用符号（22 个 func + `jsonBodyLimit` + `errUnhandled`，原记录 22 应修正为 24），unwrap 文件 6 个导出函数全仓仅注释性提及。整包 3 文件已删除，`internal/openaicompat/doc.go` 域图与 `docs/functions/OpenAI到Anthropic协议桥接设计.md` 已同步。
- 补充同步面：`docs/functions/流式提交边界受限重放与异常终局处置设计.md:27` 原称「桥接层 5 处已各自消费 parse-error」，已随包退役改为历史说明。

### T2 gateway/internal/recordmaintenance 整包为死代码（高置信）

- 假设：`gateway/internal/recordmaintenance/dispatch.go` 零导入，`record_maintenance_jobs` 的 gateway 生产侧已不存在（注释自述「表监控路由族删除」），整包（dispatch.go + dispatch_test.go）可退役；jobs 侧 drain/retention 对存量行仍保留。
- 证据：
  - 全仓 import 计数：`backend-go-gateway/internal/recordmaintenance` = 0（`rg -l -F '"...recordmaintenance"'`）。
  - `rg -n 'record_maintenance_jobs' -g '*.go' -g '!**/*_test.go' backend-go`：gateway 仅命中 `internal/recordmaintenance/dispatch.go` 的常量与 DDL；jobs/maintenance 命中 drain/retention/upgrade 校验，均不导入 gateway 包。
  - `dispatch.go:22-24` 注释：「生产者面已随表监控路由族删除」；`:30-33` 称「与 jobs 消费端执行器同一集合」，但无导入方。
  - `golangci-lint unused` 另报该包 `newRecordMaintenanceJobID`、`rfc3339Pattern`、`canonicalInstant`、`instantMillis`（dispatch.go:216-237）未使用。
- 状态：**已修复（批 1）**。验证批 1 confirmed：生产导入 0，唯一引用者是包内自测二进制；`dispatch.go` 无 INSERT/入队方法，仅表名常量与 DDL；jobs 自持同款 DDL 并在启动时执行，maintenance 两处先 `tableExists` 再操作，无外部脚本依赖。整包（dispatch.go + dispatch_test.go）已删除；jobs 侧 `queue.go` 与 `worker_retention.go` 中「与 gateway 侧逐字一致 / gateway cleanup POST 生产」等注释已同步为历史说明。
- 未决：生产者归零后 jobs drain 轮询长期空转，整表是否退役（含 35 天行龄清理）属 C 类裁决，不在本次清理范围。

### T3 gateway/internal/supergroupfixtures 为纯测试孤岛（低危）

- 假设：该目录仅 `registry_test.go`，无任何导入；测试读取 `docs/functions/超级分组设计.md` 的 44 个 fixture id 并扫描 gateway 测试代码断言引用。它会被 `go test ./...` 执行，不是死文件，但属于跨目录文档-测试耦合，设计文档格式变化会直接挂测试。
- 证据：`ls` 仅 `registry_test.go`；import 计数 0；文件头注释自述「设计文档读取 44 个 fixture_id」。
- 状态：假设
- 分级建议：保留（测试有效）；仅登记为脆弱点，不按垃圾删。

### T4 jobs recordmaintenance 退避阶梯 Go 实现无消费（中置信）

- 假设：`jobs/internal/recordmaintenance/queue.go:92-103` 的 `retryBackoffDelaysMs`/`retryBackoffDelayMs` 未被任何 Go 代码引用（重试 SQL 用字面量 CASE），注释自述「供测试与文档锚定」但测试也直接写字面量；存在 SQL 与常量双份口径漂移风险。
- 证据：`golangci-lint unused` 报两符号 unused；`rg -n 'retryBackoffDelay'` 仅 queue.go 定义与注释，`t207_queue_pg_test.go:138/179` 断言使用直接计算的 `want`（未调用该函数）；实际退避在 `queue.go:293` 的 SQL CASE 字面量。
- 状态：**已修复（批 3）**。`retryBackoffDelaysMs`/`retryBackoffDelayMs` 已删除；`RetryWithBackoff` 注释改为指向 SQL CASE 阶梯，`drain.go` 注释同步。jobs `go build` 与 `internal/recordmaintenance` 测试通过。
- 分级建议：A 类小清理（SQL 是唯一运行口径）。

### T5 accounts/accountscore 三个未使用符号（中置信）

- 假设：`profileMatches`、`profileUnpinnedMatches`（capabilityallowed.go:196/208）与 `openAIChatEndpointModeSet`（endpointmodes.go:190）为历史兼容/映射重构后残留。
- 证据：`golangci-lint unused` 三条；两函数签名含 `...string` 期望集合，像是旧 profile 匹配器。
- 状态：**已修复（批 3）**。accountscore 包内 `profileMatches`/`profileUnpinnedMatches`/`openAIChatEndpointModeSet` 已删除；兄弟包 `accounts` 的同名活符号未触碰。gateway `go build` 与 accountscore 测试通过。
- 分级建议：A 类小清理（限定包内删除）。

### T6 accounts/accountstransfer 未使用字段与 helper（中置信）

- 假设：`batch.go:442 leaseMemberProfile` 字段、`batch.go:1668 supportModelItemsFromBatchStrings`、`import.go:2234 anySliceOrNil` 未使用。
- 证据：`golangci-lint unused` 三条；`leaseMemberProfile` 无读写点。
- 状态：**已修复（批 3）**。`leaseMemberProfile` 字段、`supportModelItemsFromBatchStrings`、`anySliceOrNil`（facade 副本；`accounts` 包同名活符号未动）已删除；accountstransfer 测试通过。
- 分级建议：A 类小清理。

### T7 settings/store.go 统计数据存在性 helper 死代码（中置信）

- 假设：`usageStatsDataTables`（store.go:386）与 `usageStatsDataExists`（store.go:1406）未使用，原「统计库是否有数据」能力已删或改走其他查询。
- 证据：`golangci-lint unused` 两条；表清单为硬编码表名数组。
- 状态：**已修复（批 3）**。4 个符号与注释已删除：`usageStatsDataTables`、`usageStatsDataExists`、`Store.statsDB`、`SetStatsDatabase`；`assertUsageStatsTimezoneUpdateAllowed` 保持拒绝语义不变。gateway `go build` 与 settings 测试通过。
- 分级建议：A 类小清理（4 符号）。

### T8 recordmaintenance/proxypools/accountquality 等零散未使用符号（低危）

- 假设：以下为重构残留：
  - `gateway/internal/proxypools/store.go:251/258` `derefOrEmpty`/`derefInt`
  - `gateway/internal/recordmaintenance/dispatch.go:216-237` 四个 helper（并入 T2）
  - `shared/platform/accounttest/accountquality/precheck.go:25 queueName`、`queue.go:33/35 nextRun/scheduleFn`
  - `shared/platform/accounttest/exactkeyprobe/config.go:8 maxJ1Capacity`
  - `shared/platform/mockupstream/video_gemini.go:63 cancelled`、`video_glm.go:55 model`
  - `jobs/internal/jobleader/gate.go:85 releaseMu`
  - `jobs/internal/accountops/availability.go:459 outerEntityName`
  - `jobs/internal/retention/datacleanup.go:184/213 cleanupInBatches/cleanupRetentionInBatches`、`recordmaintenance.go:310 statsWriter`
  - `maintenance/internal/groupspolicymigration/policy.go:288 rawIsEmptyObject`
  - `maintenance/internal/accountsingleprotocol/single_protocol.go:160 failures`
  - `maintenance/internal/schema/model_catalog_data.go:268/269` 两常量、`model_check_builtin_questions.go:57 builtinModelCheckQuestionCreator`
  - `maintenance/internal/mockdata/domain_*.go` 8 个 helper（chatCodexPNG/JPEG/WebP/StorageKey/ImageExtension/WriteAssetFile、recordValue、observabilityNullTime 等）
- 证据：均为 `golangci-lint unused` 直接命中（行号与符号见上）。
- 状态：**已修复（批 12-14）**。清单内符号已全部删除：proxypools 两 helper、platform accountquality/exactkeyprobe/mockupstream 死字段与死常量文件、jobs jobleader/accountops/retention 死符号、maintenance groupspolicymigration/accountsingleprotocol/schema/mockdata 死符号；四模块重扫非测试 unused 清零。
- 分级建议：A 类小清理；按包分批删除并跑对应包测试。

### T9 configregistry 弃用登记机制零生产条目（中置信）

- 假设：`configregistry` 支持 `Deprecated`/`RemovedIn` 字段并在 markdown/check-config 中提示，但生产条目零使用；同时代码中存在实际废弃 env（如 jobs `JUHE_AI_JOBS_WORKER_ENABLED` 总开关告警、`JUHE_AI_USAGE_SPOOL_DIR` 旧名回落），说明弃用登记没有同步到注册表。
- 证据：`rg -c 'Deprecated:\s*"' configregistry/*.go` 仅测试命中 1；`jobs/cmd/juhe-ai-jobs/worker_config.go:34-36` 描述废弃 worker 开关；`gateway/cmd/juhe-ai-gateway/runtime.go`/`jobs/.../worker_config.go` 存在 `JUHE_AI_USAGE_SPOOL_DIR` 回落（PLAN 旧 C05 项）。
- 状态：**已裁决（2026-12-04）**：`Deprecated`/`RemovedIn` 仅用于仍被读取的旧别名，已删除变量不登记。条目举例的两个 env 均已无读取方（仅注释）：`JUHE_AI_USAGE_SPOOL_DIRECTORY` 随 2026-11-09 spool 退役删除，`JUHE_AI_JOBS_WORKER_ENABLED` 总开关已无读取。漂移测试收割改为 Go AST（只认 `token.STRING` 字面量），注释不再为已删 env 续命；`configregistry` 测试通过。
- 分级建议：机制保留为旧别名过渡工具，不强制补零读取条目。

### T10 仓库跟踪的历史产物与个人文件（低危，需用户裁决）

- 假设：仓库跟踪了 47 个 `gui-test-screenshots/rev33/*.png`（2026-09 视觉验收产物，最近一次随 2026-11-28 提交带入）、`output/playwright/*.png`、`output/停在六点十分-角色候选/*.{jpg,png}`（疑似个人媒体文件）、`reports/perf-baseline-20260918/README.md`、`resources/images/*`。
- 证据：`git ls-files gui-test-screenshots | wc -l` = 47；`git ls-files output reports resources` 列出 13 个文件；`output/停在六点十分-角色候选/` 与项目主题无关。
- 状态：**已处置（2026-12-04）**：47 张 rev33 截图与 2 张 playwright 产物删除；4 个个人媒体移入 `.local/repo-artifacts-removed/` 后从工作区删除；`reports/perf-baseline-20260918/README.md` 与其 gitignored `.prof` 证据保留（被性能结论引用）；`resources/images` 仅保留 README 引用的 `qq.png`/`scheduling-engine.svg`。
- 分级建议：已执行；不再需要用户逐项裁决。

### T11 本地未跟踪残留：code-interpreter 临时目录（低危）

- 假设：`gateway/internal/openaicompat/data/code-interpreter-tmp/` 本地存在大量 2026-09 的 `ci-*` 目录，code-interpreter 已于 SEC6 退役；该目录被 `.gitignore` 忽略，属本机垃圾。
- 证据：`openaicompat/.gitignore` 内容为 `data/`；目录 mtime 2026-09-19；`git ls-files` 无跟踪。
- 状态：**已清理（2026-12-04）**：`code-interpreter-tmp` 下 586 个临时目录（3.2MB）删除，空 `data/` 目录一并移除；均为 `.gitignore` 覆盖的本机垃圾，无跟踪文件受影响。
- 分级建议：本地清理（不涉及仓库），需用户确认无历史调试价值。

### T12 gateway 生产代码零引用符号批次（工具证据完整，待抽样验证）

工具复核（`--max-issues-per-linter 0 --max-same-issues 0` 后共 375 条，其中非测试文件约 120 条）。以下为**非测试文件**的死符号，按包分组；均为 Go 模块内零引用（含测试零引用），不含 T1/T2 已单列项：

| 包 | 符号（file:line） |
| --- | --- |
| `cmd/juhe-ai-gateway` | `chainOpenAIResponsesModes` chain_accounts_secret.go:505；`anyStringPtr` :698；`chainAccountAPIKeyRotationKey` chain_apikey_rotation_redis.go:84；`apiKeyIDOfGatewayRequest` chain_media_video.go:1831；`chainInt64ToFloat` chain_pricing.go:437；`(*chainPricingResolver).invalidate` :99；`(*realtimeConnectionRedis).count` chain_realtime_redis.go:147；`realtimeConnectionCountScript` :77；`pricingModel` 字段 chain_usage.go:418；`logger` 字段 compose_account_test_local.go:71 |
| `internal/accounts` | `surface` 字段 connections.go:502；`optionalCredentialDateTime` credentials_normalize.go:433；`clientCompatibility` 字段 endpoint_modes.go:217；`anthropicEndpointModeValues` :69；`accountHealthCheckEndpointModeOrder` :954；`groupAccountStatsDirtyAll` invalidation.go:86；`(*Store).markAllGroupStatsDirty` :92；`projectCredentialKeys` m11_reads.go:596；`multiKeyBalanceQueryMessage` m11_routes.go:334；`adaptCLIProxyAPI`/`parseCpaInput`/`modelMappingsEqual`/`importCreateInput` transfer_subdomain_bridge.go:303/322/391/421；`normalizedHealthCheckModel` write.go:277 |
| `internal/authz` | `teamMemberDisplayLabel` instance_provision.go:418；`isOpenOfferStatus`/`grantTargetID`/`nowPlus`/`requireString`/`boolInt`/`txExec` model.go:232-315；`(*Store).getOffer` :71；`writeFail` routes.go:550；`reconcileMu`/`reconcileCursor` 字段 store.go:95/96；`usageIdQueryKeys`/`listQueryKeys` usage_routes.go:41/45 |
| `internal/gatewaydispatch` | `laneCapacityOptions`/`gatewayruntimecacheGroupSchedulingPolicy` capacity.go:21/29；`boolToInt` :370；`openAIResponsesCompactPattern` gatewayoauthcodex/oauthadapter.go:36；`isOpenAIProtocolProfile` gatewayupstream/providerprotocol.go:36；`sortedStringsCopy` preparation.go:283；`gatewayprotoLaneType` shims.go:17 |
| `internal/gatewayproxyhealth` | `isOpenAIProtocolProfile`/`normalizeProviderToken` proxyhealth.go:365/369 |
| `internal/gatewaycodex` | `geminiStreamGeneratePattern`/`geminiGeneratePattern` strategy.go:433/434；`geminiProxyClientPattern` :693 |
| `internal/gatewayrouting` | `opts` 字段 rediscounter.go:32；`redisRouteStateKey` routeselector.go:652 |
| `internal/gatewayruntimecache` | `quotaLimitsHasEnabled` sqlmodels.go:467；`gatewayAPIKeyPrewarmChunkSize` sqlprewarm.go:27 |
| `internal/gatewaysession` | `canSessionAffinityRotateWithinSameTier` affinityorder.go:164；`redisRootPrefix` redisdriver.go:89 |
| `internal/gatewayquota` | `redisRootPrefix` rediscache.go:21；`formatRFC3339Millis` rfc3339.go:28 |
| `internal/gatewayopenai` | `accountMappings` mapping.go:160 |
| `internal/gatewaypreauth` | `affinityBindingAlias` resolverport.go:82 |
| `internal/gatewayresponse` | `readStatus` streamread.go:77 |
| `internal/gatewayusage` | `sensitiveAssignmentKeyAlternatives` diagnostics.go:22 |
| `internal/gatewaybody` | `gatewayParsedBodyWorkerMemoryMultiplier` jsonparser.go:43 |
| `internal/gatewayaccounteffects` | `distributedRecoveryProbeDueRetryDelayMs` policyavoidance.go:32；`timeParseRFC3339` time.go:23 |
| `internal/groups` | `(*Store).ownedGroupHasAccounts` store.go:1447；`nullableSchedulingJSON` super_members.go:400 |
| `internal/aipublic` | `(*Deps).assertProviderCodeEnabled` target.go:244（C01 providerCode 收口残留候选） |
| `internal/apikeys` | `gptVendorCode` store.go:84（vendor 解耦残留候选） |
| `internal/modelcheckprobe` | `bearerToken` probe.go:718；`newCodexIdentity` :731；`deleteHeaderFold` :783 |
| `internal/playground` | `decodeInputImage` images.go:88 |
| `internal/providers` | `validateCustomModelMediaPricing` write_routes.go:995 |
| `internal/proxypools` | `derefOrEmpty`/`derefInt` store.go:251/258 |
| `internal/schedulingpreferences` | `nullPtrString` core.go:210 |
| `internal/settings` | `usageStatsDataTables`/`(*Store).usageStatsDataExists` store.go:386/1406 |

- 状态：工具证据已确认（unused）；其中 `assertProviderCodeEnabled`、`gptVendorCode`、`clientCompatibility`、三个 `gemini*Pattern`、`isOpenAIProtocolProfile`、`accountHealthCheckEndpointModeOrder` 与已退役对象语义直接相关，优先验证。
- 分级建议：A 类（零引用、无外部契约）批量删除；每包删除后跑 `go test ./<pkg>`。`gatewaydispatch` 的 `gatewayprotoLaneType` 属 shims 层，与 T14 合并处理。
- **修复状态（批 13，2026-12-03）**：T12 表列的非测试 unused 符号已全部删除（含 cmd 层 10 项、accounts 11 项、authz 11 项、gatewaydispatch 6 项及其余包），`golangci-lint unused` 重扫 gateway 非测试文件清零；顺带修正 `gatewayproxyhealth` 两个 OAuth 常量桶测试漂移（OAuth 账户退场后按真实 BaseURL 入桶）。

### T13 前端零引用空组件（高置信）

- 假设：`frontend/src/components/RuntimeAvailabilityAlert.vue` 全仓零引用；文件只有空模板 `<template />` 与 3 个 props 定义，`frontend/eslint.config.js:42` 还为它保留 `vue/valid-template-root: warn` 例外。
- 证据：`rg -n 'RuntimeAvailabilityAlert' frontend` 仅命中 eslint 配置注释；组件最近改动 2026-07-23。
- 状态：已确认（工具+人工读文件）
- 分级建议：A 类（删组件 + 同步删 eslint 例外）。

### T14 gatewaydispatch 门面桥/shims 层（结构债，需裁决）

- 假设：`gatewaydispatch/gatewayupstream_bridge.go`（340 行）、`gatewayoauthcodex_bridge.go`（209 行）、`shims.go`（40 行）是 REFACTOR-0006 阶段 A 的过渡门面：类型 alias、常量 alias、一行直调转发，目的是让根包/测试/外部消费方 `gatewaydispatch.XXX` 引用零改动；`shims.go` 还存在 `var _ = context.Background`/`var _ = errors.As` 等空白引用。此类转发不是运行时负担，但使同一符号存在两套名字与两个 import 面。
- 证据：两文件头注释自述「本桥以类型 alias…保持根包留守文件、测试文件与全部外部消费文件的引用零改动」「转发均为一行直调」；`shims.go:38-40` 三个 `var _`。
- 状态：假设（待确认消费方数量与拆除成本）
- 分级建议：C 类（结构统一）——不是缺陷；若立项，需一次性把消费方改 direct import 再删桥，工作量大、收益是可读性/单一符号面。`shims.go` 的空白引用可先归 A 类小清理。

### T15 accounts 四个 subdomain 门面桥（结构债，需裁决）

- 假设：`accounts/transfer_subdomain_bridge.go` 503 行、`balance_subdomain_bridge.go` 451 行、`test_subdomain_bridge.go` 396 行、`runtime_reset_subdomain_bridge.go` 165 行，合计约 1,515 行，均为 REFACTOR-0005 阶段 C 的纯转发/别名层，目的是「保证根包内既有引用与外部消费文件零改动」。迁移已落地但桥未拆。
- 证据：四个文件头注释逐字自述「REFACTOR-0005 阶段 C 桥接层……集中保留类型别名、历史私有名别名、Store 方法转发与自由函数转发」；`transfer_subdomain_bridge.go` 内 4 个 helper 已被 unused 命中（T12）。
- 状态：假设
- 分级建议：C 类（结构统一）；可先删 unused helper（A 类），桥本体留待专项。

### T16 jobs 生产代码零引用符号批次（工具证据完整）

`--max-issues-per-linter 0` 重扫共 140 条，其中非测试文件 21 条：

| 包 | 符号（file:line） |
| --- | --- |
| `cmd/juhe-ai-jobs` | `(*workerAssembly).setLeaderGate` worker_assembly.go:1120；`proxyMemberProfileID` 字段 worker_balance_detect.go:264 |
| `internal/accounthealth` | `(*Runner).runInput` scheduler.go:1001（A02 旧输入通道退役后残留候选，优先验证） |
| `internal/accountops` | `outerEntityName` availability.go:459 |
| `internal/circuitstore` | `seedBindingSystemAccountID` 字段 listavailability_rows.go:100；`usageWeekKey`/`usageMonthKey` listavailability_sources.go:242/250 |
| `internal/cleanuprepo` | `nowISO` cleanuprepo.go:154；`mapString`/`mapNumber`/`statsaggRowFromMap` statssubtract.go:108/129/161 |
| `internal/jobleader` | `releaseMu` 字段 gate.go:85 |
| `internal/proxylatency` | `executionAdmission` 类型 store.go:41 |
| `internal/recordmaintenance` | `retryBackoffDelaysMs`/`retryBackoffDelayMs` queue.go:92/95（见 T4） |
| `internal/retention` | `cleanupInBatches`/`cleanupRetentionInBatches` datacleanup.go:184/213；`(*RecordMaintenanceRunner).statsWriter` recordmaintenance.go:310 |
| `internal/statsagg` | `quotaHourlyWindowRebuildBatchSize` stages_quota.go:44；`scopeBinding` 类型 :57；`(*WindowRefresher).businessDB` :92 |

- 状态：工具证据已确认（unused）
- 分级建议：A 类批量删除；`accounthealth.runInput` 需先确认不是"预留输入面"（若 A02 已删除文件输入、PG direct input 走别的入口，则为死代码）。
- **修复状态（批 12，2026-12-03）**：T16 表列 19 个非测试 unused 符号已全部删除；`golangci-lint unused` 重扫 jobs 非测试文件清零。`runInput` 确认无生产/测试调用（定时批处理走 `prepareScheduledInput`），按死代码处理。

### T17 Node 写者停止门禁恒真残留（高置信，语义债）

- 假设：`NodeWriterStopped` 是 Node→Go 割接期的"Node 写者已停止"证据字段；Node 后端已于 2026-09-05 清零、2026-09-30 清理足迹，但该字段仍存在于至少 8 处 `OwnerGate` 结构（`businessauth`、`business/settings`、`business/session_retention`、`business/key_model_runtime`、`business/group_dirty_cursor`、`business/circuit_runtime`、`business/circuit_control_plane`、`authsys`、`modelcheckowner`），生产装配点硬编码 `true`，`Ready()` 恒真。
- 证据：
  - `gateway/cmd/juhe-ai-gateway/runtime.go:592` `cfg.BusinessNodeWriterStopped = true`
  - `gateway/internal/modelcheckowner/config.go:86` `cfg.NodeWriterStopped = true`；`:36-39` 注释仍称其为 "explicit cutover fence. It must be true before…"
  - `gateway/internal/businessauth/service.go:28,32`、`business/settings/settings.go:21,23`、`business/session_retention/retention.go:30,34`、`business/key_model_runtime/redis.go:16,61`、`business/group_dirty_cursor/store.go:37,41`、`business/circuit_runtime/owner.go:17,19`、`business/circuit_control_plane/store.go:38,40`、`authsys/owner_gate.go:16,21`、`modelcheckowner/host.go:66`、`business_source.go:71`、`store.go:222`
  - 生产装配全部传 `cfg.BusinessNodeWriterStopped`/`j3bConfig.NodeWriterStopped`，源头恒 true。
- 状态：已确认（读代码；生产恒真）
- 分级建议：A 类（删除恒真门禁条件与字段，行为等价）；同时收敛 8 处重复的 `OwnerGate` 结构定义。若保留字段作审计证据，至少应改名为 `HandoffConfirmed` 合并，避免让后续维护者误以为 Node 仍在运行。需验证是否存在测试刻意构造 `false` 分支（存在则保留分支测试价值，但生产路径仍可简化）。

### T18 旧模型目录 DTO 键 `mode`/`supportedApiProtocols` 投影仍被前端消费（C03 未闭合）

- 假设：PLAN-20261029 的 C03 计划「前端改用 endpoint modes 后删除旧 DTO 键投影」尚未完成；后端 `DeriveLegacyModeAndProtocols` 仍被目录/管理面/模型选择多处调用，前端 `useProviderModelSelectOptions.ts`、`types/domain/providers.ts`、模型映射选择仍消费 `supportedApiProtocols`。
- 证据：后端 `providers/endpoint_modes.go:103`、`providers/catalog.go:435/1097`、`cmd/.../chain_catalog.go:392/757/851`、`business/settings/settings.go:236`；前端 `useProviderModelSelectOptions.ts:10/47/56/59/70`、`types/domain/providers.ts:194/256/265`。
- 状态：已确认（仍在用，不能按垃圾直接删）
- 分级建议：C 类（契约迁移未完成）——保留投影，待前端迁移 endpoint modes 后按 C03 收口；不是本轮可删项。

### T19 gateway `internal/openaicompat/doc.go` 域图过时（文档失同步，随 T1）

- 假设：`doc.go:9-13` 仍把 `openaicompatbridge` 描述为「cross-protocol conversion domain: request-body build matrix, response / SSE transform matrix, stream state machines, hosted-tool executor vocabulary」，并把 `openai-compatible-computer` 映射到该包的 computer adapter；这些能力已于 2026-11-07 退役。
- 证据：`doc.go` 原文；`openaicompatbridge` 目录只剩 aliases.go/doc.go/gemini_codeassist_unwrap.go；`Codex Responses转Chat协议转换设计.md` 头部退役声明。
- 状态：已确认；分级建议：A 类文档修复（随 T1 删除时同步更新域图）。

## 二、R1 文档契约摸底（子代理取证，文档原文可直接核对）

### D1 多个待办指针指向已不存在的编号（文档失同步，中置信）

- 假设：以下文档仍引用待办编号，但 `docs/待办与阻塞事项.md` 当前 9 条中已无对应条目，读者无法追溯：
  - `backend-go/README.md` L74 的 T187（`juhe_dataset.runtime_*` 表生产 DROP）
  - `docs/functions/升级兼容与迁移账本设计.md` L16 的 T119/T117c/T248
  - 同文件 L15 的 T84 B/C 剩余项
  - `docs/architecture/功能开发指导.md` L88 的 T66；`docs/functions/README.md` L15 的 T66（同号不同事项，见 D6）
  - `docs/functions/README.md` L10/L12/L14/L15 的 T68/T78/T222
- 证据：上述行号与当前待办清单逐条比对（清单仅 T264/T289/T214/W62/W53/C2/W55 等 9 条）。
- 状态：已确认（文档事实）；分级建议：A 类文档修复（删指针或补「已完成」结论），但需先核实对应事项真实状态，不能只删字。
- **处理（2026-12-04）**：已核实并回正可判定的指针——T253 对应 `protocols`/`protocol_endpoint_families` 已随 revision 38 退役（核心功能设计已改为已完成）；T187（`juhe_dataset.runtime_*` 生产 DROP）与 T88（生产库 11 张历史表清理）并入待办 T296 生产库核实；T233 对应演练场视频集下一版并入待办 T298；T84 残余与 T272/T273 并入 T295；T104/T180/T222/T68/T78/T277/T240 等发布验证类指针改为「原编号已失效，以发布记录为准」；D4（`CREATE SCHEMA` 口径）与 generic/一次性命令/注册表机制并入待办 T294。仍有历史文档（plans/bug/refactors）保留旧编号作为历史记录，不再作为现行指针。

### D2 AGENTS.md 与 2026-12-02 generic vendor 裁决冲突（文档矛盾，高影响）

- 假设：`AGENTS.md` 项目定位段仍写「十家真实厂商；未知厂商一律拒绝；用户不选协议」，但 2026-12-02 起管理面新建账户缺省为 `generic` 通用中转（revision 42 引入第 11 个 vendor，`generic_*` 三 preset 重新登记），`docs/architecture/架构总览.md` L5/L230 已按新裁决更新。
- 证据：`AGENTS.md`「项目定位」段 vs `docs/architecture/架构总览.md` L5、`docs/functions/供应商与上游协议面重构设计.md` §2.3；架构总览 L248 自身仍保留「账户必须归属十家真实 vendor_code」旧句，同文件内部亦冲突。
- 状态：已确认（文档矛盾）；**已回正（2026-12-04）**：按 2026-12-02 revision 42 `generic-vendor-seed` 现行裁决，更新 `AGENTS.md` 项目定位段与 `docs/architecture/架构总览.md` L35/L62/L99/L248/L321——十家真实厂商之外明确登记 `generic` 通用中转行（管理面新建账户缺省、Base URL 自填、三连接预设），`openai`/`hybrid`/`generic_http` 退役口径不变，未知厂商仍拒绝。

### D3 升级账本头部 SchemaRevision 落后于正文（文档失同步，低危）

- 假设：`docs/functions/升级兼容与迁移账本设计.md` L3 写「截至 2026-12-01 SchemaRevision=41」，正文 §6.4 L160-161 已写 revision 42；头部未同步。
- 状态：**已修复（批 1）**：头部已同步为 SchemaRevision=42。

### D4 全新安装是否需手工 CREATE SCHEMA 两处说法不一致（文档矛盾，中危）

- 假设：`backend-go/README.md` L24 要求「PG 先手工 CREATE SCHEMA 再执行 maintenance 命令」；升级账本 §8.3 L340 称「步骤 Apply 前统一 `CREATE SCHEMA IF NOT EXISTS`，全新库无需再手工」。
- 状态：**已回正（2026-12-04）**：实际行为是 `--ensure-schema` 建 business/dataset/usage/stats 四 schema；`upgrade` 对 j3a/j3b/account_balance 由 `EnsureTargetSchema` 自动 `CREATE SCHEMA IF NOT EXISTS`；只有直接调用 `--apply-*` 一次性命令才需手工 `CREATE SCHEMA`。`backend-go/README.md`、`docker/single-server/README.md` 与升级账本 §8.3 已按此边界补充说明。

### D5 一次性命令保留期口径自相矛盾（文档矛盾，影响 D 类退役）

- 假设：`PLAN-20261029T151306819Z` 多处写「按升级账本裁决，CLI 旗标保留到下一个 MAJOR」，但升级账本 §8.1/§8.2 原文是「割接/修复工具不属于升级路径，不入账本、不参与门禁」，全文无 MAJOR 条款。
- 证据：PLAN L149/L150/L152/L153/L158/L230；升级账本 L318/L325（`rg MAJOR` 在指定文档零命中）。
- 状态：**已裁决（2026-12-04）**：升级账本 §8.1 明确一次性命令保留/退役由命令自身生命周期决定，不设「保留到下一个 MAJOR」统一期限；旧 PLAN 该口径失效。

### D6 功能开发指导与 functions/README 的 T66 撞号（文档失同步，低危）

- 假设：`docs/architecture/功能开发指导.md` L88 用 T66 指「PG 造数重写」，`docs/functions/README.md` L15 用 T66 指「模型目录卡片化人工验收」；两处编号相同、事项不同，且当前待办均已无此号。
- 状态：已确认；分级建议：A 类文档修复（去编号或改为已完成说明）。

### D7 已退役桥接仍被设计文档描述为「现行实现」（文档失同步，中危）

- 假设：`docs/functions/OpenAI到Anthropic协议桥接设计.md` L297 仍写「现行 Go 实现位于 openaicompatbridge，请求构建在 bridge_request_*.go、SSE 在 bridge_stream.go」；这些文件已随 2026-11-07 跨协议桥退役删除，与 T1 死包同源。
- 证据：该文档 L297 与 `openaicompatbridge` 目录实际只剩 3 个文件（aliases.go/doc.go/gemini_codeassist_unwrap.go）对照；`Codex Responses转Chat协议转换设计.md` 头部已有退役声明，本文件缺。
- 状态：已确认；分级建议：A 类文档修复（加退役声明或移入历史索引）。

### D8 升级账本 §9.11 的存量库升级待办指针已过时（文档失同步，低危）

- 假设：`docs/functions/供应商与上游协议面重构设计.md` §9.11 末尾称存量库停写窗 upgrade「登记在待办清单」，但生产 26→38 全途经升级窗已于 2026-11-29 完成（升级账本 L180），待办清单已无该条目。
- 状态：已修复（2026-12-04）：删除过期待办指针，改为“生产 26→38 全途经升级窗已于 2026-11-29 完成”；升级账本 §8.3 的 `CREATE SCHEMA` 条件句同步改为 §20.3 已裁决口径。

## 三、R1 分域攻击假设

### R1-F 前端遗留入口与字段（已返回，2026-12-03）

覆盖结论：无死 API 模块（client.ts 36 个 namespace 均有消费方）、无路由僵尸（6 条 `menuVisible:false` 为 statsWorkspace 页签形态）、menuIcons 与路由差集仅 1 处。OAuth/generic_http/hybrid 的高频命中绝大多数是现役 fail-closed 拒绝文案；`generic` vendor 是 2026-12-02 现役通用中转能力，不报；`hybrid_scoring` 等历史来源常量是防历史数据混入的排除过滤，不报。

- H1｜`components/RuntimeAvailabilityAlert.vue` 整文件死组件（空 template、全仓 0 引用）｜**已修复（批 1）**，`eslint.config.js` 对应白名单同步删除。
- H2｜`layouts/menuIcons.ts:94` `/system-teams` 永不命中的图标死键（路由只有 `/my-teams`、`/authorization-teams`）｜A 类。
- H3｜`shared/providerProtocol.ts:111/119` `isMinimaxProviderCode`/`isQwenProviderCode` 全仓（含测试）仅定义行 2 处命中｜A 类。
- H4｜`shared/providerProtocol.ts:103/107/123` `isDeepSeekProviderCode`/`isGlmProviderCode`/`isGeminiProviderCode` 生产零调用，仅自测引用｜A 类（连带自测锚）。
- H5｜`shared/providerProtocol.ts:71/91` `isOpenAIProtocolProvider` 仅自测、`isGatewaySupportedProtocolProfile` 仅 regression 脚本引用｜A 类（连带自测/回归锚）。
- H6｜`shared/providerProtocol.ts:131` `preferredDefaultProvider` 死导出，现役为 :136 `preferredDefaultProviderCode`｜A 类（易误用的近似命名双函数）。
- H7｜`shared/formatters.ts:144` `formatLocalTime` 生产零调用，仅自测｜A 类。
- H8｜`shared/dateRange.ts:33` `isMonthKey` 生产零调用，仅自测｜A 类。
- H9｜`composables/useScopedDomainApi.ts:77` `useScopedAccountsApi` 生产零调用，仅自测｜A 类。
- H10｜`composables/useUsageStatsWindow.ts:99` `clearUsageStatsWindowCache` 生产零调用，仅自测与 regression 隔离脚本引用｜A 类（删除需同步 regression 脚本）。
- H11｜`views/usage-records/usageRecordCostDetails.ts:194` `'openai-compatible'` 历史 usage 兜底分支（后端现役只产 openai/anthropic/gemini）｜B 类：需先确认历史 `usage_records` 是否仍含旧值。
- H12｜`views/operation-logs/operationLogLabels.ts:42` `openai_oauth` 操作日志标签无现役产生点｜B 类：旧日志行展示兜底，需数据确认。
- H13｜`views/playground/PlaygroundVideoView.vue:1685-1697` `stripLegacyWorkbenchFields` 旧 IndexedDB 恢复记录的废弃字段剥离｜C 类：一次性本地数据兼容，退役期待定。
- H14｜`views/playground/videoSubmissionSnapshot.ts:1` 注释称「写入 IndexedDB」但实现仅 JSON 深拷贝｜A 类文档性修正。
- H15｜`shared/providerProtocol.ts:56-59/66-69` 5 个协议族常量生产零引用｜不动：契约完整性保留，置信低。
- H16｜`types/domain/*.ts` 约 40 个导出 type 生产零引用｜不动：前后端契约镜像有意全量保留，置信低。

### R1-C jobs 任务族残留（已返回，2026-12-03）

覆盖结论：jobs internal 28 包均有非测试消费方，无零导入死包；oauthrefresh 已不存在；usagespooldrain 为现役 usagewriter 溢出补偿；jobregistry 38 scheduled 条目与 schedule.go 32 键一一对应。`generic_*` preset 为 2026-12-02 现役通用中转批，与 AGENTS.md 十家厂商口径的张力同 D23。

- C1｜`cleanuprepo/dataretention.go:65` `usage_range_window_requests` 无运行时读写方，仅保留期清理空转（文档描述的登记→生成链路无实现）｜**已核实并处置（2026-12-04）**：生产 `juhe_stats.usage_range_window_requests` 存在但 0 行；`统计指标与分层聚合设计` 已改为「31 天钳制 + 预生成窗口/实时回退，登记表为预留空表」；清理规则已从 `dataretention.go` 删除（空表空转，无行为影响），表 DDL 保留为预留。
- C2｜`worker_runtime_state.go:57` 跨进程运行态沿用 `<ns>:oauth` Redis 键域（gateway 同键，单改会失联；旧哨兵前缀语义与命名背离）｜C 类（跨进程键契约，需同步改名或保留说明）。
- C3｜`worker_config.go:36` 注释称废弃总开关「仍在启动早期输出废弃告警」，实际无读取、无告警（启动器静默 delete）｜A 类注释回正。
- C4｜`main.go:396-400` `if j3bConfig.Enabled` 恒 false 死分支（LoadConfig 恒返回 Enabled:false），与「保留防御」注释矛盾｜B 类（删除或保留需裁决，涉及防御策略）。
- C5｜`worker_partial_jobs.go:27/34` `workerPartialJobGaps` 恒空，遍历循环为永不执行脚手架｜B 类（保留理由为 registry 翻转后收缩，可评估注册表驱动收敛）。
- C6｜`opsjobs/jitter.go:16-41` 被动调度抖动第三份私有实现（gateway 已收敛 platform schedulejitter，jobs 另有薄壳）｜**已收敛（2026-12-04）**：`opsjobs` 与 `accounttest` 两份逐字副本移除，毫秒语义策略单源落在 `shared/platform/schedulejitter/jitter_ms.go`（`WindowMS`/`OffsetMS`/`DelayMS`），两包仅保留薄封装；`schedulejitter`/`accounttest`/`opsjobs` 测试全部通过。
- C7｜`circuitstore/store.go:150` 熔断确认失败数归一化跨进程双实现 + Legacy=1 第三份常量｜B/C 类（跨模块不可 import，需共享契约测试锁齐）。
- C8｜`accountops/schedule.go:83` 可用性时间计划 JSON 解析三处镜像（jobs + gateway accounts + gateway apikeys）｜B/C 类（需契约测试或收敛）。
- C9｜`accounthealth/projection.go:1433` `framing_complete_neutral` 被注释定性为仅历史存量，但共享探针平台仍现役产出同值｜**已核实（2026-12-04）**：生产 `juhe_jobs.account_health_outcomes` 有 17,009 条该值历史行（observed_at 2026-10-30 01:21 ～ 2026-11-05 21:49 +08），处于 35 天保留窗边界附近（最旧行已进入清理判定范围）；accounthealth 读面仅做历史归一，共享 `accountquality`/`gatewayproto` 的同名枚举服务其他域，不构成矛盾。保留归一分支，待保留窗清空后再评估删除。
- C10｜`proxylatency/result_projector.go:225`、`taskruns/store.go:20-22`、`accounthealth/store.go:19-22` sqlite 退役残留的单值枚举 + 恒 false 门禁 + 零消费 `Mode()`｜**部分修复（2026-12-04）**：`taskruns.Store.Mode()` 已删除；其余 `StoreMode` 单值枚举与 `mode != StorePostgres` 门禁保留——配置结构、测试夹具与跨包 store 构造仍携带该字段，删除需跨包改形且不改变行为，登记为可读性债（C 类），不在清理批强制收口。
- C11｜`jobs/internal/datadir/datadir.go:6` 包注释仍列 usage spool/codex-context/chat-assets 三个已退役目录族；`worker_config.go:31` 同款｜A 类注释回正。
- C12｜`statsrebuild/statsrebuild.go:22` 注释宣称含 system metrics trend windows，jobs 内零命中（2026-10-14 已删该任务族）｜A 类注释回正。
- C13｜`worker_settings_crossprocess.go:18` 注释称「OAuth 跨进程 Redis 客户端」，实为 settings/账户状态版本用途｜A 类注释回正。
- C14｜`accounthealth/direct_input_reader.go:667` `OR a.schedulable = 1` legacy 行兼容豁免｜**已核实（2026-12-04）**：生产 `accounts` 未删除行 1568 条，`status='active'` 全部 `schedulable=1`（104/104），不存在 active+schedulable=0 legacy 行；`temporary_unavailable` 11 行亦全部 schedulable=1。谓词中的 recovery-status 豁免保留为策略（非 legacy 兜底），注释已改为策略表述，行为不变。

**修复状态（批 19/21/22，2026-12-04）**：C3/C11/C12/C13 注释已回正（批 6）；C10 的 `taskruns.Store.Mode()` 已删除，剩余单值 `StoreMode` 枚举与 `mode != postgres` 门禁保留（配置/测试夹具依赖，见 C10 条）；C1 已删除空转清理并回正文档；C6 抖动双副本已收敛到 `schedulejitter`；C9/C14 已按生产只读核实结论保留分支并回正注释；C2/C4/C5/C7/C8 未处置（结构债，见 T295）。

**修复状态（批 1/8/9）**：E4 随批 1 删除；E5 整包 31 文件随批 8 删除；E8 `jsonenc.WriteJSON` 与自测、E9 三个无主域常量随批 9 删除。

### R1-E shared 平台重复封装（已返回，2026-12-03）

覆盖结论：42 个 platform 包均有 import；无完全零引用包。H4（openaicompatbridge）已在批 1 删除；H5 与 R1-B B7 相互独立确认零导入，已在批 8 删除。

- E1｜`timefmt/rfc3339.go:21` 与 jobs `statsagg/rfc3339.go`、gateway `gatewayanthropic/rfc3339.go`、`openaicompatcore/timeutil.go` 共 4 份 `ParseRFC3339Instant`｜**已修复（2026-12-04）**：三处调用方改为一行委托 `timefmt.ParseRFC3339Instant`，实现单源保留在 `timefmt`；语义分歧以 `timefmt` 的严格日历校验/毫秒保留为准。
- E2｜`openaicompatcore/timeutil.go:24` 与 timefmt 有真实语义分歧：小数位丢弃 vs 保留毫秒｜**已修复（2026-12-04）**：随 E1 收敛到 `timefmt`，`openaicompatcore` 不再保留第二份解析实现。
- E3｜`usagewriter/rfc3339.go:21` 3 个一行转发 + `daysInMonth` 仅测试直测｜**已修复（2026-12-04）**：删除 `usagewriter/rfc3339.go` 转发壳，消费方直连 `timefmt`；`daysInMonth` 与对应表测试删除。验证：`usagewriter`、`statsagg`、`gatewayanthropic`、`openaicompatcore` 测试通过，全仓测试编译通过。
- E4｜`openaicompatbridge` 整包零导入｜**已修复（批 1）**。
- E5｜`openaicompatstorage` 整包零导入（2026-11-09 不再装配）｜**已修复（批 8）**：31 个跟踪文件删除，gateway build 通过；`internal/openaicompat/doc.go` 同步为历史记录。
- E6｜`chain_compose.go:726` 生产不赋值 compat，`chain_v1.go` compat 派发与 401 预熔断计数不可达（约 180-400 行）｜B 类（R1-B B6 同源；删除需连同 4 个 cmd 测试重构）。
- E7｜`openaicompatcore` 除协议族常量与 `NormalizeEndpointFamily` 外，导出面唯一消费方是已删死包/测试（约 400 行）｜C 类（需区分共享现役能力与存储死面后收敛）。
- E8｜`jsonenc.WriteJSON` 全仓零引用；`EncodeJSON` 仅 1 消费方且收敛目标已回退｜A 类候选（删 `WriteJSON`；`EncodeJSON` 保留）。
- E9｜`rediscfg` `DomainCache`/`DomainRouting`/`DomainSpeedFirst` 生产零消费｜A 类候选（删无主常量，确认无文档契约引用）。
- E10｜`contracts` 项目标识/版本/计数/指纹整簇零消费（`ArchitectureVersion`、`ProjectID`、`RegistryFingerprint`、`ComboDriverCounts` 等）｜B/C 类（契约镜像可能是发布工具预留，需确认后再删）。
- E11｜`usagepricing/catalog.go:283` legacy mode 反推两份同语义实现（与 gateway `chain_catalog.go` 同优先级）｜B 类（双改风险，需 golden 锁齐）。
- E12｜`schemagate.EvaluateWithState` 包外仅测试引用｜A 类候选（可降为包内函数）。
- E13｜`mockupstream` 29 个引用文件均为测试，零生产导入｜观察项（测试替身定位，不是垃圾）。
- E14｜`upstreamcatalog` 常量包外零引用（包内默认值）｜A 类候选（降为包内常量）。
- E15｜`pgcfg` 读取的 `PGPASSWORD/PGAPPNAME/POSTGRES_PASSWORD` 不在 configregistry（drift 只收割 `JUHE_AI_*`）｜观察项（登记范围缺口，非废弃变量）。
- E16｜`gateway/internal/accountmodel` 别名/转发层与 `accountstest` 直连 platform 并存｜B 类（兼容转发层收敛，弱）。

**修复状态（批 14/18，2026-12-04）**：platform `golangci-lint unused` 非测试文件清零，删除 7 个死符号（accountquality 死字段、mockupstream 死字段、billing 死函数、exactkeyprobe 仅含死常量的 `config.go`）；contracts 重扫亦清零。E12/E14 仍为可读性项；E1-E3 已在批 18 收敛到 `timefmt` 单源；E10/E11/E16 未处置。

**修复状态（批 7/9/10/15-17，2026-12-04）**：B11 `schedulejitter` shim 已删除（6 个消费方直连 platform 包，jobs build/test 通过；顺带修正 proxylatency 的 glm 默认档案测试漂移）；B13 死枚举、B14 冗余 switch、B15 OAuth 取值表注释已回正。批 13 删除 B1 的零引用 `openAIResponsesCompactPattern` 单项；批 15-17 完成 B1-B4（OAuth 归一/适配死链与 headerpolicy）、B6（compat 派发链）、B12（退役列投影），详见对应条目的修复状态。

### R1-B 网关主链包装层（已返回，2026-12-03）

覆盖结论：确证可回收按收益排序：openaicompatstorage 垂直（约 5-6k 行零装配）> OAuth codex 归一/头投影/错误链（约 1k 行）> compat 派发与计数队列（约 400 行）> 桥接层死段与别名层；熔断 sha1/lua 已收敛，账户 Key 池厂商白名单是已接受决策。

- B1｜`gatewaydispatch/gatewayoauthcodex/oauthnormalizer.go`、`oauthadapter.go` OAuth codex 归一/适配出口生产死链（约 800 行不可达）｜A 类（需确认无动态引用后删除）。
- B2｜`gatewaydispatch/gatewayoauthcodex_bridge.go:163-209` 13 个转发包装中 12 个生产零调用｜A 类（随 B1 收敛）。
- B3｜`gatewayupstream/headerpolicy.go:163/177` 官方 OAuth 客户端 header 白名单成死链｜A 类（随 B1）。
- B4｜`gatewaypreauth/errorresponse.go:150` Codex 适配器错误渲染分支不可达（错误类型仅由 B1 死链构造）｜A 类（随 B1）。
- B5｜`gatewaydispatch/grok_fallback.go:105` xAI CLI 403 回退依赖已退场 OAuth 头投影｜B 类（推断不可达，需复核下游伪造头场景）。
- B6｜`cmd/juhe-ai-gateway/chain_openaicompat.go` + `chain_v1.go` compat 三族派发与 401 预熔断计数机器生产死（compat 恒 nil，约 400 行）｜A 类（需确认测试依赖后整块退役）。
- B7｜`internal/openaicompat/`（doc.go + openaicompatstorage 约 5-6k 行）整垂直零装配零生产 importer，`Deps.Mount` 无调用方｜C 类结构债（最大单块；需先确认 /v1 files/vector_stores 是否产品面保留）。
- B8｜`gatewaycircuit/suppression.go:241/364/608` 本地账户抑制写面退役但状态机保留（自述为 cmd 测试编译保留）｜B 类（删除需连同 cmd 测试重构）。
- B9｜`chain_dispatch_recoverable_wait.go:14-16` G11 等待接线为休眠抑制机制服务，生产不可达｜B 类（登记过的休眠能力）。
- B10｜`shared/platform/schedulejitter` vs `jobs/internal/opsjobs/jitter.go` vs `gatewaycircuit/jitter.go` 抖动三份实现｜**已收敛（2026-12-04）**：`opsjobs`/`accounttest` 逐字副本与 `gatewaycircuit` 的窗口/偏移/延迟算法统一委托 `shared/platform/schedulejitter` 毫秒 API；`gatewaycircuit` 旧实现 `min` 先于减法导致正向偏移被压成 0→1，收敛时按对称语义修正为 +w 上限并更新 `w9e` 断言（行为修正，低风险）；gatewaycircuit/schedulejitter/opsjobs/accounttest 测试通过。
- B11｜`jobs/internal/schedulejitter/jitter.go` 纯一行转发 shim 包（3 函数）｜A 类（5 个消费方直 import platform 后删除）。
- B12｜`chain_accounts.go:184-192` + `chain_accounts_secret.go:205-217` 已退役列过渡零值字段仍携带读取｜A 类（注释自述同批退役）。
- B13｜`gatewaydispatch/candfilters.go:46-48` 死枚举 `ModelSkipReasonUnsupportedMapping`（零产生零引用）｜A 类候选（删除前复核审计历史行过滤）。
- B14｜`gatewayruntimecache/types.go:51-62` `NormalizeRouteStrategyMode` 冗余 switch（两臂均 return value）｜A 类机械简化。
- B15｜`gatewaydispatch/historypreppolicy.go:41-54` 注释仍载已退役 OAuth 取值表｜A 类注释回正。
- B16｜`gatewaydispatch/gatewayupstream_bridge.go` + `gatewayoauthcodex_bridge.go` REFACTOR-0006 门面桥约 550 行（OAuth 段全死，活段仅保持 import 前缀）｜C 类结构债（T14 同源）。

**修复状态（2026-12-04 OAuth 归一/适配死链批）**：B1-B4 已完成。删除 `gatewayoauthcodex/oauthnormalizer.go`（566 行）、`oauthadapter.go`（202 行）、`errors.go`（78 行）与 `version_override_outbound_test.go`；保留的 history sanitizer hook 类型移入 `historysanitizer.go`，GPT 覆盖类型/克隆 helper 移入 `types.go`；`gatewayoauthcodex_bridge.go` 只保留活面（sanitizer hook、builtin tools、GPT overrides、测试可见 wrapper）；删除 `gatewayupstream/headerpolicy.go` 整文件及 bridge 中 `IncomingHeaders`/`OfficialOAuthClientHeaderProfile`/`CopyOfficialOAuthClientRequestHeaders`/`HeadersToObject`/scoped-header 判定与白名单；`gatewaypreauth/errorresponse.go` 删除 `CodexAdapterValidationError`/`CodexAdapterErrorMarker` 分支，只保留 `GatewayRequestValidationError` 渲染。验证：gateway `go build`、`go test ./internal/gatewaydispatch/...`、`./internal/gatewaypreauth`、`./cmd/juhe-ai-gateway` 全绿；全仓 `go test -run '^$' ./...` 编译通过。
**修复状态（2026-12-04 B6）**：`chain_openaicompat.go` 整文件删除（compat mux/dispatcher、scope resolver、`bearerTokenOf`、`chainCompatFamilies`、404 writer），同步删除 4 个 compat 测试文件并从 `chain_v1.go`/`compose.go` 移除恒 nil 的 compat 装配与 401 预熔断计数；`compose.go`/`gatewaychain.go`/`w1_routing_arms_test.go`/`w2_assembly_tail_test.go` 注释回正。验证：gateway build 与 cmd 包测试通过。
**修复状态（2026-12-04 B12）**：删除 `chain_accounts.go` 的 `ProviderProtocolProfileID`/`ClientCompatibility`（含 `resource_*` 两列）候选窗口投影与 `chain_accounts_secret.go` 的死回退/恒同值分支；协议档案身份改为只从 `ConnectionPresetCode` 经 `contracts.PresetProfileID` 派生，账户侧兼容性固定 `openai_standard`（请求级兼容画像由 API Key `requestClientCompatibility` 承载）。相关 cmd 测试同步。

**修复状态（批 7/9/11/15/19，2026-12-04）**：A1 已删端点注释与空转测试已清理；A2/A4/A5/A11 已删除；A13 aipublic 6 个死包装、A14 5 个零散死符号已删除；A6 随 B12 收口；A15 的 dead 校验函数已删除。A3/A8/A9/A16/A17/A18 已逐条核实并明确保留（证据见各条），不再作为清理对象。
### R1-A 管理面兼容残留（已返回，2026-12-03）

覆盖结论：14 个聚焦包全量 rg + 关键文件精读；M11 路由前端均有调用者；未发现已删物理列被实际 SELECT/写入（H6 为恒空投影 shim）。

- A1｜`accounts/m11_reads.go:3`、`m11_routes.go:39-47` 已删端点 `GET /{id}/oauth-reauthorization-context` 残留注释；3 个测试按不存在路由空转绿｜A 类（注释回正 + 测试清理）。
- A2｜`accounts/m11_routes.go:475-479` `containsStatusChanged` 死函数靠 `var _ =` 保活，仅自证测试｜A 类。
- A3｜`accounts/test_dispatch_routes.go:852-857,880` 草稿白名单仍收 `"type"` 键但无读取（旧客户端兼容已成空操作）｜A 类。**保留（2026-12-04 核实）**：前端 `accountDraftTestPayload.ts` 仍发送 `type: 'api_key'`，该键是现行草稿测试请求体的一部分；删除白名单键只会让请求体与白名单漂移，无清理收益。
- A4｜`accounts/protocol_context.go:164-170` `vendorDefaultBaseURL` 生产零调用，仅自测｜A 类。
- A5｜`accounts/m11_routes.go:334` `multiKeyBalanceQueryMessage` 零引用｜A 类。
- A6｜`accounts/client_compatibility.go:95-110` 等：物理列已 DROP，读取面恒投影空串，normalize 分支不可达；`clientCompatibility` 扫描后未读｜B 类（需按契约文档确认投影 shim 是否仍为前端字段占位）。**已按 B12 收口（2026-12-04）**：`chain_accounts_secret.go` 不再读退役列，账户侧兼容性固定 `openai_standard`；`normalizeOpenAIAccountClientCompatibility` 仍按协议面 + 厂商派生（gpt responses 面 → `codex_responses`，其余 `openai_standard`），是现行投影逻辑而非死分支。
- A7｜`providers/fix_listitem_peak.mjs` 一次性 codemod 脚本入库（目标改动已落地，pattern 失配）｜A 类（删文件）。
- A8｜`providers/store.go:115-133,342` `ProtocolProfiles` 恒空、`ParentCode`/`BaseURL` 无赋值，DTO 仅为前端未迁移键保留｜B 类（需前端契约迁移完成确认）。**保留（2026-12-04 核实）**：前端模型选择仍消费 `protocolProfiles` 与 `parentCode` 键，后端恒空投影是现行前端契约占位，迁移完成前删除会破坏页面。
- A9｜`accountscore/credentials.go:29-30` `upstreamModel`/`upstreamEndpointFamily` 恒等于 target 字段，前端无此二字段｜B 类（API 回显清理，需契约确认）。**保留（2026-12-04 核实）**：账户导入 v1 兼容路径仍读写 `upstreamModel*`/`upstreamEndpointFamily` 键，属于已登记的导入兼容契约。
- A10｜accounts 四个 subdomain bridge 门面约 148 项生产死转发（transfer 65/test 49/runtime_reset 25/balance 9）｜C 类结构债（T14/T15 同源，需专项裁决）。
- A11｜`authz/store.go:92-96` `reconcileMu`/`reconcileCursor` 孤儿字段与失同步注释｜A 类。
- A12｜`settings/store.go:386,1406` 统计时区探针死代码｜**已修复（批 3，T7）**，复核一致。
- A13｜`aipublic` 死包装簇：`assertProviderCodeEnabled`、`emptyGroupTarget`、`ensureCtx`、`jsonMarshal`、`ptrToNullString`、`nullStringText`｜A 类候选（部分仅自测引用，需逐个确认）。
- A14｜`apikeys/store.go:84`、`routestrategies/config.go:325`、`schedulingpreferences/core.go:210`、`groups/store.go:1447`、`groups/super_members.go:400` 零散死符号｜A 类。
- A15｜`authz` 死符号簇 15 项，含 `validateAuthorizationExpiresAtForWrite` 无调用（潜在校验缺失疑点）｜**已核实并清理（2026-12-04）**：创建走 `validateAuthorizationCreateExpiresAt`，延长/缩短按设计 §5.3/§5.4 在 `ExtendOffer`/expire 路径内联校验（晚于当前时刻、延长晚于现值、缩短早于现值），`validateAuthorizationExpiresAtForWrite` 无生产调用、属 Node 移植遗留；删除该函数及 `TestW11AExpiryForWriteArms`，`authz` 测试通过。
- A16｜`aipublic/accounts.go:379/791-793` add 接受 `protocolFace` 而 update 不接受｜B 类（需契约文档确认是否有意不对称）。**保留（2026-12-04 核实）**：`docs/functions/接口契约与权限矩阵.md` 明确 PATCH 不接受协议面（协议单选后协议面不可变更），不对称是现行契约。
- A17｜`modelcheckowner/business_source.go` 4 个 J3b 凭据解密包装生产未用（OAuth 时代残余）｜B/C 类（误删可能破坏存量解密，需先核 runtime 链与 BUG-0308 保留项）。**保留（2026-12-04 核实）**：解密包装属于存量凭据读取的兼容面，`modelcheckowner` 的 J3b 运行链仍可能消费；无删除证据，保留并登记观察。
- A18｜`groups/options.go:577,751` `legacy_group_provider_field` 400 分支前端已不再发送｜B 类（外部直调防御，可裁决保留）。**保留（2026-12-04 核实）**：该分支是外部直调旧字段时的显式 400 防御，文档已登记为现行错误契约；前端不再发送不构成删除理由。

**修复状态（批 6/10）**：M1-M5 注释/文档已回正（步骤数 12→28、codex 覆盖点与幽灵 DDL、厂商数 9→10+generic、BUG-0349 清退状态）。M6/M7 仍待裁决或另行实现。

### R1-D 迁移工具与 schema 残留（已返回，2026-12-03）

覆盖结论：18 个 maintenance internal 包均有非测试 import；现有 schema 非测试源仅 2 条破坏性 `DROP TABLE`（B08/B09 口径），0 条 DROP COLUMN；退役对象无 CREATE；28 步与 SchemaRevision=42/golden 三方一致。

- M1｜`upgradepipeline/pipeline.go:3-4` 头注仍写「12 个具体步骤」，实际 28 步｜A 类注释回正。
- M2｜`mockdata/domain_chat_codex_modelcheck.go:14-15` 覆盖点仍列已退役 codex context 三表｜A 类注释回正。
- M3｜同文件 :26-28 引用已不存在的 `pg_schema_chat.go`/`pg_schema_codex_context.go` 与退役 env｜A 类注释回正。
- M4｜`schema/pg_seed.go:3` 写「vendors（9 真实厂商）」，实际 10 真实厂商 + generic｜A 类注释回正。
- M5｜`docs/bug/README.md:32` BUG-0349 尾注仍写「派生表待退役命令清退」，runbook 显示已清退｜**已核实（2026-12-04）**：生产 `juhe_business` 无 `account_name_search_terms`/`account_name_search_documents`/`account_list_availability_projection_search_terms`，投影索引无 `search_index_complete` 列，无 `account_list_availability_name_search_dirty_trigger` 函数；BUG-0349 清退完成，文档尾注已在批 14 回正。
- M6｜`upgradepipeline/pipeline.go:1043-1045` `validateRegistry` 只查 revision 重复、不查 step_id 重复｜**已修复（2026-12-04）**：`validateRegistry` 增加 step_id 唯一校验（重复时报告两个 revision），`TestValidateRegistryRejectsBrokenRegistries` 增加重复 step_id 红灯用例；当前 28 步注册表无重复，测试通过。
- M7｜`seed_menu_visibility.go` T262 一次性命令无生产执行留档、无退役判据｜**已处置（2026-12-04）**：生产 2026-11-30 执行（收窄谓词后 written=66 / skippedNoUsage=94，重跑 written=0）；`seed_menu_visibility.go`、用户菜单设计 §11.3、单机 README 已补执行留档，命令保留为幂等重建工具。

**修复状态（批 14/21，2026-12-03/04）**：maintenance `golangci-lint unused` 非测试文件清零，删除 18 个死符号（含退役 codex mock 资产函数簇）；M1-M6 已处置（M5 于 2026-12-04 生产只读核实清退完成）；M7 已补生产执行留档并明确保留为幂等重建工具。

### R1-G 部署配置与脚本残留（已返回，2026-12-03）

**修复状态（批 5/21）**：G1/G2 文件已删除；G3/G6/G7/G8/G9 注释与文档已回正；G4/G5 配置注册表已修正（drift 测试通过）；G11 4 张截图已删除；G12/G13 package.json 悬空项已删除；G14/G15/G16 `.gitignore` 死规则已删除。compose 的 jobs `JUHE_AI_LOG_DIR` 注入一并移除（jobs 零读取）。G10 已按 T297 处置（2026-12-04），G17 已修复。

覆盖结论：compose 无 Node 服务/3307 端口/Node 进程名；`docker/cluster` 为明确保留的打底能力，未列为垃圾；维护子命令与 README 列举一致；跟踪生成物与个人文件需裁决。

- G1｜`scripts/assert-migration-version-compatibility.ps1` Goose 时代僵尸脚本（全仓 0 调用，指向的 `backend-go/db/migrations` 已不存在，升级账本设计 :705 明文已删）｜A 类。
- G2｜`docker/postgres/init/001-extensions.sql` 旧 K3s/Harbor compose 的 PG init 残留（全仓 0 引用，single-server 无该挂载，扩展改由 command + 手工 CREATE）｜A 类。
- G3｜`docker/README.md:5` 称 `Dockerfile.go-project` 已删，但文件仍被跟踪且 regression 脚本活跃读取｜A 类文档回正（改 README，保留文件与测试）。
- G4｜`configregistry/entries_gen.go:75` 仍登记已删 env `JUHE_AI_OPENAI_COMPATIBLE_FILES_ROOT`（全仓无 Getenv，仅注释字面量）｜A 类（删注册项，核查 drift 测试）。
- G5｜`entries_gen.go:70` `JUHE_AI_LOG_DIR` 归属 jobs 漂移（jobs 非测试源零读取）｜A 类（Process 改 `["gateway"]`）。
- G6｜`docker/single-server/compose.yml:238-241` jobs 注释仍按已退役 F1 索引器写理由｜A 类注释回正。
- G7｜`docker/single-server/deploy.sh:711/714` 发布后验证标签仍提 spool 同源 + drain 断言（同文件 :12-13 自述已删）｜A 类标签回正。
- G8｜`deploy/README.md:24` 仍称 jobs 承载 F1 索引与 F2 表监控、进程内 grep｜A 类文档回正。
- G9｜`docker/single-server/compose.yml:3` 头注释对照已删除的 `docker/compose.yml`｜A 类注释回正。
- G10｜`gui-test-screenshots/rev33/*.png`（47 个）与 `output/` 个人媒体/测试产物入库｜**已处置（2026-12-04）**：47 张 rev33 截图与 2 张 playwright 产物删除；4 个个人媒体移入 `.local/repo-artifacts-removed/` 后从工作区删除；`reports/perf-baseline-20260918/README.md` 与其 gitignored `.prof` 证据保留（被性能结论与重构-0008 引用）。
- G11｜`resources/images/{admin,aiuser,home,statistics}-page.png` 4 张零引用截图｜A 类候选（删除前复核引用）。
- G12｜根 `package.json:40` script `test:provider-auth-account-capability` 指向 frontend 不存在的同名脚本｜A 类（删悬空 script）。
- G13｜根 `package.json:70` `"main": "index.js"` 指向不存在文件（Node 时代元数据）｜A 类。
- G14｜`.gitignore:62` 指向旧布局 `backend-go/docker/single-server/build/bin/`；`backend-go/docker/` 为空壳本地目录｜A 类（删规则/空目录）。
- G15｜`.gitignore:40` 忽略已删除的 `juhe-ai-runtime-log-indexer` 二进制｜A 类。
- G16｜`.gitignore:15` 白名单例外指向不存在且未跟踪的 `reports/perf-limit-report-2026-05-17.json`｜A 类。
- G17｜`scripts/start-go-project.mjs:52` 等三处容量白名单仍含已退役 env 前缀（行为是过滤放行，非缺陷；三副本漂移风险）｜**已修复（2026-12-04）**：`scripts/start-go-project.mjs`、`deploy/start.sh`、`deploy/start.ps1` 三份容量白名单同步移除 `JUHE_AI_USAGE_SPOOL_*`（T188 网关直投 PG）与 `JUHE_AI_*_WORKER_REPLICAS`（Go 侧零读取）；`bash -n deploy/start.sh` 与 `release-go-project-launcher-regression.mjs` 通过。

**修复状态（批 10）**：D9-D12、D16-D19、D21-D22 已按代码/golden 回正（jobregistry 46 条、registry 23/45/72、moonshot 补列、revision 40 加法步骤、破坏性语句动态 2、命令清单注记、两个 plans 状态）；D13-D15 头部/索引状态同步。D20（生产库表）与 D23（generic 口径）仍待裁决。

### R1-H 文档契约一致性（已返回，2026-12-03）

覆盖结论：账户/分组/策略路由/调度偏好四面契约与代码一致；部署指南与单机 README 的 revision/env/命令口径已同步到 42。失同步集中在计数快照、升级账本内部矛盾、plans/README 状态过期。

- D9｜`docs/architecture/架构总览.md:41/284` jobregistry 计数过期（文档 48/33/15/41/2/1/4；代码实测 46 条 = 32 scheduled + 6 localqueue + 2 ipcqueue + 2 controlipc + 4 maintenance，GoWired 37 / GoOwnedElsewhere 3 / GoEliminatedByDesign 1）｜A 类文档回正（以 registry 代码为准）。
- D10｜`docs/functions/README.md:17` 单 mode 组合数写 60，测试与另两份文档写 72｜A 类。
- D11｜`架构总览.md:83` preset/组合计数写 20/37，核心功能设计与测试为 23/45/72｜A 类。
- D12｜`供应商与上游协议面重构设计.md:25` §1 定案表 vendor_code 漏 moonshot（同文档 §1.1 已列十家）｜A 类。
- D13｜`架构总览.md:7` 连接器批状态仍写 P6 迁移/发布待授权，待办 T199 指针与升级账本显示已完成｜A 类（状态回正，生产发布事实另见 D14）。
- D14｜`docs/plans/README.md:14` 多节点计划索引写进行中，计划正文写已完成｜A 类。
- D15｜`docs/plans/README.md:24` SQLite 退役计划索引写实施中，正文/架构总览显示已收口｜A 类。
- D16｜`升级兼容与迁移账本设计.md:3` SchemaRevision=41（正文已 42）｜**已修复（批 1）**；本 R1-H 复核再次确认一致。
- D17｜`升级兼容与迁移账本设计.md:177` revision 40 被写成「纯 DDL 空号无步骤」，实际已注册 `accountProtocolFaceStepID` 步骤｜A 类。
- D18｜`升级兼容与迁移账本设计.md:373/410` `destructiveDDLStatements` 写 12，实际动态 `PostgresDestructiveStatementCount()` 当前 2｜A 类。
- D19｜`升级兼容与迁移账本设计.md:26/66/478` 「14 个一次性命令」未计入后续新增子命令｜A 类（以 main.go 分发为准重写计数/映射）。
- D20｜`架构总览.md:37` `gateway_model_catalog_snapshots` 保留声明在仓库内无落点（生产库未验证）｜**已核实并回正（2026-12-04）**：生产库 `pg_class` 全 relkind 无该表（任意 schema），仓库代码零引用；架构总览 L37 已改为「已退役（代码零引用，生产库无该表）」。
- D21｜`docs/plans/README.md:59` Codex OAuth 账户模型映射计划「待开始」载体已随 OAuth 退场消失｜A 类（状态改退役/删除条目需 owner 确认）。
- D22｜`docs/plans/README.md:12` 账户亲和计划「待发布（T199）」指针已随待办删除失效｜A 类（状态回正，发布事实另证）。
- D23｜`架构总览.md:62/99` 仍称只有十家真实厂商，未覆盖 2026-12-02 `generic` 正式行（与 AGENTS.md D2 同源冲突）｜**已回正（2026-12-04）**：与 D2 同批更新，L62/L99/L35/L248/L321 均登记 `generic` 通用中转行；`AGENTS.md` 同步。

### 其他分域

（R1-A/B/C/D/E 角色返回后追加）
