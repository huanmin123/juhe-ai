# 调度实施验收记录（2026-12-15）

<a id="deleted-account-retention"></a>
## AI 账户删除、清敏和历史统计（T344）

[原问题](../待办与阻塞事项.md#t344)中的慢查询由已删除账户清理触发。按[当前契约](../functions/核心功能设计.md)，逻辑删除立即停用账户，满一个月后由 jobs 分批清理敏感信息。历史用量、审计和统计按各自的保留规则处理。API Key 删除仍有独立清理流程，旧版本已删除的记录不回填。

| 验收场景 | 已核对的结果 |
| --- | --- |
| 普通、整族和授权账户 | 删除撤销有效授权。合法重新认领实例会重置清敏标记，已清除的凭据不会恢复。 |
| 到期清敏 | dev 隔离 PostgreSQL 覆盖月末截止时间、锁后条件变化、连接外键、手动测试草稿、事务回滚和重试。首批 20 条都失败时，第 21 条仍完成清敏。孤儿实例能在默认搜索路径写入健康版本和停用事件。 |
| 后台任务与历史 | `TestT344WiredAccountCleanupPreservesHistory` 通过实际注册的到期任务、内存消息处理和定时重试核对结果。到期任务不投递历史清理任务。相同旧消息重放两次后只移除对应目标，历史请求数 7、输入 Token 123 保持不变。独立仓储用例在没有历史表的库上也能处理旧目标。 |
| 列表与趋势 | 已删除的账户以稳定 ID 和“账户已删除”显示。验证了只存在小时统计、原授权已失效、跨租户隔离、日期范围、旧名称屏蔽、205 条已删账户明细分页，以及外部账户无法挤掉 50 项选中上限内的合法结果。 |
| 版本升级 | `TestRev48RedactionSchemaAndHistoricalVerify` 覆盖新建库、缺列补齐和重复执行，复验 revision 4、29、41。来源先清敏、软删实例待清敏和空凭据合法实例通过，异常活跃实例及无凭据普通账户仍被拦截。 |

性能验证在 dev 隔离库中保留全部现有索引和默认规划选项。在升级夹具上增加 2,048 条已清敏与 40 条待处理样本，执行 `ANALYZE` 后以 `EXPLAIN (ANALYZE, BUFFERS, TIMING OFF)` 核对首批查询。实际使用 `idx_accounts_deleted_redaction_pending` 的 `Index Only Scan`，取 20 条，无额外排序，共命中 4 个共享缓冲块，回表检查 22 次。单次执行时间 0.058 毫秒，仅代表该样本的候选查询。原跨分区慢查询已从此链路移除，不能拿该时间和旧 SQL 计算生产提速倍数。

能力域旧迁移用例曾在建表第 531 条超过普通回调 30 秒期限，随后暴露种子缺少 `protocol_face`。夹具改为先注册隔离库回收，将建表、种子限时分别设为 90 秒和 30 秒，并按表形状提供协议字段。原断言不变，`TestV2UpgradeRetiredDomainTerminal` 和 `TestV2UpgradeChatMissingModesStillFails` 在 dev 重跑通过。

清理、旧消息、任务注册和失败分支共 41 项定向竞态测试通过。三项 Go 程序均构建通过。前端验证覆盖相关 Vue 模板和 TypeScript 转译、确认与结果提示及两项账户回归脚本，未做浏览器实机操作。未连接生产或真实上游。

发布顺序和回退限制见[部署指南](../deploy/部署指南.md)。禁止旧 jobs 接管任务。上线后对照首次到期任务前后旧 SQL 调用增量、待清敏数量、失败目标和历史报表，独立区分 API Key 和时间保留任务。

<a id="background-recovery"></a>
## 提交前补验 · 后台统计、探针和恢复（2026-12-15）

本轮以 `master@8c88eb944` 为基线，核对 Go gateway 与 jobs 在刷新失败、同源排队、租约失效和配置变更时的行为。没有调整线上调度权重、并发上限和重试预算。

| 链路 | 已复现的问题 | 修复与验收 |
| --- | --- | --- |
| 缓存率与审计 | 慢告警阻塞快照读取，迟到的预热重复查库。未采样且不保留成功正文的请求仍为每次出站准备客户端摘要。 | [快照刷新](../functions/缓存率感知调度与用量缓存率展示设计.md)共用 60 秒有效期和 10 秒查询期限，失败时保留旧快照，释放锁和刷新占用后限频告警。[原始审计](../functions/原始审计日志设计.md)延迟到首次失败才准备这类请求的客户端载荷，覆盖并发提交和超限分支。 |
| 统计窗口 | 两份跨平台统计测试以 `_windows_test.go` 结尾，在 macOS 和 Linux 被 Go 按平台排除。 | 更名为 `_timewindows_test.go`。13 个 dev 用例覆盖全量与增量一致、无变化零写入、跨日、孤儿清理、额度窗口与超时回滚。统计窗口算法未改。分离 jobs 主程序与用量落盘测试中的 Windows 进程和文件句柄操作。 |
| 手动账户 | 旧屏蔽会影响手动账户，失败后可经直接确认或来源避让激活再次触发探测。 | [开关快照](../functions/AI账户后台自动探测总开关设计.md)取物理来源。手动保留并发许可、失败记录、切号和避让，不创建共享屏蔽或投递探针，同一请求后续自动候选仍可投递。 |
| 定时巡检与电路恢复 | 同上游队列消耗了定时探测的 95 秒，单行错误阻断巡检，失租后仍可能派发。电路恢复解析目标后又获一整份租期。 | [定时巡检](../functions/账号健康检测设计.md)保留候选优先级，取得上游名额后才计算单次探测期限，显式任务仍用原截止时间。单行失败可重试，确认失租则取消本轮。补投影前验租，旧 owner 被接管后不能通过校验。电路目标解析和探测共用剩余租期，租期不足按未知结算。 |
| 主模型确认 | 确认请求没有携带精确能力和持有者信息。旧版任务可能使用新配置探测并写回结果。 | [主模型确认](../functions/AI账户主探测与Key模型短屏蔽修复设计.md)沿用现有文本列。版本不符跳过探测，匹配成功且状态已写入才清理对应持有者的栅栏。Redis 结算重试不重复出站。 |
| 模型恢复队列 | 固定读队首会挡住第 129 项。按排名翻页时前页结算会让等待项前移，已选择但未领到共享槽的候选也会被遗漏。 | 每轮最多 128 项，含最多 32 项重核。用到期毫秒和能力标识续读，批读状态并按来源批查开关。等待项溢出时保护全局和同来源保留槽。覆盖 129、130、134、240 项、同分成员删除及跨来源 Redis 领取限制。 |

### 验证与发布边界

- [复验命令与结果](../../reports/dispatch-background-2026-12-15.txt)包含 gateway 78 项、jobs 99 项顶层竞态测试通过。两项需要数据库的电路恢复用例另在 dev 通过，计入 41 项隔离 PostgreSQL 验证。按用例名复核，未见本轮临时数据库残留。8 个排队与失租用例另以 `-race` 连跑 5 次，40 次均通过。两个可执行程序均构建通过，进程隔离守卫通过。
- 本地模拟故障与 800 次健康首发重叠。8 档预算各跑 5 轮，每档的单轮 P95 中位数为 0.110–0.234 毫秒。该数据只说明本地测试路径，不能据此估算上游耗时、线上吞吐或费用。Redis 测试使用 miniredis，未连接真实供应商或生产系统。Windows 专用路径未在 Windows 系统运行。
- 冷却终态补投影在业务写入前和追加审计时分别核对租约。校验和业务写入跨事务，未验证两者之间恰好发生接管的情形。
- 发布按[部署指南](../deploy/部署指南.md)先让新版 jobs 接收新旧任务，再开放新版 gateway。回滚先停新版投递，等新格式任务排空。无需新增表列。
- 发布后分别观察[前台排队耗尽](../待办与阻塞事项.md#t347)、[误屏蔽](../待办与阻塞事项.md#w66)和[统计水位查询](../待办与阻塞事项.md#t353)。[已删除账户清理的跨分区扫描](../待办与阻塞事项.md#t344)已在[后续补验](#deleted-account-retention)中单独处理。

<a id="dispatch-attribution"></a>
## T388 调度中止、重试和结算复验（2026-12-15）

从普通请求和 Grok 兼容回退中的总时间中止告警追查到响应头、正文、许可续租和切号预留之间的交接。改动限于 Go gateway、对应测试和功能契约。沿用现有首字与总时间阈值、重试预算、日志策略和客户端交接方式，无数据库或部署配置变化。

| 场景 | 修复前复现 | 修复后验收 |
| --- | --- | --- |
| 策略中止和候选耗尽 | 总时间中止触发未证实传输告警，耗尽原因可能显示首字超时 | 普通派发和 Grok 回退按 `upstream_request / normal_route_total_time_timeout` 结束一次，不另写失败用量。耗尽告警分开记录首字和总时间。 |
| 响应头与截止回调重叠 | 迟到的中止把正文截成 `partial`，长流结束前备用槽位和 RPM 均未归还 | 响应头胜出时读完 `partial-done`，备用槽位和同窗 RPM 在长流结束前各退一次。截止胜出才交接预留，同轮旧回调不能覆盖新预留。 |
| 软观察与真实失败 | 软截止选择继续后，快速 EOF 和 503 失去原有重试机会。建连前拨号失败可能触发模型短屏蔽，真正的最终中断反而可能漏记 | 有可重放性和预算的快速瞬态失败仍可原地重试。慢失败和非瞬态错误不因此重试。建连前失败按未知释放模型许可，最终有证据的上游失败只记一次。 |
| 已出站后的取消 | Grok 第二跳排队或等待响应头时取消可能回到首跳 403，失去许可可能误记客户端断开，或在 200 正文阶段触发上游失败和重派 | 真实取消记 `downstream_closed`。客户端仍在而前台许可失效时记 `gateway_key_model_permit_lost`，服务端不重放，不记账号与来源失败。未提交时沿用客户端重试交接，不能断连时返回 503。已提交时保留原状态，已完成的有效流式终止事件不改判。 |
| 压缩头与 JSON 检查 | gzip 截断出站两次且未记模型失败。JSON 检查已收到许可失效却返回首字超时，释放预留零次 | gzip 截断只出站一次并记一次真实失败，区分解压时的两类取消。首字决策期间收到失租则释放一次预留，普通 JSON 字节仍须通过语义检查。 |
| 停止续租后的在途结果 | 停止后返回的错误、空许可或成功结果可能再触发失租、污染指标或重新排程 | 首次有效输出和最终结算两种停止时点分别覆盖三种迟到结果。停止前的有效续租结果仍生效。 |

原待办把真实拨号异常和无法证实已出站的错误归在同一告警下。调用链确认两者分流。真实拨号异常保留 `gateway_upstream_request_failed` 和既有[日志原文策略](../functions/安全与日志策略.md)，后者仍记录原有脱敏告警。详见[网关错误处理完整链路](../functions/网关错误处理完整链路.md)、[速度优先切号设计 §8.1](../functions/普通路由速度优先延迟切换设计.md)和[尝试审计](../functions/原始审计日志设计.md)。

### 验证范围与留证

- [复验清单](../../reports/t388-dispatch-2026-12-15.txt)列出修复前复现、命令和修复后记录。六个包 193 个顶层测试通过，含子用例 333 项。其间四个包的 69 个顶层测试另经 `-race` 通过，含子用例 140 项。两轮均零跳过、零失败，计数有重叠。
- 禁用外部依赖时跳过的三条分组回退分支另在 dev 隔离 PostgreSQL 运行，三条均通过。事后核对本次临时库残留为零。未访问生产环境或真实上游。
- 正文失租两条修复前失败的临时日志被复跑覆盖，清单中只列当时观察摘要。JSON、SSE 的修复后验证和真实断流对照均有记录。竞态检测仅覆盖所执行路径。
- 不由本地结果推算生产误屏蔽率或成功率。模型前置许可（T347，见[D-113](../decisions/D-113-模型前置并发预算.md)）的发布验证和 [W66](../待办与阻塞事项.md#w66) 的生产观察仍分别跟踪。

<a id="dispatch-boundaries"></a>
## 后续三阶段实施与验收（T382–T387）

**T382–T387 已完成定向验证和独立复审。** 本轮从 `master` 的 `e66277fb5` 开始，验证对象限于网关调度、相关审计与计价接口，实验不调整现行 64 次真实出站上限或默认速度基准。独立复审发现的边界用例与对应修复一起复验。下方 T375–T380 是上一轮记录。

| 阶段 | 事项 | 可核对的结果 |
| --- | --- | --- |
| 一 | T382 出站计时 | 键模等待、传输排队和同步查价等本地准备不计入上游首字与同号快慢重试，用户端耗时仍包含这些等待。Grok 兼容回退保留首轮上游耗时，第二次传输准备成功或失败都扣除本地等待。出站前复查启动门，等待头部的硬截止不随队列或速度优先软观察继续而平移。首次拒启不新增出站计数或尝试审计行。未出站且能确认扣减、仍在同一窗口的 RPM 会退还。见[墙钟](../functions/调度慢失败直切与来源避让记账及墙钟收尾修复设计.md)、[审计](../functions/原始审计日志设计.md)、[RPM](../functions/AI账户每分钟请求上限设计.md)。 |
| 一 | T383 来源失败确认 | A 传输中断后，B 预检容量拒绝返回 429 且 B 零出站，或 B 实际接管成功，两种情况下只确认 A 一次。真实响应层另测心跳后失败帧、无帧、取消审计和未接管槽位释放。见[来源回避](../functions/IP级账号回避与自动切号设计.md)。 |
| 一 | T384 错误响应正文 | 短 502、正文空闲、压缩头停流、畸形分块与完整错误响应、主动限长、解码失败分开处理。同号原地重试的中间失败不写来源或桶。真实跨组样本另测短 502 后 B 成功。见[错误处理](../functions/网关错误处理完整链路.md)。 |
| 二 | T385 决策与写入观测 | 七类列表在 20、21、130 项下校验上限和截断位。缺少速度样本也能记录候选。日志明确区分热质量顺序和准备首选，结合可用的审计与用量明细核对实际派发。派发与响应阶段均注入共享桶记录失败，验证告警脱敏、用户响应不变。见[轨迹](../functions/网关全链路轨迹日志设计.md)。 |
| 三 | T386 速度基准 | [同一快照的 11 组对照](../reports/软忙候选与速度基准对照-2026-12-15.md)中，4 组首选变化。缓存档宽 20 个百分点不要求两候选至少相差 20 个百分点。缺少真实流量下首发成功率和费用证据，保留现行排序。 |
| 三 | T387 重试与成本 | [8 档重试梯度与已知成本](../reports/调度重试梯度与成功成本对照-2026-12-15.md)分别报告客户端交付、派发层样本、故障重叠期间的健康首发和分层配对。客户端组 64 个请求交付 30 个，92 次出站有 46 次可按模拟用量估价，含 16 次旁路假定失败用量。按同一批请求的实际交付数核算，未知费用单列。 |

### 修复前后核对

| 回归用例 | 修复前可复现的结果 | 修复后的要求 |
| --- | --- | --- |
| `TestT382C1RecheckedAfterLocalQueue` | 排队后已不足启动窗口，仍发出 1 次且未退 RPM | 零出站，按同窗口退回预占 |
| `TestT382GrokFallbackLocalQueueExcluded`、`TestT382GrokFailedFallbackQueueExcluded` | 二次准备成功时首字记为 305 ms 并误触发软截止，失败时原 403 被记为 283 ms | 扣除第二次本地等待，保留首轮上游时间 |
| `TestT382GrokFallbackObservationReportsLogicalTime` | 200 ms 阈值被记录成 97 ms，首轮已观察时总时间回调可触发两次 | 每个维度只决策一次，记录逻辑尝试的耗时与有效阈值 |
| `TestT382GrokFallbackControlSignalsReachEngine`、`TestT382GrokFallbackControlSignalClosesOriginal` | 二次发送的切号和墙钟错误被原 403 覆盖，预留丢失。未配置首字阈值时，流式与非流式请求到墙钟均出现审计已开始 1 次、已完成 0 次 | 向引擎传递调度结果，墙钟按策略终结已发尝试，关闭不再使用的 403 正文，较早的普通网络超时仍保留 403 |
| `TestT383FallbackRouteActionSettlement`、`TestT383RouteActionAfterHeartbeat` | 正常 429 遗漏前组失败，仅有心跳且未返回失败帧时反而确认 | 正常终态确认一次，仅有心跳不确认 |
| `TestT384InvalidCompressedFailureHeaderKeepsHTTP`、`TestT384CompressedFailureShortHeaderIdleTimeout` | 格式错误覆盖 HTTP 结果，短压缩头停流可能阻塞在正文守护之前 | 保留已知状态，本地解码错误不误计，读停流按正文超时处理 |
| `TestT385DecisionSummaryToLog`、`TestT385ResponseBucketWarning` | 21 项列表截断标志丢失，响应阶段桶写入告警包含原始错误 | 上限仍为 20，超过时标记，告警不写原始错误 |

### 本轮验证边界

- 在 `backend-go/projects/gateway` 下按包串行执行定向测试。T382–T385 联合复验通过 7 个包的 157 个顶层测试（含子项 266 个）。随后分别复验回退计时与消费者、超时错误字段、切号与墙钟终态，关键路径另用 `-race` 检查。联合复验、补测和下述 T382–T385 dev 验证按顶层名称去重共 189 项，验收运行无失败、无跳过。[复验清单](../../reports/t382-385-verification-2026-12-15.txt)保留实际测试名、各包结果和独立 dev 验证摘要，未跑全量。T386、T387 的命令与原始数据分别在两份实验报告内。
- dev 使用 `pgtestkit` 临时 PostgreSQL 和本地 HTTP 模拟上游。跨组 3 个场景、目录估价和 2 种服务档的 8 档预算对照均通过，复查对应临时库剩余 0 个。跨组测试走真实网关处理程序。仅静态核对回退时墙钟与首响应时限精确相等的分支。未用真实 HTTP/2 重置或生产 Redis 故障验证，也未连接真实供应商或生产流量。若续次 RPM 的 Redis 命令已发出而响应丢失，无法确认是否扣减，沿用保守不退，残余影响限于当前分钟窗口。未修改存储结构、默认参数或部署配置。
- 本地结果不证明线上误伤率、成功率、首字尾延迟或结算成本变化。总时间中止告警已在 [T388 后续复验](#dispatch-attribution)中修正。既有 T347 和 [W66](../待办与阻塞事项.md#w66) 按原范围保留。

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
