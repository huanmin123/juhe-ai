// Tests alongside pg_schema.go. The golden counts are extracted from the Node
// PostgreSQL schema sources (backend/src/storage/postgres-schema.ts); regenerate
// them when the Node sources change. The live-database smoke test is opt-in via
// the JUHE_AI_PG_SCHEMA_SMOKE_URL environment variable.

package schema

import (
	"bytes"
	"context"
	"crypto/pbkdf2"
	"crypto/sha512"
	"database/sql"
	"encoding/base64"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// goldenPostgresSchemaStatementCount is the number of statements produced by
// collectPostgresSchemaStatements() in backend/src/storage/postgres-schema.ts,
// plus the Go-appended statements (model-check question bank table, its
// indexes and is_builtin ALTER column, the custom_question_ids ALTER columns,
// the stats success_cost_usd ALTER column statements and the Go-appended
// backfill_progress marker table — the six stats backfill UPDATE statements
// were retired to the --apply-success-cost-backfill subcommand, 2026-10-12 —
// the chat_conversations
// account-binding ALTER columns, the model_quality_schedules
// interval_minutes CHECK migration DO block, the accounts
// health_check_endpoint_mode audio/video CHECK migration DO block, the M2
// media_jobs table with its three indexes, the usage_records
// output_video_seconds ALTER column, the chat_assets media CHECK migration DO
// block, the system_accounts expedited_account_limit ALTER column, the
// accounts expedited_recovery_enabled ALTER column, and the accounts
// capability_domain ALTER column (AI 账户能力域拆分
// PLAN-20261011T141004000Z); the retired bind-mode ALTERs
// were removed with the account-only binding migration, and the model-check
// question-tests submission-gate table adds its two indexes and the question
// bank last_test ALTER columns). 2026-10-12 AI 问答简化（决策 F）批次 -15：
// chat_conversations 八个工具绑定列的 CREATE/ALTER、chat_user_tool_preferences
// 与 chat_image_generations 两表及其两枚索引从当前 schema 退役。
// Regenerate them when either source changes.
// 调度偏好独立实体（PLAN-20261012T033000000Z P1）批次 +7：scheduling_preferences
// 建表、api_keys.scheduling_preference_id 幂等 ALTER、scheduling_preferences
// 四枚索引与 api_keys 绑定列索引。v2 用户裁决修订（2026-10-13）第 4 条批次 +1：
// scheduling_preferences.enabled 存量库幂等 DROP COLUMN（列退役，创建即启用）。
// 模型检测超时处罚开关批次 +2：model_quality_policies /
// model_quality_schedules 各一条 timeout_penalty_enabled 幂等 ALTER。
// 媒体工作室 P0 批次（媒体工作室设计 §3）+12：studio_assets / studio_tasks /
// studio_operations / studio_user_asset_usage 四张建表、api_keys.studio_
// domains_json 幂等 ALTER、api_keys purpose CHECK 迁移 DO 块，以及
// idx_api_keys_studio_purpose_unique 与 studio 五枚索引（business indexes）。
// studio 退场契约修订（2026-10-14）批次 -2：破坏性 studio-retirement-tables
// 与 studio-retirement-api-keys-column 两条退出当前 schema（破坏性清理收敛到
// 显式维护命令 --apply-studio-retirement）；purpose CHECK 迁移 DO 块改写为
// 三值 legacy 词表的加法式修复（二值存量库修回三值），语句仍在。
// 718→700：2026-10-14 监控改造退役系统指标六表（system_metrics_*×3、
// process_event_loop_*×3，各 1 TABLE+2 INDEX=18 条 stats DDL）——实现随
// f1991b708 删除，本金数漏改（2026-10-17 专门批取证回正）。
// 700→678：供应商与上游协议面重构批（设计 §9 一次性裁决第 2 步切片，
// juhe_business 335→313）——-9 旧建表（providers、provider_protocol_
// profiles、profile families、provider_model_catalog、custom_provider_
// models、两张 provider default health-check、旧 account_supported_models、
// account_model_mappings）+7 新增（vendors、models、account_connections、
// account_endpoint_modes、account_supported_models 新形态、
// account_entry_mappings、account_connections 反向外键守卫 DO 块）、-23/+3
// 索引（删 provider/profile 维度 accounts 六枚与 oauth refresh 两枚、trigram
// 一枚，groups 四枚，旧表五枚目录/唯一索引与 supported_models/mappings 三枚；
// 加 idx_models_identity_unique、idx_groups_owner_name_unique、
// idx_groups_owner_default_unique）、-1/+0 触发器（profiles 脏标记触发器与
// mark_dirty_profile/profile_dirty_trigger 两函数随 provider_protocol_profiles
// 退役，CREATE/DROP 成对移除）。
// 678（±0）：2026-10-17 复审 blocker 修复批——accounts 健康检查三列
// （health_check_connection_id / health_check_endpoint_mode /
// health_check_model）转 nullable、health_check_endpoint_mode CHECK
// 22→25 值（建表内联与 accounts-health-check-endpoint-mode-pg-check DO 块
// 重建均原位改写、不新增语句），account-list-projection-pg-dirty-triggers
// 的 ROW() 比较纳入 vendor_code / connection_driver_code / oauth_type /
// health_check_connection_id；语句总数与 DO 块数不变。
// 678→679：2026-10-18 修复批——dbb2543e6 移除旧 account_model_mappings
// 建表但运行时仍读写（key-model 恢复 CheckContract、seed、accounts/usage
// 域），fresh 库 chain 网关启动 CheckContract fail-fast；恢复 ensure 建表
// （+1 TABLE juhe_business，providers 外键随收敛移除），存量迁移语义不变。
// 679→686：2026-10-18 修复批（同日第二笔）——dbb2543e6 同批移除的其余
// 7 张旧供应商表（providers、provider_protocol_profiles、profile families、
// provider_model_catalog、custom_provider_models、两张 provider default
// health-check）运行时仍读写，恢复 ensure 建表（+7 TABLE juhe_business，
// 列与约束逐字取回 dbb2543e6^ 版本，protocols 复合外键保留——该表仍在
// 当前建表清单；旧表索引不补建），存量数据迁移语义不变。
// 686→678：A 路线撤 shim 批（同日第三笔）——迁移窗口 shim 一次性收敛撤除
// （设计 §9 第 11 条：删除所有旧字段和旧 seed，不提供兼容分支）：撤回上述
// 679→686 恢复的 8 张旧表 ensure 建表（-8 TABLE juhe_business），配套旧
// seed（pgSeedLegacyProviders/Profiles、旧 provider_model_catalog 目录种子）
// 与 pgNullableText 同批删除；种子语句不计本 golden，总数变化仅 -8。
// 682→683：用量记录压缩标记批——usage_records compaction_expected 幂等
// ALTER 一条（使用记录延迟健康分档设计 §压缩请求识别；建表内联同位改写、
// 不另计语句）。683→689：provider 维度持久列退役批（B4①）——juhe_business
// +6 DROP COLUMN 幂等退役语句；codex 三表 -3 CREATE INDEX（boundary）+3
// DROP COLUMN，组内合计不变。689→691：media_jobs 归属改列批（AI 问答免 Key
// 直调计划 §3.3）——juhe_business +2（owner_system_account_id 幂等 ALTER 与
// api_keys 归属回填 UPDATE 各一条）。691→693：B4 两表 provider 维度收尾批
// ——juhe_business +2（account_test_tasks / media_jobs 各一条
// provider_protocol_profile_id 幂等 DROP COLUMN，写入面同批停写）。
// 693→681：2026-10-30 B08 撤除 12 条幂等收列语句（业务 9：scheduling_
// preferences.enabled 1 条 + business-provider-dimension-retirement 组 8 条；
// codex 3：codex-context-provider-code-retirement 组 3 条）——生产只读预检
// 确认 12 条目标旧列全部不存在，收列退役完成；当前 schema 0 条 DROP COLUMN。
// 675：2026-10-30 B09 退役 authorization_*_usage_range_windows 两表
// （-2 TABLE -6 INDEX +2 DROP TABLE），juhe_stats 238→232。
// 675→678：2026-10-30 models 能力声明三列批（T82 根治）——juhe_business +3
// （models-capability-declaration-pg-columns 组三条幂等 ALTER；建表 DDL 原位
// 加列不另计语句）。678→679：AI 账户后台自动探测总开关批（W1 存储列）——
// juhe_business +1（account-background-probe-pg-column 幂等 ALTER；建表 DDL
// 原位加列不另计语句）。679→627：my-chat 会话面退役批（演练场设计 §8）——
// juhe_chat 组 52 条 DDL 整组移除（pg_schema_chat.go 删除；chat_* 11 表不再
// 进当前 schema，dev 清库/生产备份后 drop 由维护窗口另行授权）。
// 627→628：AI 账户每分钟请求上限批（设计 §7.1）——juhe_business +1
// （account-rpm-limit-pg-column 幂等 ALTER；建表 DDL 原位加列不另计语句）。
// 628→630：时间计划闸门批（时间计划闸门与账户状态解耦设计 §3.1）——juhe_business
// +2（accounts / api_keys 各一条 availability_schedule_gate 幂等 ALTER；建表
// DDL 原位加列不另计语句）。
// 630→634：用量统计消费水位批（BUG-0345 根治）——juhe_usage +4
// （两个统计聚合器各一列幂等 ALTER + 各一条部分索引）。
// 634→622：账户名称搜索去索引化批——juhe_business -12（3 张派生词项表
// 建表语句 + 9 枚相关索引；搜索读取侧改为 accounts.name 直查，pg_trgm
// 扩展与 idx_accounts_name_c_trgm_lookup 保留）。
// 622→623：2026-11-05 九家真实厂商收口——juhe_business +1（accounts
// vendor_code/connection_driver_code 一致性 CHECK 的幂等 ALTER DO 块）。
// 623→625：2026-11-06 媒体任务索引批——juhe_business +2（media_jobs
// owner_system_account_id+created_at 与 status+created_at 两条幂等 CREATE
// INDEX）。
// 625→641：2026-11-06 代理池批——juhe_business +16（4 条建表/序列语句、
// 4 条幂等 ALTER、1 个二选一 CHECK/FK DO 块、6 条索引、1 个 dirty 触发器
// 块）。设计见 docs/functions/代理池设计.md §4.6/§11.2。
// 641→650：2026-11-07 API Key 安全策略批A 存储（API Key 安全策略与出站内容
// 脱敏设计 §4.1）——juhe_business +7（security_policies 建表、
// api_keys.security_policy_id 幂等 ALTER、安全策略索引组 5 条），
// juhe_usage +2（usage_records security_policy_applied / pii_hits_json 幂等
// ALTER；建表 DDL 原位加列不另计语句）。
// 650→637：2026-11-07 跨协议 Responses→Chat 桥退役批——juhe_codex_context
// 组 13 条整组移除（schema 不再保留；存量 schema 由 revision 20 升级步骤
// DROP，ensure-schema 不再预建）。
// 637→638：2026-11-07 防护次数写后缓存批（API Key 安全策略与出站内容脱敏
// 设计 §4.3.1）——juhe_business +1（security_policies.protection_count 幂等
// ALTER；revision 21 纯 DDL 空号）。
// 638→642：T117b 支撑索引批（账户域表结构与索引审计报告-2026-11-04 §一）——
// juhe_business +4（account_supported_models(model_id,account_id)、可用性投影
// account_id、models(system_account_id,scope,vendor_code)、
// system_sessions(system_account_id,last_seen_at DESC)；media_jobs
// owner_created 原位补 id DESC 后缀不改计数）。
// 642→637：T117c 冗余索引回收批 -5（同上方 per-schema 注释；proberepo
// EnsureSchema 的重复唯一索引语句删除属 shared 模块不计入）。
// 637→639：2026-11-09 演练场产物暂存 PG bytea——juhe_business +2
// （playground_artifacts 建表 + created_at 索引）。
// 639→641：2026-11-09 非业务数据保留清理索引批——juhe_stats +2
// （background_task_runs.created_at、background_job_leases.lease_until）。
// 641→627：2026-11-10 退役 usage shard 目录四表——juhe_usage -14
// （4 CREATE TABLE + 10 CREATE INDEX，revision 23）。
// 627→628：2026-11-13 T207 收口批（revision 24）——juhe_business +1
// （account-circuit-outbox-status-failed-pg-check：outbox 终态 failed 的
// 幂等 CHECK 约束替换 DO 块；建表 DDL 原位放宽词表/不变式并具名不改计数）。
// 628→629：2026-11-19 单 IP 并发限制迁至 API Key 批（revision 25）——
// juhe_business +1（api-key-client-ip-concurrency-limit-pg-column 幂等
// ALTER；api_keys 建表 DDL 原位加列不另计语句）。
// 629→630：2026-11-19 非对话媒体统一计费批（revision 26）——juhe_business
// +1（models-media-pricing-json-pg-column 幂等 ALTER；models 建表 DDL
// 原位加列与对象 CHECK 不另计语句）。
// 630→631：2026-11-20 向量/重排协议批（revision 27）——juhe_business +1
// （account-endpoint-mode-pg-check 幂等约束替换 DO 块；account_endpoint_modes
// 与 accounts.health_check_endpoint_mode 两处建表 CHECK 原位扩到 27 值，
// accounts-health-check-endpoint-mode-pg-check 的定位谓词改为 rerank_json）。
// 631→718：2026-11-21 授权接收方确认与来源治理批（revision 28）——
// juhe_business +87（40 ADD COLUMN、5 CREATE TABLE、23 CREATE INDEX、
// 13 DO、6 DROP INDEX；明细见 per-schema 注释）。
// 718→719：2026-11-21 向量/重排独立能力域批（revision 29）——juhe_business
// +1（account-capability-domain-vector-rerank-pg-check：capability_domain
// CHECK 四值→六值的幂等约束替换 DO 块；建表内联与存量守卫 ALTER 原位扩到
// 六值，不新增语句；明细见 per-schema 注释）。
// 719→716：2026-11-21 授权屏蔽功能退役批——juhe_business -3（撤销
// resource_authorization_blocks 建表与 2 条部分索引；撤销前后 revision 28/29
// 均未发布，直接删除不留退役语句；明细见 per-schema 注释）。
// 716→669：2026-11-22 revision 31 授权治理简化批（授权治理模型大简化裁决）——
// juhe_business -47（4 表 + 26 条 revision 28 加列 + settings.enabled 原生列 +
// 10 条索引 + 6 个退役 CHECK DO 块 + 1 条 enabled ALTER DEFAULT 退役；撤销
// 前后 revision 28/29/30 均未发布，直接删除不留退役语句；3 个 status CHECK
// DO 块与 4 条 open 唯一索引为原位改写 7 值词表、不另计语句；存量 dev 库由
// revision 31 authz-claim-simplification 步骤 DROP 收敛；明细见 per-schema
// 注释）。
// 669→667：2026-11-22 revision 31 补删批（额度 limits_json 全链退役裁决）——
// juhe_business -2（runtime/grants 两条 limits_json quota_snapshot 部分索引；
// runtime/grants 两处 limits_json 建表内联基列与配额脏标记函数 CASE 收敛为
// 原位改写不另计语句，两个授权 scope binding seed CTE 为种子常量不计本
// golden；存量 dev 库两列由 revision 31 步骤 DROP、授权绑定行由步骤 DELETE）。
// 667→671：2026-11-22 演练场图像工作台批——juhe_business +4
// 671→670：2026-11-22 授权团队历史成员退役批（revision 32）——成员表 DDL
// -2（status/removed_at 列删）、索引族 -1（team(team_id,status) 删，唯一
// partial 索引并入全列唯一）
// （playground_artifacts.job_id 幂等 ALTER、playground_image_jobs 建表 +
// account_created / expiry 部分索引 2 条；演练场设计 §5.1）。
// 677→675：2026-11-23 revision 33 归还退役批——juhe_business -2（sources
// returned_at/returned_by 两条幂等 ADD COLUMN 撤销；3 个 status CHECK DO 块
// 与 grants/sources 两条 ended_at CHECK DO 块原位改写 6 值词表不另计语句）。
// Regenerate them when either source changes.
// 675→683：revision 35 视频工作台新增 8 条加法 DDL。
// 683→684：revision 36 集级生成设置加法列。
// 689→692：T248 revision 37 存量形状收敛批——juhe_business +3（运行时
// account_circuit_reconcile_cursors / account_health_probe_request_outbox
// 建表各一条 + pending 索引一条；fresh 与生产存量同形，运行时懒建保留为
// no-op；存量库由 revision 37 同一停写事务补齐）。
// 692→694：2026-11-28 视频素材 URL 批——juhe_business +2
// （playground_video_assets.external_url 幂等 ADD COLUMN + category CHECK
// 重建 DO 块；参考视频作为集内素材只保存公网 URL）。
// 694→692：revision 38 目标 schema 最后一批收敛（设计 §9.11）——
// juhe_business -2（protocols / protocol_endpoint_families 两张旧表各一条
// CREATE 删除；accounts 列收敛是 CREATE TABLE 文本原位改写不另计语句）。
// 692→693：revision 40 账户协议面锁定加法批（账户协议面选择改造）——
// juhe_business +1（account-protocol-face-pg-column 幂等 ALTER；accounts
// 建表 DDL 原位加 protocol_face 列与内联四面 CHECK，不另计语句）。
// revision 41 协议单选终态只原位改写 accounts 建表内联 CHECK 词表（四面→
// 九值 + NOT NULL）与守卫 ALTER 词表，语句数不变（693）。
// 693→698：2026-12-05 统计滚动前缀批（revision 43）——juhe_stats +5
// （usage_scope_daily_prefix 建表、end 索引、stat_date 维护索引、
// usage_scope_daily_prefix_dirty 建表、dirty min_changed_date 扫描索引）。
// 698→686：2026-12-05 T299② 旧范围窗口表退役批（revision 44）——juhe_stats
// -12（usage_scope_range_windows / usage_range_window_requests 两表 -2
// CREATE、7 条范围窗口索引、5 条 media-stats-pg-columns 媒体 ALTER 撤销；
// +2 DROP TABLE 走破坏相，与 B09 同口径）。
// 686→685：2026-12-08 accounts.vendor_code 退役批（revision 45）——
// juhe_business -1（accounts vendor/driver 一致性 CHECK 幂等 ALTER DO 块
// 撤除：CHECK 与列由 revision 45 accounts-vendor-code-drop 步骤删除，fresh
// 建表即终态；dirty-triggers 语句原位改写为四臂形状、不另计语句）。
// 685→680：2026-12-10 账户内多 Key 退役批（revision 46）——juhe_business -5
// （account_api_key_runtime_states / account_api_key_pool_probe_cursors 两表
// CREATE 撤除、五枚 key 池运行态索引撤除、破坏相新增 2 条 DROP TABLE 走
// Source account-apikey-pool-retirement，与 revision 44 同口径；key 池运行态
// 触发器与函数是 dirty-triggers 语句内文本原位改写为五臂形状、不另计语句）。
// 680→685：2026-12-13 父子账户容器批（revision 47）——juhe_business +5
// （account_families 建表、accounts.family_id 幂等 ADD COLUMN、
// account-families-account-fk 守卫 DO 块、父容器名唯一索引与子账户
// family_id 部分索引；纯加法、无数据步骤）。
// 685→688：revision 48 清敏标记补列、待处理部分索引与手动测试账户索引。
// 688→686：revision 49 模型检测综合计分与单档检测批 -2（超时处罚开关退役：
// model-quality-timeout-penalty-pg-column 两条幂等 ADD COLUMN 撤销；策略 /
// 计划两表建表 DDL 原位去 profile 与 timeout_penalty_enabled 列、处罚快照表
// 原位去 profile 列，不另计语句）。
// 686→685：2026-12-18 账户直连代理绑定列退役批——juhe_business -1（
// idx_accounts_proxy_profile 索引语句撤除；建表 DDL、约束与 dirty-triggers
// 语句原位收敛不另计语句）。
// 685→681：2026-12-19 独立池健康探测退役批（revision 52）——juhe_business -4
// （proxy_profiles 三条池健康列幂等 ALTER 与 idx_proxy_profiles_pool_health_due
// 索引语句撤除；建表 DDL 与 proxy-pool-dirty-triggers 语句原位收敛为
// test_status failed 跃迁门不另计语句；三列由步骤
// proxy-pool-health-retirement 的 DROP 目标声明承载）。
// 681→686：2026-12-22 定时检查两档间隔与连续不达标处罚批（revision 53）——
// juhe_business +5（model-quality-schedule-tiered-interval-pg-columns 四条
// 幂等 ADD COLUMN 与 model-quality-schedule-tiered-interval-pg-checks 一个
// 五具名 CHECK DO 块；建表 DDL 原位加列与内联 CHECK 不另计语句）。
const goldenPostgresSchemaStatementCount = 694

// goldenPostgresSchemaStatementCountsPerSchema pins the per-schema statement
// counts of collectPostgresSchemaStatements().
var goldenPostgresSchemaStatementCountsPerSchema = map[string]int{
	// 335→313：供应商与上游协议面重构批（见上方 golden 总数注释的 -9+7/-23+3
	// 明细，全部落在 juhe_business）。313→314：2026-10-18 修复批恢复旧
	// account_model_mappings ensure 建表（见上方总数注释）。314→321：同日
	// 第二笔恢复其余 7 张旧供应商表 ensure 建表（+7 TABLE）。321→313：A 路线
	// 撤 shim 批一次性撤回上述 8 张旧表 ensure 建表（-8 TABLE）。313→316：
	// 超级分组首批 +3（groups.group_kind 幂等 ALTER、super_group_members
	// TABLE、idx_super_group_members_member_group INDEX）。53→54：用量记录
	// 压缩标记批 +1（usage_records compaction_expected 幂等 ALTER）。
	// 316→322：provider 维度持久列退役批（B4①）+6（business 六列幂等
	// DROP COLUMN 退役语句）。322→324：media_jobs 归属改列批（AI 问答免 Key
	// 直调计划 §3.3）+2（owner 列幂等 ALTER 与归属回填 UPDATE）。324→326：
	// B4 两表 provider 维度收尾批 +2（account_test_tasks / media_jobs 各一条
	// provider_protocol_profile_id 幂等 DROP COLUMN）。326→317：2026-10-30
	// B08 撤除 business 9 条幂等 DROP COLUMN（enabled 1 + provider 维度 8）。
	// 317→320：models 能力声明三列批（T82 根治）+3（三条幂等 ALTER）。
	// 320→321：后台自动探测总开关批 +1（account-background-probe-pg-column）。
	// 321→322：AI 账户每分钟请求上限批 +1（account-rpm-limit-pg-column）。
	// 322→324：时间计划闸门批 +2（accounts / api_keys 各一条
	// availability_schedule_gate 幂等 ALTER）。324→312：账户名称搜索
	// 去索引化批 -12（3 TABLE + 9 INDEX）。312→313：2026-11-05 九家真实
	// 厂商收口 +1（accounts vendor/driver 一致性 CHECK 幂等 ALTER）。
	// 313→315：2026-11-06 媒体任务索引批 +2（media_jobs owner+created、
	// status+created 幂等 CREATE INDEX）。315→331：2026-11-06 代理池批 +16
	// （详见总数注释）。331→338：2026-11-07 API Key 安全策略批A 存储 +7
	//（security_policies 建表 + api_keys.security_policy_id 幂等 ALTER +
	// 索引组 5 条，详见总数注释）。338→339：2026-11-07 防护次数写后缓存批
	// +1（security_policies.protection_count 幂等 ALTER，详见总数注释）。
	// 339→343：T117b 支撑索引批 +4（account_supported_models(model_id,account_id)、
	// 可用性投影 account_id、models owner 三列、system_sessions owner 两列；
	// media_jobs owner_created 原位升级三列不改计数）。
	// 343→338：T117c 冗余索引回收批 -5（accounts 五枚 0 扫描无查询引用索引：
	// credential_fingerprint / owner_name_lookup / type_c_trgm_lookup /
	// system_account_last_used / owner_list_order，生产已同步 DROP
	// CONCURRENTLY；审计报告-2026-11-04 §6）。
	// 338→340：2026-11-09 演练场产物暂存 PG bytea +2（playground_artifacts
	// 建表 + created_at 索引；多节点无需共享盘）。
	// 340→341：2026-11-13 T207 收口批 +1（account-circuit-outbox-status-failed-pg-check
	// 约束替换 DO 块，revision 24；详见总数注释）。
	// 341→342：2026-11-19 revision 25 单 IP 并发限制迁至 API Key +1
	// （api-key-client-ip-concurrency-limit-pg-column 幂等 ALTER）。
	// 342→343：2026-11-19 revision 26 媒体统一计费 +1
	// （models-media-pricing-json-pg-column 幂等 ALTER）。
	// 343→344：2026-11-20 revision 27 向量/重排协议 +1
	// （account-endpoint-mode-pg-check 幂等约束替换 DO 块）。
	// 344→431：2026-11-21 revision 28 授权接收方确认与来源治理 +87
	// （40 条幂等 ADD COLUMN：system_accounts/system_teams.deleted_at、
	// grants 的接收/审批/来源/周期/结束字段、authorizations 的状态/接收模式、
	// sources 的 grant_id/接收/拒绝/归还/复核/双修订/周期字段、
	// group_authorization_settings 快照字段；
	// 5 张新表：分组快照账户、屏蔽、通知、发起暂停、offer cooldown；
	// 23 条幂等索引含旧 active-only 唯一索引的 DROP 后重建；
	// 13 个 DO 块：用户名/团队名唯一索引切换、grant 接收状态 CHECK、
	// 快照模式 CHECK、通知类型 CHECK 等；6 条旧唯一索引 DROP INDEX IF EXISTS）。
	// 432→429：2026-11-21 授权屏蔽退役批 -3（resource_authorization_blocks
	// 建表 + 2 索引撤销）
	// 431→432：2026-11-21 revision 29 向量/重排独立能力域 +1
	//（account-capability-domain-vector-rerank-pg-check 约束替换 DO 块）。
	// 432→382：2026-11-22 revision 31 授权治理简化批 -47（4 张退役表建表 +
	// 8 条表相关索引 + grants/sources pending_expiry 2 条索引 + 26 条
	// revision 28 加列 + group_authorization_settings.enabled 原生列（建表
	// DDL 原位删除不另计语句）+ 1 条 enabled ALTER DEFAULT + 6 个退役 CHECK
	// DO 块；3 个 status CHECK DO 块与 4 条 open 唯一索引原位改写 7 值词表
	// 不另计语句；撤销前后 revision 28/29/30 均未发布，直接删除不留退役
	// 语句，存量 dev 库由 revision 31 步骤 DROP 收敛）。
	// 382→380：2026-11-22 revision 31 补删批 -2（runtime/grants 两条
	// limits_json quota_snapshot 部分索引；两处 limits_json 建表内联基列与
	// 配额脏标记函数 CASE 收敛为原位改写不另计语句，两个授权 scope binding
	// seed CTE 为种子常量不计本 golden）。
	// 380→384：2026-11-22 演练场图像工作台批 +4（playground_artifacts.job_id
	// 幂等 ALTER、playground_image_jobs 建表 + account_created 索引 +
	// expiry 部分索引；演练场设计 §5.1）。
	// 383→390：工作台的六张表和 sets_updated 索引。
	// 390→388：2026-11-23 revision 33 归还退役批 -2（sources
	// returned_at/returned_by 两条幂等 ADD COLUMN 撤销；3 个 status CHECK
	// DO 块与 grants/sources 两条 ended_at CHECK DO 块原位改写 6 值词表
	// 不另计语句，存量 dev 库由 revision 33 authz-return-retirement 步骤
	// DROP 收敛）。
	// 388→396：revision 35 视频工作台项目、素材、分镜、拆镜账本和归档。
	// 396→399：revision 36 集级生成设置加法列（上方计数注释的当前值）。
	// 399→402：T248 revision 37 存量形状收敛批 +3（两张运行时交接表建表 +
	// pending 索引；fresh 与生产存量同形）。
	// 402→404：2026-11-28 视频素材 URL 批 +2（external_url 幂等 ADD COLUMN
	// 与 category CHECK 重建 DO 块）。
	// 404→402：revision 38 收敛批 -2（protocols / protocol_endpoint_families
	// 两张旧表 CREATE 删除）。402→403：revision 40 账户协议面锁定加法批 +1
	// （account-protocol-face-pg-column 幂等 ALTER；建表 DDL 原位加列不另计
	// 语句）。revision 41 协议单选终态只原位改写列/约束词表，语句数不变。
	// 403→402：revision 45 vendor_code 退役批 -1（accounts
	// vendor/driver 一致性 CHECK 幂等 ALTER DO 块撤除；dirty-triggers 语句
	// 原位改写为四臂形状不另计语句）。
	// 402→397：2026-12-10 账户内多 Key 退役批（revision 46）-5（key 池运行态
	// 两表 CREATE 撤除 + 五枚索引撤除 + 破坏相 2 条 DROP TABLE；dirty-triggers
	// 语句原位改写为五臂形状不另计语句）。
	// 397→402：2026-12-13 父子账户容器批（revision 47）+5（account_families
	// 建表、accounts.family_id 列、外键 DO 块、两枚索引）。
	// revision 48 清敏标记补列、待处理索引与手动测试账户索引 +3。
	// revision 49 模型检测综合计分与单档检测批 -2（model-quality-timeout-
	// penalty-pg-column 两条幂等 ADD COLUMN 撤销；三表建表 DDL 原位去列不另
	// 计语句）。686→685 / 403→402：2026-12-18 账户直连代理绑定列退役批 -
	// 1（idx_accounts_proxy_profile 索引语句撤除；建表 DDL / 约束 / 触发器
	// 文本原位收敛不另计语句）。
	// 402→398：2026-12-19 独立池健康探测退役批（revision 52）-4（proxy_profiles
	// 三条池健康列幂等 ALTER 与 idx_proxy_profiles_pool_health_due 索引语句
	// 撤除；建表 DDL / 触发器文本原位收敛不另计语句）。
	// 398→403：2026-12-22 定时检查两档间隔与连续不达标处罚批（revision 53）
	// +5（model-quality-schedule-tiered-interval-pg-columns 四条幂等 ADD
	// COLUMN 与 model-quality-schedule-tiered-interval-pg-checks 一个五具名
	// CHECK DO 块；建表 DDL 原位加列与内联 CHECK 不另计语句）。
	"juhe_business": 410,
	// 52→0：my-chat 会话面退役批（演练场设计 §8）——juhe_chat 组 52 条整组
	// 移除，schema 不再保留。
	"juhe_dataset": 7,
	// 53→54：用量记录压缩标记批 +1（compaction_expected 幂等 ALTER）。
	// 54→58：用量统计消费水位批 +4（两个聚合器各一列幂等 ALTER 与各一条
	// 部分索引）。58→60：2026-11-07 API Key 安全策略批A 存储 +2
	//（usage_records security_policy_applied / pii_hits_json 幂等 ALTER）。
	// 60→46：2026-11-10 退役 usage shard 目录四表 -14（4 TABLE + 10 INDEX，
	// revision 23）。
	// 49→50：revision 57 模型健康明细活动查询部分索引 +1。
	"juhe_usage": 50,
	// 256→238：同六监控表退役 -18（2026-10-17 专门批取证回正）。
	// 238→232：2026-10-30 B09 退役 authorization_*_usage_range_windows 两表
	//（-2 TABLE -6 INDEX +2 DROP TABLE）。232→234：2026-11-09 保留清理
	// 索引批 +2（background_task_runs.created_at / background_job_leases.lease_until）。
	// 234→239：2026-12-05 统计滚动前缀批 +5（usage_scope_daily_prefix 建表、
	// end 索引、stat_date 维护索引、usage_scope_daily_prefix_dirty 建表、
	// dirty min_changed_date 扫描索引）。239→227：2026-12-05 T299② 旧范围
	// 窗口表退役批（revision 44）-12（-2 TABLE -7 INDEX -5 媒体 ALTER
	// +2 DROP TABLE）。
	"juhe_stats": 227,
	// juhe_codex_context 组 13 条已随 2026-11-07 跨协议桥退役整组移除
	// （schema 不再保留；存量 schema 由 revision 20 升级步骤 DROP）。
}

// goldenPostgresSchemaNameOrder is the Node first-seen schema order, which is
// also the CREATE SCHEMA execution order.
var goldenPostgresSchemaNameOrder = []string{
	"juhe_business",
	"juhe_dataset",
	"juhe_usage",
	"juhe_stats",
}

func TestModelHealthTablesFollowAccountForeignKey(t *testing.T) {
	accounts, count := false, 0
	for _, statement := range postgresSchemaStatements {
		if strings.Contains(statement.SQL, "CREATE TABLE IF NOT EXISTS accounts (") {
			accounts = true
		}
		if statement.Source == qualityTargetsStatement.Source || statement.Source == ModelHealthHourlyStatement.Source {
			count++
			if !accounts {
				t.Fatalf("%s references accounts before it exists", statement.Source)
			}
		}
	}
	if count != 2 {
		t.Fatalf("expected both model tables, got %d", count)
	}
}

func TestPostgresSchemaStatementsGoldenCount(t *testing.T) {
	statements := Statements()
	if len(statements) != goldenPostgresSchemaStatementCount {
		t.Fatalf("len(Statements()) = %d, want %d (Node collectPostgresSchemaStatements)", len(statements), goldenPostgresSchemaStatementCount)
	}
	if len(postgresSchemaStatements) != goldenPostgresSchemaStatementCount {
		t.Fatalf("len(postgresSchemaStatements) = %d, want %d", len(postgresSchemaStatements), goldenPostgresSchemaStatementCount)
	}
	for i, statement := range statements {
		if strings.TrimSpace(statement) == "" {
			t.Fatalf("statement %d is empty", i)
		}
	}
}

func TestModelHealthActivityIndexShape(t *testing.T) {
	const want = `CREATE INDEX IF NOT EXISTS idx_usage_records_system_account_account_model_created_sort ON usage_records(system_account_id, account_id, model, created_at DESC) WHERE traffic_source = 'gateway' AND model IS NOT NULL`
	for _, statement := range postgresSchemaStatements {
		if statement.SQL == want {
			if statement.SchemaName != "juhe_usage" || statement.Source != "usage-records-pg-indexes" {
				t.Fatalf("model activity index has wrong placement: %+v", statement)
			}
			return
		}
	}
	t.Fatalf("missing model activity index statement: %s", want)
}

func TestPostgresSchemaStatementCountsPerSchema(t *testing.T) {
	counts := make(map[string]int, len(goldenPostgresSchemaStatementCountsPerSchema))
	firstSeenOrder := make([]string, 0, len(goldenPostgresSchemaNameOrder))
	for _, statement := range postgresSchemaStatements {
		if _, known := goldenPostgresSchemaStatementCountsPerSchema[statement.SchemaName]; !known {
			t.Fatalf("statement %d has unknown schema %q", statementIndex(postgresSchemaStatements, statement), statement.SchemaName)
		}
		if _, seen := counts[statement.SchemaName]; !seen {
			firstSeenOrder = append(firstSeenOrder, statement.SchemaName)
		}
		counts[statement.SchemaName]++
	}
	for schemaName, want := range goldenPostgresSchemaStatementCountsPerSchema {
		if got := counts[schemaName]; got != want {
			t.Fatalf("schema %s statement count = %d, want %d", schemaName, got, want)
		}
	}
	if len(counts) != len(goldenPostgresSchemaStatementCountsPerSchema) {
		t.Fatalf("schema count = %d, want %d", len(counts), len(goldenPostgresSchemaStatementCountsPerSchema))
	}
	if strings.Join(firstSeenOrder, ",") != strings.Join(goldenPostgresSchemaNameOrder, ",") {
		t.Fatalf("schema order = %v, want %v", firstSeenOrder, goldenPostgresSchemaNameOrder)
	}
}

func TestPostgresSchemaStatementsAreIdempotencyGuarded(t *testing.T) {
	var doBlocks, alterColumns, droppedColumns, alterDefaults, extensions, triggerBlocks, triggers, droppedTriggers int
	for i, statement := range postgresSchemaStatements {
		trimmed := strings.TrimSpace(statement.SQL)
		upper := strings.ToUpper(trimmed)
		if strings.HasPrefix(upper, "CREATE TABLE") || strings.HasPrefix(upper, "CREATE INDEX") ||
			strings.HasPrefix(upper, "CREATE UNIQUE INDEX") || strings.HasPrefix(upper, "CREATE EXTENSION") {
			if !strings.Contains(upper, "IF NOT EXISTS") {
				t.Fatalf("statement %d (%s) lacks IF NOT EXISTS: %.80s", i, statement.Source, trimmed)
			}
		}
		if strings.HasPrefix(upper, "DROP INDEX") && !strings.Contains(upper, "IF EXISTS") {
			t.Fatalf("statement %d (%s) lacks IF EXISTS: %.80s", i, statement.Source, trimmed)
		}
		if strings.HasPrefix(upper, "ALTER TABLE") {
			// 幂等守卫双形态：加列走 ADD COLUMN IF NOT EXISTS；删列走
			// DROP COLUMN IF EXISTS。2026-10-30 B08 撤除全部 12 条幂等收列
			// 语句后当前无删列语句；保留本计数分支，使未来新增删列语句
			// 必须同步更新下方 0 条断言（有意新增破坏性语句须走 golden 评审）。
			switch {
			case strings.Contains(upper, "ADD COLUMN IF NOT EXISTS"):
				alterColumns++
			case strings.Contains(upper, "DROP COLUMN IF EXISTS"):
				droppedColumns++
			case strings.Contains(upper, "ALTER COLUMN") && strings.Contains(upper, "SET DEFAULT"):
				// SET DEFAULT 本身可重复执行；唯一用例（revision 28 的
				// group_authorization_settings.enabled 默认值收敛）已随
				// revision 31 授权治理简化批撤销，当前 0 条。
				alterDefaults++
			default:
				t.Fatalf("statement %d (%s) is an unguarded ALTER TABLE: %.120s", i, statement.Source, trimmed)
			}
		}
		if strings.HasPrefix(upper, "DO ") {
			doBlocks++
			// 幂等守卫三形态：对象存在性探测（IS NOT NULL / IF EXISTS）
			// 或约束/索引缺失探测（IF NOT EXISTS）。
			if !strings.Contains(upper, "IS NOT NULL") &&
				!strings.Contains(upper, "IF EXISTS") &&
				!strings.Contains(upper, "IF NOT EXISTS") {
				t.Fatalf("statement %d (%s) is an unguarded DO block", i, statement.Source)
			}
		}
		if strings.HasPrefix(upper, "CREATE EXTENSION") {
			extensions++
		}
		if strings.Contains(upper, "CREATE TRIGGER ") {
			triggerBlocks++
			triggers += strings.Count(statement.SQL, "CREATE TRIGGER ")
			droppedTriggers += strings.Count(statement.SQL, "DROP TRIGGER IF EXISTS ")
		}
	}
	// 87 = 98 - 11：2026-10-12 AI 问答简化批（决策 F）退役 11 条工具绑定
	// ALTER（chat_conversations 的 search/image 三列与 video/audio 四列，
	// 以及 chat_user_tool_preferences 的 video/audio 四列）；其余仍为原
	// 清单 + api_keys.scheduling_preference_id 守卫加列（调度偏好独立实体
	// PLAN-20261012T033000000Z）+ 模型检测超时处罚开关两表
	// timeout_penalty_enabled 幂等 ALTER 各一条。媒体工作室退场批的
	// api_keys.studio_domains_json 幂等 DROP COLUMN 已随 studio 退场契约修订
	// （2026-10-14）移出 ensure（破坏性清理收敛到 --apply-studio-retirement），
	// 仅剩调度偏好 enabled 列退役一条 DROP COLUMN。
	// DO 块 5→6：供应商与上游协议面重构批新增 account_connections 反向外键
	// 守卫 DO 块（account-connections-account-fk，具名约束幂等补挂；PG 外键
	// 目标必须已存在，双方互引只能单边内联，同 api-keys-purpose DO 块守卫
	// 模式）。2026-10-17 复审 blocker 修复批复用既有
	// accounts-health-check-endpoint-mode-pg-check DO 块原位改写（词表
	// 22→25 值），块数保持 6。100→101：用量记录压缩标记批
	// （usage_records compaction_expected 幂等 ALTER）。101→102：media_jobs
	// 归属改列批（owner_system_account_id 幂等 ALTER）。102→105：models
	// 能力声明三列批（T82 根治）+3。105→106：后台自动探测总开关批
	// （account-background-probe-pg-column）+1。其余口径不变：
	// DROP COLUMN IF EXISTS 12→0 条（2026-10-30 B08 撤除 12 条幂等收列语句：
	// 业务 9——调度偏好 enabled 1 条 + B4① provider 维度 6 条 + B4 两表收尾
	// provider_protocol_profile_id 2 条；codex 3——三表 provider_code），
	// 当前 schema 无删列语句）、1 条 CREATE EXTENSION、2 个含
	// CREATE TRIGGER 的语句块。106→92：my-chat 会话面退役批（演练场设计 §8）
	// 移除 juhe_chat 组 14 条 ALTER TABLE ADD COLUMN（chat_conversations 绑定
	// 列 8 + 语义列 2、chat_user_tool_preferences 4）。92→93：AI 账户每分钟
	// 请求上限批 +1（account-rpm-limit-pg-column）。93→96：时间计划闸门批 +2
	// （accounts / api_keys 各一条 availability_schedule_gate；当批未同步本计数，
	// 由本批一并回正）+ 用量统计消费水位批 +1（两列中第一列；另一列计入下一条）。
	// 101→104：2026-11-07 API Key 安全策略批A 存储 +3（api_keys.
	// security_policy_id + usage_records security_policy_applied / pii_hits_json，
	// API Key 安全策略与出站内容脱敏设计 §4.1）。104→105：同日防护次数写后
	// 缓存批 +1（security_policies.protection_count，设计 §4.3.1）。
	// 105→106：2026-11-19 revision 25 单 IP 并发限制迁至 API Key +1
	// （api_keys.client_ip_concurrency_limit 幂等 ALTER）。
	// 106→107：2026-11-19 revision 26 媒体统一计费 +1
	// （models.media_pricing_json 幂等 ALTER）。
	// 107→147：2026-11-21 revision 28 授权接收方确认与来源治理 +40
	// （见上方 per-schema 注释）。147→121：2026-11-22 revision 31 授权治理
	// 简化批 -26（grants 11 + sources 10 + runtime 3 + settings 快照 2；
	// settings.enabled 为建表原生列、随建表 DDL 删除，不占本计数）。
	// revision 31 补删批（limits_json 全链退役）的 runtime/grants 两处
	// limits_json 亦为建表内联基列原位删除，不占本计数。
	// 121→122：2026-11-22 演练场图像工作台批 +1（playground_artifacts.job_id
	// 幂等 ALTER，演练场设计 §5.1）。
	// 122→120：2026-11-23 revision 33 归还退役批 -2（sources
	// returned_at/returned_by 两条幂等 ADD COLUMN 撤销）。
	// 120→124：revision 35 视频工作台对四个既有表执行加法 ALTER。
	// 124→125：2026-11-28 视频素材 URL 批 +1（playground_video_assets.external_url）。
	// 125→129：revision 36 之后各加法批累计（历史注释未逐条登记）；
	// 129→130：revision 40 协议面锁定批 +1（accounts.protocol_face 幂等
	// ALTER；revision 41 只原位改写守卫词表，不增删语句）；
	// 130→125：revision 44（2026-12-05，T299 ②）旧范围窗口表退役批随两表
	// 撤除 5 条媒体 ALTER（usage_range_window_requests/usage_scope_range_windows
	// 侧加列），ALTER TABLE ADD COLUMN 回落 125。
	// 125→126：revision 47 父子账户容器批 +1（accounts.family_id 幂等 ALTER；
	// account_families 建表内联列不另计）。
	// revision 48 清敏标记列 +1。
	// 127→125：revision 49 模型检测综合计分与单档检测批 -2（超时处罚开关退役，
	// model-quality-policies / model_quality_schedules 两条 timeout_penalty_enabled
	// 幂等 ALTER 撤销；两表 profile 列为建表内联列原位删除，不占本计数）。
	// 125→122：2026-12-19 独立池健康探测退役批（revision 52）-3（proxy_profiles
	// 三条池健康列幂等 ADD COLUMN 撤销；三列为建表内联历史列原位删除，不占本
	// 计数，DROP 由步骤 proxy-pool-health-retirement 承载）。
	// 122→126：2026-12-22 定时检查两档间隔与连续不达标处罚批（revision 53）
	// +4（model-quality-schedule-tiered-interval-pg-columns 四条幂等 ADD
	// COLUMN；建表 DDL 原位加列不另计语句）。
	if alterColumns != 129 {
		t.Fatalf("ALTER TABLE ADD COLUMN count = %d, want 129", alterColumns)
	}
	// B08（2026-10-30）撤除 12 条幂等收列语句后为 0；保留计数断言以防新增
	// DROP COLUMN 绕过 golden 评审。
	if droppedColumns != 0 {
		t.Fatalf("ALTER TABLE DROP COLUMN count = %d, want 0 (B08 removed all 12 idempotent DROP COLUMN statements on 2026-10-30)", droppedColumns)
	}
	// revision 28 的 enabled fail-closed DEFAULT 收敛语句已随 2026-11-22
	// revision 31 授权治理简化批撤销（settings.enabled 列退役，存量库由
	// revision 31 步骤 DROP）；当前 0 条。保留计数断言以防新增 SET DEFAULT
	// 绕过 golden 评审。
	if alterDefaults != 0 {
		t.Fatalf("ALTER TABLE ALTER COLUMN SET DEFAULT count = %d, want 0 (revision 31 retired the revision 28 enabled default)", alterDefaults)
	}
	// 6→5：juhe_chat 组的 DO 块随 my-chat 会话面退役（演练场设计 §8）。
	// 5→6：2026-11-05 九家真实厂商收口新增 accounts vendor/driver CHECK 幂等
	// ALTER DO 块。7→8：2026-11-13 T207 收口批新增
	// account-circuit-outbox-status-failed-pg-check（outbox 终态 failed 的
	// CHECK 约束替换 DO 块，revision 24）。8→9：2026-11-20 revision 27 向量/
	// 重排协议新增 account-endpoint-mode-pg-check（endpoint_mode 与
	// health_check_endpoint_mode 两个 CHECK 约束替换 DO 块）。
	// 9→22：2026-11-21 revision 28 授权接收方确认与来源治理 +13
	// （system_accounts/system_teams 逻辑删除后的活跃唯一索引切换、
	// resource_authorization_grants 接收/团队审批/来源状态 CHECK、
	// resource_authorization_sources 接收/复核/周期状态 CHECK、
	// group_authorization_settings.snapshot_mode CHECK、
	// authorization_notifications.type CHECK 等，均为具名约束幂等补挂）。
	// 22→23：2026-11-21 revision 29 向量/重排独立能力域新增
	// account-capability-domain-vector-rerank-pg-check（capability_domain
	// CHECK 四值→六值的幂等约束替换 DO 块）。23→17：2026-11-22 revision 31
	// 授权治理简化批 -6（grants acceptance_mode/pending_expiry、sources
	// dormant/accepted_revision/pending_expiry、settings snapshot_mode 六个
	// 退役 CHECK DO 块删除；三个 status CHECK DO 块原位改写 7 值词表不改
	// 计数，存量 dev 库旧约束由 revision 31 步骤重建）。
	// 20→21：2026-11-28 playground_video_assets category CHECK 重建 DO 块。
	// 21→27：revision 38 账户协议身份收敛批 +6（六条引用 account_type 的
	// accounts 索引语句改为列守卫 DO 块，使加法相在 rev37 旧形状库（列仍叫
	// type）上跳过、RENAME 后由 revision 38 步骤单源补建）。
	// 27→28：2026-11-29 account-list-projection-pg-dirty-triggers 改为形状
	// 自适应 DO 复合体（按 accounts.account_type 列在位与否在 fresh 原文与
	// DirtyTriggersStatementLegacySQL 旧形状冻结文本间二选一；加法相装 fresh
	// 毒函数导致旧形状库 42703 的根治，见 pg_schema_dirty_triggers_shape.go）。
	// 28→27：2026-12-08 accounts.vendor_code 退役批（revision 45）——accounts
	// vendor/driver 一致性 CHECK 幂等 ALTER DO 块随列退役撤除（CHECK 由
	// revision 45 accounts-vendor-code-drop 步骤删除，fresh 建表即终态）。
	// 27→28：2026-12-13 revision 47 父子账户容器批 +1
	// （account-families-account-fk：accounts.family_id 外键幂等补挂）。
	// 28→29：2026-12-22 定时检查两档间隔与连续不达标处罚批（revision 53）+1
	// （model-quality-schedule-tiered-interval-pg-checks：五个具名 CHECK 幂等
	// 补挂；PG 列级内联 CHECK 自动名 = <表>_<列>_check，表级 idle >= active
	// 显式命名，fresh 与迁移库同文同名）。
	if doBlocks != 29 {
		t.Fatalf("DO block count = %d, want 29", doBlocks)
	}
	if extensions != 1 {
		t.Fatalf("CREATE EXTENSION count = %d, want 1", extensions)
	}
	if triggerBlocks != 3 {
		t.Fatalf("trigger block count = %d, want 3", triggerBlocks)
	}
	// proxy_profiles 触发器随 2026-10-17 触发器治理（PLAN-20261017T035500000Z）
	// 有意单向移除：CREATE 定义删除、块尾保留 legacy DROP IF EXISTS 清理存量库
	//（随 ensure-schema 重放生效）——允许 DROP 比 CREATE 多（legacy 清理尾巴），
	// 但 CREATE 不得多于 DROP（那是幂等性破坏）。
	if triggers > droppedTriggers {
		t.Fatalf("CREATE TRIGGER count %d exceeds DROP TRIGGER IF EXISTS count %d; trigger creation would not be idempotent", triggers, droppedTriggers)
	}
}

func statementIndex(statements []PGStatement, target PGStatement) int {
	for i, statement := range statements {
		if statement.SchemaName == target.SchemaName && statement.Source == target.Source && statement.SQL == target.SQL {
			return i
		}
	}
	return -1
}

// TestPostgresQualityScheduleIntervalCheckContract pins the widened
// model_quality_schedules.interval_minutes CHECK (lower bound 10 -> 1 minute)
// in both the CREATE TABLE statement and the guarded legacy migration, while
// the three recovery_interval_minutes CHECKs keep the 10-minute floor. The
// DO block cannot be exercised without a live PostgreSQL, so this asserts the
// SQL text (the migration targets pg_get_constraintdef's normalized
// '((interval_minutes >= 10) AND ...)' rendering, verified against a real
// catalog).
func TestPostgresQualityScheduleIntervalCheckContract(t *testing.T) {
	var createTable string
	var migration string
	for _, statement := range postgresSchemaStatements {
		switch {
		case strings.Contains(statement.SQL, "CREATE TABLE IF NOT EXISTS model_quality_schedules"):
			createTable = statement.SQL
		case strings.Contains(statement.SQL, "model_quality_schedules_interval_minutes_range_check"):
			migration = statement.SQL
		}
	}
	if createTable == "" || migration == "" {
		t.Fatalf("missing schedule CREATE TABLE or migration statement")
	}
	if !strings.Contains(createTable, "CHECK (interval_minutes BETWEEN 1 AND 10080)") {
		t.Fatalf("schedule CREATE TABLE must widen interval_minutes to BETWEEN 1 AND 10080")
	}
	recoveryChecks := strings.Count(createTable, "CHECK (recovery_interval_minutes BETWEEN 10 AND 10080)")
	if recoveryChecks != 1 {
		t.Fatalf("schedule CREATE TABLE must keep exactly one recovery_interval_minutes BETWEEN 10 AND 10080 check, got %d", recoveryChecks)
	}
	for _, legacyFragment := range []string{
		"to_regclass('juhe_business.model_quality_schedules') IS NOT NULL",
		"LIKE '%(interval_minutes >= 10)%'",
		"EXECUTE format('ALTER TABLE juhe_business.model_quality_schedules DROP CONSTRAINT %I', legacy_constraint)",
		"ADD CONSTRAINT model_quality_schedules_interval_minutes_range_check CHECK (interval_minutes BETWEEN 1 AND 10080)",
	} {
		if !strings.Contains(migration, legacyFragment) {
			t.Fatalf("interval migration missing fragment %q", legacyFragment)
		}
	}
	if strings.Contains(migration, "recovery_interval_minutes") {
		t.Fatalf("interval migration must not touch recovery_interval_minutes")
	}
	// policies 与 enforcements 的 recovery 下限不受本次放开影响。
	for _, statement := range postgresSchemaStatements {
		if strings.Contains(statement.SQL, "CREATE TABLE IF NOT EXISTS model_quality_policies") &&
			!strings.Contains(statement.SQL, "CHECK (recovery_interval_minutes BETWEEN 10 AND 10080)") {
			t.Fatalf("model_quality_policies must keep the 10-minute recovery floor")
		}
		if strings.Contains(statement.SQL, "CREATE TABLE IF NOT EXISTS account_quality_enforcements") &&
			!strings.Contains(statement.SQL, "CHECK (recovery_interval_minutes BETWEEN 10 AND 10080)") {
			t.Fatalf("account_quality_enforcements must keep the 10-minute recovery floor")
		}
	}
}

// TestPostgresAccountsHealthCheckContract pins 复审 blocker B-1/B-2（设计 §10
// 与 :114 硬规则）：accounts 的 health_check_connection_id /
// health_check_endpoint_mode / health_check_supported_model_id 三列 nullable（NOT NULL +
// 复合外键会让 fresh 库任何插入顺序都无法创建账户；创建事务先插 accounts 暂
// NULL、事务内同一条 UPDATE 补齐）、health_check_endpoint_mode 列级 CHECK
// 精确覆盖 §2.2 的 27 值、复合外键 (id, health_check_connection_id) 保留，
// CHECK 迁移 DO 块按 rerank_json 判别旧 25 值（及更早）约束；同批
// account_endpoint_modes 的 CHECK 也由幂等 DO 块替换覆盖 27 值。
// DO 块无法在无服务环境下执行，与 interval CHECK 契约测试同口径只断言 SQL
// 文本；三列 nullable 的实际插入顺序行为由 SQLite 同构 DDL 测试
// （TestSQLiteAccountsHealthCheckNullabilityAndForeignKey）覆盖。
func TestPostgresAccountsHealthCheckContract(t *testing.T) {
	var createAccounts, createEndpointModes, modeMigration, endpointModeMigration, dirtyTriggers string
	for _, statement := range postgresSchemaStatements {
		switch {
		case statement.Source == "business" && strings.Contains(statement.SQL, "CREATE TABLE IF NOT EXISTS accounts ("):
			createAccounts = statement.SQL
		case statement.Source == "account-connections-tables" && strings.Contains(statement.SQL, "CREATE TABLE IF NOT EXISTS account_endpoint_modes ("):
			createEndpointModes = statement.SQL
		case statement.Source == "accounts-health-check-endpoint-mode-pg-check":
			modeMigration = statement.SQL
		case statement.Source == "account-endpoint-mode-pg-check":
			endpointModeMigration = statement.SQL
		case statement.Source == "account-list-projection-pg-dirty-triggers":
			dirtyTriggers = statement.SQL
		}
	}
	if createAccounts == "" || createEndpointModes == "" || modeMigration == "" || endpointModeMigration == "" || dirtyTriggers == "" {
		t.Fatalf("missing accounts CREATE TABLE, endpoint-mode tables, endpoint-mode migrations or dirty trigger statement")
	}
	// B-1：三列必须 nullable，不得保留 NOT NULL。
	for _, fragment := range []string{
		"health_check_connection_id text NOT NULL",
		"health_check_supported_model_id text NOT NULL",
		"health_check_endpoint_mode text NOT NULL",
	} {
		if strings.Contains(createAccounts, fragment) {
			t.Fatalf("accounts CREATE TABLE must keep %q nullable (设计 §10 硬规则)", fragment)
		}
	}
	if !strings.Contains(createAccounts, "health_check_connection_id text,") ||
		!strings.Contains(createAccounts, "health_check_supported_model_id text,") ||
		!strings.Contains(createAccounts, "health_check_endpoint_mode text CHECK (") {
		t.Fatalf("accounts CREATE TABLE missing the nullable health-check triple declarations")
	}
	// 复合外键保留（PG MATCH SIMPLE：任一列为 NULL 跳过检查，NULL 暂存语义正确）。
	if !strings.Contains(createAccounts, "FOREIGN KEY (id, health_check_connection_id) REFERENCES account_connections(account_id, id)") {
		t.Fatalf("accounts CREATE TABLE must keep the composite health-check FK")
	}
	// B-2：建表内联 CHECK 覆盖 §2.2 全 27 值（accounts 语句中 mode 值只出现在
	// health_check_endpoint_mode CHECK 词表内）。
	for _, mode := range sqliteHealthCheckEndpointModeVocabulary {
		if !strings.Contains(createAccounts, "'"+mode+"'") {
			t.Fatalf("accounts health_check_endpoint_mode CHECK must cover %q (27 值词表)", mode)
		}
	}
	// DO 块：判别谓词改为按 27 值新值定位旧约束，具名重建同样覆盖 27 值。
	if !strings.Contains(modeMigration, `NOT LIKE '%rerank_json%'`) {
		t.Fatalf("endpoint-mode migration must locate legacy 25-value CHECKs via rerank_json")
	}
	if strings.Contains(modeMigration, `NOT LIKE '%message_token_counting%'`) {
		t.Fatalf("endpoint-mode migration must not keep the stale message_token_counting predicate (25-value CHECK would be skipped)")
	}
	if strings.Contains(modeMigration, `NOT LIKE '%realtime_session%'`) {
		t.Fatalf("endpoint-mode migration must drop the retired realtime-only legacy predicate")
	}
	for _, mode := range sqliteHealthCheckEndpointModeVocabulary {
		if !strings.Contains(modeMigration, "''"+mode+"''") {
			t.Fatalf("endpoint-mode migration named CHECK must cover %q (27 值词表)", mode)
		}
	}
	// account_endpoint_modes 的 CHECK 同样必须覆盖 27 值：建表内联与幂等替换
	// DO 块（account-endpoint-mode-pg-check）两处都要有，且替换块按 rerank_json
	// 判别旧 25 值约束。
	for _, mode := range sqliteHealthCheckEndpointModeVocabulary {
		if !strings.Contains(createEndpointModes, "'"+mode+"'") {
			t.Fatalf("account_endpoint_modes CREATE TABLE CHECK must cover %q (27 值词表)", mode)
		}
		if !strings.Contains(endpointModeMigration, "''"+mode+"''") {
			t.Fatalf("account-endpoint-mode-pg-check named CHECK must cover %q (27 值词表)", mode)
		}
	}
	if !strings.Contains(endpointModeMigration, `NOT LIKE '%rerank_json%'`) {
		t.Fatalf("account-endpoint-mode-pg-check must locate legacy 25-value CHECKs via rerank_json")
	}
	if !strings.Contains(endpointModeMigration, "account_endpoint_modes_endpoint_mode_check") {
		t.Fatalf("account-endpoint-mode-pg-check must recreate the named endpoint_mode CHECK")
	}
	// 顺手项：dirty 触发器 ROW() 比较纳入健康检查连接列（revision 45 起
	// fresh 原文不再引用 vendor_code，逐臂断言见下）。revision 51 起 fresh
	// 原文第一臂由 rev51 臂判定头收口（其后才是 rev46/rev45/rev39 存量形状臂）。
	headEnd := strings.Index(dirtyTriggers, DirtyTriggersShapeGuardRev51Head)
	if headEnd < 0 {
		t.Fatalf("dirty trigger shape guard missing the revision 51 arm head")
	}
	freshArm := dirtyTriggers[:headEnd]
	for _, fragment := range []string{
		"new_accounts.connection_driver_code", "old_accounts.connection_driver_code",
		"new_accounts.oauth_type", "old_accounts.oauth_type",
		"new_accounts.health_check_connection_id", "old_accounts.health_check_connection_id",
	} {
		if !strings.Contains(freshArm, fragment) {
			t.Fatalf("accounts update dirty trigger fresh arm ROW() comparison must include %s", fragment)
		}
	}
	// revision 45 终态（fresh 原文第一臂）：vendor_code 列已退役，ROW() 比较
	// 不得再引用它，连接身份唯一载体为 connection_driver_code。
	if strings.Contains(freshArm, "vendor_code") {
		t.Fatalf("revision 45 fresh dirty trigger text must not reference vendor_code")
	}
	// rev45 臂：形状守卫必须按 vendor_code 缺席分支，派生文本同样零引用。
	if strings.Contains(DirtyTriggersStatementRev45SQL, "vendor_code") {
		t.Fatalf("revision 45 dirty trigger text must not reference vendor_code")
	}
	for _, fragment := range []string{
		"new_accounts.connection_driver_code", "old_accounts.connection_driver_code",
		"new_accounts.health_check_connection_id", "old_accounts.health_check_connection_id",
	} {
		if !strings.Contains(DirtyTriggersStatementRev45SQL, fragment) {
			t.Fatalf("revision 45 dirty trigger text must keep %s", fragment)
		}
	}
	// revision 39 终态（第三臂/换版文本）：账户类型维度与 OAuth 列退役后，
	// ROW() 比较不得再引用 account_type / oauth_type，但健康检查连接列保留；
	// 该臂只服务 revision 39-44 存量形状库（vendor_code 列在位），冻结文本
	// 必须保留 vendor_code 引用，不得被 rev45 终态误同步。
	for _, fragment := range []string{
		"new_accounts.account_type", "old_accounts.account_type",
		"new_accounts.oauth_type", "old_accounts.oauth_type",
	} {
		if strings.Contains(DirtyTriggersStatementRev39SQL, fragment) {
			t.Fatalf("revision 39 dirty trigger text must not reference %s", fragment)
		}
	}
	for _, fragment := range []string{
		"new_accounts.vendor_code", "old_accounts.vendor_code",
		"new_accounts.health_check_connection_id", "old_accounts.health_check_connection_id",
		"new_accounts.health_check_supported_model_id", "old_accounts.health_check_supported_model_id",
	} {
		if !strings.Contains(DirtyTriggersStatementRev39SQL, fragment) {
			t.Fatalf("revision 39 dirty trigger text must keep %s", fragment)
		}
	}
}

// TestPostgresAccountsProtocolFaceColumn pins revision 41 协议单选终态
// （账户协议单选与协议全名）：accounts.protocol_face NOT NULL + 九值 CHECK
// （4 个 chat 协议面 + 5 个域名面），fresh 建表内联声明与 ensure-schema 存量
// 库守卫 ALTER 同词表。约束采用列级内联形态，PG 自动名
// accounts_protocol_face_check；revision 41 步骤重建的具名约束必须同名同
// 定义（fresh 与迁移库形状指纹对齐），由 cmd/juhe-ai-maintenance 的注册表
// golden 钉住常量值。守卫列保持可空——NOT NULL 由 revision 41 在 face 回填
// 后施加（pre-40 存量库抵达 upgrade 的过渡形状）。
func TestPostgresAccountsProtocolFaceColumn(t *testing.T) {
	const faceVocabulary = "('chat_completions','responses','messages','generate_content','video','audio','image','embedding','rerank')"
	const columnDDL = "protocol_face text NOT NULL CHECK (protocol_face IN " + faceVocabulary + ")"
	const guardColumnDDL = "protocol_face text CHECK (protocol_face IN " + faceVocabulary + ")"
	var createAccounts, guard string
	for _, statement := range postgresSchemaStatements {
		switch {
		case statement.Source == "business" && strings.Contains(statement.SQL, "CREATE TABLE IF NOT EXISTS accounts ("):
			createAccounts = statement.SQL
		case statement.Source == "account-protocol-face-pg-column":
			guard = statement.SQL
		}
	}
	if createAccounts == "" || guard == "" {
		t.Fatal("missing accounts CREATE TABLE or account-protocol-face-pg-column statement")
	}
	if !strings.Contains(createAccounts, columnDDL) {
		t.Fatalf("accounts CREATE TABLE must declare protocol_face NOT NULL with the nine-face CHECK: %.400s", createAccounts)
	}
	if !strings.Contains(guard, "ADD COLUMN IF NOT EXISTS "+guardColumnDDL) {
		t.Fatalf("account-protocol-face-pg-column must add protocol_face idempotently with the same nine-face CHECK: %s", guard)
	}
	if strings.Contains(guard, "NOT NULL") {
		t.Fatal("ensure-schema 守卫列必须保持可空：NOT NULL 由 revision 41 回填后施加")
	}
}

// sqliteHealthCheckEndpointModeVocabulary 是设计 §2.2 的 27 值全词表
// （与 account_endpoint_modes CHECK、accounts.health_check_endpoint_mode
// CHECK、registry capabilityDomainLanes 并集同源；2026-11-20 协议补齐批
// 追加 embeddings_json / rerank_json）。
var sqliteHealthCheckEndpointModeVocabulary = []string{
	"images_json", "chat_json", "chat_sse",
	"responses_json", "responses_sse",
	"messages_json", "messages_sse", "message_token_counting",
	"generate_content_json", "generate_content_sse",
	"interactions_json", "interactions_sse", "count_tokens", "embed_content",
	"embeddings_json", "rerank_json",
	"audio_speech", "audio_transcription_json",
	"video_create", "video_get", "video_content", "video_cancel",
	"audio_job_create", "audio_job_get", "audio_job_content", "audio_job_cancel",
	"realtime_session",
}

func TestPostgresSeedPasswordHashFormat(t *testing.T) {
	hash, err := hashSeedPassword("admin")
	if err != nil {
		t.Fatalf("hashSeedPassword: %v", err)
	}
	parts := strings.Split(hash, "$")
	if len(parts) != 5 {
		t.Fatalf("hash parts = %d, want 5: %q", len(parts), hash)
	}
	if parts[0] != "pbkdf2" || parts[1] != "sha512" || parts[2] != strconv.Itoa(pgSeedPasswordIterations) {
		t.Fatalf("unexpected hash header %q", hash)
	}
	salt, err := base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil {
		t.Fatalf("decode salt: %v", err)
	}
	derived, err := base64.RawURLEncoding.DecodeString(parts[4])
	if err != nil {
		t.Fatalf("decode digest: %v", err)
	}
	if len(salt) != 16 {
		t.Fatalf("salt length = %d, want 16", len(salt))
	}
	if len(derived) != 32 {
		t.Fatalf("digest length = %d, want 32", len(derived))
	}
	// Node hashPassword / Go gateway verifyNodePBKDF2Password both derive from
	// the base64url salt TEXT bytes — the historical defect derived from the
	// raw decoded salt bytes, producing hashes neither runtime could verify.
	recomputed, err := pbkdf2.Key(sha512.New, "admin", []byte(parts[3]), pgSeedPasswordIterations, 32)
	if err != nil {
		t.Fatalf("recompute pbkdf2: %v", err)
	}
	if !bytes.Equal(recomputed, derived) {
		t.Fatal("recomputed digest does not match the stored digest")
	}
}

// TestSeedPasswordHashMatchesNodeVerifySemantics is the seed-interop
// regression: a Go seed hash must verify under the exact byte semantics of
// Node verifyPassword, mirrored byte-for-byte here from backend
// src/storage/crypto.ts (pbkdf2Sync(password, saltText, ...)) and the Go
// gateway modelcheckauth.verifyNodePBKDF2Password (pbkdf2 over []byte(salt
// text)). The seed self-test previously replayed the same raw-salt mistake as
// hashSeedPassword, so the incompatible hash went unnoticed.
func TestSeedPasswordHashMatchesNodeVerifySemantics(t *testing.T) {
	const password = "admin"
	hash, err := hashSeedPassword(password)
	if err != nil {
		t.Fatalf("hashSeedPassword: %v", err)
	}
	parts := strings.Split(hash, "$")
	if len(parts) != 5 {
		t.Fatalf("hash parts = %d, want 5: %q", len(parts), hash)
	}
	iterations, err := strconv.Atoi(parts[2])
	if err != nil {
		t.Fatalf("parse iterations: %v", err)
	}
	expected, err := base64.RawURLEncoding.DecodeString(parts[4])
	if err != nil {
		t.Fatalf("decode digest: %v", err)
	}
	// Node verifyPassword: pbkdf2Sync(password, salt, iterations, len, sha512)
	// where salt is the base64url TEXT (parts[3]).
	derived, err := pbkdf2.Key(sha512.New, password, []byte(parts[3]), iterations, len(expected))
	if err != nil {
		t.Fatalf("derive with node semantics: %v", err)
	}
	if !bytes.Equal(derived, expected) {
		t.Fatal("seed hash must verify under the Node base64url-salt-text semantics")
	}
	// The raw-salt-bytes interpretation must NOT verify: if it does, the seed
	// has regressed to the incompatible derivation.
	rawSalt, err := base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil {
		t.Fatalf("decode salt: %v", err)
	}
	if legacy, err := pbkdf2.Key(sha512.New, password, rawSalt, iterations, len(expected)); err == nil && bytes.Equal(legacy, expected) {
		t.Fatal("seed hash unexpectedly verifies under raw-salt-byte derivation; base64url text semantics regressed")
	}
}

func TestPostgresSeedDataParity(t *testing.T) {
	// The default seed data must stay aligned with the schema objects it feeds.
	// 供应商与上游协议面重构（设计 §1.1/§8/§9）：vendors 为 10 个真实厂商 +
	// 2026-12-02 通用中转批的 generic 行（openai 兼容行与 hybrid 行随旧供应商
	// 维度删除；2026-11-30 增 moonshot）；provider_protocol_profiles 及其
	// family 绑定 seed 随旧表退役；默认分组无供应商维度，组名收敛为「默认分组」。
	if len(pgSeedProviders) != 11 {
		t.Fatalf("vendor seeds = %d, want 11", len(pgSeedProviders))
	}
	wantVendors := map[string]bool{
		"gpt": true, "xai": true, "deepseek": true, "anthropic": true, "gemini": true,
		"glm": true, "minimax": true, "volcengine": true, "qwen": true, "moonshot": true,
		"generic": true,
	}
	seenVendors := map[string]bool{}
	for _, vendor := range pgSeedProviders {
		if seenVendors[vendor.Code] {
			t.Fatalf("duplicate vendor seed %q", vendor.Code)
		}
		seenVendors[vendor.Code] = true
		if !wantVendors[vendor.Code] {
			t.Fatalf("unexpected vendor seed %q (must be one of the §1.1 vendors + generic)", vendor.Code)
		}
	}
	if len(seenVendors) != len(wantVendors) {
		t.Fatalf("vendor seeds %v miss §1.1 codes", seenVendors)
	}
	// revision 38（设计 §9.11）：protocols / protocol_endpoint_families 旧表
	// 与 seed 已整包退役，协议身份由 registry surface 派生，无 seed 计数断言。
	// 2026-10-07 默认资源收口：默认分组 seed 收敛为一项；供应商维度删除后
	// 组名收敛为「默认分组」。
	if len(pgSeedGroups) != 1 {
		t.Fatalf("group seeds = %d, want 1", len(pgSeedGroups))
	}
	if pgSeedGroups[0].SystemAccountID != "sys_admin" || pgSeedGroups[0].Name != "默认分组" {
		t.Fatalf("sole group seed = %+v, want the sys_admin 默认分组", pgSeedGroups[0])
	}
	if len(pgSeedGlobalSettings) != 2 {
		t.Fatalf("global settings = %d, want 2", len(pgSeedGlobalSettings))
	}
	// system settings 71→67：-4 来自 2026-10-14 监控改造批删除
	// systemMetricsSampleIntervalSeconds / tableMonitorMaxTablesPerRun /
	// systemMetricsRetentionDays / systemMetricsHourlyRetentionDays 四键
	//（f1991b708 实现侧已删、本计数漏改；2026-10-17 专门批取证回正）。
	// system settings 68→71：+3 来自 M5b realtime 会话生命周期键与
	// 2026-10-02 日志与审计 retention 批（与 sqlite 侧钉值同源）；
	// 71→72：+1 来自 2026-10-08 客户端版本自动跟版键（与 sqlite 侧钉值同源）；
	// 72→71：-1 来自 2026-10-12 AI 问答简化批——生图总超时键
	// chatImageGenerationTotalTimeoutSeconds 随生图工具退场。
	// 67→69：+2 来自调度慢失败直切与墙钟收尾修复设计 §5（快速失败耗时门槛
	// 与尝试启动最小剩余窗口两键，与 sqlite 侧钉值同源）。
	// 69→68：-1 来自 2026-11-09 T187 运行日志索引保留期键随 F1 下架退场。
	// 68→64：-4 来自 revision 39 OAuth 账户退场批——oauthAccessTokenRefresh
	// IntervalSeconds / LeadSeconds / BatchSize / RetryBackoffSeconds 四键随
	// OAuth 刷新链路退场；
	// 64→63：revision 44（2026-12-05，T299 ②）随旧范围窗口表退役 settings 键
	// usageHotWindowRefreshIntervalSeconds。
	// 63→65：成功和问题审计正文的两个按段阈值。
	if len(pgSeedSystemSettings) != 65 {
		t.Fatalf("system settings = %d, want 65", len(pgSeedSystemSettings))
	}
	for key, want := range map[string]string{"auditLogSuccessPayloadMaxBytes": "524288", "auditLogProblemPayloadMaxBytes": "2097152"} {
		var got string
		for _, setting := range pgSeedSystemSettings {
			if setting.Key == key {
				got = setting.ValueJSON
			}
		}
		if got != want {
			t.Fatalf("seed %s = %q, want %q", key, got, want)
		}
	}
	for _, key := range []string{"appName", "appIcon"} {
		found := false
		for _, setting := range pgSeedGlobalSettings {
			if setting.Key == key {
				found = true
			}
		}
		if !found {
			t.Fatalf("global settings missing key %q", key)
		}
	}
}

// TestEnsurePostgresIdempotentSmoke is the opt-in PostgreSQL integration test.
// It only runs when JUHE_AI_PG_SCHEMA_SMOKE_URL points at a disposable
// PostgreSQL database; otherwise it is skipped so plain `go test` stays green.
func TestEnsurePostgresIdempotentSmoke(t *testing.T) {
	databaseURL := os.Getenv("JUHE_AI_PG_SCHEMA_SMOKE_URL")
	if databaseURL == "" {
		t.Skip("JUHE_AI_PG_SCHEMA_SMOKE_URL not set; PostgreSQL schema smoke test skipped")
	}

	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatalf("open pgx: %v", err)
	}
	defer db.Close()
	if err := db.PingContext(ctxWithTimeout(t)); err != nil {
		t.Fatalf("ping postgres: %v", err)
	}

	ctx := ctxWithTimeout(t)

	result1, err := EnsurePostgres(ctx, db)
	if err != nil {
		t.Fatalf("first EnsurePostgres: %v", err)
	}
	if result1.StatementCount != goldenPostgresSchemaStatementCount {
		t.Fatalf("first EnsurePostgres statement count = %d, want %d", result1.StatementCount, goldenPostgresSchemaStatementCount)
	}
	if result1.SchemaCount != len(goldenPostgresSchemaNameOrder) {
		t.Fatalf("first EnsurePostgres schema count = %d, want %d", result1.SchemaCount, len(goldenPostgresSchemaNameOrder))
	}
	tableCount1, err := countPGSmokeTables(ctx, db)
	if err != nil {
		t.Fatalf("count tables after first EnsurePostgres: %v", err)
	}
	if tableCount1 == 0 {
		t.Fatal("no tables were created in the juhe_* schemas")
	}

	result2, err := EnsurePostgres(ctx, db)
	if err != nil {
		t.Fatalf("second EnsurePostgres (idempotency): %v", err)
	}
	if result2 != result1 {
		t.Fatalf("second EnsurePostgres result = %+v, want %+v", result2, result1)
	}
	tableCount2, err := countPGSmokeTables(ctx, db)
	if err != nil {
		t.Fatalf("count tables after second EnsurePostgres: %v", err)
	}
	if tableCount2 != tableCount1 {
		t.Fatalf("table count changed between runs: %d -> %d", tableCount1, tableCount2)
	}

	seed1, err := EnsurePostgresSeeds(ctx, db)
	if err != nil {
		t.Fatalf("first EnsurePostgresSeeds: %v", err)
	}
	if seed1.StatementCount == 0 {
		t.Fatal("first EnsurePostgresSeeds executed no statements")
	}
	seed2, err := EnsurePostgresSeeds(ctx, db)
	if err != nil {
		t.Fatalf("second EnsurePostgresSeeds (idempotency): %v", err)
	}
	if seed2.StatementCount != seed1.StatementCount {
		t.Fatalf("seed statement count changed between runs: %d -> %d", seed1.StatementCount, seed2.StatementCount)
	}

	var adminRows int
	var mustChangePassword int
	if err := db.QueryRowContext(ctx,
		`SELECT count(*), coalesce(max(must_change_password), 0) FROM "juhe_business"."system_accounts" WHERE id = 'sys_admin' AND username = 'admin'`,
	).Scan(&adminRows, &mustChangePassword); err != nil {
		t.Fatalf("query seeded admin account: %v", err)
	}
	if adminRows != 1 {
		t.Fatalf("seeded admin account rows = %d, want 1", adminRows)
	}
	// BUG-0224: the seeded super admin must carry must_change_password = 1 so
	// the first login hits the must_change_password 403 gate.
	if mustChangePassword != 1 {
		t.Fatalf("seeded admin must_change_password = %d, want 1", mustChangePassword)
	}
}

func ctxWithTimeout(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func countPGSmokeTables(ctx context.Context, db *sql.DB) (int, error) {
	var count int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema IN ('juhe_business', 'juhe_dataset', 'juhe_usage', 'juhe_stats', 'juhe_codex_context')`).Scan(&count)
	return count, err
}
