# D-142 统计链路 Redis 流化解耦

## 基本信息

- 日期:2026-12-25
- 状态:已接受(方向经用户批准;实施与契约生效随第一批交付)
- 范围:usage 用量链路(含 jobs 探针用量)、client_ip_policy_hits、账户行副作用写回节奏、gateway/jobs 职责边界
- 关联契约:[网关统计链路Redis流化设计](../functions/网关统计链路Redis流化设计.md)、[存储设计](../functions/PostgreSQL与Redis高性能模式设计.md)、[IP统计与封禁设计](../functions/IP统计与封禁设计.md)
- 关联计划 / 储备:无
- 取代关系(实施交付时在受影响条目与索引标注):修订 T188(2026-11-09 gateway 直投 PG)与 [D-131](D-131-用量记录可靠性边界.md) 四项载体条款——内存队列直投形态、溢出 spool 回放、死信目录与人工处置、"失败批次退出自动链"(改为瞬时失败有界重试、确定性失败逐条跳过计数)。保留 D-131 的"统计允许丢失"精神、`ON CONFLICT` 幂等投递与复核条件(用量承担精确结算职责时重评)。审计链路不在本决策范围(第二批另立)。

## 背景与证据

用户裁决(2026-12-25):统计/计费类数据允许丢失、不要求精确一致,要求 `/v1` 热链路零 PG 写,动态值登记 Redis、jobs 统一消费,后续只优化消费者。取证(经深度档需求评审修正后):现行链路 gateway 内嵌完整数据管道(队列/flush/重试/spool/死信/停机排空约束),且 **jobs 探针用量也经同一 shared Writer 落库**;`client_ip_policy_hits` 黑名单命中在请求协程同步直写 PG,违反 [IP统计与封禁设计](../functions/IP统计与封禁设计.md) 既有"异步批量、请求不等待"契约(git 3060a429e 迁移收口引入,归属实施时复核);jobs 统计聚合 ingestgate 水位门控需接入新载体;单机 Redis `maxmemory 1gb` + `noeviction` 是新载体的硬预算约束。D-131 自留复核条件"部署拓扑无法让回放进程读取各节点溢出文件时重新评估"对应多机形态,本决策将其关闭。

## 备选方案

- 维持内存队列直投,仅放宽 flush 参数:gateway 内嵌管道与多机复核条件原样保留,热链路仍有 PG 写面。
- PG 交接表(Go 现行跨进程手段):每请求一条 INSERT,违背热链路零 PG 写目标。
- Redis Stream 生产-消费(gateway/jobs XADD、jobs 消费者组):热链路零 PG 写,gateway 管道与 jobs writer family 整体退役,Node 时代 Stream+writers 模式有真实先例(含使用记录,见高性能模式计划 2026-06-27 行),允许丢语义下无需精确投递机器。

## 决定

第一批:usage 记录(gateway 收尾 + jobs 探针两条生产流)与黑名单命中统计改经 Redis 交 jobs 消费落库;gateway 写入机器与 jobs 回放器退役;账户行副作用写回(`last_used_at` 与健康成功列)经 store 注入式 30 秒节流窗;`client_ip_policy_hits` 按既有契约回正为异步批量(distinct 5000 上限保留,Lua 原子登记与读删);ingestgate 三源联合水位(内存源 + 未投递源 + pending 源,全部按 payload createdAt 求值)接入 Stream。收尾侧定价快照改经 Redis 缓存目录产出:新增 `CatalogPricing` 适配器(runtimecache 目录行 → usagepricing 计价 → 完整 `*CostBreakdown`),目标定为"热链路零 PG **写** + 快照经缓存目录"——注意 runtimecache 目录 TTL 为 24 小时(非 60 秒),本方案下成本按最长 24h 前目录冻结,主代理采纳项,标注待用户复核(改选 60s PG 直读保留价格即时性);健康列节流同为主代理采纳项待用户复核(改选只节流 `last_used_at`)。失败快照去向经用户确认原样保留(失败专属、BodyText ≤16KB)。消费侧终态分类:JSON/plan 非法逐条跳过;瞬时错误有界重试(60s 弃权留 pending);确定性 DB 错误拆批二分定位毒条目跳过计数——毒记录不进 pending、不压统计水位。Redis Stream 为"允许丢失统计域"的显式例外(存储设计"Redis 不承载未落库消息"条款按此收窄);条件触发的功能写(租约/锁/媒体任务/避让)不进 Redis,维持同步。

## 理由

统计允许丢失,Stream + `MAXLEN` 封顶即完整表达缓冲语义,不引入精确投递复杂度;gateway 删除的管道机器与 jobs writer family 远多于新增的 XADD 面,总复杂度下降;发布窗排空链大幅缩短;消费合并/加速收敛到 jobs 单处;D-131 预留的多机复核条件由此关闭。当年"消灭 Redis n/IPC"针对的是进程间 IPC 队列承载跨进程消息的形态;本决策引入的是允许丢失统计域的短时缓冲,且 Node 先例本身包含使用记录——历史论据以"形态不同"为准,不声称"当年只消灭不容丢失域"。

## 后果

Redis 从缓存件升级为统计链路强依赖,且 noeviction 下 OOM 会连带限流/熔断/并发等全部 Redis 状态写失败(最大新增风险,缓解为内存预算 ≤700MB + MAXLEN 封顶 + XADD 快速失败丢弃);gateway 崩溃丢失窗口缩至 FinalizationDispatch 上限(env 可达 100 万,生产值实施时核对);Redis 故障期收尾产物与 ip 命中丢弃不补;MAXLEN 裁剪丢弃无逐条计数;毒消息跳过计数、无死信人工面;D-131"失败批次退出自动链"的保障不复存在,由允许丢失语义接管。

## 影响

[网关统计链路Redis流化设计](../functions/网关统计链路Redis流化设计.md) 为实施与验收依据;交付内同步:存储设计(§队列与消费并发、§事务与一致性:210 及关联行)、IP 统计与封禁设计(命中统计节)、D-131(部分取代标注)、架构总览、多节点部署、部署指南、docker/single-server/README、functions README 等(完整清单见设计 §9)。参见[决策索引](README.md)。

## 变更记录

- 2026-12-25:按用户裁决登记;深度档需求评审 B1-B11 修订后状态改已接受,补充 jobs 探针用量、ingestgate、Redis 内存预算与 B1/B5 主代理采纳项(待用户复核)。
- 2026-12-25(二轮复评后):修正定价缓存事实(runtimecache TTL 24 小时,适配器需产出完整 `*CostBreakdown`);补充消费侧终态分类(毒记录拆批定位、不压水位)、ingestgate 三源水位契约、ip hash 5000 上限保留、节流 store 注入接缝。
- 2026-12-25(三轮复评后):退化语义对齐源码(适配器失败 = `pricing_status=catalog_error` + 有计量维度时 `cost_usd=0`,非 NULL;**该表述已被下条修正**);水位固定读序 U→P→M 与 XRANGE 严格边界;拆批上界 O(N) 与错误分类双白名单(23514 分区缺失为瞬时);ip hash TTL 在登记 Lua 写入时续期;停机排空超时仅告警不计数。
- 2026-12-25(四轮复评后):适配器失败修正为沿用现行 freeze 完整路径(非 nil fallback 快照,cost_usd 无条件置 0);未投递源按全部条目最小 payload createdAt;ip hash 上限判定改 `HEXISTS==0 && HLEN>=5000`;解码/NUL、按 application_name 归因验收、验收拆分场景补齐;失败快照去向经用户确认原样保留(快照为失败专属、BodyText ≤16KB,用户约束全量内容不进 Redis 的取证结论已落文)。
