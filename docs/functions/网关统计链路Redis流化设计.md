# 网关统计链路 Redis 流化设计

> 状态:第一批待实施(修订稿 v5,四轮深度档评审阻断项已覆盖;失败快照去向经用户确认保留;B1/B5 取舍见 §3/§13 待用户复核)。
> 本文是第一批交付的行为契约与验收依据。决策依据见 [D-142](../decisions/D-142-统计链路Redis流化解耦.md)。

## 1. 背景与前提

- 用户裁决(2026-12-25):网关统计/计费类数据不要求精确一致,允许异常丢失、"大差不差";要求 `/v1` 热链路**不直接写 PostgreSQL**,动态值登记 Redis,由 jobs 统一消费落库。消费侧的合并策略与加速策略是后续独立演进面。
- 现状取证(2026-12-25,经两轮评审修正后口径):
  - usage 链路:收尾任务经 `GatewayUsageFinalizationQueue`(边界三重:`UsageFinalizationMaxItems` env 默认 2048/范围 [1, 1_000_000]、队列字节预算、active 并发 `ConcurrencyGlobalMax` env 默认 5000/范围 [1, 50000];drop-on-full 计数)→ spooled recorder(缓冲 4096,位于 `cmd/juhe-ai-gateway/chain_usage.go`)→ `usagewriter.Writer`(队列 10k 条/64MB、1000 条/批、500ms 冲刷、16 分片)直投 PG,配溢出 spool 与死信目录(BUG-0363/0367)。停机排空:recorder 4s、writer 5s、finalization 2s。
  - **jobs 进程也在生产 usage 记录**:探针用量经 `probeUsageWriter`(`worker_health_usage.go`)→ jobs 侧独立 `usagewriter.Writer`(`worker_assembly.go` `wireUsageWriterFamily`,`EnqueueDurable` 语义)落库。shared `usagewriter.Writer` 不是 gateway 专属,退役方案必须覆盖 jobs 生产者(§5.4)。
  - jobs 统计聚合有 ingestgate 水位门控(`ingestgate.Check`,安全截止时间防游标越过未落库记录),`DrainStatus.RedisStreamOldestCreatedAt` 字段为 Node redis_stream 形态预留、当前恒空——新 Stream 必须接入该水位,读序与取值契约见 §5.5(两轮评审确认的读序/乱序/裁剪反例已闭合)。
  - `client_ip_policy_hits`:黑名单命中在请求协程同步单行 upsert PG(`gatewayclientip/policycache.go:487-488` redis/performance 分支绕过既有缓冲);命中路径时区源为 `ipstatsTimezone`(60 秒快照缓存),非无缓存查询。[IP统计与封禁设计](IP统计与封禁设计.md) §命中统计要求"异步批量写入、网关请求不能等待数据库写入",当前实现是契约偏差(git 3060a429e 迁移收口引入,归属实施时以 `git log -S` 复核登记)。
  - 定价冻结需读定价目录并产出完整成本快照(`*CostBreakdown`,含行项/倍率/状态;`cost_breakdown_snapshot_json` 列依赖它)。现行 `usagepricing.NewCatalog(businessDB)`:进程内 60 秒缓存、miss 回源 PG `models` 表、经 `writerBreakdownFromBilling` 产出完整快照。gateway 另有经 Redis 缓存的目录读面 `chainUsagePricingCatalog`(`chain_pricing.go`):runtimecache 目录缓存 **TTL 24 小时 + 失效事件**(`gatewayruntimecache/service.go:32`)+ 1 秒 rows 缓存,但它只产出 `PricingFacts` 标量,**不含 Breakdown**,不能直接接冻结(§5.2 的适配器契约)。
  - 条件触发的功能写(代理租约、账户锁 CAS、媒体任务、避让打脏)是调度/任务正确性,不在本改造范围。
- Redis 侧:键规则 `juhe-ai:{<namespace>}:<key>`,域经 `rediscfg.DomainNamespace`;单机 compose Redis `maxmemory 1gb` + `noeviction` + AOF(everysec)+ RDB。全库尚无 Stream 使用。Node 时代曾有 `juhe-ai:queue:<domain>` / `<domain>-writers` Stream 消费者组先例(record maintenance、runtime-log-index、**使用记录**,见 [高性能模式计划](../plans/计划-20260626T000630000Z-PostgreSQL与Redis高性能模式.md)),Go 总设计将其消灭——消灭对象是"进程间 IPC 队列承载跨进程消息"的形态;本改造引入的是"允许丢失统计域的单/双生产者、单消费者组消费"形态,语义不同(§2)。

## 2. 与现行决策的关系(取代与保留)

- 取代 [D-131](../decisions/D-131-用量记录可靠性边界.md) 以下条款(交付时在 D-131 索引行与变更记录标注,部分取代):①writer 内存队列直投形态→Stream 载体;②溢出 spool 落盘回放→`MAXLEN` 封顶丢弃;③死信目录与人工处置→毒记录逐条跳过计数(无人工死信面);④"失败批次退出自动链"→"瞬时失败有界重试、确定性失败定位隔离跳过"(§5.3)。保留:统计允许丢失的精神、`ON CONFLICT(created_at, id) DO NOTHING` 幂等投递、分区 ensure、事务提交后账户副作用、复核条件(用量承担精确结算职责时重评)。
- 修订 T188(2026-11-09 直投裁决):gateway 直投 PG 改为 XADD 生产、jobs 消费。T188 的幂等语义与写侧形状(含成本快照完整性)全部保留。
- [PostgreSQL与Redis高性能模式设计](PostgreSQL与Redis高性能模式设计.md) §"事务与一致性"第 210 行"Redis 不承载未落库消息"条款按本设计收窄:统计域(usage / ip_policy_hits)的 Stream 是显式例外;§"队列与消费并发"随交付修订。审计域在第二批前维持现状(§11)。
- jobregistry 注释"Redis n/IPC 分派按总设计消灭"的边界收窄为"不容丢失域的 IPC 队列";统计域经 [D-142](../decisions/D-142-统计链路Redis流化解耦.md) 显式引入。
- [D-130](../decisions/D-130-统一存储形态.md) 不冲突:PG 仍是持久事实源,Stream 是允许丢失的短时统计缓冲。

## 3. 目标与非目标

目标(第一批):

1. `/v1` 请求链路(含收尾与拒绝路径)**零 PG 写**;验收口径限定为 `juhe_usage.usage_records` 与 `client_ip_policy_hits` 的写操作为零(条件功能写与 dev 默认开启的审计写不属于本改造范围,见 §12#1)。
2. **收尾侧定价快照改经 Redis 缓存目录产出**:目录行取自 runtimecache(24h TTL + 失效事件 + 1s rows 缓存),经计价适配器产出完整 `*CostBreakdown`;PG 残余读收敛至 runtimecache 回源(miss/失效事件时)。**主代理采纳项,待用户复核**(§13:该方案价格新鲜度受 24h 目录缓存约束,相对现行 60s 直读是取舍变化)。
3. gateway 侧 usage 写入机器退役(recorder/`usagewriter.Writer`/spool/死信);jobs 侧探针 writer 装配与 `usagespooldrain` 退役,探针用量并入同一 Stream(§5.4);shared `Writer`/Spool 组件整体删除。
4. 账户行副作用写回(`last_used_at` 与健康成功列)增加账户级 30 秒节流窗,实现为 store 注入式节流层(§7)。
5. ingestgate 水位接入新 Stream(§5.5),统计聚合游标不越过 Stream 内未落库记录。
6. 积压可观测、丢失面明确并登记(§8/§10)。

非目标(第一批):

- 不改审计链路(生产当前因 T264/BUG-0372 关闭;dev 默认开启的审计写是现状,不属于本改造验收范围)。第二批见 §11。
- 不把定价计算挪到消费侧:定价冻结保持在 gateway 收尾侧与 jobs 探针侧(探针记录无定价输入)。
- 不改管理面统计读面(statsagg / 前缀表机制;仅 ingestgate 水位源更换)。
- 不改条件触发的功能写(代理租约、锁、媒体任务、避让)。
- 无 schema 变更、无 env 变更、无容器/进程变更。

## 4. 总体架构

```
gateway /v1 收尾(FinalizationQueue:maxItems 2048 + 字节预算 + maxConcurrency 5000,drop-on-full 计数)
  └─ 收尾 worker:构造 UsageRecordInput → Normalize(稳定 id/createdAt)
       → 定价冻结(§5.2 适配器,完整 *CostBreakdown)
       → XADD juhe-ai:{<ns>}:queue:usage-events(500ms 超时,失败丢弃计数)

jobs 消费任务族 usage-events-consumer(leader 门控单副本)
  └─ 消费者组 XREADGROUP 攒批(批 1000 / 500ms tick)
       ├─ 解码(jsonx 契约:OrderedObject 键序 + json.Number 保精度,§5.3)
       ├─ BuildWritePlanIsolated:非法记录逐条跳过 + 计数 + XACK
       ├─ 合法批 WriteBatch(分区 ensure + 16 分片 + ON CONFLICT DO NOTHING)
       │     瞬时失败:内存重试退避,总时长上限 60s,超时弃权留 pending
       │     确定性失败:拆批二分定位毒条目,跳过 + 计数 + XACK
       ├─ 提交后账户副作用 UPDATE(store 注入 30s 节流层,§7)
       └─ 成功 XACK;崩溃残留 pending 由周期 XAUTOCLAIM(idle>60s)回收
  └─ ingestgate.Probe(三源联合水位,§5.5)

gateway preauth 黑名单命中(拒绝路径)
  └─ Lua 原子登记(上限 5000 distinct,超限丢弃计数;100ms 超时,失败丢弃计数)

jobs 消费任务族 ip-policy-hits-consumer(每 10s,Lua 原子读删)
  └─ ≤5000 field → 500 行 chunk 批量 upsert(policy.go 语句迁入 jobs 可达位置)
```

FinalizationQueue 保留为请求 goroutine 与收尾 IO 的隔离层,边界与丢弃语义不变;recorder(4096 条通道,无字节预算)退役——其缓冲对象(writer 64MB 字节预算队列)不复存在,XADD(毫秒级)由 FinalizationQueue 直接缓冲。gateway usage 内存上界 = FinalizationQueue 边界(队列 maxItems/字节预算 + active ≤maxConcurrency,active 任务各持一条记录,单条上限受既有单任务字节预算约束)——**与现行 FinalizationQueue 完全一致**,净变化是移除 recorder(4096 条通道)与 writer(64MB 字节预算)两段缓冲,不是收缩到 maxItems 条(首轮表述错误已修正)。

## 5. usage 链路契约

### 5.1 Stream 与消息

- 键:`juhe-ai:{usagequeue}:queue:usage-events`——字面量中的 `{usagequeue}` 是 hash tag;实际键为 `juhe-ai:{<ns>}:queue:usage-events`,`<ns>` 由 rediscfg `DomainNamespace` 按"根 namespace + 域段"合成(生产根 namespace 与域段注册以 rediscfg 现行实现为准,实施时以运行时键值核验);消费者组 `juhe-ai:{<ns>}:usage-events-writers`。
- 消息 payload:`UsageRecordInput` JSON,**以 jsonx 规范形状序列化**(与现行 `NormalizeUsageRecordInput` 输出一致);`PricingSnapshot` 以 `*CostBreakdown` 编码。**快照体量事实**(2026-12-25 用户复核约束取证):快照为**失败记录专属**——成功行与探针流量显式 nil(`chain_usage.go:628` 契约注释,对齐 Node finalization 语义;例外:成功且 body 超限时携带小型 omission 快照,`nonstream.go:1402-1423` 三态门控);请求快照为小标量(Method/Path/脱敏 URL/ClientIP/traceID/档位,不含请求正文);大块仅为失败记录响应快照的 `BodyText`(上游错误响应文本,单字符串 ≤16KB、整快照上限 64KB)。因此 Redis 承载的不是"全量请求内容",Payload 常态为数百字节级标量,大内容仅在失败时出现并随失败记录进 Stream(用户拍板原样保留)。XADD 前经快照收紧(PricingSnapshot any→`*CostBreakdown`,现行 `convertUsageRecordInput` 逻辑**下沉 shared usagewriter 包**供两侧调用);消费侧解码用**递归 token 流解码器**(形态参照 `gatewaysecpol/orderedjson.go`,在 shared usagewriter 内实现为 UsageRecordInput 的自定义解码入口并路由 snapshot 字段)——**必须递归保序**:`jsonx` 现实现只保顶层键序、嵌套对象经 `sortedMapKeys` 排序且直接 `json.Unmarshal` 到 any 不会产生 OrderedObject,嵌套快照(如 headers)往返会变形(T235 回归);数字一律 `json.Number`。禁止普通 `json.Unmarshal` 到 any。
- `MAXLEN` 实施期以生产实测确定:样本取生产 `usage_records` 记录体分布(p50/p95,含失败快照,单快照可达 64KB)与 Redis 现存 `used_memory`,取值满足 Stream 稳态占用 ≤200MB 且 Redis 总量 ≤700MB(为运行态/限流/熔断键域留 ≥300MB),硬上限 500000 条,近似裁剪。实测值与依据写入交付物。

### 5.2 gateway 生产侧与定价适配器

- 收尾 worker 执行:Normalize → 定价冻结 → JSON 序列化(jsonx 规范形状)→ `XADD * MAXLEN ~ N`。
- **定价适配器契约**(第二轮评审 B1 闭合,第三/四轮修正退化语义):在 `chain_pricing.go` 新增实现 `usagewriter.CatalogPricing` 的适配器——目录行取 runtimecache(`chainCatalogPriceRows` 既有转换),经 usagepricing 既有计价路径按行产出完整 billing breakdown,再经快照转换(`chain_media_video_settlement.go` 的 `chainMediaJobPricingSnapshot` 同款逐字段映射,实施时提取共享 helper)产出 `*CostBreakdown`,**行项/倍率/ServiceTier 状态齐全,与现行 `NewCatalog` 输出形状一致**;适配器须同款补齐 `PricingStatus`/`PricingStatusReason` 映射(`chain_media_video_settlement.go:214-217` 形态,该 helper 本身不复制这两个字段)。**适配器失败(目录 miss 且回源失败)沿用现行 freeze 完整路径,非简化 nil**:`pricing_status=catalog_error` 后经现行 `FreezeUsageRecordPricingFacts`(`freeze.go:238-268`)——`cost_usd` 无条件置 0(`applyUnpricedZeroAmounts:214-230` 对 unpriced/catalog_error 在 CostUsd==nil 时置 0,不按计量维度过滤),快照为**非 nil fallback 快照**(`PricingSnapshotForWrite:280-295` 返回 FallbackPricingSnapshot,freeze_test.go:124-158 既有断言锁定)。适配器不复刻该逻辑。`usagepricing.NewCatalog(businessDB)` 直连装配在 gateway 退役。**B1 取舍标注**:runtimecache 目录 TTL 24 小时(非 60 秒),本方案下成本按最长 24h 前目录冻结(失效事件与人工改价触发提前刷新);用户若要求价格即时性,可改选保留 60 秒 PG 直读(现状,目标 1/2 相应改写)——待用户复核。
- XADD 客户端:独立短超时 500ms、单次尝试无内部重试;失败(含 Redis 不可达/OOM)丢弃该记录并计入丢弃计数,不重试不落盘,不带业务错误进请求。
- 退役件:recorder(4096 缓冲)、`usagewriter.Writer`、`FileOverflowSpool`、`FileDeadLetterSpool`、writer 5s 排空、recorder 4s 排空;gateway 停机仅剩 FinalizationQueue 2s 排空,超时未完成任务**沿用现行行为仅 Warn 告警、不新增丢弃计数**(现行 `chain_compose.go` 排空超时即 Warn,`DroppedCount` 只在满队 drop-on-full 时递增——不擅自新增停机计数)。生产 `.env` 实际取值(maxItems/并发)核对列入实施清单。

### 5.3 jobs 消费侧

- 新任务族 `usage-events-consumer` 注册 jobregistry,leader 门控单副本;`XGROUP CREATE ... MKSTREAM` 幂等建组,**起始 ID=0**(从 Stream 中任何已有消息开始消费——新 Stream 无存量,但回滚重放/重建场景下宁可重复消费由幂等兜底,不漏);Redis 连接独立于运行态池。
- 批参数:批 1000 / tick 500ms(沿用现行参数,消费侧调优是独立演进面)。
- 落库流水线:解码(递归保序解码器,§5.1 契约)→ 快照收紧(shared helper)→ `BuildWritePlanIsolated`(逐条校验)→ 合法批 `WriteBatch` → XACK。
- **拒绝与终态分类**(第二轮评审 B4 闭合,第三轮修正上界与错误分类):
  - JSON 解析失败 / plan 非法(空 SystemAccountID、未知 trafficSource 等):逐条跳过 + 计数 + XACK,不阻塞队列。
  - `WriteBatch` 整批失败:**瞬时错误**(默认类,见下白名单)内存重试固定退避 1s、总时长上限 60s,超时弃权、消息留 pending 交 XAUTOCLAIM;**确定性错误**(记录级数据错误白名单命中)拆批二分定位毒条目,**上界 O(N) 次额外 WriteBatch(按插入尝试次数计:单毒条目 ~2log₂N、k 个毒条目最坏 2N-1 次插入尝试;总行处理上界高于此,批规模 ≤1000、次数有界并纳入消费耗时观测)**,毒条目跳过 + 计数 + XACK,其余条目正常落库——毒记录不进 pending、不压水位(2026-11-17 空 owner 毒批停摆 6.5h 的教训延伸)。拆批后仍无法定位(单条即确定性失败)按单条跳过计数。多毒用例:同批两条毒记录、两个半批都递归的场景覆盖。
  - 错误分类采用双白名单,**未命中一律按瞬时**:记录级确定性白名单(22021 非法编码等数据错误);瞬时白名单(57P01 断连、08xxx 连接类、40P01 死锁、40001 序列化失败、**23514 分区缺失——沿用 `partitions.go` 既有"忘日期键后重试"语义,绝不归为毒记录**)。实施交付含错误分类用例表(22021/57P01/08xxx/23514/40P01/40001)。毒记录实测触发字段为**顶层文本字段原始 NUL**(如 errorMessage/traceId;快照 JSON 经 `json.Marshal` 会转义 `\u0000`,PG 不拒绝)。
- pending 回收:消费循环每轮 `XAUTOCLAIM`(idle > 60s,与批重试上限同源);单副本下服务于"consumer 崩溃/重启后回收残留",多副本下重复认领的重复处理由 `ON CONFLICT` 幂等兜底。
- 成功判定:`WriteBatch` 无错误即对整批 XACK(批内 ON CONFLICT 跳过不算错误)。

### 5.4 jobs 探针用量并入同一 Stream

- `probeUsageWriter` 改造:作用域解析(resolveScope,PG 读,jobs 进程内非热链路,保留)后不再 `EnqueueDurable`,改 XADD 同一 Stream(同 payload 契约;探针记录无定价输入,freeze 为空操作)。
- 语义变化登记:现行"满则报错不丢"改为"XADD 失败丢弃计数"——探针用量本体已由 `account_health_outcomes` 落库,用量补记允许丢(代码注释既有口径);空 owner 毒批教训由"resolveScope 失败不投递 + 消费侧 Isolated 逐条隔离"双重承接。
- jobs 侧退役:`wireUsageWriterFamily` 的 Writer/overflow spool/deadLetter/`usageOverflowReplay`(`usagespooldrain.Drainer`)与探针 writer 依赖;spool 目录体系退出运行时(历史文件处置 §9)。

### 5.5 ingestgate 水位接入(三源联合契约)

消费任务实现 `ingestgate.Probe` 并注入统计任务族装配。水位取三源 **payload createdAt** 的最小值(全部按消息 payload 内的 `createdAt` 字段求值,**禁止按 Stream ID 排序近似**——XADD 乱序时 ID 序 ≠ createdAt 序):

1. **未投递源**:`XRANGE` 以**严格大于 last-delivered-id** 为下界(`XRANGE (<last-delivered-id> +)`,排除已投递消息——含上界会把停流期间最后一条已 ACK 消息误入水位,经 ingestgate 停流分支钉死 `SafeCreatedBefore`,最后一条永不聚合);**对该范围内全部未投递条目求最小 payload createdAt,不得只取首条**——XADD ID 序可与 createdAt 序相反(chain_usage.go:567 入队前写 CreatedAt,Normalize 保留),只读首条会让游标越过 ID 更大但 createdAt 更早的记录(尚未认领);
2. **pending 源**:`XPENDING` 全量条目(扩展形式)对应消息的最早 payload createdAt(崩溃残留);PEL 中已被 `MAXLEN` 裁剪的条目(XRANGE 无 payload)跳过 + 计数,不参与水位、不报错;
3. **consumer 内存源**:当前已 `XREADGROUP` 认领、尚未 XACK/弃权的全部批次的最早 payload createdAt(消费中未落库)。内存源与 consumer 的认领/ACK/弃权操作**同一互斥锁**,且 probe 按**未投递源 → pending 源 → 内存源**顺序读取。

**读序闭合论证**:probe 期间被认领的消息——认领时刻起进入内存源(与锁互斥),probe 的内存源读取最后执行,必然可见,闭合"XPENDING 读后、XRANGE 读前的认领窗口"(三源顺序 P→U→M 存在双漏,固定 U→P→M 无);认领后已 XACK 的消息已落库,不需要水位保护;弃权留 pending 的消息被 pending 源覆盖;崩溃后内存清空由 pending 源覆盖。乱序 XADD 反例由"按 payload createdAt 聚合"闭合;裁剪 PEL 反例由"跳过 + 计数"闭合。

- `Ready` = 消费循环活跃(最近 `2×tick` 内完成过一轮消费轮询)。
- `SafeCreatedBefore` 语义:Stream 积压时游标推迟;`MAXLEN` 裁剪掉的记录不在水位内(已丢失,游标越过,§10 登记允许)。
- `DrainStatus` 其余字段随 writer 退役置零值,新计数通道承接(§8)。
- 验收:statsagg / client-ip-stats-aggregation / account-quality-refresh 出数正常;读序反序、乱序 XADD、裁剪 PEL、consumer 停滞四场景单测(§12#7)。

## 6. ip_policy_hits 契约(契约偏差回正)

- gateway 侧:删除 `policycache.go` redis/performance 同步 PG 直写分支与非 redis 分支 `pendingHits` 缓冲,黑名单命中一律 Lua 原子登记 `juhe-ai:{<ns>}:stats:ip-policy-hits`(`<ns>` 同 §5.1 由 DomainNamespace 合成):`field = <ipHash>|<statDate>|<policyId>`,`value = <hitCount>|<lastHitAt>`(RFC3339,取**命中时刻**);Lua 读旧值拆分、count+1、lastHitAt 取较新,单脚本原子;**每次写入脚本内执行 `EXPIRE 2 天`(活跃续期,`DEL` 后新写入的 hash 从首条登记起即带 TTL——"读删后重设"不可行,DEL 后键不存在 EXPIRE 是空操作)**;上限检查同脚本内 `HLEN`(O(1),免独立计数键及其 TTL 一致性问题)。客户端超时 100ms、单次尝试,失败丢弃计数——拒绝路径新增等待 ≤100ms,满足 IP 契约。
- **有界契约**(第二轮评审闭合,恢复既有契约精神;第四轮修正 off-by-one):hash distinct field 上限 **5000**(沿用 IP 设计现行数字,避免契约面扩大),登记 Lua 内判定 **`HEXISTS == 0 && HLEN >= 5000` 时丢弃新 distinct field 并计数**(新 field 会在 HLEN=5000 时被拒,上限恒不突破;既有 field 的累加不受限、必然成功)——与现行"超出窗口丢弃并计数"语义一致;5000 field × ~100B ≈ 0.5MB,内存预算安全。
- statDate 折算:注入现行 settings 时区源(`ipstatsTimezone` 60 秒快照,跟随失效机制)。
- jobs 侧 `ip-policy-hits-consumer`:每 10s Lua 原子读删(HGETALL + DEL 同脚本,field ≤5000)→ 复用 `recordHitsPostgres` 500 行 chunk 批量 upsert(语句形状不变);读删之间到达的命中重新累计到下一轮(Lua 删除后登记幂加,不丢不重)。
- `StatsWriterBridge` 读路径(策略读取)保留不动,只退役写分支。
- 契约同步修订:[IP统计与封禁设计](IP统计与封禁设计.md) §命中统计(:13 机制描述、:316 异步批量口径、:394 固定窗口)按本节重写(5000 上限保留,批量投递改"10s 读删全量 + chunk 500 upsert")。
- 管理面读面形状不变;`client_ip_policy_hits` 表不动。

## 7. 账户行副作用节流(store 注入式接缝)

- **接缝契约**(第二轮评审 B5 闭合):副作用在 `WriteBatch` 内部调用(`store.go:162` → 未导出 `applyAccountSideEffects`),consumer 无法外部拦截——改为在 `PostgresShardStore` 增加**可选节流依赖**(构造配置注入,如 `SideEffectThrottle` 接口;nil = 现行行为,不破坏既有调用方与测试),`WriteBatch` 内部调用副作用写回前经节流层:账户在 30 秒窗内已写过则跳过本次副作用 UPDATE(usage_records 本体写入不受影响)。
- 节流范围:账户级 30 秒窗同时覆盖 `last_used_at` 与健康成功写回(`last_health_success_at` / `next_health_check_at`)——每条成功流量都置 `AccountHealthSuccessAt`(`rows.go:252-260`),仅节流 `last_used_at` 时活跃账户仍每批 UPDATE(首轮评审 B5)。
- **不补写语义**:窗内被跳过的副作用值不排队,窗过后由后续批次的新值覆盖;**持续流量下展示滞后 ≤30s,停止流量后保持最后已写值**。SQL 单调守卫(`last_used_at < 新值`、successNewer)与 D-141 next 计划刷新条件全部保留;D-141 的影响口径:**成功写回最多晚 30 秒生效;被节流跳过的成功会使下一次健康检查最多提前 30 秒**(判定为小时级粒度,分档结果不变,主代理确认不构成 D-141 契约变更)。
- 修改文件:`usagewriter/store.go`(注入点)、`account_health_writeback.go`(节流调用);消费任务装配时提供 30s 窗实现。多副本:消费任务单副本,节流表单实例;未来多 consumer 各自节流,账户行更新频率最多 N 次/30s、单次滞后仍约 30s,允许。进程重启节流表清零,无错误值风险。
- 验收:账户行 UPDATE 频率对照(改造前每批 vs 改造后 ≤1 次/30s/账户);窗内合并、跨窗放行、重启清零、nil 依赖(现行行为)单测。

## 8. 可观测性

- 消费侧采样日志(沿用现行 `usage_record_queue_flush` 风格):每轮消费条数/耗时、积压水位(XLEN、XPENDING 条数——不用 `XINFO GROUPS lag`,MAXLEN 裁剪后可为 NULL)、毒条目跳过计数、节流命中数、消费失败计数、水位裁剪 PEL 跳过计数。
- gateway 侧:FinalizationQueue 丢弃计数沿用 `gateway_usage_finalization_dropped`;XADD 失败并入该计数另标原因;ip 命中登记失败/超限计数同风格。
- 消费侧新计数并入 ingestgate Probe 载荷(§5.5);积压告警口径:XLEN > 100000 或消费停滞 > 5min 记 Error 采样日志(日志面承接,不新增告警设施)。

## 9. 部署与文档同步

- 不新增 env、进程、容器;Stream/MAXLEN/批参数/节流窗均为代码常量(不设开关)。实测依据写入交付物(§5.1)。
- 历史遗留目录:`usage-record-overflow-spool/`、`usage-record-dead-letter/` 中可能有未回放记录,**人工清理前需核对文件并经用户授权**(删除操作);运维手册登记一次性清理步骤与丢失影响说明。
- 文档同步清单(交付内逐项修订,未完成不得宣称任务完成;含第二轮评审补充的现行文档):
  - [PostgreSQL与Redis高性能模式设计](PostgreSQL与Redis高性能模式设计.md):§队列与消费并发(usage 链路/停机排空/spool/死信)、§事务与一致性:210 及 :34/39/52/138/145/198/327 关联行;
  - [IP统计与封禁设计](IP统计与封禁设计.md)::13(机制/上限/缓存)、:316(异步批量口径)、:394(固定窗口)三处;
  - [D-131](../decisions/D-131-用量记录可靠性边界.md)(部分取代标注)、[D-142](../decisions/D-142-统计链路Redis流化解耦.md) 状态、决策索引 README(D-131 取代标注);
  - [架构总览](../architecture/架构总览.md)::312/321;
  - [多节点部署与不停机发布设计](多节点部署与不停机发布设计.md)::16/378/616;
  - [统计指标与分层聚合设计](统计指标与分层聚合设计.md)::693-694(ingest 水位源);
  - [运行日志降噪与终态语义设计](运行日志降噪与终态语义设计.md)::26-28/41(`usage_record_spool_drain_*` 日志);
  - [使用记录延迟健康分档与输出吞吐展示设计](使用记录延迟健康分档与输出吞吐展示设计.md)::86-87/97(直投与 spool 测试表述);
  - [统计数据集与结果库拆分设计](统计数据集与结果库拆分设计.md)::73/82(共享 usagewriter 写入表述);
  - [数据集库分片写入设计](数据集库分片写入设计.md)::7(gateway/jobs 共用 usagewriter 表述);
  - [非对话媒体统一计费设计](非对话媒体统一计费设计.md)::460/484(usagepricing 60 秒缓存兜底表述——随 §5.2 适配器同步);
  - [可靠统计与读写资源隔离设计](可靠统计与读写资源隔离设计.md):标注 Node 时代历史效力;
  - [部署指南](../deploy/部署指南.md)::106/296/550/578;[集群上线与开发兼容指南](../deploy/集群上线与开发兼容指南.md)::56;[linux/README](../deploy/linux/README.md)::30;[troubleshooting](../deploy/troubleshooting/README.md)::46;
  - [develop/运行说明](../develop/运行说明.md)::88;[测试与验证说明](../develop/测试与验证说明.md)::69/327;
  - `docker/single-server/README.md`::25/111-114/166/184;
  - `docs/functions/README.md`:索引本设计;
  - 运维手册(.local):停机步骤、清理步骤。

## 10. 风险与丢失面登记

| 场景 | 现行丢失面 | 改造后丢失面 |
| --- | --- | --- |
| gateway 崩溃/SIGKILL | finalization 队列内 + active 未完成(maxItems/字节预算 + ≤maxConcurrency) + recorder 4096 + writer ~64MB | finalization 队列内 + active 未完成(同公式,净减两段) |
| 停机排空超时(2s) | recorder/writer 排空超时丢弃 | finalization 排空超时未完成任务:沿用现行行为仅 Warn 告警、不计数(§5.2) |
| Redis 故障/OOM(noeviction) | 无对应物 | XADD/HINCRBY 与**全部 Redis 状态写**(限流/熔断/并发/策略缓存)同时失败;统计断 + 运行态降级,恢复后不补 |
| MAXLEN 裁剪 | 无对应物 | 丢最旧,无逐条计数,丢失量靠水位曲线估计;裁剪 PEL 条目跳过计数,水位不覆盖 |
| jobs 停机/消费停滞 | 溢出落盘可回放 | Stream 积压(MAXLEN 内不丢),恢复后追赶,ingestgate 推迟统计游标 |
| AOF(everysec) | 无对应物 | Redis 故障切换时最多 ~1s 计数丢失 |
| 毒记录 | 死信目录人工处置 | JSON/plan 非法逐条跳过计数;DB 确定性错误拆批定位后跳过计数;无人工面 |
| ip hash 读删后 PG 失败/崩溃 | 无对应物 | 丢当轮(≤10s)未消费计数 |
| ip hash TTL 过期 | 无对应物 | 消费停滞 > 2 天丢未消费计数 |
| 定价适配器失败(目录 miss 且回源失败) | 目录读取失败快照为空(cost 列 NULL) | 走现行 freeze 完整路径:pricing_status=catalog_error、cost_usd 无条件置 0、非 nil fallback 快照 |
| 回滚残留 | 无对应物 | git revert 后 Stream/hash 残留未消费,运维手册登记清理(需授权) |

- Redis 升级为统计链路强依赖 + OOM 连带面是本设计最大新增风险,缓解 = §5.1 内存预算(≤700MB)+ MAXLEN 封顶 + ip hash 5000 上限 + XADD/HINCRBY 快速失败丢弃。
- 生产 `.env` 的 FinalizationMaxItems / ConcurrencyGlobalMax / Redis used_memory 实际值核对列入实施清单(两轮评审均列为未核项)。

## 11. 第二批(审计流化,另立计划)

审计链路带 owner lease / 终态唯一写语义,生产当前因 T264/BUG-0372 关闭。第二批与 T264 设置源驱动修复合并设计,单独评审,本设计不含审计改动。

## 12. 验收标准(第一批,可执行判定)

| # | 验收项 | 判定方法 |
| --- | --- | --- |
| 1 | 热链路零 PG 写(限定口径) | 代码审计:gateway 项目无 `usagewriter.Writer` 装配、无 `usagepricing.NewCatalog(businessDB)` 装配;dev 压测期按 **application_name 过滤**(gateway/jobs 启动经 `PGAPPNAME` 设置,实施时核对环境未覆盖)审计 gateway 连接对 `juhe_usage.usage_records` 与 `client_ip_policy_hits` 的写语句为 0——jobs 消费任务与探针补记对这两表的写是改造目标本身,不计入。排除项(不属于本改造):条件功能写(租约/锁/媒体/避让)、审计写(dev 默认 `JUHE_AI_AUDIT_LOG_ENABLED=true`)、目录缓存回源读 |
| 2 | 端到端落库与快照形状 | dev 发有成本维度请求 → `usage_records` 行字段与改造前同形状;`cost_breakdown_snapshot_json` 断言**行项/金额/倍率/ServiceTier 状态齐全**(与现行 NewCatalog 输出对拍);**目录读失败用例**:断言走现行 freeze 完整路径(pricing_status=catalog_error、cost_usd=0、非 nil fallback 快照);payload 往返单测:OrderedObject 键序、json.Number 精度、PricingSnapshot 收紧存活(T235 对齐);`last_used_at`/健康列按 30s 节流(窗内合并、跨窗放行、重启清零、nil 依赖单测) |
| 3 | 黑名单命中 | 构造命中请求:`client_ip_policy_hits` ≤15s 落库,hit_count/last_hit_at(命中时刻)正确;Lua 登记与读删竞态单测(不丢不重);5000 上限边界单测(HLEN=5000 时新 field 丢弃、既有 field 累加,恒不出现 5001)+ 丢弃计数;TTL 续期与**超过 2 天过期**单测;命中请求 PG 操作为 0 |
| 4 | 幂等 | 同一消息重复投递(同 id/createdAt 载荷重放)不产生重复行(ON CONFLICT) |
| 5 | 毒记录与终态 | 非法 JSON、plan 非法(空 SystemAccountID/未知 trafficSource)、DB 确定性拒绝(**顶层文本字段原始 NUL** 触发 22021;快照 JSON `\u0000` 转义不触发)三类:逐条/拆批跳过 + 计数 + XACK,批次继续,水位不被压住;错误分类用例表(22021/57P01/08xxx/23514/40P01/40001)通过且 23514 走分区重试不归毒 |
| 6 | pending 回收与重试 | 杀 consumer 留 pending → 重启后 XAUTOCLAIM 回收落库;瞬时错误重试 60s 弃权留 pending 路径单测;确定性错误拆批定位单测(含 O(N) 上界观测) |
| 7 | ingestgate 水位 | probe 单测六场景:读序认领窗口(U→P→M 无双漏、P→U→M 反例复现)、乱序 XADD·未投递源(ID 序与 createdAt 序相反,含未投递多条取最小 createdAt 而非首条)、裁剪 PEL 跳过、XRANGE 严格边界(停流最后一条已 ACK 不入水位)、consumer 停滞 Ready=false;端到端:statsagg 出数正常、人为积压时 `SafeCreatedBefore` 推迟 |
| 8 | 探针用量 | dev 触发探针 → 记录经 Stream 落库;作用域解析失败不投递语义保持 |
| 9 | 积压与内存(三场景) | (a) 停 jobs + **负载低于 FinalizationQueue 容量**压测 gateway:XLEN 增长、**XADD 失败计数=0 且队列满丢弃计数=0**、gateway 内存**不超过 FinalizationQueue 的 maxItems/字节预算加 active 上界**;(b) Redis 故障注入:XADD 失败丢弃计数可见;(c) 超载压测(队列满):drop-on-full 丢弃计数可见;全程 Redis `used_memory` ≤700MB 观测记录 |
| 10 | 停机与 pending 无泄漏 | gateway SIGTERM 收尾排空 2s 有界(compose stop_grace_period 30s 内);jobs SIGTERM → 等待 >60s(XAUTOCLAIM 窗口)重启 → 断言 XPENDING 无残留且数据落库 |
| 11 | jobregistry | `background_worker_usage_records` / `client-ip-policy-hit-buffer` 退役、新消费任务族登记,注册表断言更新 |
| 12 | 文档同步 | §9 清单(含第二轮补充的 5 份现行文档与 IP 设计三处)逐项核对完成 |
| 13 | 实测交付物 | MAXLEN/批参数依据报告(记录体分布、used_memory、参数取值);适配器与现行定价对拍样本(含边缘模型/媒体) |

验收环境:dev(`pnpm dev` 全家桶 + 真实 dev PG/Redis);生产实施与 spool 历史目录清理单独授权。

## 13. 实施边界与待复核项

- 改动模块:gateway `chain_usage_writer.go`(退役)、`chain_usage.go`(deliverer 换 XADD、recorder 退役)、`chain_pricing.go`(CatalogPricing 适配器,含 PricingStatus 映射)、`chain_compose.go`/`chain_runtime.go`(装配)、`gatewayclientip`(命中登记 Lua 化、policy.go 批量 upsert 迁移)、`gatewaypreauth` 接线;jobs `worker_assembly.go`/`worker_health_usage.go`/`worker_ingestgate.go`/`worker_probe_jobs.go`(writer family 退役、探针 XADD、gate probe)、jobregistry 条目、新消费组件;shared `usagewriter`(`convertUsageRecordInput` 及快照收紧下沉、**递归保序解码器**(形态参照 `gatewaysecpol/orderedjson.go`)、store 节流注入点、jsonx 嵌套排序边界说明、`Writer`/Spool 组件删除)。
- 禁改:`usage_records` 字段与唯一键;FinalizationQueue 边界 env 语义与丢弃语义;定价冻结位置(gateway/jobs 生产侧);审计链路;D-141 判定行为(节流仅改写回节奏);无 env/开关新增。
- 回滚:单 commit 交付,git revert 恢复 T188 直投装配(shared 写侧语义保留于该提交);回滚后 Stream/hash 残留处置见 §9/§10。
- **待用户复核项**(主代理按保守方向采纳,用户改选时回本设计修订并重评受影响范围):
  1. B1 定价目录:A(Redis 缓存目录 + 适配器,24h TTL,价格按最长 24h 前目录冻结;失效事件/人工改价提前刷新)vs B(保留现行 60s PG 直读,价格即时但热链路有 PG 读)。当前按 A 落文。
  2. B5 健康列节流:A(30s 同窗节流 `last_used_at` + 健康成功列,成功写回最多晚 30 秒生效,D-141 分档不变)vs B(只节流 `last_used_at`,健康列每批写回)。当前按 A 落文。
  3. ~~失败快照去向~~ **已确认(2026-12-25 用户拍板)**:A 原样保留——快照为失败记录专属(成功/探针恒 nil)、响应 BodyText 单字符串 ≤16KB(整快照上限 64KB),失败记录随快照进 Stream,内存预算按标量均值 + 失败快照实测体量评估(§12#13)。
