# 调度实施验收记录（2026-12-15）

<a id="repair"></a>
## 三阶段修复与复验

**T375–T380 六项修复在本地与授权 dev 范围内完成。** 两个升级反例通过，来源 IP 批读和账户行缓存率完成定向回归。重试预算基础与扩展验收均通过，测试隔离库已回收。前端类型检查仍受 [T381](../待办与阻塞事项.md#t381) 阻塞。未进行生产验证。

本轮以 `~/shenbianyun/juhe-ai` 的 `master` 提交 `ed7c38bd7` 加已有的 87 个本地变化为起点。验收时改动仍在本地工作区，未部署。提交和推送状态以 Git 记录为准。早期“未通过”结论和原始反例保留在下方。

| 阶段 | 工作 | 结果与复验入口 |
| --- | --- | --- |
| 一 · 升级状态 | T375 来源回避 | 新写、排序、成功清理只访问 `entry:transport-v2:`。旧 502 样本留在旧键自然过期。两条旧样本和新旧混合样本验证均由红转绿。 |
| 一 · 升级状态 | T376 共享桶 | 缺格式版本的旧记录保留原截止时间。新版自动桶允许成功恢复。验证旧显式期限、叠加、滚动旧写、全命中旁路、到期与 CAS 重读，见[错误链路](../functions/网关错误处理完整链路.md)。 |
| 二 · 性能 | T377 来源回避读取 | 按最多 64 条 GET 分批，缺来源不读取。复现方式及测量边界见[来源 IP 批读基准](../reports/来源IP回避批读基准报告-2026-12-15.md)。 |
| 二 · 展示 | T378 用量分析 | 普通与显选范围补足写缓存差值，按有效来源的连接协议计算行比例。桌面和移动端同用 `cacheReadRate`，全局摘要继续原口径。 |
| 三 · 交接 | T379 状态与实验材料 | [历史计划](deep-dive-review-调度新旧基线-20261215.md)区分首轮调度旧号和当前项目待办，重试报告保留脱敏明细与复算方式。 |
| 三 · 环境 | T380 dev 初始化 | 建库先注册回收，完整 DDL 与 seed 分开计时。基础与扩展命令分别运行，见[后端测试分层规则](../develop/后端测试分层规则.md)及[重试报告](../reports/调度重试预算对照实验报告-2026-12-15.md)。 |

### 升级与回退

IP 新键不会继承旧键里的有效传输样本，首个窗口需重新积累。回滚到旧版时仍可见未过期的旧键。共享桶不能整体切换空命名空间。旧格式无法区分自动和显式避让，新版保守保留至原期限。混跑时旧版写入按原有规则执行。全程不清空共享 Redis。

### dev 初始化取证

在 dev 独立空库用 pgx 查询追踪器仅采集耗时。25 次 `SELECT 1` 往返中位数 5.08 ms。完整 `EnsurePostgres` 的 685 项 DDL 加上建 schema 和形状检查，共 692 次调用，合计 31.76 秒，零调用错误。单次 P50 为 37.39 ms，P95 为 89.47 ms，最长 974.90 ms。按连续 100 次划分，各段总耗时为 7.19、3.38、6.31、4.03、3.99、4.72、2.13 秒，最后一段 92 次。旧 30 秒覆盖整个准备函数，累计耗时已可单独解释超时，无法从此分离服务端和网络各自的耗时。

仅验收夹具的整库建表改用 90 秒上限，seed 仍为 30 秒。未变更生产初始化、通用库管理时限或业务尝试上限。低预算组断言、销毁网关、回收临时库后再启动高预算组。包级强制终止仍可能阻断清理，需要独立核对临时库。

### 修复后定向验证

以最终实现为准。下表列顶层用例，重复复跑和子用例不累加。耗时包含命令启动开销。

| 项目 | 已复现的问题与复验结果 |
| --- | --- |
| T375、T377 | 旧 HTTP 样本独立触发、与新传输样本混计均已隔离。批读中断曾使未读的 3 条或部分读取中的 1 条有效记录被删除。修复后先检查整批和每条命令，遇不完整批次不做删除，保留已知首错。最终包内 133 通过、6 跳过（外部并发及策略库用例），21.01 秒。另用驱动钩子模拟重试中断后已成功命令被补填截止错误，复现 `context deadline exceeded` 掩盖 `WRONGTYPE`。修复后批次错误只作为回退，6 个目标测试复跑通过，1.92 秒，含 7 种不完整批次。 |
| T376 | 复现旧期限提前清除及 300 秒被较短策略覆盖。补上格式识别后，包内 158 通过、0 跳过，5.89 秒。故障注入按实际调用调整至批读入口，保留原错误断言。 |
| T377 性能 | 130 个冷候选、有来源、每次往返额外模拟 1 ms，完整预检的来源读取从逐键 130 次变为 3 批，三轮 P95 中位数 177.0 → 6.285 ms。无来源两者均零读取。每轮 30 个样本。1 个候选、无额外延迟时 0.0655 → 0.084 ms，有少量固定开销。该基准使用 miniredis 和受控依赖，不能外推线上请求 P95。 |
| T378 后端 | 修复前普通与显选行的缓存写量均为零。修复后 DeepSeek Messages 的 20 万普通输入、10 万缓存读、70 万缓存写得 10.0%，同值 OpenAI 为 50.0%。纯函数 1 项含 8 个边界子例通过，1.12 秒。dev 独立 PostgreSQL 的 7 项通过，20.22 秒，含非零前日锚点、授权来源、调用方范围、删除占位、分页和趋势。 |
| T378 前端 | 2 项模板与口径测试通过（0.70 秒），供应商展示和渐进加载回归通过（0.39、0.32 秒）。没有做浏览器走查。历史聚合未按协议分桶，按当前有效连接解释，缺失时沿用启发式，无法还原跨协议混合历史。 |

**单独未通过项**　`pnpm typecheck` 退出 2（32.14 秒）。`src/theme/codemirror.ts:3` 无法解析 `@lezer/highlight`，`src/views/stats/statsChartOptions.ts:203–207` 的 `triggerOn` 与类型声明不符。两处文件本轮均未改，缺少改前执行记录，详见 [T381](../待办与阻塞事项.md#t381)。

### dev 预算复验与跳过条件

在授权的 dev 环境以真实 gateway、maintenance 和本地模拟上游执行。预算 1 与 64 的对照首次恢复后通过，用时 575.51 秒。将断言移入各自子用例、增加缺失与重复场景检查后再次通过，用时 550.30 秒（命令 557.95 秒）。两次实测均额外挽救 4/4 个后续场景，总出站 5 → 10。两轮独立数据库均已核对回收。

随后补测外部依赖授权门。当仅开启两项场景开关时，原来两组子用例跳过，父用例误报通过。把现有授权检查前移到基础用例父级后，以下命令复跑用时 1.35 秒，返回顶层 `--- SKIP: TestPhase3RetryBudgetIncrementalSuccess`，不创建子用例。此项只验证跳过条件。已授权的对照结果取自前移检查前的复跑。预算、场景及断言未随授权门调整。工作目录同下。

```sh
JUHE_AI_TEST_EXTERNAL=0 JUHE_AI_E2E_FULLCHAIN=1 JUHE_AI_E2E_PHASE3=1 \
  go test -mod=readonly -p 1 -count=1 -timeout=60s -v \
  -run '^TestPhase3RetryBudgetIncrementalSuccess$' ./cmd/juhe-ai-gateway/acceptance
```

测试日志需要保留当前预算组的完整明细。用临时 Go overlay 在外部依赖关闭时构造两组五条正常样本，两组独立断言通过。另将预算 64 首条出站数改为 7 以触发失败。原验证只输出 1 条，拆开记录与断言循环后输出 5 条，仍因首发成功场景的出站数应为 1 次而失败。故障注入按预期失败，不计入 dev 结果。该调整只改变断言前打印明细的顺序，未重跑授权基础组。

扩展用例通过，用时 513.95 秒（命令 518.63 秒），9 个场景覆盖健康首发、同号 502、持续失败恢复、混合模型、Responses、SSE、取消与两种协议的成本配对，临时库回收后剩余 0 个。健康首发排除预热后 P95 为 3824.21 ms，12 条尝试中 8 条可计价，4 条失败缺量。[重试实验报告](../reports/调度重试预算对照实验报告-2026-12-15.md)第 3.2 节保留复算样本和初始化分段耗时。

### 复现入口

Go 1.26.10，工作目录 `backend-go/projects/gateway`。每次单独运行，确认不继承外部测试开关或覆盖库目标的变量。前四条不启用外部依赖。最后一条仅适用于已获授权且配置好隔离测试库的 dev 环境。性能基准与两项网关验收使用表首链接中的独立命令。

```sh
go test -mod=readonly -p 1 -count=1 -timeout=120s -v ./internal/gatewayclientip
go test -mod=readonly -p 1 -count=1 -timeout=120s -v -run '^TestT(375|377)' ./internal/gatewayclientip
go test -mod=readonly -p 1 -count=1 -timeout=120s -v ./internal/gatewayproxyhealth
go test -mod=readonly -p 1 -count=1 -timeout=120s -v -run '^TestT378AccountUsageCacheRateBoundaries$' ./internal/statreads
JUHE_AI_TEST_EXTERNAL=1 go test -mod=readonly -p 1 -count=1 -timeout=150s -v \
  -run '^(TestT378AccountUsageCacheRateWindowAndAuthorization|TestAccountUsagePageAggregatesAndPaginates|TestWdAccountUsageHandlerGuardsAndSelectedAccounts|TestWdAccountUsageKeepsRowsForDeletedAccounts|TestWdAccountUsageKeywordCallerAccountScope|TestAccountUsageSummaryScopedCaller|TestWdAccountUsageTrendDailySeries)$' ./internal/statreads
```

前端从 `frontend` 目录逐条复核。

```sh
pnpm exec vitest run src/views/usage-stats/AccountUsageStatsTable.cacheRate.test.ts
pnpm test:usage-stats-provider-display
pnpm test:usage-stats-progressive-loading
pnpm typecheck
```

---

## 历史验收范围（修复前）

按[交接计划](deep-dive-review-调度新旧基线-20261215.md)验收 `ed7c38bd7` 上的本地工作区。开始时有 54 个已修改和 31 个未跟踪文件。远端 master 指向同一提交。调度旧任务号与并行工作重复，本次按功能核对。只验收，不更改受审实现、不发布。

第一轮检查来源 IP、上游桶、缓存分母、批读和比较器、许可观测及对照实验。第二轮查真实组装、失败归因、跨请求状态和测试反例。最后复核证据与交付边界。详细证据见[验收问题记录](deep-dive-review-调度实施验收-20261215-issues.md)。

## 修复前的判断与范围

**修复前的本地验收未通过。** 仓库定向测试 126 项通过、1 项在建库阶段超时，另有两类升级反例失败。合入前应关闭 [T375](#repair) 和 [T376](#repair)。两个问题均由升级前的 Redis 状态触发。新写入的样本通过了相应对照。未读取生产，不推测已有多少受影响的键。没有变更调度实现、测试文件、配置、分支、暂存区和远端。

当前基线为 `master` 的 `ed7c38bd7e68eb281608c41b646c194da4cb514b`，项目为 `~/shenbianyun/juhe-ai`。原交接的 `b81a439eb` 到本地 HEAD 相差 5 个提交。远端分支核对使用 `git ls-remote origin refs/heads/master`。本地尚有未跟踪的生产源码（如 `gatewayusage/cacheaccounting.go`）、测试和报告。单看远端或只看 `git diff` 会遗漏交付内容。

### 分阶段核对

| 范围 | 判断 | 可核对证据与边界 |
| --- | --- | --- |
| 一 · 来源 IP 回避 | 升级阻塞 | `cmd/chain_compose.go:624–630` 接通排序，`chain_v1_loop.go:2301–2314,2563–2606,3141–3179` 处理转移、终态和取消。实际组合根测试使用隔离 PG 和内存回避服务。旧 HTTP 计数仍会影响下一次排序，见 [T375 反例](deep-dive-review-调度实施验收-20261215-issues.md#ip-upgrade)。 |
| 一 · 共享故障桶 | 升级阻塞 | `gatewaydispatch/attemptoutcomes.go:856–872`、`cmd/chain_wiring_w2c.go:663–675` 及桶门限、半开、取消、流中断和新 TTL 用例通过。旧策略期限不受保护，见 [T376 反例](deep-dive-review-调度实施验收-20261215-issues.md#bucket-upgrade)。 |
| 一 · 缓存率与账户列表 | 范围内通过 | `gatewaycacherate/cacherate.go:163–183` 汇总读、写、输入，`gatewayhotquality/cacherate_keys.go:108–120,319–335`、`accounts/list_usage.go:211–215,297–309` 根据协议选择分母。原生 Messages 的 A、B 分别为 18%、37.5%，两种偏好均选 B。今日与滚动窗口仅能同窗核对。独立的用量分析页另见 T378。 |
| 二 · 许可观测 | 装配验证通过 | `cmd/chain_wiring_w2c.go:388`、`gatewayaccounteffects/keymodelattempt.go:295–315` 和 `chain_keymodel_observability_wiring_test.go:55–109` 验证日志及结算、失败两族指标，未将账号、模型、IP 加作标签。T347、W66 的真实发布效果仍待观察，无独立真值不报告“已确认误伤率”。 |
| 二 · 比较器与批读 | 限定范围通过 | `gatewayhotquality/cacherate_keys.go:280–309` 对 P95 有值、缺值建立统一顺序。`runtime.go:639–659` 回填保留首项，`redis_store.go:370` 每批 64 条。`gatewayproxyhealth/proxyhealthrecord.go:937` 去重批读。已测分批、排列、坏数据和错误边界。全链尚有 [T377](#repair)。 |
| 三 · 重试、成本、速度 | 只支持受控实验 | 对照预算为 1 与 64。成本取目录价和模拟用量，缺失成本保持未知。软忙样本确实能使首选从 2400 ms / 90% 翻转成 1500 ms / 5%。现有证据不足以改变默认预算、速度窗口或生产成本排序。 |

### 复验记录

Go 1.26.10，darwin/arm64，工作目录 `backend-go/projects/gateway`。仅运行受影响的测试。顶层测试按名称去重，不叠加子用例或初次跳过的项。

| 验证 | 结果 |
| --- | --- |
| 8 个目标包，禁用外部依赖，`-race` | 108 通过，2 跳过。跳过项为 `TestListPageUsageHydrationLocksIn`、`TestW14BStatsUsageSourceHelpers`。 |
| dev PostgreSQL 定向 `-race` | 12 通过，含补验的两项、生产组合根、重试租约、账户统计 SQL 及 7 项缓存快照用例。使用 pgtestkit 新建临时库。 |
| 未用 RPM 退款 `-race` | 5 通过，覆盖内存与 miniredis 的窗口、释放和幂等。上述三组累计 125 个不同顶层用例。 |
| 额外 Go overlay 升级反例 | 两类失败。旧 HTTP 两次、旧 HTTP 加新传输各一次均误后置。显式桶剩余 299 秒时旧组丢失 2 个键，新组保留 2 个。反例独立于仓库测试，未将临时探针写入项目。 |
| 130 个候选的批读复测 | miniredis，3 轮，每轮 5 次，按每轮 ns/op 的中位数。热质量逐项 13.62 ms、批读 10.57 ms。上游桶逐项 4.66 ms、批读 1.78 ms，内存分配约 1.67 → 3.00 MB/op。仅用于验证方向，未复测 1000/3000 候选或线上延迟。 |

受控实验原始依据见[重试预算报告](../reports/调度重试预算对照实验报告-2026-12-15.md)与[批读报告](../reports/热质量与故障桶批量读取基准报告-2026-12-15.md)。已复核本地基础 JSON 汇总、扩展 JSON 九个场景及四组配对。原墙钟测试日志记录 249.306 秒返回 503，本次未重复执行该长时场景。用量分析行的反例依据源码，未进行浏览器验收。

### dev 验收环境与补充数据

使用项目 dev 的 PostgreSQL 和 Redis，测试夹具为每个网关新建临时库和随机 Redis 命名空间。网关使用真实 Go 二进制，上游为进程内模拟服务，没有启动 jobs、调用外部供应商或访问生产。未复用日常开发业务库。

扩展用例 `TestPhase3RetryBudgetExtendedCoverage` 通过，耗时 545.53 秒。重跑得到的九个场景最终状态和调用次数，以及四组成本配对明细均与提供的本地 JSON 一致。健康首发预热后 20 个样本的 P50 为 3237.07 ms、P95 为 5039.22 ms，包含隔离夹具开销。此数字不用于估计生产首字延迟。

| 目录模型组 | 尝试行 | 去重成功 | 成本缺失 | 已知成本 / 去重成功（USD） |
| --- | ---: | ---: | ---: | ---: |
| Chat A | 3 | 2 | 1 | 0.00026 |
| Chat B | 3 | 2 | 1 | 0.0026 |
| Responses A | 3 | 2 | 1 | 0.00003 |
| Responses B | 3 | 2 | 1 | 0.0003 |

12 行尝试中有 8 行可计价。4 笔失败都缺成本，不能按免费计。样本只证明模拟用量与目录价配对及去重计算，未验证真实账单、不同策略的配对收益或生产误伤率。

两项长用例首次共用一次 `go test -timeout=15m`。扩展用例已通过，基础用例进入第二个网关初始化时整包在 904.088 秒结束，返回失败，栈位于 `phase3_retry_budget_test.go:56,146`。耗时与 15 分钟包级超时相符，过滤后的记录未保留超时原文。清理前按运行中记录的进程、库名和 OID 逐一比对，仅回收该次未走完清理的两个零连接临时库。未清空 Redis。下次应分开运行两条命令，避免共享包级超时。

**修复前，基础预算对照未通过。后续结果见 [T380](#repair)。** `TestPhase3RetryBudgetIncrementalSuccess` 按原命令独立运行时，第二个网关的隔离库在 `phase3_retry_budget_test.go:146` 的 `prepare[0]` 超时，报 `schema statement 683 (juhe_stats/usage-scope-prefix): timeout: context deadline exceeded`。其他验收进程退出后，在相同配置下串行复测，首个库在第 145 行报 `schema statement 547 (juhe_stats/stats): timeout: context deadline exceeded`。未放宽超时、断言或跳过门槛。

`acceptance/harness_test.go:393–396` → `backend-go/shared/platform/pgtestkit/pgtestkit.go:72,118–122` 给每个准备函数 30 秒，`projects/maintenance/internal/schema/pg_schema.go:145–157` 使用同一上下文依次执行建表语句。报错编号是超时时所在的循环下标，不能据此断定单条 SQL 慢或调度策略有误。该初始化代码不在本次改动内。预算 1 成功 1/5、预算 64 成功 5/5、总出站 5 与 10 是原报告及本地 JSON 的历史结果，本次没有独立跑完这组断言。结束时另按夹具库名查询 dev 的 pg_database，本次长用例临时库匹配数为 0。回收证据来自独立的数据库检查，测试日志不包含回收清单。

**本轮总计**　仓库定向用例按顶层名称去重，126 项通过、1 项在初始化阶段失败。扩展场景按一个顶层用例计。另有两类本次新构造的升级反例，不并入仓库用例数。两类实现缺陷和这项验证缺口分别跟进。

### 修复前的复审记录与交接

- R1 对照交接、Git 基线、生产组装和测试覆盖，沿调用关系核查来源、上游桶、账户、排序和许可。原交接编号已被并行任务复用。
- R2 扩展至跨版本共享 Redis、统计读侧和复现实验文件。新发现见 [T375–T380](#repair)。两项升级缺陷阻塞合入，读取性能、既有统计页、交付材料和验收环境单列跟进。
- R3 复核反例、相反样本、范围和证据。计数短暂覆盖与 Redis Cluster 跨槽的初步怀疑已分别按协议、键生成逻辑排除。评审只报告，不含修复批次。以本次三轮定向验收为限，未达到连续三轮无新发现，不作无缺陷保证。
- 当时的交接要求是优先把两个升级反例固化到项目测试，保留本轮通过的正常用例。特别区分 IP 旧样本应隔离和显式避让旧样本应保留两种相反要求。再复核原有业务契约和未跟踪源码是否随交付包含。禁止用清空共享 Redis 来消除反例。

<details>
<summary>展开修复前的定向复验命令</summary>

在 `backend-go/projects/gateway` 运行。第二组和最后两组要求单独授权的 dev 隔离测试环境，先确认凭据和目标均解析到 dev。以下不包含任何连接信息。扩展实验如需导出对照 JSON，可将 `JUHE_AI_PHASE3_EXTENDED_REPORT` 指向本次独立的新文件。

```sh
JUHE_AI_TEST_EXTERNAL=0 go test -mod=readonly -p 1 -race -count=1 -timeout=120s -v -run \
  '^(TestApplyCacheRateWindow|TestApplyCacheRateWindowAnthropicDenominator|TestAvoidanceActivationThresholdAndOrdering|'\
'TestAvoidanceClearForAccount|TestAvoidanceConfirmAfterSuccessSkipsSuccessAccount|TestAvoidanceMemoryExpiryAndEviction|'\
'TestAvoidancePendingFailureLimit|TestAvoidanceRedisModeMatchesMemoryContract|TestAvoidanceScopeNormalizationTable|'\
'TestAvoidanceTTLFromSettingsClampsToMax|TestAvoidanceTransferPendingFailuresRequiresSameScope|'\
'TestAvoidanceTwoRequestConfirmationsSinkAndTTLRecovery|TestCacheRateComparatorWeakOrderingProperties|'\
'TestCacheRateQuantizationBoundaries|TestChainKeyModelAdmissionInjectsProductionLoggerAndMetrics|'\
'TestChainProxyHealthPortRecordsFailureAndAvoidsBucket|TestChainProxyHealthPortRecordsUpstreamFailureAndSuccess|'\
'TestCompareMaterializedSpeedMixedP95Properties|TestCompositionWiringGuard|'\
'TestDecideHotQualityCandidateAnthropicDenominatorFlipsWinner|TestDecideHotQualityCandidateCacheKeyEnablement|'\
'TestDecideHotQualityCandidateCacheQuantumModeTierWidth|TestDecideHotQualityCandidateCacheRateExplanation|'\
'TestDecideHotQualityCandidateCacheRateLoopSample|TestDecideHotQualityCandidateCacheRateShuffleInvariance|'\
'TestDecideHotQualityCandidateEwmaUnknownAlwaysQualified|TestDecideHotQualityCandidateOrderKeySequence|'\
'TestDecideHotQualityCandidateP95Regression|TestDecideHotQualityCandidateRelativeSpeedWindow|'\
'TestDecideHotQualityCandidateSpeedFirstParameterSet|TestDecideHotQualityCandidateSpeedThresholdModes|'\
'TestDispatchCompleteResponseFailureDoesNotRecordUpstreamBucket|TestDispatchCompleteResponseFailureNotRemembered|'\
'TestDispatchDownstreamClosedFailureNotRemembered|TestDispatchRememberUpstreamTransportFailuresWithDedupe|'\
'TestDispatchReplayCompleteResponseFailureDoesNotCountSourceAvoidance|'\
'TestDispatchReplaySameAccountRetrySuccessDoesNotCountSourceAvoidance|'\
'TestDispatchReplayTransportFailureAccumulatesSourceAvoidance|TestFetchFirstAvailableUpstreamDegradationError|'\
'TestGatewayProxyKey|TestGatewayUpstreamBucketKeys|TestGatewayUpstreamBucketKeysVendorBoundary|'\
'TestHandleUpstreamAttemptErrorRecordsUpstreamBucketForProvenTransportFailure|'\
'TestHandleUpstreamAttemptErrorSkipsUpstreamBucketForDiagnosticAndCancellation|'\
'TestHandleUpstreamAttemptErrorSkipsUpstreamBucketForProxyAndDialFailures|TestListPageUsageHydrationLocksIn|'\
'TestMemoryUpstreamBucketExplicitTTLOutlivesDefaultAvoidTTL|TestMemoryUpstreamBucketSuccessCleanupAtomicWithConcurrentFailure|'\
'TestMemoryUpstreamBucketSuccessSkipsFailuresAfterObservation|TestMixedP95PresenceOrdersTotally|'\
'TestNonStreamBodyFailureTwoAccountsTriggerSharedBucketAvoidance|TestNonStreamBodyReadFailureRecordsAvoidanceAndBucket|'\
'TestNonStreamBodyTimeoutRecordsTransportFailure|TestNonStreamCompleteNon2xxAndProtocolFailureDoNotRecord|'\
'TestNormalizeOpenAIBaseURLForBucket|TestOrderGatewayAccountsAvoidsSpecificBucket|'\
'TestOrderGatewayAccountsByHotQualityCacheRateInjection|TestOrderedPayloadsFromDecisionEmpty|'\
'TestOrderedPayloadsFromDecisionIndexesRuntimeKeys|TestOrderedPayloadsFromDecisionRejectsMissingRuntimeKey|'\
'TestPrepareDispatchAccountsDegradationAppliedAudits|TestPrepareDispatchAccountsPortErrorsPropagate|TestProxyHealthCASExhausted|'\
'TestProxyHealthConcurrentFailureRecording|TestProxyHealthDistinctThresholdBoundary|'\
'TestProxyHealthExplicitTTLSurvivesFailureRecord|TestProxyHealthHalfOpenLifecycle|TestProxyHealthPriorityTiersPreserved|'\
'TestProxyHealthRedisDriverPaths|TestProxyHealthRedisSuccessCleanupPreservesExplicitPolicyTTL|'\
'TestProxyHealthSharedBucketHalfOpenSingleProbe|TestProxyHealthSuccessCleanupPreservesExplicitPolicyTTL|'\
'TestRecordStreamTransportFailureWithoutConfirm|TestRequestRouteFallbackListStatesError|'\
'TestResolveGatewayKeyModelAttemptCapabilityAndMainProbe|TestResponseHandlingDeliveredComplete|'\
'TestResponseRoundTerminalLockLeaseWiring|TestSettleCompleteNon2xxTerminalDoesNotClearSuccessState|'\
'TestSettleSuccessDeliverySideEffectsSkipsTerminalFailure|TestSettleTerminalStreamTransportFailureRecordsAndConfirms|'\
'TestSuppressGatewayUpstreamBucketLocallyForSeconds|TestT312FenceAndIntentWriteFailuresObservable|'\
'TestT312KeyModelPermitMetricsExposedWithBoundedLabels|TestT312PrecommitReleaseFailureObservable|TestT312RenewFailureObservable|'\
'TestT312SettlementAndReleaseFailureObservable|TestT368OrderGatewayAccountsUsesBatchStoreWhenSupported|'\
'TestT368ProxyHealthBucketBatchPropagatesErrors|TestT368ProxyHealthBucketBatchReadEquivalenceAndRoundTrip|'\
'TestT368ProxyHealthBucketBatchSkipsMissingExpiredBadJSON|TestT368ProxyHealthRedisBatchOrderUsesStrictRead|'\
'TestT368RedisHotQualityStoreGetManyBatchChunking|TestT368RedisHotQualityStoreGetManyErrors|'\
'TestT368RedisHotQualityStoreGetManyMatchesSequential|TestT368RedisStateStoreStrictBatchSemantics|'\
'TestT372ChainResponseCancelMarksDownstreamClosed|TestT372DispatchAbortDiscardsPendingWithoutConfirming|'\
'TestT372DispatchWallTerminalConfirmsPending|TestT372ErrorPayloadProtocolFailureConfirmsPending|'\
'TestT372TerminalFinalFailureStillConfirms|TestT372TerminalStreamTransportFailureRejectsCancelledHandling|'\
'TestT372TransportFailureThenClientCancelDoesNotConfirm|TestT372WritableEndedRetryEarlyReturnDiscardsPending|'\
'TestT374SpeedWindowSamplesWithSoftBusy|TestTodayCacheReadRateGate|TestW14BStatsUsageSourceHelpers|'\
'TestW1ClientIPAccountAvoidanceRememberFunc|TestW1ConfirmClientIPAccountAvoidanceAfterSuccess|'\
'TestW1RecordProxyHealthUpstreamSuccessBounds|TestW1TransferClientIPAccountAvoidancePending)$' \
  ./cmd/juhe-ai-gateway ./internal/accounts ./internal/gatewayaccounteffects ./internal/gatewayclientip ./internal/gatewaydispatch ./internal/gatewayhotquality ./internal/gatewayproxyhealth ./internal/gatewayusage

JUHE_AI_TEST_EXTERNAL=1 go test -mod=readonly -p 1 -race -count=1 -timeout=150s -v -run \
  '^(TestComposeGatewayChainWiresClientIPAvoidanceOrderingToPreflightService|TestListPageUsageHydrationLocksIn|'\
'TestW14BStatsUsageSourceHelpers|TestAccountListUsageSummariesPGDialectBranches|'\
'TestV1DispatchLoopConsumesAccountLockRetryLeaseAfterResponseHandling|TestSnapshotSourceAggregatesCacheWriteTokens|'\
'TestSnapshotSourceLoadsGlobalAccountWindow|TestSnapshotSourceCutoffFollowsInjectedTimezone|'\
'TestSnapshotSourceNoRequeryWithinTTLAndZeroIO|TestSnapshotSourceFailureKeepsOldSnapshotAndStales|'\
'TestSnapshotSourceNeverLoadedIsStale|TestSnapshotSourceWarnRateLimited)$' \
  ./cmd/juhe-ai-gateway ./internal/accounts ./internal/gatewaycacherate

JUHE_AI_TEST_EXTERNAL=0 go test -mod=readonly -p 1 -race -count=1 -timeout=120s -v \
  -run '^Test(MemoryAccountConcurrencyReleaseUnusedRPMWindow|MemoryAccountConcurrencyReleaseUnusedRPM|RedisAccountConcurrencyReleaseUnusedRPM|ChainConcurrencyStoreRedisReleaseUnusedRefundsRPM|ChainConcurrencyStoreMemoryReleaseUnusedRefundsRPM)$' \
  ./cmd/juhe-ai-gateway ./internal/gatewayclientip

JUHE_AI_TEST_EXTERNAL=0 go test -mod=readonly -p 1 -count=3 -run '^$' \
  -bench '^BenchmarkT368(HotQualityOrder|ProxyHealthBucketRead)$/^n=130$' -benchmem -benchtime=5x \
  ./internal/gatewayhotquality ./internal/gatewayproxyhealth

JUHE_AI_TEST_EXTERNAL=1 JUHE_AI_E2E_FULLCHAIN=1 JUHE_AI_E2E_PHASE3=1 \
  go test -mod=readonly -p 1 -count=1 -timeout=15m -v \
  -run '^TestPhase3RetryBudgetExtendedCoverage$' ./cmd/juhe-ai-gateway/acceptance

JUHE_AI_TEST_EXTERNAL=1 JUHE_AI_E2E_FULLCHAIN=1 JUHE_AI_E2E_PHASE3=1 \
  go test -mod=readonly -p 1 -count=1 -timeout=15m -v \
  -run '^TestPhase3RetryBudgetIncrementalSuccess$' ./cmd/juhe-ai-gateway/acceptance
```

</details>
