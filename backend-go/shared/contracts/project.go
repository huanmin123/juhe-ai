package contracts

// ArchitectureVersion identifies the cross-project contract generation.
// It is deliberately independent from any business module or deployment release.
const ArchitectureVersion = "go-projects-v1"

// SchemaRevision 是二进制认识的最高结构/步骤版本号，与升级迁移步骤的
// revision 共用同一个递增序号空间（见《升级兼容与迁移账本设计》§6.4/§7.4）：
// DDL 语句清单或步骤注册表的任何变化（含修改既有语句文本）都必须在本次交付
// 内分配新 revision 并把本常量提到本次最高值；golden 测试同时钉住 DDL 清单
// digest 与 (revision, step_id, implVersion) 有序对。P1 已交付账本与首批 12
// 个步骤（revision 1..12）；T91-3 追加 revision 13
// （account-schedulable-normalization）。2026-11-03 revision 14
// accounts.rpm_limit 加法列（纯 DDL 空号）：AI账户每分钟请求上限设计 §7.2
// 为纯 DDL 增量，无新数据步骤，按《升级兼容与迁移账本设计》§6.4 占用
// revision 14 空号、不写入 schema_migrations，由 DDL golden 与本常量共同
// 表达；upgrade 依据 dbRevision < SchemaRevision 触发加法相补列。2026-11-03
// revision 15 时间计划闸门（《时间计划闸门与账户状态解耦设计》§3）：accounts
// 与 api_keys 各新增 availability_schedule_gate 加法列，纯 DDL 增量、无数据
// 步骤（存量自愈走同步任务内建，§7），因此同样不写入 schema_migrations。
// 2026-11-03 revision 16 用量统计消费水位（BUG-0345 根治）：
// juhe_usage.usage_records 新增 usage_stats_aggregated_at /
// client_ip_stats_aggregated_at 两列与两条部分索引，纯 DDL 增量；存量行的
// 水位结算由聚合器首次运行自举完成（不是升级步骤，不需要停写窗口），因此同样
// 不写入 schema_migrations。2026-11-05 revision 17 九家真实厂商收口：
// accounts 新增 vendor_code NOT NULL + connection_driver_code = vendor_code
// 的一致性 CHECK（generic_http / vendor NULL 账户退役），纯 DDL 空号；必须
// 前置清退 --purge-unsupported-vendor-accounts 已随 revision 17 完成（命令
// 于 2026-11-26 停用删除），现由
// ensure-schema/upgrade 添加约束。2026-11-06 revision 18 代理池（代理池设计
// §4.6/§11.2）：proxy_pools / proxy_pool_members / account_proxy_leases 三表、
// 租约生成序列、accounts.proxy_pool_id 与二选一 CHECK、proxy_profiles 三列
// 健康投影及索引/触发器，纯 DDL 加法相；无新数据步骤，不写入
// schema_migrations。2026-11-07 revision 19 API Key 安全策略批A 存储（API
// Key 安全策略与出站内容脱敏设计 §4.1）：juhe_business 新表
// security_policies、api_keys 加列 security_policy_id、juhe_usage.usage_records
// 加列 security_policy_applied / pii_hits_json，纯 DDL 空号；内置安全策略行
// 由 maintenance seed / ensure-schema 补种臂恢复式预置（不是升级步骤），不写
// 入 schema_migrations。2026-11-07 revision 20 跨协议模型映射退役与
// codex_context schema 清退（退役跨协议模型映射与 ChatBridge 清理计划
// PLAN-20261106T162344524Z 批次C）：注册表新增 revision 20 数据/破坏步骤，
// 按序执行三个阶段——legacy endpoint family 归一
// （normalize-legacy-entry-mapping-families）、非合规 account_entry_mappings
// 行删除（retire-cross-protocol-entry-mappings）、juhe_codex_context schema
// 删除（retire-codex-context-schema，4 表 9 索引）；账本契约一个 revision 只
// 能注册一个步骤（schema_migrations.revision 主键 + 注册表唯一校验），三个
// 阶段合入同一 Destructive 步骤、逐阶段计数进 detail_json 与 dry-run 输出，
// 步骤写入 schema_migrations，只在 contract/all 相执行。2026-11-07 revision
// 21 防护次数写后缓存（API Key 安全策略与出站内容脱敏设计 §4.3.1）：
// security_policies 新增 protection_count bigint NOT NULL DEFAULT 0 加法列
// （gateway Redis 增量经进程内刷写任务合并入库），纯 DDL 空号，按《升级兼容
// 与迁移账本设计》§6.4 不写入 schema_migrations，由 DDL golden 与本常量共同
// 表达。2026-11-09 revision 22 高并发分组退役（普通分组可选调度策略设计 §5，
// T195 阶段③）：注册表新增 revision 22 数据/破坏步骤
// （retire-high-concurrency-groups），把 juhe_business.groups 全部行迁为
// personal、16 键旧策略按 --global-max 映射为两键
// （defaultSoftConcurrency / clientIpConcurrencyLimit，两项都默认 → NULL），
// group_authorization_settings 的 group_type/策略列清为 personal/NULL（覆盖
// 退役），超级分组自身行按首成员重算；畸形 JSON/未知键/未知 group_type 行
// needs_review 阻断。步骤写入 schema_migrations，只在 contract/all 相执行；
// 列形态不变（group_type/scheduling_policy_json 列保留，无 DDL 空号）。
// 2026-11-10 revision 23 退役 usage shard 目录四表（用户裁决“没有需求就
// 去掉”）：注册表新增 revision 23 破坏性步骤
// （retire-usage-shard-catalog），在停写窗口内 DROP
// juhe_usage.usage_record_shard_entries / usage_record_account_shards /
// usage_record_api_key_shards / usage_record_shards；生产写入链路只写
// juhe_usage.usage_records，列表与清理均直接读该日分区表，四表无生产读取方。
// 步骤写入 schema_migrations，只在 contract/all 相执行。2026-11-13 revision
// 24 账户熔断 outbox 终态 failed（T207 收口）：juhe_business.account_circuit_
// outbox 的 status 词表 CHECK 与状态不变式 CHECK 放宽 'failed' 终态臂并具名
// （account_circuit_outbox_status_check / account_circuit_outbox_status_
// invariant），新增幂等约束替换 DO 块（account-circuit-outbox-status-failed-
// pg-check）把存量表旧约束按定义文本定位替换；jobs circuitstore 与 gateway
// circuit_control_plane 的 ReleaseForReplay 在 attempt 达上限时写 failed。
// 纯 DDL 空号，无数据步骤，不写入 schema_migrations。2026-11-19 revision 25
// 单 IP 并发限制迁至 API Key（APIKey单IP并发限制设计 §4）：api_keys 新增
// client_ip_concurrency_limit integer NOT NULL DEFAULT -1 加法列，并注册
// migrate-key-client-ip-limit 数据/破坏步骤（revision 25），把存量
// groups.scheduling_policy_json.clientIpConcurrencyLimit 映射到可达 API Key、
// 分组策略重写为单键 defaultSoftConcurrency 或 NULL、超级分组自身行按首成员
// 重算；冲突默认 needs_review/exit 3，显式 --conflict-policy=min 收敛。
// 步骤写入 schema_migrations，只在 contract/all 相执行。2026-11-19 revision 26
// 非对话媒体统一计费（《非对话媒体统一计费设计》§5.1）：models 新增
// media_pricing_json text 加法列与对象形状 CHECK；纯 DDL 空号，无数据步骤，
// 不写入 schema_migrations。2026-11-20 revision 27 向量/重排协议
// （《对外协议面对齐 new-api 设计》§4.4/§4.5/§6.3）：
// account_endpoint_modes.endpoint_mode 与 accounts.health_check_endpoint_mode
// 的 CHECK 词表追加 embeddings_json / rerank_json；新增
// account-endpoint-mode-pg-check 幂等约束替换 DO 块，把存量两个约束按定义
// 文本定位后重建（旧 health 迁移块按 message_token_counting 定位，对 25 值
// 约束会假成功，本批同批修正）。纯 DDL 空号，无数据步骤，不写入
// schema_migrations。2026-11-21 revision 28 授权接收方确认与来源治理
// （《授权接收方确认与来源治理设计》§7/§12）：授权 grant/source/runtime 扩展
// 状态与接受修订字段，新增分组快照、屏蔽、通知、暂停发起、cooldown 表，
// system_accounts/system_teams 逻辑删除；注册
// authz-recipient-consent-governance 数据/回填步骤（legacy 回填、grant_id 匹配、
// 快照建立、约束 VALIDATE、外键收紧、复核通知）。2026-11-21 revision 29 向量/
// 重排独立能力域（《AI账户能力域向量重排拆分设计》§6）：accounts.capability_
// domain CHECK 四值→六值（建表内联、存量守卫 ALTER 与新具名重建 DO 块
// account-capability-domain-vector-rerank-pg-check）；注册
// capability-domain-vector-rerank 数据步骤（阶段记录 ruleVersion 1→2 升级 +
// 存量账户按推导 v2 重推导，混合声明进失败清单人工处理，RequiredBeforeStartup）。
// 2026-11-21 revision 30 五域上游接口能力退役（《AI账户上游接口能力设计》§3）：
// 注册 capability-domain-declaration-retirement 数据步骤（RequiredBeforeStartup，
// 无 DDL 纯数据步骤，写入 schema_migrations）：删除 image/audio/video/embedding/
// rerank 五域账户加密凭据中的 supported_endpoint_modes 键与 account_endpoint_modes
// 中五域账户行，输出清洗报告；chat 域声明校验与 endpoint mode 词表（健康检查 /
// 连通性探测执行面）保留。旧二进制读空声明 = 不受限，清洗后状态向前兼容。
// 2026-11-22 revision 31 授权治理简化（授权治理模型大简化裁决）：revision
// 28/29/30 未上生产仅 dev、无兼容包袱，审批/冷却/快照/复核机制根治退役——
// 照 resource_authorization_blocks 撤销先例，未发布 revision 的 DDL 语句直接
// 删除不留退役语句：resource_authorization_group_accounts、
// authorization_notifications、resource_authorization_offer_cooldowns、
// system_account_authorization_suspensions 四表与 grants/sources/runtime/
// group_authorization_settings 的 29 条退役列（含 settings.enabled，分组授权
// 开关机制取消；含补删批的 runtime/grants limits_json 建表基列——授权额度
// 全链退役，两条 quota_snapshot 部分索引与两个授权 scope binding seed 回填
// 臂同批退役）退出当前 schema；grants/sources/runtime 三个 status CHECK
// 收敛为 7 值词表（pending/active/paused/expired/revoked/returned/declined），
// acceptance_mode/pending_expiry/dormant/accepted_revision/snapshot_mode 等
// 退役 CHECK 与 pending_expiry 索引一并删除。注册 authz-claim-simplification
// 数据/破坏步骤（RequiredBeforeStartup，写入 schema_migrations）：存量 dev 库
// 由该步骤在单事务内 DROP 退役对象、收敛非 7 值状态（pending_* / dormant /
// needs_review → pending，superseded → returned）、DELETE 授权来源 quota
// scope binding 行后重建收敛 CHECK。
// 2026-11-22 revision 34 演练场视频集工作台：新增视频集、素材、分镜、generation
// 与 request 去重表。纯加法 DDL，无数据迁移步骤；upgrade 在 schema revision 落后时
// 执行 additive ensure，不写入 schema_migrations。当前值 34。
// Revision 35 extends the video workbench with storyboard drafts and archived results.
// Revision 36 adds nullable video set generation settings without backfill.
// Revision 37 is the account connector/free-model-name migration: support items
// become identity + match mode, mappings point at support items, check models
// reference support items, personal catalog and vendors default models retire.
// Revision 38 is the final target-schema convergence (供应商与上游协议面重构设计
// §9.11): accounts.protocol_code / protocol_version columns retire (account
// protocol identity derives from the connection preset registry surface),
// accounts.type renames to account_type, and the reader-less protocols /
// protocol_endpoint_families tables plus their seeds are dropped. Registered
// account-schema-final-convergence step (Destructive, RequiredBeforeStartup).
// Revision 39 is the account-type dimension retirement: accounts.account_type /
// oauth_type / oauth_access_token_expires_at / oauth_refresh_token_present,
// account_test_tasks.account_type and every projection/index/trigger branch
// carrying the type dimension are dropped. Registered
// account-type-dimension-retirement step (Destructive, RequiredBeforeStartup).
// Revision 40 is the account protocol-face selection (account-protocol-face):
// accounts.protocol_face text NULL is an additive column recording the
// account-level face lock (chat_completions / responses / messages /
// generate_content; NULL = all faces declared by the preset). In the same
// release the deepseek_openai_v1 vocabulary narrows to the chat pair, while
// xai_openai_v1 drops only the responses pair (non-chat lanes unchanged);
// the xai narrowing was revoked on 2026-12-01 (official xai-sdk-ts covers
// the Responses API), see connector_registry.go.
// Additive only: no column drops and no data migration; old binaries
// read NULL as unlocked.
// Revision 41 is the account single-protocol convergence
// (account-single-protocol): one account carries exactly one protocol.
// accounts.protocol_face becomes NOT NULL with the CHECK widened to the
// four chat faces plus the five domain faces (video/audio/image/embedding/
// rerank); existing rows are backfilled in one transaction (chat rows by
// the connection preset declaration — single-face preset → that face,
// multi-face preset → first declared face Chat Completions; authorization
// instance rows inherit the source account; five-domain rows → domain),
// account_endpoint_modes and the credential supported_endpoint_modes
// shadow are narrowed to the face capability set, and a health check mode
// outside the set is moved to the face SSE mode. Registered
// account-single-protocol step (Destructive, RequiredBeforeStartup).
// Revision 42 is the generic relay vendor seed (generic-vendor-seed,
// 2026-12-02 账户去供应商化与多协议支持): vendors gains the idempotent
// `generic` row ("通用中转", enabled) so management-created accounts default
// to a generic relay identity and satisfy the accounts.vendor_code FK.
// No table shape changes: the step is a pure seed (Satisfied = row present and
// enabled, Apply = upsert by code), additive and online-safe.
// Revision 45 is the accounts.vendor_code retirement batch (2026-12-08 用户
// 裁决，账户列表模型系列筛选与 vendor_code 退役设计 §4.2): the accounts
// vendor dimension is dropped for good — vendor_code column, its CHECK
// accounts_vendor_driver_consistency_check and the vendor_code→vendors FK go
// away; connection_driver_code (historically CHECK-equal to vendor_code) is
// the sole carrier of the connection identity. Registered
// accounts-vendor-code-drop step (Destructive, RequiredBeforeStartup): the
// new write chain no longer writes vendor_code (INSERT fails against the
// CHECK) and the old binary fails the contracts v32 column list after the
// drop — both directions force upgrade-before-binary-swap.
// Revision 43 is the usage scope daily prefix batch (2026-12-05 统计前缀读面
// 与前端保活治理): juhe_stats gains usage_scope_daily_prefix,
// usage_scope_daily_prefix_dirty, the end-date lookup index and the stat_date
// maintenance index, plus the `backfill-usage-scope-prefix` deployment step.
// This is pure additive DDL with no schema_migrations step (the revision is
// occupied as a DDL-only number like revisions 14/15/16), so EnsureAdditive
// creates the tables when dbRevision < 43.
// Revision 44 is the retired usage range window drop batch (2026-12-05 T299②，
// 旧范围窗口表退役): juhe_stats loses usage_scope_range_windows and the empty
// usage_range_window_requests (their only runtime reader/writer pair was
// retired with the usage_scope_daily_prefix switch), and
// usageHotWindowRefreshIntervalSeconds leaves the settings seed/whitelist.
// The registered account-single-protocol step bumps ImplVersion to 2 in the
// same batch (§7.4: post-guard-fix re-evaluation adopts on conforming
// databases; golden updated accordingly). The two DROP TABLE statements run
// via EnsureDestructive with no schema_migrations step (DDL-only revision like
// the B09 authorization window drops).
//
// Revision 45 is the accounts.vendor_code drop batch (2026-12-08 模型系列前缀
// 筛选批): the column, its consistency CHECK and FK retire together with the
// registered accounts-vendor-code-drop step.
//
// Revision 46 is the retired account API-key pool drop batch (2026-12-10
// AI账户多key退役与批量多账户创建设计 §7.3): juhe_business loses
// account_api_key_runtime_states and account_api_key_pool_probe_cursors (the
// account-scoped multi-key mechanism retires end to end), plus the
// account_list_availability_api_key_runtime dirty trigger and its function.
// The two DROP TABLE statements run via EnsureDestructive with no
// schema_migrations step (DDL-only revision like revision 44).
//
// Revision 47 is the account family container batch (AI账户父子账户与多Key容器
// 设计 §4.1/§4.2/§11.1): juhe_business gains account_families (canonical
// shared_config, connection identity / expiry columns, family tier, family-level
// privileges and lock switch) plus accounts.family_id with its partial index and
// ON DELETE RESTRICT foreign key. Pure additive DDL, no data migration and no
// schema_migrations step; every existing accounts row keeps family_id NULL and
// behaves exactly as an independent account.
// Revision 48 adds accounts.deleted_data_cleared_at, its pending redaction
// partial index, and an account_test_tasks account_id index. This is additive
// DDL without a schema_migrations step.
//
// Revision 49 is the model-check composite scoring / single-profile batch
// (模型检测综合计分与单档检测设计 §5.2，2026-12-17 用户裁决): juhe_business
// loses model_quality_policies.{profile,timeout_penalty_enabled},
// model_quality_schedules.{profile,timeout_penalty_enabled} and
// account_quality_enforcements.profile; juhe_j3b loses
// account_quality_health_hourly.profile and
// model_check_runs.{trusted_comparison_enabled,trusted_comparison_available}.
// model_check_runs.profile is kept as the historical-discrimination column
// (new runs write 'standard'; no CHECK). The registered destructive step
// model-check-composite-single-profile runs in the stop-write window: old
// binaries fail the contracts v35 column lists after the drop, so upgrade
// must precede the binary swap.
//
// v36 (revision 50/51)：代理池关系反转批（代理解析关系反转与账户仅绑池实现
// 设计 D7）——revision 50 把存量直连代理账户迁移为共享单成员池（含软删账户/
// 家庭共享配置），revision 51 删除账户直连代理绑定列及其约束、索引与可用性
// dirty 触发器直连分支。两步均为 Destructive+RequiredBeforeStartup，必须停写
// 窗口执行并先完成全量备份；旧二进制删列后撞 contracts v36 列清单 fail-fast。
//
// v37 (revision 52)：独立池健康探测退役（计划-20261219T020000Z，2026-12-19
// 用户裁决「代理池不应该有自己的检查，有代理检查就够了」）——proxy_profiles
// 删除 pool_health_status / pool_health_failure_streak / pool_health_checked_at
// 三列与 idx_proxy_profiles_pool_health_due 到期索引；proxy-pool-dirty-triggers
// fresh 文本改为 AFTER UPDATE OF name, type, enabled, test_status，函数在
// ROW(name,type,enabled) 变化或 OLD/NEW test_status 的 failed 布尔跃迁时按
// proxy_pool_members 关联账户标脏（池成员可分配门统一消费 test_status，J3a
// 任一 vendor 目标失败即整体 failed、跨池排除——用户已确认该语义）。
// Destructive+RequiredBeforeStartup，必须停写窗口执行并先完成全量备份；旧
// 二进制删列后撞 contracts v37 列清单 fail-fast。
//
// v38 (revision 53)：定时检查两档间隔与连续不达标处罚批（计划-
// 20261222T100413130Z，D-052）——model_quality_schedules 读写面切换为
// active_interval_minutes / idle_interval_minutes / penalty_failure_threshold
// / consecutive_failures 四列（接口 intervalMinutes 同批删除）；旧列
// interval_minutes 本发布批次保留不读不写（清单移除），下一发布批次由破坏
// 相删除并为新列补 NOT NULL（D-060）。非破坏性回填步骤
// model-quality-schedule-tiered-interval（TargetPrimary，ImplVersion=1），
// 无 Destructive / RequiredBeforeStartup。
//
// v39 (revision 54)：账户模型健康当前事实与验证任务元数据。新增
// account_model_health_states 当前路径状态表，并为 account_test_tasks 增加
// purpose/config_revision/health_writeback 三个兼容列，不保存请求响应正文或历史。
// v40 (revision 55)：自有账户按模型与协议独立的质量计划。
// v41 (revision 56)：账户模型健康小时证据。
// v42 (revision 57)：模型健康明细活动查询索引。为 usage_records 增加按
// system_account_id/account_id/model/created_at 的网关流量部分索引，配合
// 模型健康活动查询的账户归属约束，避免 isolated 路径触发全量历史分区扫描。
const SchemaRevision int64 = 57

// MinRequiredRevision 是本二进制正常运行所需的最低库结构版本（多节点发布
// 设计 §5.1）：有结构变更的发布批次等于本批 SchemaRevision；库低于该值时
// 新二进制必须 fail-fast，先执行本批 expand。旧二进制在 expand 后能否继续
// 运行由库侧 schema_state.min_readable_binary_revision 决定，不由本常量表达。
// 每次发布随 SchemaRevision 同步更新。
const MinRequiredRevision int64 = SchemaRevision

type ProjectID string

const (
	ProjectGateway     ProjectID = "gateway"
	ProjectJobs        ProjectID = "jobs"
	ProjectMaintenance ProjectID = "maintenance"
)
