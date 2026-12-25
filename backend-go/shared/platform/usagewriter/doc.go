// Package usagewriter is the shared usage-record (使用记录) persistence slice
// used by gateway and jobs, mirroring the Node record pipeline pieces:
//
//	backend/src/storage/usage-record-shards.ts        → shards.go (id 生成、
//	                                                    分片路由、bucket 键)
//	backend/src/storage/usage-records.repository.ts   → rows.go (批量写计划、
//	                                                    列序、默认值、失败归因)、
//	                                                    freeze.go (pricing freeze)、
//	                                                    store.go (分片与目录落库)
//	backend/src/modules/gateway/usage/record-queue.service.ts
//	                                                  → records.go (normalize、
//	                                                    snapshot bounding)
//	backend/src/shared/rfc3339.ts                     → rfc3339.go
//	backend/src/shared/queue-size.ts                  → size.go
//
// # D-142 统计链路 Redis 流化（2026-12-26 第一批）
//
// gateway 收尾路径与 jobs 探针经 stream.go/streampayload.go 直投 Redis Stream
// （XADD 500ms 超时单次、256KB 体量检查、容量熔断端口），jobs
// usage-events-consumer 消费落库；进程内 Writer 队列、溢出/死信 spool、
// FinalizationDispatch 与 usagespooldrain 均已退役。store.go 在 WriteBatch
// 内保留分片事务、分区 ensure、ON CONFLICT 幂等与提交后的账户行副作用
// （节流补写见 sideeffect_throttle.go，§7）。
//
// # 与 G17 (gateway/internal/gatewayusage) 的契约关系
//
// gateway/internal/gatewayusage 冻结了 UsageRecorder port；2026-11-09 T188
// 起其 UsageRecordInput 是本包 UsageRecordInput 的类型别名（编译期同型）。
// 分片 id 格式按 G17 的声明归属本 slice
// （"The shard-id format stays with the writer slice (J-F/G20)"）。
//
// # pricing freeze
//
// freeze.go 复刻 freezeUsageRecordPricingFactsAsync 的冻结时点语义：记录在
// 收尾时点定价一次，冻结的 pricingSnapshot 之后不再按未来目录重新解释
// （对照 gateway/internal/pricing 包注释中的冻结声明；定价算法本身留在
// C03 的 pricing 包，本包通过 CatalogPricing port 调用）。
//
// 所有时间源为注入 Clock；单元测试跑内存 mock/miniredis 与临时目录，真实 PG
// 集成测试经 pgtestkit 授权门（JUHE_AI_TEST_EXTERNAL=1）访问隔离测试库。
package usagewriter
