# 单机 Docker 部署（国内服务器，go-only）

> 这里维护配置契约与发布机制。首次部署、验证、升级及回滚按[部署指南](../../docs/deploy/部署指南.md)执行。主机、配置、入口、备份、排障和迁移见[组件目录](../../docs/deploy/README.md)。发布前核对[待办与阻塞事项](../../docs/待办与阻塞事项.md)。

生产环境在国内单台 Debian 13 服务器上用 Docker Compose 运行 PostgreSQL、Redis、gateway、jobs、maintenance 和 Caddy。三个 Go 二进制在本地交叉编译。实例资料仅保存在私有目录 `.local/project-resources/prod/`。部署范围见 [D-005](../../docs/decisions/D-005-单机与集群部署边界.md)。

## 拓扑

```
:80 / :443 Caddy ──> gateway:3000（管理 SPA /__aisys__/ + OpenAI 兼容 /v1）
gateway ─┬─ postgres:5432（单库 juhe_ai，7 schema，见下）
         └─ redis:6379（DB0；cache/state/J3b circuit 等按 {namespace:域} 键空间隔离，namespace=prod）
jobs ─────┘（与 gateway 共用同一 PG/Redis/namespace）
maintenance：compose --profile tool 一次性容器（幂等 CLI）
Prometheus（infra 机，经既有 SSH 隧道）──> 生产机宿主回环 127.0.0.1:3306（gateway GET /__aisys__/metrics）
                                     └──> 生产机宿主回环 127.0.0.1:3305（jobs 健康监听指标）


一次性随窗幂等命令（非对话媒体统一价格换算；`deploy.sh upgrade` 每个升级窗自动执行，库已推进时无操作）：`juhe-ai-maintenance migrate-media-pricing --dry-run --manifest-out /app/backend/data/media-pricing-<批次>.json --dsn "$JUHE_AI_POSTGRES_URL"` 只读盘点 `source='manual-override'`、`media_pricing_json` 为空且 legacy 媒体价非空的行；正式执行去掉 `--dry-run` 并补 `--stop-write-confirmed --backup-confirmed`，单业务库事务写入、持有升级编排锁、重复执行幂等。只换算 `models` 表真实存在的 `output_usd_per_image`、`image_output_usd_per_1m`、`audio_output_usd_per_1m`、`audio_input_usd_per_1m`；STT 的 token×25 还需与生成目录同 provider/model 秒价一致才自动换算；视频秒/次价、TTS 字符/秒价、STT 秒价只在静态层，不在本命令范围。无法自动换算的行保持 NULL，在 manifest `manual_review` 中列出，由维护者人工补价；不得用目录价静默覆盖人工价。执行位置固定在 `upgrade` 完成之后（`--phase=all`/`--phase=expand` 均可，列已建出）、启动新二进制之前；库缺 `media_pricing_json` 列时命令拒绝并提示先升级。契约见 `docs/functions/非对话媒体统一计费设计.md` §9.2/§9.3。

统计滚动前缀回填命令（统计读面切换批次）：`juhe-ai-maintenance backfill-usage-scope-prefix --stop-write-confirmed --dsn "$JUHE_AI_POSTGRES_URL" [--timezone Asia/Shanghai]` 在停写窗口内清空并全量重建 `juhe_stats.usage_scope_daily_prefix`（白名单 scope × 最近 35 天，每天一行累计值），并清理 `usage_scope_daily_prefix_dirty` 中统计今日及以前且无未来日桶的脏行（晚于今日的脏标记、以及同日与未来日桶混合的脏行保留，等未来日期到达后再刷新）；数据源是 `usage_stats_daily`，不触碰业务事实表。命令持有升级编排锁，从 `system_settings.usageStatsTimezone` 解析统计日切（`--timezone` 可覆盖），输出单行 JSON（`scopes/rows/activeScopes/prefixScopes/incompleteScopes/driftScopes`），完整性检查失败或漂移非零以 exit 1 阻断发布。执行位置固定在 `upgrade` 建表之后、gateway/jobs 启动之前（`deploy.sh upgrade` 已自动执行）；重跑幂等。增量维护由 jobs 的 `usage-scope-prefix-refresh` 任务承担（60s 一轮，脏范围刷新 + 今日 carry-forward + 35 天 prune），无需产品开关。契约见 `docs/functions/统计指标与分层聚合设计.md` §任意日期范围汇总。

```

- Redis `queue` 是 Node 时代残留概念，Go 代码不读 `JUHE_AI_REDIS_QUEUE_URL`，无需第三个实例。
- 存量库按 `upgrade` 编排收敛，不通过新建空库后导入旧业务的方式升级。
- 6 个 PG schema：4 个由 `maintenance --ensure-schema` 建（business/dataset/usage/stats）；`juhe_jobs`、`juhe_j3b` 需手工 `CREATE SCHEMA AUTHORIZATION juhe_ai` 后由 maintenance `--apply-j3a-proxy-latency-postgres` / `--apply-j3b-model-check-postgres` / `--apply-account-balance-postgres --dsn "$JUHE_AI_POSTGRES_URL"`（J2 account_balance 四表）建表（完整序列见 `.local/project-resources/prod/runbooks/国内单机Docker部署与运维.md`）。手工建 schema 只针对**直接调用**这些 `--apply-*` 一次性命令的路径；走 `maintenance upgrade` 时 `j3a`/`j3b`/`account_balance` 三个 target 由编排器 `CREATE SCHEMA IF NOT EXISTS` 自动创建（升级账本 §8.3），无需手工建。
- **存量库运行 `--ensure-schema` 前必须停写并完成可恢复备份。** 除建表、补列、建索引和内置行补种外，ensure 还可能执行破坏性 DROP TABLE（目标以 `print-destructive-targets --dsn` 披露为准）。studio 遗留对象已由 `--apply-studio-retirement` 清退完成（ensure 不再创建）。ensure 尾部执行 `usage_records` **存量分区 autovacuum reloptions 幂等回填**（`autovacuum_vacuum_scale_factor=0.05 / vacuum_threshold=5000 / analyze_scale_factor=0.02`，逐分区 `ALTER TABLE ... SET`，重复执行结果不变）：分区首次获得 reloptions 的 ALTER 取毫秒级 AccessExclusiveLock 元数据锁（修改已有 reloptions 则为 ShareUpdateExclusive 不阻塞读写），因此同样只在停写窗内随发布窗执行；该回填不进 schema 语句清单，**不出现在 `upgrade --dry-run` 报告中**，核实生效用 `SELECT relname, reloptions FROM pg_class/juhe_usage 分区`。`--online` expand 路径不执行该回填（避免在线瞬时排它锁），走 online 升级的库由下一次 `--ensure-schema` 补齐终态。
- 如存量库仍有未维护的 `juhe_chat` schema，清理必须另行获得维护窗口授权。
- 模型检测题库内置题：`model_check_question_bank` 新增 `is_builtin` 列（`--ensure-schema` 幂等补列，PG `ADD COLUMN IF NOT EXISTS`），8 道系统内置公开题（草莓字母计数、9.11 vs 9.9、糖果多步算术、牛奶稀释等）由 seed 幂等写入（固定 id 条件 upsert：新行插入、存量内置行题面随 seed 版本恢复权威值）。生效方式：发版后跑 `maintenance --ensure-schema --seed`——只跑 ensure-schema 会补列但不写内置题数据；seed 幂等可重入，对用户自拟题无副作用。
- 账户"特供"恢复标记：业务库加法式两列——`accounts.expedited_recovery_enabled`（integer 0/1，DEFAULT 0）与 `system_accounts.expedited_account_limit`（可空 integer 0–100，NULL 读侧默认 3），随发版执行既有 `--ensure-schema` 幂等补列生效（PG `ADD COLUMN IF NOT EXISTS`），无额外命令、无新增环境变量；回滚上一版二进制无需处理该列（加法式变更，旧代码不读）。契约见 docs/functions/AI账户特供快速恢复通道设计.md。
- 模型检测题库提交门禁：业务库加法式一表两列——新表 `model_check_question_tests`（题目可用性测试记录，含 `(created_by, created_at)` 与 `draft_hash` 索引）与 `model_check_question_bank` 的 `last_test_id`/`last_test_json` 两列，随例行 `--ensure-schema` 幂等建表/补列/建索引生效（加法式 schema，无需手工迁移），无额外命令、无新增环境变量；回滚上一版二进制无需处理（加法式变更，旧代码不读）。契约见 docs/functions/模型检测设计.md §5.7。
- 成功成本历史回填治理：`juhe_stats` 含 `backfill_progress` 回填标记表（table_name 主键 + status/cursor_json/updated_at），随例行 `--ensure-schema` 幂等建表。六张统计表的成功成本历史回填已由 `--apply-success-cost-backfill` 完成，marker 表保留。迟到且符合条件的行由扣减事务内 CASE 补正。
- 账户能力域列（AI 账户能力域拆分 M1）：业务库 `accounts` 新增 `capability_domain`（`TEXT NOT NULL DEFAULT 'chat'` + CHECK 四值 `chat`/`video`/`audio`/`image`）。新库建表含列；存量库随例行 `--ensure-schema` 幂等补列（PG `ADD COLUMN IF NOT EXISTS`，列已存在时仍做类型/NOT NULL/DEFAULT/CHECK 四值形状校验），**只加列不赋域**；赋域与存量声明裁剪只由 `--migrate-account-capability-domain` 停写窗口执行（赋域同时把声明裁剪至落域 lane 集，仅混合声明行回写 `credentials_encrypted`，报告列明被裁值与建议归属域），阶段记录存 `global_settings` key `account_capability_domain_migration`（存量库均已迁移完成，过程见 git 历史）。新版 gateway/jobs 启动对该列做只读形状校验，缺失 / 形状不符 fail-fast，只校验不 ALTER。**M2 启动阶段门禁**：形状校验之上还要求阶段记录已封存 `m2_finalized`——记录缺失 / 停在中间阶段 / ruleVersion 不符即 fail-fast，错误信息直接给出迁移命令序列；全新空库由 `--ensure-schema` **自动封存**该记录，`accounts` 非空的存量库一律不自动写记录（现存量库均已封存 `m2_finalized`）。契约见 docs/plans/计划-20261011T141004000Z-AI账户能力域拆分.md。
- 调度偏好独立实体（调度偏好独立实体与 API Key 绑定 P1）：业务库加法式一表一列一内置行——新表 `scheduling_preferences`（`id` text 主键、`system_account_id` 可空（内置行恒 NULL）、`name` NOT NULL、`chat_mode` CHECK 两值 `cost_first`/`speed_first`、`chat_speed_first_config_json` 可空、`built_in` integer 0/1 词表（默认 0）、`created_at`/`updated_at` NOT NULL；索引：`idx_scheduling_preferences_owner_name_unique[_lower]`（`(system_account_id, name)` 精确 + lower 归一，均挂 `WHERE built_in = 0`）、`idx_scheduling_preferences_builtin_id_unique`（`UNIQUE(id) WHERE built_in = 1`）、`idx_scheduling_preferences_owner`）、`api_keys.scheduling_preference_id` 绑定列（text 可空，PG `ADD COLUMN IF NOT EXISTS` 幂等补列，列级 `REFERENCES scheduling_preferences(id)` 无 ON DELETE 子句仅作 belt，存在性/owner 校验以事务内校验为主）与固定 id 内置行 `schpref-builtin-chat-cost-first`（`默认调度偏好`，`built_in=1`/`chat_mode='cost_first'`/owner NULL；P1 名称「对话·成本优先」随 v2 更名退役，seed / ensure 臂幂等恢复权威名）。**内置行落库通道**：`--seed` 链在系统内置资源顺序位恢复式幂等 upsert；`--ensure-schema` ensure 臂同源补种（固定 id 冲突时仅在目标行仍是 `built_in=1` 时恢复权威字段，`updated_at` 不在更新列、重复执行不漂移；固定 id 被自定义行占用时不触碰）——**存量库升级 = 跑 `--ensure-schema` 即得内置行**。**新版 gateway/jobs 启动对其做只读四臂校验（臂 1：表形状 8 列 + `chat_mode`/`built_in` 两组 CHECK，v2 起无 `enabled`；臂 2：api_keys 绑定列；臂 3：内置行存在且 `built_in=1`、`chat_mode` 合法；臂 4：P2 起要求 `global_settings` key `scheduling_preferences_migration` 存在且 `stage=completed`），缺失或不符 fail-fast，只校验不 ALTER 不补种，错误信息给出 `juhe-ai-maintenance --ensure-schema` 与 `juhe-ai-maintenance --migrate-scheduling-preferences` 运维动作**。存量库升级跑 `--ensure-schema` 即得内置行，阶段记录均已封存 `completed`；全新空库由 `--seed` 建表并自动封存完成记录。依赖 `enabled` 的旧版使用九列校验，回滚前须先恢复匹配的表结构。
- 用量记录压缩标记列：usage 库 `usage_records` 新增 `compaction_expected`（integer NOT NULL DEFAULT 0，列序紧跟 `route_group_id`），记录请求是否命中 Codex 压缩判定（`/responses/compact` 路径或 `/responses` 体内联压缩触发器），供使用记录列表打「压缩」标记并按压缩专用延迟档判读。随例行 `--ensure-schema` 幂等补列生效（PG 分区表 ALTER 父表自动及于既有分区）。**gateway 与 jobs 必须同批发布**（spool JSON 契约两侧同名 tag）；旧版二进制不读该列，回滚免处理（加法式变更）；存量行不回填，前端按 endpoint 推断回退识别。契约见 docs/functions/使用记录延迟健康分档与输出吞吐展示设计.md。
- provider 维度兼容性：媒体任务及管理面 `providerCode` 使用 vendor 值。现行 ensure 不执行旧版 provider 删列。若需回退到依赖旧列的二进制，启动前须先恢复对应数据库备份。
- 模型能力显式声明三列（custom 目录行能力矩阵恒空根治）：业务库 `models` 新增 `supported_tools_by_protocol_json`（text NOT NULL DEFAULT '{}'，PG `jsonb_typeof` object CHECK，二维「协议 × 工具」矩阵）、`input_modalities_json` / `output_modalities_json`（各 text NOT NULL DEFAULT '[]'，JSON array CHECK，模态词表 `text`/`image`/`audio`/`video`/`file`）；builtin 行不落值（能力仍由代码内静态快照兜底，行为不变）。随例行 `--ensure-schema` 幂等补列生效（PG `ADD COLUMN IF NOT EXISTS`），无一次性命令、无新增环境变量；`shared/contracts` 业务 schema 契约版本 v18→v19（同发布窗口与其他 schema 批次叠加时以 `backend-go/shared/contracts` 当前版本常量为准），新版 gateway 启动按 contracts 列清单对三列做存在性校验（缺列 fail-fast，只校验不 ALTER；列形状由 ensure 的 ALTER 携带 DEFAULT/CHECK 保证），升级顺序不变——先 ensure 后起新版 gateway；旧版二进制不读三列，回滚免处理（加法式变更）。存量 custom 行不自动回填：需 owner 在模型广场编辑显式声明（如 `chat_completions` 下勾 `function_calling`）后 AI 对话工具才注入。契约见 docs/functions/供应商与上游协议面重构设计.md §3 与 docs/functions/AI问答工具体系与主子模型设计.md §6.4。
- gateway 启动硬性要求 J3b 运行态索引 ready：新库必须先跑 `docker compose run --rm gateway -init-account-circuit-runtime-index`。
- **J3b 模型检测 schema 期望清单（通用化）**：新二进制与 maintenance 不再要求 `model_token_intercept_baseline_versions`，也不再读写 `model_account_trust_results.usage_integrity_status` 等 Token 专属列；新库 bootstrap 不创建该表与这些列。如需回退依赖这些对象的旧二进制，先恢复清理前的兼容备份。新库缺少旧结构，旧二进制会因 schema 校验失败拒绝启动。
- 管理前端由 gateway 从镜像内 `/app/frontend/dist` 提供（必须显式 `JUHE_AI_FRONTEND_DIST_PATH`，默认空不挂 SPA）；根路径 `/` 由 Caddy 301 到 `/__aisys__/`。
- PG/Redis 不对宿主机发布端口。入口为 `https://aijh.huanmin.top`（Caddy ACME 自动续期，80 常驻 308 升级 HTTPS，443/udp HTTP/3）。
- **Caddy → gateway upstream 必须保持 HTTP/1.1**：客户端交接（锁死 hold / 预算耗尽 / 临时隔离等非终态失败）依赖 `http.Hijacker` 先提交 200 传输头再断开，让 Caddy 把截断响应透传给客户端；Caddy `reverse_proxy` 默认 HTTP/1.1 upstream 满足该条件。**不要给 gateway 反代块配置 `transport http { versions h2c }`**——HTTP/2 upstream 不支持 Hijack，交接会退化为 503，客户端是否重试取决于其策略。Caddy 2.11.7 真机验证：SSE 与 JSON 截断均透传为 200 + 不完整正文，未提交响应才由 Caddy 合成 502；证据见 [BUG-0351](../../docs/bug/问题-0351-client_handoff以503渲染导致客户端不重试.md)「错误帧裁决」与 T121 记录（已关闭）。
- **Nginx 形态（如改用 Nginx 反代，真机验证）**：交接行为与 Caddy 一致——先提交 200 头再断连时客户端收到 200 + 截断正文（Nginx 默认与 `proxy_http_version 1.1` 两种 upstream 均验证，nginx/1.31.8），未提交响应直接断连才合成 502。注意事项：① Nginx 每次交接都会在 error 级日志记录 `upstream prematurely closed connection`，这是预期行为，告警规则不要按该日志判故障；② SSE 依赖网关已发送的 `X-Accel-Buffering: no` 关闭缓冲（心跳与交接均设置），也可在 location 显式 `proxy_buffering off;`；③ 多实例 upstream 建议 `proxy_next_upstream off;`，避免网关真实崩溃（未提交响应）时 Nginx 把非幂等 POST 重放到另一实例造成重复请求。
- 指标暴露（替代已下线的系统指标统计/表监控自维护采样）：gateway 健康监听 `JUHE_AI_GATEWAY_HEALTH_LISTEN_ADDRESS=0.0.0.0:3306`（承载 `GET /__aisys__/metrics`）与 jobs 健康监听 `JUHE_AI_JOBS_HEALTH_LISTEN_ADDRESS=0.0.0.0:3305` 经宿主回环端口映射发布（`"127.0.0.1:3306:3306"` / `"127.0.0.1:3305:3305"`）——**仅宿主回环可达，部署层必须拒绝公网入口、只允许受限 Prometheus 抓取**（监控机经本机回环或 SSH 隧道抓取，60s 采样预算；抓取片段、面板导入与告警基线见 `monitoring/README.md`，通用接入与复用说明见 [docs/deploy/monitoring/README.md](../../docs/deploy/monitoring/README.md)）。
- pprof 诊断端点：gateway 健康监听承载只读 pprof 诊断面 `GET /debug/pprof/`（标准 net/http/pprof：index/heap/allocs/goroutine/block/mutex/threadcreate/profile/trace/cmdline/symbol，仅 GET），用于堆/goroutine 增长等运行时问题定位。与 metrics 同监听、不新增端口，依赖既有宿主回环发布契约——**仅生产机宿主经 `127.0.0.1:3306` 可达，禁止加入 Caddy/反代或任何公网发布**；抓取产物（profile 文件）属一次性诊断产物，不入仓库。注意信任边界：容器网络（compose 默认网 `172.18.0.0/16`）内其他容器也可直达健康监听的 pprof 面（容器间互通不经过宿主端口映射），信任边界即 compose 内网；公网仍不可达。
- postgres 服务经 compose `command` 预置内存调优：`shared_buffers=2GB`、`effective_cache_size=4GB`（后者为优化器估值不占内存）。此前镜像默认 `shared_buffers=128MB` 在 8GB 单机上是隐性瓶颈（两库共享 128MB 缓存导致命中率 0.85~0.95、iowait ~9%、checkpoint 5 分钟一轮）。**新建实例勿删此 command**，改参数需同步本节与 `.local` 运维手册。`wal_buffers=64MB` 同样固化在该 `command`（T352 可选 DB 减负项 A）：PG 18 自动取值上限为 16MB，调大只为在 fsync 停顿期多吸收 WAL、缓解 `WALInsert` 排队，不改持久化语义，也不消除 commit 的 `WALWrite` 等待（停顿期主等待）；`postmaster` 级参数，改动须重建 postgres 容器；内存增量 +48MiB（生产机 available 日最低基线约 2.43GB）。效果观察口径见 `docs/待办与阻塞事项.md` W68。
- PostgreSQL 通过 `command` 设置 `wal_compression=on`，用少量 CPU 换取全页镜像压缩，并设置 `max_wal_size=2GB` 放宽检查点间隔。更改这两个启动参数时须重建 postgres 容器。
- postgres 服务 `command` 另预置 `shared_preload_libraries=pg_stat_statements`（慢 SQL 可追溯契约）：实例需执行一次 `CREATE EXTENSION pg_stat_statements`（juhe_ai 库，幂等报错即已存在）后即可查询累计语句统计（Top-N 采样口径与命令见 `.local/project-resources/prod/runbooks/监控与告警运维.md`）。**实例级日志参数固化在 compose `command`**（此前只靠数据卷内 `postgresql.auto.conf` 的 `ALTER SYSTEM`，全新数据卷须手工重放）：`log_min_duration_statement=500ms`、`log_line_prefix='%m [%p] app=%a '`、`log_connections=on`、`log_lock_waits=on`，取值与原 `ALTER SYSTEM` 完全一致。要点：①`command` 行的优先级高于 `ALTER SYSTEM`，调整这四项须改 compose 并重建 postgres 容器，此后对它们执行 `ALTER SYSTEM` 不会生效；②存量实例的 `postgresql.auto.conf` 里可能仍有这四项（生产另有一项等于默认值的 `log_transaction_sample_rate=0`），值相同、无冲突，不必清理；③全新数据卷只靠 compose 即得到同样的日志行为，不再需要重放 SQL。核对（四项应全部 `source=command line`；存量实例在下次重建 postgres 容器前仍显示 `configuration file`，值相同）：

  ```sh
  docker compose exec -T postgres psql -U juhe_ai -d juhe_ai -At -c "select name, setting, source from pg_settings where name in ('log_min_duration_statement','log_line_prefix','log_connections','log_lock_waits') order by name"
  ```

  该日志不进 Loki（alloy 只采应用容器），追溯窗口受容器 json-file 日志轮转（20MB×3）约束——生产由 `daemon.json` 提供，新机由 `host-init.sh` 第 4 项保证；**容器重建会丢日志，重建前先备份**（运维手册 5.8 节同规）。
- redis 服务 `command` 预置 `--slowlog-max-len 1024`（慢命令可追溯契约；阈值维持默认 `slowlog-log-slower-than=10ms`——生产慢命令实测集中在 10~15ms 的 Lua 脚本，收紧到 1ms 会用常规 eval 刷满环形缓冲，丧失巡检价值）。持久留痕由宿主机 `/opt/juhe-monitoring/redis-slowlog/` 快照 cron（每 5 分钟 id 增量导出 jsonl + node-exporter textfile 指标）负责，安装与口径见 `.local` 监控手册；slowlog 本身在 Redis 重启后清空，快照文件不受影响。
- **连接来源标识**：PG 慢语句日志与 `pg_stat_activity` 靠 `app=%a` 区分来源。三个进程启动时由 `pgcfg.PrepareProcessEnv` 设置 `PGAPPNAME=juhe-ai-gateway|juhe-ai-jobs|juhe-ai-maintenance`，连接串不再追加 `?application_name=`；显式设置的 `PGAPPNAME` 不会被覆盖。
- caddy 服务声明 `init: true`：healthcheck 的 busybox wget 走 https 每次探测泄漏 1 个 `ssl_client` 子进程，caddy 自身作为容器 PID 1 不回收，可能积累僵尸进程并耗尽进程额度。 必须保留 `init: true`，由容器 init（tini）回收子进程。
- 同机共存：聚合AI公益站（juhe-pw 栈，`gyai.huanmin.top`）以 external 方式加入本栈网络并复用本栈 PG/Redis/Caddy；`Caddyfile` 为两栈共享文件（含公益站反代块），划分与修改纪律见 `.local/project-resources/prod/assets/` 服务器资产台账「同机共存」节。

## 目录

```
docker/single-server/
├── compose.yml          # Compose 拓扑（本目录即 Compose 项目目录；gateway/jobs 必须 working_dir: /app/backend，见下）
├── Caddyfile            # 共享入口配置：aijh.huanmin.top（本项目）+ gyai.huanmin.top（同机公益站 juhe-pw 栈）；ACME 自动 HTTPS，:80 常驻 308
├── Dockerfile.runtime   # alpine + 预编译二进制 + 前端 dist（未设 WORKDIR，cwd 锚定靠 compose）
├── deploy.sh            # 发布脚本（防呆流程，见下「更新发布」节）
├── verify-release.sh    # 发布后验证（gateway 内存双限断言，随发布自动上传执行）
├── host-init.sh         # 主机层优化自检（swap/sysctl/journald/Docker 容器日志轮转/时钟同步，幂等；deploy.sh 每次发布自检，新机初始化单独执行）
├── monitoring/          # 监控交付物：collector/（应用机采集端）、stack/（监控机 Prometheus/Grafana/Loki/告警）、stack/dashboards/（面板 JSON）
├── .env                 # 密钥、连接串与部署变量（gitignore；服务器同路径放置，见下".env 契约"）
├── .env.example         # 现行配置模板（入库，不含密钥；复制为 .env 后填值）
└── build/               # 本机构建产物（gitignore）：bin/ + frontend-dist/
```

## 升级门禁与 upgrade

[升级契约](../../docs/functions/升级兼容与迁移账本设计.md) · [停写、预检、验证及回滚](../../docs/deploy/部署指南.md#9-日常更新与升级) · [备份取舍 D-006](../../docs/decisions/D-006-升级备份范围.md)

版本映射（[D-053](../../docs/decisions/D-053-版本与发布规约semver与两版滚动窗口.md)）：当前发布 `v1.1.0` = revision 53；上一发布 `v1.0.0` = revision 52。本文件只保留当前与上一发布的升级路径与验证/回滚口径，更早批次的迁移过程见 git 历史。

当前交付要求 schema revision 53（定时检查两档间隔与连续不达标处罚批：`model-quality-schedule-tiered-interval` revision 53）。`SchemaRevision` 和 `MinRequiredRevision` 均为 53，业务契约为 `business-postgres-gateway-v38`。该步骤非破坏性（不标 `Destructive` / `RequiredBeforeStartup`，无 `DestructiveTargets`）：加法相给 `model_quality_schedules` 以可空列加 `active_interval_minutes`、`idle_interval_minutes`、`penalty_failure_threshold`、`consecutive_failures` 并建五个 CHECK（两档间隔 `5..10080`；空闲不小于活跃；次数 `1..5`；计数 `>= 0`），账本步骤单事务把未回填行的两档间隔回填为原 `interval_minutes` 与 5 的较大者（原间隔不足 5 分钟的抬到 5 分钟）、次数阈值 2、计数 0，步骤详情报告回填行数与被抬到 5 的行数；`interval_minutes` 保留但新二进制不读不写，下一发布批次删除并补 `NOT NULL`。接口同批变更：`quality-schedules` 的 `intervalMinutes` 删除，新增 `activeIntervalMinutes` / `idleIntervalMinutes` / `penaltyFailureThreshold` 与只读 `consecutiveFailures`；定时检查与计划立即执行的题库 / 辅助项阈值不达标须连续达到计划配置的次数才处罚。本批无新增/变更 env；gateway/jobs/frontend 必须同批发布（旧前端提交 `intervalMinutes` 会被新网关 400 拒绝）。发布窗纪律：停写窗口（默认 `--phase=all`，不可滚动 `deploy.sh all`；集群不得在旧写者存活时执行 `--phase=expand`——旧二进制的写入不产生新列值，新二进制领取计划时整批失败）。备份：本批无破坏性目标，`deploy.sh upgrade` 默认零备份直接放行；升级成功后旧镜像被启动门禁拒绝，需要升级前整库恢复点时须显式 `JUHE_AI_DEPLOY_FULL_BACKUP=1`，否则回滚只能用每日核心业务备份或前向修复。`maintenance upgrade` 自动执行 revision 53，无必须手工执行的独立命令。发布前可选只读预检（须授权、结果脱敏）：`SELECT count(*) FILTER (WHERE interval_minutes < 5), count(*) FROM juhe_business.model_quality_schedules`（原间隔小于 5 的存量行升级后两档都抬到 5 分钟）；`SELECT count(*) FROM juhe_business.accounts WHERE deleted_at IS NULL AND last_used_at IS NOT NULL AND last_used_at !~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}[T ][0-9]{2}:[0-9]{2}:[0-9]{2}'`（期望 0：定时检查完成回写按 `last_used_at::timestamptz` 判定活跃期，非 ISO 时间文本会使该账户启用中计划的完成回写持续失败）。验证：`/health` 的 `schemaRevision=53`；只读核验 `SELECT count(*) FROM juhe_business.model_quality_schedules WHERE active_interval_minutes IS NULL OR idle_interval_minutes IS NULL OR penalty_failure_threshold IS NULL OR consecutive_failures IS NULL OR active_interval_minutes < 5 OR idle_interval_minutes < 5` 为 0，且 `SELECT count(*) FROM juhe_business.model_quality_schedules WHERE active_interval_minutes = 5 AND idle_interval_minutes = 5 AND interval_minutes < 5` 等于预检的 `below_5`（被抬到 5 分钟的存量计划数；未做预检时与升级步骤详情报告的被抬升行数比对，核验紧随升级执行）；页面打开「定时检查」浮窗，存量计划显示两档相等的检查频率。回滚：升级在破坏相入口前失败可直接用旧镜像（步骤 53 已执行后不要在回退期间创建或编辑计划）；之后旧镜像不可启动，恢复升级前备份并回退镜像或前向修复。契约口径见[模型质量定时检查与处罚恢复设计](../../docs/functions/模型质量定时检查与处罚恢复设计.md) §6.1 与[升级兼容与迁移账本设计](../../docs/functions/升级兼容与迁移账本设计.md) revision 53 条目。

**revision 52（上一发布批，独立池健康探测退役：`proxy-pool-health-retirement`）**：该批 `SchemaRevision` 和 `MinRequiredRevision` 均为 52，业务契约为 `business-postgres-gateway-v37`。该步骤 `Destructive=true` + `RequiredBeforeStartup=true`：单事务先以 fresh 单源重装 `proxy-pool-dirty-triggers`（`AFTER UPDATE OF name, type, enabled, test_status`，仅在 `test_status` 进入/离开 `failed` 布尔跃迁时按池成员关联绑定账户标脏）再 `DROP INDEX idx_proxy_profiles_pool_health_due` 与 `DROP COLUMN proxy_profiles.pool_health_status/pool_health_failure_streak/pool_health_checked_at`；`DestructiveTargets` 为 `juhe_business.proxy_profiles` 三列，由 `poolhealthretirement` 包导出。Preflight 只读统计并输出 `test_status='failed'` 池成员的代理档案数、涉及池数与全成员不可分配启用池及其绑定账户数（升级后立即不可用的面；查询错误 fail-closed，统计不阻断）。fresh schema 不再创建三列/索引；contracts `proxy_profiles` 契约移除三列/索引并纳入 `test_status`。本批无新增/变更 env；gateway/jobs/frontend 必须同批发布；jobs `proxy-pool-health` 任务与 Redis 成员健康键 `juhe-ai:{<namespace>}:proxy-pool:member-health:*` 同批退役（历史键按 TTL 自然过期，不再读写）。发布窗纪律：停写窗口（默认 `--phase=all`，不可滚动 `deploy.sh all`）+ `JUHE_AI_DEPLOY_FULL_BACKUP=1` 全量整库备份（`print-destructive-targets` 对本批只披露 `proxy_profiles` 宿主表，删列并重装触发器后旧二进制不可运行，定向备份不满足回滚），备份在停写后、升级前完成并经 `pg_restore -l` 核验；发布后 24–72h 观察：池绑定 `proxy_pool_unavailable` 占比、preflight p95/p99、每次尝试进入完整解析次数（阈值按 Preflight failed 成员所在启用池与全成员不可分配启用池的发布前 72 小时请求量占比折算预期增量，见[监控接入](../../docs/deploy/monitoring/README.md) §7），并观察 AccountListDirty 2s 放弃与 55P03。验证：`/health` 的 `schemaRevision=52`；只读核验三列与索引不存在、dirty 触发器函数文本不含池健康标识且含 `NEW.test_status` failed 判定与 `proxy_pool_members` 分支；抽检池成员 `assignable` 按 `test_status != 'failed'` 生效。回滚 = 恢复升级前全量备份 + 旧镜像（升级后旧二进制因 `MinRequiredRevision=52`/契约 v37 fail-fast，不可仅回退镜像）。契约口径见[代理池设计](../../docs/functions/代理池设计.md) §6.2/§7/§11 与[升级兼容与迁移账本设计](../../docs/functions/升级兼容与迁移账本设计.md) revision 52 条目。

### 按待执行步骤核对升级条件

- **定时检查两档间隔（revision 53）**：非破坏性回填步骤，随 `deploy.sh upgrade` 自动执行；从 52 升级时待执行项仅 53，无 Preflight、无必须手工执行的独立命令。默认零备份放行，但升级后旧镜像不可启动（见上文回滚口径）。

- **容量规划**：成片分块归档到 PostgreSQL，备份和容量规划须计入每位用户最多 4 GiB 的归档空间。每个进行中的 ZIP 导出在 gateway 系统临时目录最多占用 1 GiB 加 16 MiB。

### 升级与备份机制

- **gateway/jobs 启动即检查升级状态**（只读）：库未被本二进制的 `upgrade` 收敛时 fail-fast，错误文案给出 `juhe-ai-maintenance upgrade` 命令；**系统绝不自动迁移**，升级时机由使用者决定。
- **升级入口**：`./deploy.sh upgrade`（本机执行）＝ build 新镜像 → 停写 → 定向备份（默认；无破坏性目标时零备份放行）或全量备份确认（`JUHE_AI_DEPLOY_FULL_BACKUP=1`）→ 容器内 `maintenance upgrade --phase=all`（账本编排，断点可重跑）→ 随窗幂等命令（backfill-usage-scope-prefix / migrate-media-pricing）→ 拉起 → 发布后验证。跨版本升级同一条命令，`--dry-run` 可预演。**revision 52 批（独立池健康探测退役，上一发布）必须使用 `JUHE_AI_DEPLOY_FULL_BACKUP=1` 全量备份（停写后、升级前完成并核验可读），默认定向/零备份不满足回滚要求。** revision 53 批（当前）无破坏性目标，默认零备份放行；但升级后旧镜像不可启动，需要升级前恢复点时显式全量备份。
- 定向备份先载入 `.env` 并导出本次 `JUHE_AI_IMAGE_TAG`，再独立检查 `print-destructive-targets` 的退出状态。准备或查询失败时保持停写，仅查询成功且无目标时跳过转储。
- **停写窗备份策略**：每日核心业务备份（账户/授权/路由/配置纳入、usage/stats 流水排除，7 份轮转），发布窗不默认整库备份。`deploy.sh upgrade` 停写后默认执行**定向最小备份**：新版 maintenance 镜像随镜像带的只读子命令 `maintenance print-destructive-targets --dsn "$JUHE_AI_POSTGRES_URL"` 披露本次升级的破坏性目标（ensure 清单的 `schema.DestructiveTargets()` + 升级步骤声明的 `upgradepipeline.Step.DestructiveTargets`，逐行空格分隔 `schema table column`；步骤型 DROP 也纳入披露），Go 侧按库内现状过滤（表级目标参数化 `to_regclass` 探测表存在性，列级目标 `information_schema.columns` 探测列存在性——已删列=已升级，零目标；探测失败非零退出 → 发布中止，不当作零目标），deploy.sh 对现存目标的宿主表 `pg_dump -Fc -t schema.table` 落 `backup/juhe_ai-pre-upgrade-targeted-<ts>.dump` 并经容器内 `pg_restore -l` 核验（列级目标按宿主表整表转储，列数据随表覆盖）；无现存目标即零备份直接放行。**全量整库备份退化为显式授权通道**：`JUHE_AI_DEPLOY_FULL_BACKUP=1` 时保留原 24h dump 校验（`JUHE_AI_DEPLOY_BACKUP_CONFIRMED=1` 非交互旁路）或交互 YES 门；该模式下 `backup/juhe_ai-pre-upgrade-*.dump` 仍满足旁路校验的文件名约定。回归见 `docker/single-server/deploy-upgrade-mock-test.sh`。**例外（revision 50/51 与 revision 52 代理池批）**：rev50 改写账户行/家庭 `shared_config` JSON 并新建池/成员/租约，rev51 `DestructiveTargets` 仅登记 `accounts.proxy_profile_id`，默认定向备份只覆盖宿主表 `accounts`，不覆盖数据改写；rev52 删 `proxy_profiles` 三池健康列并重装池 dirty 触发器（`DestructiveTargets` 只披露 `proxy_profiles` 宿主表），删列并重装触发器后旧二进制不可运行；两批发布窗都必须执行 `JUHE_AI_DEPLOY_FULL_BACKUP=1` 全量整库备份并核验可读，不能以默认零备份/定向备份放行。回滚 = 恢复该全量备份 + 旧镜像。
- **存量库首次升级门禁迁移顺序**：账本引入后的第一个发布起，未 upgrade 的库会被门禁拦下——发布顺序固定为 停写 → 备份 → `deploy.sh upgrade` → 启动。开发环境同理：dev 库首次以含门禁的代码启动前，先对 dev 库跑一次 `upgrade --dry-run` + `upgrade`。
- 常规发布（all）的前置核验已换成新版 maintenance 镜像的 `upgrade --dry-run`，blocked 即中止发布并指引 `deploy.sh upgrade`。

### 老库迁移检查清单

仅核对预演报告和实际库结构涉及的步骤。按 [D-053](../../docs/decisions/D-053-版本与发布规约semver与两版滚动窗口.md) 两版滚动窗口，本清单只保留当前与上一发布对应的条目（上文 revision 52/53），更早批次（revision ≤51）的迁移条件见 git 历史。

- 配置自检：`docker compose --profile tool run --rm maintenance check-config --process all`（`.env` 由 compose 注入容器，容器内无 `.env` 文件，勿传 `--env-file`；升级前核对 env 是否还合法；未登记变量/别名弃用会列出）。启动期对未登记的 `JUHE_AI_*` 变量打 WARN（不阻断）。

## 运行时数据目录契约（working_dir 必须锚定 /app/backend）

gateway/jobs 的全部"路径类"env 未配置时按 datadir 约定派生为 `<DATA_DIR>/<固定名>`，而 `JUHE_AI_DATA_DIR` 缺省是 `./data`——**相对进程 cwd**（gateway/jobs 的 `internal/datadir` 包注释即此约定）；gateway 文件日志等同族运行时路径同样相对 cwd。`Dockerfile.runtime` 只创建 `/app/backend/{data,logs}` 目录但**未设 `WORKDIR`**（Alpine 默认 cwd 为 `/`），因此：

- **compose 必须为 gateway/jobs/maintenance 保持 `working_dir: /app/backend`**（BUG-0193）。丢了这一行，gateway 的 `data/`、`logs/` 与 jobs/maintenance 的 `data/` 会解析到容器私有可写层 `/data`、`/logs`：文件日志、审计 blob、溢出 spool 等写进临时层，容器重建即静默丢失。
- **gateway↔jobs 主路径无文件交接**：用量记录由 gateway 直接写 PG `juhe_usage.usage_records`（共享 `usagewriter`，定价冻结同源），`usage-record-spool` 目录、`JUHE_AI_USAGE_SPOOL_*` env 已删除。
- **gateway 用量溢出 spool 子目录**：gateway writer 内部队列满溢时记录落盘 `data/usage-record-overflow-spool/gateway/<UnixMilli>-<pid>-<uuid>.json`（DATA_DIR 派生，无 env/开关），不再终态丢弃；jobs 侧溢出 spool 同根（子目录 `jobs/`），其 drain 扫描根目录下**全部**实例子目录并幂等回放 PG（ON CONFLICT DO NOTHING）。单机 compose gateway/jobs 共用 `./data/app/data` 同一宿主目录，gateway 溢出文件由 jobs 自动回放，闭环成立；多节点/不同源形态下 gateway 溢出文件滞留本节点 data/ 不丢也无自动清理，需手工把 `gateway/` 子目录复制到 jobs 可见的同根 `usage-record-overflow-spool/` 下等待回放（或按文件内记录手工入库）。
- **用量死信终态目录**：writer 对写计划期非法记录与重试耗尽批次落盘 `data/usage-record-dead-letter/<instance>/<usageRecordId>.json`（DATA_DIR 派生，无 env/开关；gateway 实例子目录 `gateway/`、jobs 为 `jobs/`）。该目录**不在回放扫描范围**——`usagespooldrain` 只扫描 `usage-record-overflow-spool/`，死信不会自动重投；文件为完整 `UsageRecordInput` JSON，人工核对/修正后可按文件内容重新入库，处置后删除。目录懒创建（无死信不出现），随 `data/` 一起纳入属主（UID/GID 1000），无自动清理；**单机备份仅 PG dump，不含 `data/` 文件域**（与溢出 spool 同口径）——磁盘级故障会丢失死信文件，属已知取舍。`data/usage-record-dead-letter/` 异常增长即写入面存在非法/持续失败记录，需查 `usage_record_rejected_invalid` 与 `usage_record_queue_dead_letter` 日志；多节点/cluster 形态下各节点死信目录需分别人工收集处置（jobs 只回放溢出目录，不读死信）。
- 非 compose 部署（systemd/裸进程直跑）同理：gateway/jobs 的 cwd 必须锚定到含 `data/` 的工作目录，gateway 还需含 `logs/`；或显式配置 `JUHE_AI_DATA_DIR`（gateway/jobs）与 `JUHE_AI_LOG_DIR`（gateway）绝对路径。
- 症状速查：统计页面全空但接口 200 → 先查 `SELECT count(*) FROM juhe_usage.usage_records;` 是否 0 行，再看 gateway 日志是否有 `usage_record_delivery_failed` / `usage_record_delivery_unavailable`（进程日志本地落盘，按 `JUHE_AI_LOG_DIR` 查找）。

## 安全基线

本节约束随 `compose.yml` / `Caddyfile` 固化；改动任一项必须在同一次交付内同步本节，并在发布窗口重新验证容器健康。

- **HSTS**：`Caddyfile` 的 `aijh.huanmin.top` 站点返回 `Strict-Transport-Security: max-age=31536000`。刻意不加 `includeSubDomains`，避免影响同域下其他未全程 HTTPS 的子域；80 端口仍由 Caddy 自动永久跳转 HTTPS。验证：`curl -sI https://aijh.huanmin.top/__aisys__/health | grep -i strict-transport-security`。
- **容器权限**：
- gateway/jobs/maintenance 以镜像内非 root `app` 用户运行，`read_only: true`、`cap_drop: [ALL]`；可写面：gateway 为 `./data/app/{data,logs}`，jobs/maintenance 为 `./data/app/data`，另加 `/tmp` tmpfs。
  - caddy `read_only: true`、`cap_drop: [ALL]` + `cap_add: [NET_BIND_SERVICE]`（绑定 80/443 的 TCP 与 UDP）；可写面仅 `caddy_data` / `caddy_config` 卷与 `/tmp`。
  - postgres/redis 只加 `no-new-privileges`，**不裁剪 capability、不设只读根**：官方镜像入口需要以 root 完成数据目录属主修正后再降权，裁剪 capability 会破坏首启与升级。
  - 验证：`docker inspect <container> --format '{{json .HostConfig}}'` 检查 `ReadonlyRootfs` / `CapDrop` / `SecurityOpt`；重启后全部容器 healthy。
- **请求体与慢连接上限**：管理面 JSON 默认 256 KiB（`internal/kernel`）；`/v1` 文本与媒体请求按车道限制（`internal/gatewaybody`，图片/音频最高 64MB 档）。gateway 主监听 `ReadTimeout` 10 分钟、J3b 管理别名 5 分钟、健康监听 30 秒，用于约束慢速 body 占连；64MiB 图片/音频车道（`/v1/images/edits`、`/v1/audio/transcriptions|translations` 及裸形态）在监听最外层延长到 30 分钟（`large_upload_timeout.go`），延长窗口最多 8 个并发，超出返回 503 + `Retry-After`，防止鉴权前慢速 body 无限占连。不改变 SSE 响应与 realtime WebSocket 会话语义（后者在 hijack 后由桥接层设置 idle deadline）。
- **镜像 digest**：生产源镜像已固定到 digest——`postgres:18-alpine@sha256:77f585…`、`redis:7.4-alpine@sha256:858f00…`、`caddy:2-alpine@sha256:6aeddd…`，构建基础镜像 `docker.m.daocloud.io/library/alpine:3.20@sha256:d9e853…`（多架构 index digest；完整值见 `compose.yml` 与 `Dockerfile.runtime`）。升级任一镜像时必须同时更新 tag 与 digest，并在发布窗口验证 `docker compose pull`、容器 healthy 与回滚标签；不要只改 tag 保留旧 digest。解析方法：`docker buildx imagetools inspect <image>` 读 `Digest`（多架构 index），或 `docker image inspect <image> --format '{{json .RepoDigests}}'` 读生产已拉取 digest。

## 构建与部署（本机 Windows → 服务器）

> **构建上下文边界。** 三个 `build.context` 都是 `.`（本目录 / 服务器 `/opt/juhe-ai`），
> 该目录同时存放生产 `.env`、部署脚本与 `build/` 全部产物；同目录 `.dockerignore` 只放行
> `build/bin/**`、`build/frontend-dist/**` 与 `Dockerfile.runtime`，其余（含 `.env`、`monitoring/`、
> 历史 `frontend-dist.*` 备份）不再进入 docker build 上下文。新增需要进入镜像的文件时必须先改
> `.dockerignore` 的放行规则，不得反过来放宽成整目录。

> **红线：严禁在服务器上构建/打包**（Go 编译、前端 pnpm build 等一切编译型打包只能在本地 Windows 机执行）。
> 4C8G 服务器跑构建会直接把机器拖死（OOM/卡死，整机不可用）。服务器上只允许做两件轻量事：
> `docker compose build`（仅把本地产物的二进制/dst 组装进 alpine 镜像，无编译）和 `docker compose up -d`。

```sh
# 1. 本地构建（Go 交叉编译 + 前端）
#    Go 1.26.10 基线由 go.mod 强制；GOTOOLCHAIN=auto 会自动获取补丁工具链。
for p in gateway jobs maintenance; do
  (cd backend-go/projects/$p && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -ldflags "-s -w" -o ../../../docker/single-server/build/bin/juhe-ai-$p ./cmd/juhe-ai-$p)
done
(cd frontend && pnpm build && rm -rf ../docker/single-server/build/frontend-dist && cp -r dist ../docker/single-server/build/frontend-dist)

# 2. 上传（服务器目录约定 /opt/juhe-ai；<PROD_SERVER_IP> = 生产服务器公网 IP，
#    见 .local/project-resources/prod/assets/，日常发布用 deploy.sh + JUHE_AI_DEPLOY_SERVER）
ssh root@<PROD_SERVER_IP> 'mkdir -p /opt/juhe-ai'
tar czf - -C docker/single-server compose.yml Caddyfile Dockerfile.runtime .env build \
  | ssh root@<PROD_SERVER_IP> 'tar xzf - -C /opt/juhe-ai && chmod 0755 /opt/juhe-ai/build/bin/*'

# 3. 服务器上构建镜像 + 初始化 + 启动（完整序列见运维手册）
cd /opt/juhe-ai
docker compose build          # BASE_IMAGE 已指向 docker.m.daocloud.io（BuildKit 解析 daemon 级 mirror 不可靠）
docker compose up -d postgres redis
# … maintenance 初始化与预置序列（见运维手册）…
docker compose up -d
```

> **非 root 容器（BUG-0225）**：`Dockerfile.runtime` 以固定 UID/GID 1000 的非特权用户 `app` 运行，gateway/jobs/maintenance 三进程不再以 root 跑。compose 无需 `user:` 字段（镜像 `USER app` 已生效；bind mount 属主由宿主机目录决定，加 `user:` 也解决不了挂载目录写权限）。**首次启用的一次性前置**：宿主机挂载根授权 `chown -R 1000:1000 /opt/juhe-ai/data/app`（gateway 的 data/logs，以及 jobs/maintenance 的 data；回滚 = `chown -R root:root`），否则容器以 app 身份无权写对应目录。**chown 时序（BUG-0227 部署侧成因）**：root→app 过渡发布时，chown 必须在旧容器完全停止之后执行——仍在运行的旧 root 容器会继续写入 root 属主新文件（0600），app 侧进程无权读取导致 jobs 溢出回放失败；若发布序列无法保证该时序，发布完成后必须复查 `data/app/data/usage-record-overflow-spool` 属主并对 root 属主残留文件补 chown。caddy/PG/Redis 容器不受影响（镜像各自管理用户，caddy 仍需绑 80/443）。除属主切换发布的 chown 时序外，**发布、更新与回滚流程与命令均不变**。

## 更新发布

- 单人执行发布，避开 04:00–07:00 备份窗。迁移前必须先完成相应备份，见上文「升级门禁与 upgrade」及[集群上线与开发兼容指南 §4.4](../../docs/deploy/集群上线与开发兼容指南.md)。

更新主探测确认协议时，必须避免旧 jobs 消费新版 gateway 的确认请求。先停止旧 gateway 的新请求，确认新版 jobs 已能消费新旧两种格式，再开放新版 gateway 流量。回滚时先停止新版 gateway 投递，保留新版 jobs，确认 `account_health_probe_request_outbox.source_fence` 中含 `key_model_fence` 的待处理行已排空后再切回旧版本。无需新增表列。见[主探测确认约定](../../docs/functions/AI账户主探测与Key模型短屏蔽修复设计.md)。

**推荐用发布脚本**（`docker/single-server/deploy.sh`，防呆流程）：

```sh
# 常规发布与单服务发布同样显式给版本参（D-053；漏给回落 dev-<sha> 并告警）；maintenance 单独刷新 CLI 镜像不带版本参，见部署指南 §9.1：
JUHE_AI_RELEASE_VERSION=v1.1.0 bash docker/single-server/deploy.sh all          # gateway + jobs + maintenance 一同发布（默认）
JUHE_AI_RELEASE_VERSION=v1.1.0 bash docker/single-server/deploy.sh gateway      # 单服务发布仅限 maintenance（见下方同批发布约束）
```

脚本固定执行：**部署配置预检**（先在服务器用生产 Compose 版本执行 `docker compose config -q`，校验 compose.yml/.env 插值与 `extra_hosts` 映射形式；失败即中止，尚未构建、未停容器）→ **前端漏发门禁**（见下）→ **无条件全量重编译**（不信任 `build/bin` 既有产物，防止 shared 模块修复后旧产物上线）→ 上传 → **md5 三点闭环校验**（本地新编译 = 服务器 build/bin = 容器内运行二进制）→ **部署配置同步**（compose.yml / Caddyfile / Dockerfile.runtime 与远端逐文件 md5 比对，漂移即自动 tar 上传并复核——远端 compose 资源契约不再依赖人工记忆补传）→ **迁移前置核验**（只读核验 `maintenance upgrade --dry-run`（新版 maintenance 镜像，设计 §11.3）：升级门禁未就绪（库落后/升级中断/需手工步骤）一律 blocked/3 立即中止并指引 `./deploy.sh upgrade`；maintenance 单独发布与 **`upgrade` 模式**除外——前者维护窗口先更镜像、后迁移，后者的唯一工作场景就是库落后，dry-run blocked 属预期，硬核验会让 upgrade 模式入口自死锁）→ `docker compose build` + `up -d`（maintenance 为一次性 CLI 只重建镜像不 up，`up -d` 会等其入口退出而挂起）→ 逐容器等待 healthy → 公网健康检查 → **发布后验证**（`verify-release.sh`，见下；含 gateway GOMEMLIMIT/mem_limit 内存限制断言）。任一环节失败立即退出并给出回滚提示——服务器侧 `docker compose build`/`up -d` 失败同样使发布立即中止（远端命令显式 pipefail，构建失败不会继续用旧镜像滚动更新）。**all 含 maintenance**：schema/seed 变更必须随发版落地——否则发布后 `--ensure-schema` 用旧清单"幂等成功"却漏建新表；ensure 后应核对 `StatementCount` 与本地清单期望一致。

**maintenance 单独发布**：只更新该 CLI 镜像，校验本地二进制、服务器产物与镜像内二进制 MD5 一致。镜像校验通过 `compose run --no-deps --entrypoint md5sum` 完成，不执行 maintenance 业务入口，也不启动 gateway/jobs；此次目标没有常驻进程，因此不执行迁移前置核验（维护窗口的既定顺序就是先更 CLI 镜像、后跑迁移，门禁未就绪属预期）、公网健康检查或 `verify-release.sh`。这允许 jobs 保持停止直到回填完成。恢复新版 gateway/jobs 的发布仍必须通过原有健康与 spool/drain 验证；镜像校验失败立即中止，不启动写者。

**有状态服务定义变化时先处理存量容器。** `postgres` 的 `stop_grace_period` 为 `120s`，覆盖慢盘上的关停检查点。旧容器首次切换仍使用原宽限。`deploy.sh` 中带 `--no-deps` 的独立预检不会重建依赖，但实际升级的 `compose run` 与常规 `up -d gateway jobs` 可能连带重建 PostgreSQL、Redis 等依赖。普通发布前先按[部署指南 §9](../../docs/deploy/部署指南.md#9-日常更新与升级)在维护窗口单独同步目标配置，备份、导出日志并停写，以 `docker stop -t 120 juhe-ai-postgres` 停旧库。确认干净退出后单独重建，核实健康、`StopTimeout=120` 及两条路径均不再重建数据库。异常时中止。其他有状态服务定义变化也须先按各自备份与停机要求单独处理。

**gateway 与 jobs 必须同批发布、同批回滚**：两者二进制源自同一 shared 包构建，发布一律走 `./deploy.sh all`（回滚同样整体回上一版 build/），禁止只发布或只回滚其中之一。账户余额锁语义版本（3d3ab1e32+）落地后尤其如此——「新 gateway + 旧 jobs」混跑期间，旧 jobs 的账户租约接管分支会抢占 gateway 手动刷新在途的账户租约，导致手动刷新 500。**有 schema 迁移的破坏性批次按停写窗口 `deploy.sh upgrade` 序列执行，回滚恢复发布前全量备份 + 旧镜像，不可仅回退 `build/`。**

**前端发布门禁（deploy.sh 第 [0/6] 步，仅在发布包含 gateway 时执行）**：`Dockerfile.runtime` 通过 `COPY build/frontend-dist` 打包前端。必须在构建镜像前确认前端产物与源文件一致。

- **判据**：读取线上正在服务的前端版本（gateway 容器内 `/app/frontend/dist/build-info.json` 的 `buildId`），与本地 `frontend/` 做差异比对——线上版本以来已提交的差异、已跟踪文件的未提交修改、未跟踪新文件三段并集。任一非空即判定"前端有改动"。读取失败或该 commit 在本地仓库不存在时直接中止发布（版本未知不得放行）。
- **有改动时自动补齐**：`pnpm build`（产物 `buildId` 必须等于当前 HEAD，且构建期间不得再有前端源文件改动写入，否则中止；`frontend/tsconfig.tsbuildinfo` 为 vue-tsc 增量构建缓存（gitignored 构建产物），不计入“源文件改动”判定——首次触发误报修复）→ 服务器旧目录备份为 `build/frontend-dist.bak-<时间戳>` → 上传 → 服务器产物 `buildId` 复核。新前端随本次 gateway 镜像重建生效，发布后额外校验容器内前端 `buildId` 与 HEAD 一致，防止"目录更新了但镜像没重烤"。
- **无改动时**：沿用服务器现有前端产物，不重建。`jobs` / `maintenance` 单独发布不触碰前端，不执行本门禁。
- 前置：`frontend/node_modules` 必须已安装（缺失即中止并提示 `pnpm install`）。回滚前端 = 恢复服务器 `frontend-dist.bak-*` 后重新 `docker compose build gateway && docker compose up -d gateway`。

手动流程（等价于脚本内部步骤，仅排障时用）：构建（见上节命令）→ 上传 `build/` 与配置三件（compose.yml / Caddyfile / Dockerfile.runtime，脚本发布时自动同步）→ `docker compose build gateway jobs maintenance` → `docker compose up -d`。**手动流程不含前端漏发门禁**，发布前必须自行确认 `frontend/` 相对线上前端版本无差异，或已重新 `pnpm build` 并上传 `build/frontend-dist`；也**不含迁移前置核验**——库未 upgrade 到当前 revision 时新版进程会被启动门禁拦下 fail-fast 循环。存量库上的 `--ensure-schema` / seed **必须在停写窗口内、拉起前执行**（`deploy.sh upgrade` 已按此顺序内置账本 upgrade；ensure 尾部还含 `usage_records` 分区 reloptions 幂等回填，其 ALTER 为 AccessExclusiveLock 元数据锁，同样只在停写窗内执行）；发布后勿在写者运行时补跑，漂移核验用只读 `upgrade --dry-run` 或 `/health` 的 `schemaRevision`。ensure 可能执行破坏性 DROP TABLE。先用新版 maintenance 的 `print-destructive-targets --dsn` 核对实际目标，停写并验证可恢复备份后再执行。回滚（无 schema 变更的普通批次）= 上传上一个版本的 build/ 并重新 build+up；**含破坏性迁移的批次不适用本手动流程：必须停写 + `JUHE_AI_DEPLOY_FULL_BACKUP=1` 全量备份 + `deploy.sh upgrade`（或等价手工 `--phase=all`），回滚 = 恢复发布前全量备份 + 旧镜像，不可仅回退 build/ 或镜像**。

**发布后验证（`verify-release.sh`，deploy.sh 第 [6/6] 步自动上传并在服务器运行；也可手动 `cd /opt/juhe-ai && bash verify-release.sh`）**。强制断言（无凭据）：gateway 容器 env 含 `GOMEMLIMIT` 且 `mem_limit` 非 0（BUG-0313，双限缺一会让流量高峰 RSS 无封顶膨胀拖死整机，只断言已配置、不锁定数值）。容器内端口拓扑：3000=业务链路（`/v1/*`），3306=health+metrics 专用（无 `/v1` 路由）；gateway 3306 / jobs 3305 已宿主回环发布供 Prometheus 抓取（见"拓扑"节与 `monitoring/README.md`）。发布后冒核（生产机宿主执行）：`curl -sf http://127.0.0.1:3306/__aisys__/metrics | head -n 5` 与 `curl -sf http://127.0.0.1:3305/health`。真实请求受上游实时可用性影响，不作为发布门禁。发布后通过 `audit_logs` 和 `usage_records` 的新增行核验字段。

**模型质量检测数据库约束（现行事实）**：业务库 `model_quality_schedules` 自 revision 53 起为四个可空无默认列 + 五个具名 CHECK（两档 `5..10080`、空闲不小于活跃、次数 `1..5`、计数 `>= 0`，随 `upgrade` 建出）；旧列 `interval_minutes` 保留 `1..10080` 兜底（本批不读不写，[D-060](../../docs/decisions/D-060-相邻发布升级窗口.md)）。`juhe_j3b.model_check_runs.trigger_kind` 取值域含 `schedule_now`（计划立即执行），由 `--apply-j3b-model-check-postgres` 维护（幂等可重入，与 `--ensure-schema` 相互独立）。

升级后验证（PG，`docker compose exec postgres psql -U juhe_ai juhe_ai`）：

```sql
-- 两档间隔与处罚列约束：五个具名 CHECK（两档 BETWEEN 5 AND 10080 等）
SELECT conname, pg_get_constraintdef(oid) FROM pg_constraint
 WHERE conrelid = 'juhe_business.model_quality_schedules'::regclass;
-- trigger_kind 约束应包含 schedule_now
SELECT pg_get_constraintdef(oid) FROM pg_constraint
 WHERE conrelid = 'juhe_j3b.model_check_runs'::regclass
   AND pg_get_constraintdef(oid) LIKE '%trigger_kind%';
```

写入面验证（revision 53 起的现行口径）：经管理面创建/编辑一条 `activeIntervalMinutes=5` 的定时检查计划，两档间隔下限均为 5 分钟（`idleIntervalMinutes` 不小于活跃间隔）、`penaltyFailureThreshold` 取 `1..5`；`intervalMinutes` 已从接口删除，携带即「请求体无效」。两档间隔列的 DB CHECK 自 revision 53 起为 `5..10080`，与管理面一致；`interval_minutes` 列自身的 `1..10080` 只是旧列兜底（本发布批次保留、不读不写，[D-060](../../docs/decisions/D-060-相邻发布升级窗口.md)），存量不足 5 分钟的计划已在账本升级时两档抬到 5（[D-052](../../docs/decisions/D-052-定时检查两档间隔与连续不达标处罚.md)），核验口径见上文 revision 53 条目。「`interval_minutes` 放宽到 1 分钟且回滚无需回滚约束」是 BUG-0309 当时的记录，只适用于那一次发布；revision 53 的回滚以其条目为准（升级成功后旧镜像被启动门禁拒绝）。

**存量账户默认资源补齐维护窗口**：对于只有默认分组、缺少默认路由策略及绑定或默认 API Key 的系统账户，由一次性显式命令 `--ensure-account-default-resources` 幂等补齐——对全部系统账户执行与建户链 `EnsureDefaultResources`（`gateway/internal/authsys/default_resources.go`）同款语义：缺默认分组/默认策略+绑定/默认 Key 补什么建什么，已齐账户零写入；纯加法 INSERT、不动存量行，重跑零写入即幂等自证（`maintenance/internal/accountdefaultresources` 同源镜像，改动即两处同改）。**在线可执行、无需停写**（不触碰存量行，新建默认 Key 无流量），但必须 `--backup-confirmed`（执行前完成可恢复备份确认）并显式提供 `--secret` 或 `JUHE_AI_SECRET`（默认 API Key 的 AES-GCM 密封密钥，**不回落开发默认密钥**——信封密钥与网关运行密钥不一致会导致「复制完整密钥」解密失败）；内置调度偏好行缺失时拒绝执行（先 `--ensure-schema --seed` 预置）。usage 错误 exit 2、运行失败 exit 1，stdout JSON 报告逐账户明细。注意：对"已有普通 Key 但无默认策略"的账户新建的是规范默认链（新默认分组→默认路由→默认 Key，空组待用户自行绑定 AI 账户）；若此前把存量普通 Key 手工升级过 `is_default=1`，须先回滚升级再跑本命令，否则每户出现两条默认 Key。建户链默认 Key 的 `scheduling_preference_id` 为 `schpref-builtin-chat-cost-first`。

```sh
cd /opt/juhe-ai
# 在线执行（无需停写；--backup-confirmed 的前提是已完成当日可恢复备份确认）
docker compose run --rm maintenance --ensure-account-default-resources --backup-confirmed --secret "$JUHE_AI_SECRET" --dsn "$JUHE_AI_POSTGRES_URL"
# 幂等自证：同命令重跑应得全零报告
```

**用户菜单显隐幂等重建**：「功能管理」（用户菜单显隐偏好，[用户菜单功能管理设计](../../docs/functions/用户菜单功能管理设计.md)）上线时，对**不存在** `menuVisibility` 偏好行的存量系统账户按名下使用记录点亮对应功能菜单（证据谓词：账户能力域归属、`media_jobs`/演练场作业产物归属、授权关系、自有分组/策略路由/调度偏好/安全策略等；无任何使用记录的账户跳过不写，保持前端内置默认渲染；已有偏好行——含已定制与「恢复默认」行——一律不动），由一次性显式子命令 `seed-menu-visibility` 幂等播种（`maintenance/internal/menuseed`，其默认隐藏清单是前端 `menuCatalog.ts` 的同序镜像，菜单键增删两处同改）。**在线可执行、无需停写**（纯加法 INSERT + `ON CONFLICT DO NOTHING`，不触碰存量行；与用户首次保存并发时用户端按既有 409 刷新语义继续），但必须 `--backup-confirmed`；不需要 `--secret`（值不加密）。先 `--dry-run --manifest-out` 产出可审阅 manifest（dry-run 唯一写入），再正式执行；usage 错误 exit 2、运行失败 exit 1，stdout JSON 报告逐账户 hidden 明细与逐开关点亮计数，重跑零写入即幂等自证。默认分组和默认路由不算使用记录，按 `is_default=0` 判断。命令可用于新建账户或恢复备份后的幂等重建。

```sh
cd /opt/juhe-ai
# 只读盘点：审阅计划（哪个账户点亮哪些菜单）
docker compose run --rm maintenance seed-menu-visibility --dry-run --manifest-out /tmp/menu-visibility-plan.json --dsn "$JUHE_AI_POSTGRES_URL"
# 在线播种（无需停写；--backup-confirmed 的前提是已完成当日可恢复备份确认）
docker compose run --rm maintenance seed-menu-visibility --backup-confirmed --dsn "$JUHE_AI_POSTGRES_URL"
# 幂等自证：同命令重跑应得 written=0
```

## .env 契约（模板见同目录 `.env.example`；当前实例全集见服务器 /opt/juhe-ai/.env）

### Compose 与 deploy 脚本级必含变量（BUG-0225 实例事实变量化）

- 服务器 `/opt/juhe-ai/.env` 须包含 `POSTGRES_PASSWORD`、`REDIS_PASSWORD`。三服务的 `extra_hosts` 仅保留 `host.docker.internal: host-gateway`。核对 `proxy_profiles.host` 无旧隧道域名引用后，从 `.env` 移除 `JUHE_AI_PROXY_IP_A` 和 `JUHE_AI_PROXY_IP_B`。
- 本地发布机 `docker/single-server/.env`（gitignore，不入库）：须含 `JUHE_AI_DEPLOY_SERVER=<user>@<服务器IP>`——`deploy.sh` 的 ssh 目标，环境变量同名导出优先，`.env` 次之，均缺时脚本 fail-fast 并提示取值位置。发布版本 `JUHE_AI_RELEASE_VERSION` 不进 `.env`：由发布者在命令行显式给参（D-053），脚本校验 semver、按需打本地 tag 并注入构建身份与镜像 tag。

### 容器内存治理

- `GOMEMLIMIT=3072MiB` 由 compose gateway 的 `environment` 固定，不通过 `.env` 设置。Go 堆接近软限制时 GC 会更积极。调高前按 `gateway RSS ≈ GOMEMLIMIT + 200MiB` 估算，加上 PostgreSQL（shared_buffers 2GB、wal_buffers 64MB）、系统和其他容器后至少保留 1.5GiB 页缓存，4G swap 仅用于兜底。
- `mem_limit`（cgroup 硬限，最后防线）：gateway `4g`、jobs `1g`——超限 OOM kill 只波及容器自身（restart: unless-stopped 自动拉起），不再拖死整机。PG **有意不设限**：PG 被 OOM 强杀的恢复代价远大于保护收益，其 RSS 由 shared_buffers/work_mem 自控。Redis 设 `--maxmemory 1gb` + `--maxmemory-policy noeviction`：承载全部缓存与运行态域，逐出会破坏熔断/并发等运行态正确性，所以到顶表现为写入失败而不是逐出。
- 主机层配套：4G swapfile（`/swapfile`，fstab 持久，`vm.swappiness=10` 仅作耗尽兜底）+ `vm.min_free_kbytes=262144`、`vm.watermark_scale_factor=125`（提前启动回收防 D 状态活锁）。五项主机层治理（swap / sysctl / journald 上限 / Docker 容器日志轮转 / 系统时钟同步检查）已固化为幂等脚本 **`host-init.sh`**（已纳入版本控制，见上「目录」节；swap 激活与 fstab 持久化、sysctl 配置文件与运行值分别核对，漂移自动重写并重新应用）——`deploy.sh` 每次发布自动自检（单项失败仅告警不阻塞发布），新机初始化按 `docs/deploy/host/README.md` 执行。

- `NODE_ENV=production`：触发全部生产校验（SECRET 强度、CORS 白名单必填、禁 dev 自动登录）。compose 对 gateway/jobs/maintenance 三服务固定同值；maintenance 消费 secret 的一次性命令（`--migrate-account-capability-domain`、`--verify-account-capability-domain`、`--seed`）在 production 缺 `--secret`/`JUHE_AI_SECRET` 时 stderr 报错并 exit 2，**不再回落开发默认密钥**（`juhe-ai-dev-secret-change-me` 是仓库内公开值，生产回退会让凭据信封失去保护）。
- `JUHE_AI_ALLOW_PRIVATE_UPSTREAM_BASE_URLS`（生产基线）：**生产固定 `false`**。为 `true` 时账户 `base_url` 可指向本机/内网/链路本地/CGNAT/保留地址，网关会把请求发进服务器内网（SSRF）；本栈无本地 sidecar，故生产关闭。该开关为 `false` 时，解析语义为混合放行：域名解析结果至少有一个非 blocked 地址即通过，只有全部命中 blocked ranges 才拒绝；直连与 socks5 本地解析只拨号校验通过的地址，socks5h 由代理解析（本地预检为 best-effort；混合放行只约束本地预检，代理侧仍可能选择 blocked 地址）。该开关同时约束 /v1 派发、账户手动测试、jobs 健康探针、模型检测、余额查询（手动/周期/自动探测）、模型目录刷新与 xAI Grok 用量查询——修改后必须同时重建 **gateway 与 jobs**。确需私网上游时只加 `JUHE_AI_UPSTREAM_BASE_URL_PRIVATE_ALLOWLIST` 精确 origin，不要整类放开（配置与保存侧按精确 origin 匹配；运行时拨号守卫按 host 级命中放行任意端口，scheme 由保存侧/上游 static 校验覆盖，裁决）。
- `JUHE_AI_SECRET`：≥32 位强随机；账号凭据/内建 API Key 加密封套，**有加密数据后不可更换**，务必留档。所有共享 Redis 会话亲和绑定的 Gateway 实例必须使用相同 secret：会话绑定携带上游 Key 的 HMAC 指纹（账户内 Key 会话黏性，见 `docs/functions/账户内APIKey会话亲和设计.md`），组级会话绑定键同样由该 secret 派生（独立 HMAC purpose `group-affinity:v1`，见 `docs/functions/策略路由分组会话亲和设计.md`），不同 secret 实例混跑不是受支持的稳定形态；secret 协调轮换时先统一切换全部实例再恢复流量，旧指纹自然失配并在下一次协议成功后重绑。
- `JUHE_AI_IMAGE_TAG`（compose 变量，由 `deploy.sh` 实际注入）：三服务镜像 tag 前缀（`juhe-ai-single-server:${JUHE_AI_IMAGE_TAG:-latest}-gateway|jobs|maintenance`）；不配置回落 `latest`。`deploy.sh` 以本次 `BUILD_VERSION`（发布 tag 或 `dev-<sha>[-dirty]`）注入之后每一次远端 compose 调用（dry-run/build/stop/run/up），构建、校验、运行使用同一镜像 tag，镜像与 git 版本一一对应；不写入服务器 `.env`。发布全部验证通过后脚本把 `latest-<role>` 别名指到同一镜像，因此 `.env`/运维手册里未显式带 tag 的手工 `docker compose` 仍使用最近一次成功发布；`latest` 是可变别名，版本 tag 才是回滚锚点。脚本不自动清理旧版本 tag 镜像：按磁盘预算保留最近回滚锚点，清理前确认该 tag 不再用于回滚（`docker image prune` 不会删除仍带 tag 的镜像）。手工回滚时显式带入目标版本：`JUHE_AI_IMAGE_TAG=<tag> docker compose ...`。历史镜像名 `juhe-ai-single-server:<role>` 已退役，首次升级到该版后旧 tag 镜像可清理。
- `JUHE_AI_POSTGRES_URL`：唯一主库连接串，gateway/jobs/maintenance 及全部子系统共用，必填（缺失启动 fail-fast）。审计、操作日志、J3b、J2、J3a、J1 store 等不再有独立 URL；密码只需在 `POSTGRES_PASSWORD` 维护一份（进程启动映射为 `PGPASSWORD`），URL 写 `postgres://juhe_ai@postgres:5432/juhe_ai`。
- `JUHE_AI_ACCOUNT_HEALTH_INPUT_POSTGRES_URL`：**必须显式，不回退主库**，用于保留独立库隔离能力；生产通常与主库同值。
- `JUHE_AI_LOG_DIR`（compose 已显式配 `/app/backend/logs`，对应宿主 `data/app/logs`；显式配置行为不变）：运行日志**文件写侧**目录，**须指向运行日志专用目录（compose 默认即专用）：目录内任何 .log 都在 Retention 清理范围内**。**默认开启整改起，gateway 未配置时同样派生 `<DATA_DIR>/logs`（写侧 NewFileSink 代建目录），文件日志默认可用**；`disabled` 字面量（大小写不敏感）= 显式关闭文件日志写侧（启动事件 `runtime_log_file_sink_disabled`）。起运行日志不再入库 PG、不再提供管理页与 grep：F1 索引器/清理器下架，写侧在进程启动与每次轮转后按 `JUHE_AI_LOG_RETENTION_DAYS`（默认 30 天，1..30）删除目录内全部过期 .log（按 mtime、跨实例——历次发版实例段的 rotated 与遗留 current 文件一并纳管；**本实例 current 文件除外**），`JUHE_AI_LOG_MAX_FILES`（默认 500）仅约束本实例 rotated 保留个数；集中检索由 ELK/Loki 等外部抓取承担。gateway 文件日志为 BUG-0195 修复：slog 同时写 stdout 与 `juhe-ai.<instanceID>.log`（`JUHE_AI_LOG_INSTANCE_ID` 显式优先，未配置取 hostname；多实例各写各文件），按大小轮转 `<base>.<YYYYMMDDTHHMMSSZ>.<uuid>.log`，`slog.Default()` 一并接管——HTTP 访问日志自此为 JSON 且进文件。文件路为单 worker 有界异步队列：请求路径只做定长 copy + 非阻塞入队，队列满丢弃日志（非业务数据），慢盘/NFS 卡死不会阻塞请求；正常停机最多排空 2s。
- `JUHE_AI_LOG_MAX_FILE_MB`（gateway 写侧轮转阈值，随 BUG-0195 恢复——Node 既有 env，同名同默认同范围）：默认 `100`，合法 `1..1024`，越界启动失败；另有 `JUHE_AI_LOG_MAX_FILES`（默认 `500`）/ `JUHE_AI_LOG_RETENTION_DAYS`（默认 `30`，1..30）为保留参数：Retention 由 gateway `processlog.FileSink` 写侧在启动与每次轮转后按 mtime 清理目录内全部过期 .log（跨实例、本实例 current 除外）；MaxFiles 仍仅约束本实例 rotated 保留个数。
- `JUHE_AI_LOG_INSTANCE_ID`（可选）：gateway 运行日志文件名实例段，默认 hostname；多 gateway 共享 `JUHE_AI_LOG_DIR` 时必须保证每个实例值唯一（或依赖容器 hostname 唯一），写入 `juhe-ai.<清洗后实例ID>.log`。实例段只保留 `[A-Za-z0-9._-]`，长度上限 64；该值也用于 gateway 指标 `juhe_ai_build_info.instance_id`（显式 env 优先，未配置取 hostname）。
- `JUHE_AI_JOBS_HEALTH_LISTEN_ADDRESS`（仅 jobs 使用）：jobs 健康监听地址，compose 显式配 `0.0.0.0:3305`（代码默认 `127.0.0.1:3305`，容器形态必须显式覆盖为 0.0.0.0 才能经 ports 的宿主回环映射 `"127.0.0.1:3305:3305"` 对宿主可达）——现供 infra 机 Prometheus 经 SSH 隧道抓取（见 `monitoring/README.md`）；值非法（主机名/坏端口）会启动失败。不要在 gateway 或共享 `.env` 中设置该变量。
- `JUHE_AI_GATEWAY_HEALTH_LISTEN_ADDRESS`（compose 显式配置）：gateway 健康监听地址，compose 配 `0.0.0.0:3306`（代码默认 `127.0.0.1:3306`；compose healthcheck 仍走容器内 `127.0.0.1:3306/health` 不受影响）。绑全接口只为让 ports 的宿主回环映射 `"127.0.0.1:3306:3306"` 可达，承载 `GET /__aisys__/metrics` 供 infra 机 Prometheus 抓取；端口仅发布到宿主回环，**部署层必须拒绝公网入口、只允许受限 Prometheus 抓取**（接入细节见 `monitoring/README.md`）。
- `JUHE_AI_GATEWAY_HEALTH_ALLOW_NON_LOOPBACK`（compose 显式配置 `"true"`）：健康监听 fail-closed 校验的放行开关。代码默认只允许 localhost/回环地址，`0.0.0.0:3306` 会启动失败（发布实测重启循环）；设 `true` 放行私网（RFC1918）与未指定地址（`0.0.0.0`），**公网地址任何情况下仍拒绝**（见 gateway `main.go` `validateHealthListenHost`）。jobs 侧无该校验、无对应变量。
- `JUHE_AI_GATEWAY_REQUEST_REAL_ATTEMPT_LIMIT`（可选）：整个 `/v1` 请求允许发出的真实上游 attempt 上限，默认 `64`，合法 `1..50000` 整数，非法或越界启动失败。计数由请求级 attempt tracker 跨账户、跨分组、跨引擎轮次共享，只在真实发送前递增；未出站的去重/锁行/RPM/Key 模型/容量拒绝不消耗额度。达到上限返回 `503`、payload `code=gateway_request_attempt_limit_exhausted`，不写任何 Key/账户/共享运行态，也不再切后备分组；响应层重派后再次进入引擎时入口即按上限截断，候选入口、容量等待入口、同账户重试预约前与整池抑制复查前同样先截断，不会经过并发/亲和等待或抑制复查再切组。作用域为 `/v1` 引擎发送点，`/v1/realtime` WS 拨号与媒体任务轮询代理不共享该预算。未配置即 `64`（行为默认生效，不是功能开关）；生产无需显式配置，只有需要在超大账户池下调整安全边界时才修改。契约见 `docs/functions/AI账户多key退役与批量多账户创建设计.md`（64 次请求级 attempt 预算与 Key 池无关，随多 key 退役保留）。
- 移除未登记的 `JUHE_AI_CHAT_MAX_CONVERSATIONS_PER_USER`、`JUHE_AI_CHAT_UPSTREAM_SSE_MAX_EVENTS`、`JUHE_AI_CHAT_WEB_SEARCH_TIMEOUT_MS`，否则启动时会报告未知变量。
- 从 `.env` 删除 `JUHE_AI_CODEX_CONTEXT_ROOT`，以免 `check-config` 报未知变量并以 2 退出。遗留 `codex-context/` 目录不会自动删除，清理前先备份并取得授权。
- `JUHE_AI_REDIS_URL`：唯一 Redis 连接串，必填。单节点写 `redis://redis:6379`（只允许 DB0）；Cluster 写 `redis://<node1>:6379?addr=<node2>:6379&addr=<node3>:6379`。
- `JUHE_AI_REDIS_MODE`：`single`（缺省）或 `cluster`。Cluster 由 `NewClusterClient` 发现拓扑并故障转移；single 与 cluster 都强制 DB0。
- 键空间固定 `juhe-ai:{<namespace>:<域>}:...`：cache/state/J3b/限流/会话/OAuth 等域由 hash tag 隔离，同一域内多键 Lua 与批量读同 slot，域间分布到不同 slot（`oauth` 为历史域名，现行承载账户 / API Key 跨进程运行态版本，不代表 OAuth 账户能力）。`circuit` / `keymodel` / `hotquality` 三个热点域含全局索引与多键原子脚本，只能单 slot，容量靠垂直扩容。
- `JUHE_AI_REDIS_NAMESPACE=prod`：键空间根，必填非空。
- `JUHE_AI_ACCOUNT_BALANCE_JOBS_HTTP_SECRET`（J2 账户余额手动拉取的 jobs↔gateway 共享 HTTP 认证密钥）：两进程必须同值；**≥32 字符**强校验。回退链为 `JUHE_AI_ACCOUNT_BALANCE_CREDENTIAL_SECRET` → `JUHE_AI_SECRET`——`JUHE_AI_SECRET` 满足 ≥32 字符时可省略本变量，不足时（或需与凭据密钥分权时）必须显式配置，否则 jobs 启动失败（`load J2 account-balance config`）。
- `JUHE_AI_PROXY_LATENCY_MANAGEMENT_LISTEN_ADDRESS`（jobs 侧，J3a 代理延迟管理面）：`POST /__aisys__/api/proxies/{id}/test` 手动探测入口的监听地址，默认 `127.0.0.1:0`（随机回环端口，每次启动变化；`/health` payload 报告实际监听地址）。需稳定入口或跨容器访问时显式配置 `host:port`（端口 0 = 随机）；非法 host/端口启动失败。
- `JUHE_AI_AUDIT_LOG_BLOB_DIRECTORY` 未配置时按 `JUHE_AI_DATA_DIR` 派生 `audit-blob`。J1 唯一输入为 PG 直读，显式配置 `JUHE_AI_ACCOUNT_HEALTH_INPUT_POSTGRES_URL`。
- `JUHE_AI_AUDIT_LOG_ENABLED`：部署级审计开关，默认 `true`；显式 `false` 停写全部审计（成功 / 失败 / attempts / payload / 热搜索），审计读接口不挂载（404）并在管理端隐藏审计菜单，retention 仍按保留期清理存量；非法值启动失败。单机生产通常保持默认 `true`；集群无共享 `data/` 时必须设为 `false`（原因见 `docker/cluster/README.md` §1.1）。
- AI 健康监控只读 `account_health_hourly` 条带。`juhe_jobs.account_health_outcomes` 仅供 jobs 写入、诊断及 35 天保留清理。
- 成功正文采样率固定为全量（1）：原 `JUHE_AI_AUDIT_LOG_SUCCESS_SAMPLE_RATE` 已删除，成功的率/耗时统计必须覆盖每一次成功请求；`JUHE_AI_AUDIT_LOG_SUCCESS_HOT_RETENTION_HOURS`（默认 1）与 `SUCCESS_RETENTION_DAYS`（默认 3）仍可配置。
- `--apply-j3a-proxy-latency-postgres` / `--apply-j3b-model-check-postgres` / `--apply-account-balance-postgres` / `--postgres-schema-snapshot` 全部改读 `--dsn`；`JUHE_AI_MAINTENANCE_*_POSTGRES_URL` 与 `JUHE_AI_SCHEMA_SNAPSHOT_POSTGRES_URL` 已删除。
- `JUHE_AI_OWNER_LEASE_ACQUIRE_WAIT`（compose 为 gateway 显式配 `45s`，BUG-0228）：F3 audit 与 F4 operation-log 两个启动获取点共用的 owner 租约有界等待——被前任进程持有时按 1s 间隔重试到 deadline，超时仍维持 fail-fast 原文案退出（不静默排队活 owner 并存场景）。作用：发布 recreate 窗口旧容器被 SIGKILL 截断 `defer` 租约释放时，新 gateway 在启动期等待 DB 租约 TTL（默认 30s）过期后接管。默认空/0 = 既有 fail-fast 契约不变；生产取 `45s`（> 30s TTL）。gateway healthcheck `start_period` 相应配 `75s`（等待发生在 health server 监听之前：45s 等待 + 启动余量）。jobs 无启动 fail-fast 租约，不配置该变量。F3 与 F4 获取冲突分支均有同 owner 快速路径：未过期租约的 owner_id（进程身份，默认主机名）与获取方相同时直接接管并自增 fence_token，不消耗等待预算——同 owner 的再获取只可能来自本实例自己的重启/失租恢复，旧世代写入由 fence 挡在外面；跨 owner 仍必须等过期（BUG-0228 契约不变）。失租后的 keeper 不再发放旧 owner/fence 快照，采集路径不能把已丢失的行续活。租约拓扑：写租约为每实例键 `f3-audit-log-persistence:<instanceID>` / `f4-operation-log-persistence:<instanceID>`（实例 ID 缺省取主机名，单实例部署同样使用实例键），默认键行仅承担 retention 单活。写租约 keeper 失租（续租连续失败超 2×TTL 放宽窗口或 0 行命中）进入 terminal 后，由监督组件按 5s 周期自动 `Revive` 复活（同实例键重新获取、fence 递增），producer 写门禁随之恢复、无需进程重启。
- `JUHE_AI_GATEWAY_VOLCENGINE_SPEECH_BASE_URL`（**测试 seam，生产不配置**；M6 火山语音批引入）：火山豆包 TTS 出站服务根覆盖（缺省恒官方 `https://openspeech.bytedance.com`，与账户 ark base_url 无关的 URL 构造特例）。仅验收 E2E 把 gateway 子进程出站指回本机 mock 上游时注入；**不是功能开关**（语音能力恒生效），生产/compose/直跑均不配置，误配置会把语音流量指向错误上游。
- `JUHE_AI_ALLOWED_ORIGINS`：生产必填、逗号分隔、拒绝 `*`；当前为 `https://aijh.huanmin.top` 加 `http://<生产服务器公网 IP>`（实例值见服务器 `/opt/juhe-ai/.env` 与 `.local` 资产）。
- `JUHE_AI_COOKIE_SECURE=true`（HTTPS 已启用）；`JUHE_AI_TRUST_PROXY=true`（经 Caddy）。
- `JUHE_AI_REDIS_NAMESPACE=prod`：redis 驱动下必填非空。
- 管理后台账号沿用老生产 `system_accounts`（154 个），无默认密码残留；seed 的 `sys_admin`（admin/admin）仅在全新部署或重置 schema 后出现，且 `must_change_password=1` 首登强制改密（BUG-0224），现有实例行不被 seed 重跑改写。

### 部署时需同步从 .env 移除的行（系统指标统计/表监控下线）

随「系统指标统计」与「表监控」两子系统整体下线，发布新版前需从服务器 `/opt/juhe-ai/.env` 删除以下行（只列变量名，值属实例事实不入任何文档；`.env` 属密钥文件，手工编辑前先备份，禁止把内容粘贴进仓库或文档）：

- `JUHE_AI_GO_RUNTIME_METRICS_STORE`（及同家族若存在：`JUHE_AI_GO_RUNTIME_METRICS_POSTGRES_URL` / `JUHE_AI_GO_RUNTIME_METRICS_INTERVAL` / `JUHE_AI_GO_RUNTIME_METRICS_RETENTION_DAYS` / `JUHE_AI_GO_RUNTIME_METRICS_SERVICE` / `JUHE_AI_GO_RUNTIME_METRICS_DATABASE_PATH`）
- `JUHE_AI_TABLE_MONITOR_POSTGRES_URL`（及同家族若存在：`JUHE_AI_TABLE_MONITOR_INTERVAL` / `JUHE_AI_TABLE_MONITOR_RETENTION_DAYS` / `JUHE_AI_TABLE_MONITOR_MAX_TABLES` / `JUHE_AI_TABLE_MONITOR_RUN_TIMEOUT` / `JUHE_AI_TABLE_MONITOR_OWNER_LEASE` / `JUHE_AI_TABLE_MONITOR_MAX_CONCURRENT_SOURCES` / `JUHE_AI_TABLE_MONITOR_RETENTION_BATCH_SIZE` / `JUHE_AI_TABLE_MONITOR_RETENTION_MAX_BATCHES` / `JUHE_AI_TABLE_MONITOR_INSTANCE_ID` / `JUHE_AI_TABLE_MONITOR_STORE`）
- `JUHE_AI_JOBS_HEALTH_LISTEN_ADDRESS`（gateway 跨容器抓取用途已删除；jobs 侧监听地址由 compose 显式固定为 `0.0.0.0:3305`，该变量在 `.env` 中整行移除）

### 需从 .env 移除的无效配置

以下变量已从代码删除、不会再生效；升级到本版前从 `/opt/juhe-ai/.env` 整行删除：

- Redis：`JUHE_AI_REDIS_CACHE_URL`、`JUHE_AI_REDIS_STATE_URL`、`JUHE_AI_J3B_CIRCUIT_REDIS_URL`、`JUHE_AI_J3B_CIRCUIT_REDIS_NAMESPACE`。
- PG 专属/回退 URL：`JUHE_AI_BUSINESS_POSTGRES_URL`、`JUHE_AI_AUDIT_LOG_POSTGRES_URL`、`JUHE_AI_OPERATION_LOG_POSTGRES_URL`、`JUHE_AI_J3B_POSTGRES_URL`、`JUHE_AI_J3B_BUSINESS_POSTGRES_URL`、`JUHE_AI_ACCOUNT_HEALTH_POSTGRES_URL`、`JUHE_AI_ACCOUNT_BALANCE_POSTGRES_URL`、`JUHE_AI_ACCOUNT_BALANCE_INPUT_POSTGRES_URL`、`JUHE_AI_PROXY_LATENCY_POSTGRES_URL`、`JUHE_AI_PROXY_LATENCY_INPUT_POSTGRES_URL`、`JUHE_AI_PROXY_LATENCY_RESULT_POSTGRES_URL`、`JUHE_AI_PROXY_LATENCY_MANAGEMENT_POSTGRES_URL`、`JUHE_AI_ACCOUNT_HEALTH_JOBS_OUTCOME_POSTGRES_URL`、`JUHE_AI_MAINTENANCE_J3A_POSTGRES_URL`、`JUHE_AI_MAINTENANCE_J3B_POSTGRES_URL`、`JUHE_AI_MAINTENANCE_ACCOUNT_BALANCE_POSTGRES_URL`、`JUHE_AI_SCHEMA_SNAPSHOT_POSTGRES_URL`。
- 无效读取/重复默认值：`JUHE_AI_BUSINESS_OWNER`、`JUHE_AI_PROCESS_ROLE`、`JUHE_AI_NODE_ENV`、`JUHE_AI_J3B_OWNER`、`JUHE_AI_MODEL_CHECK_ENABLED`、`JUHE_AI_ACCOUNT_BALANCE_STORE`、`JUHE_AI_PROXY_LATENCY_STORE`、`JUHE_AI_ACCOUNT_HEALTH_INPUT_SOURCE`、`JUHE_AI_COOKIE_SAME_SITE`、`JUHE_AI_AUDIT_LOG_SUCCESS_SAMPLE_RATE`、`JUHE_AI_GATEWAY_TIMING_DETAIL_SAMPLE_PERMILLE`、`JUHE_AI_USAGE_SPOOL_*`（T188 起整族退役）。
- J1 签名文件输入通道（A02 退役）：`JUHE_AI_ACCOUNT_HEALTH_INPUT_DIRECTORY`、`JUHE_AI_ACCOUNT_HEALTH_INPUT_SIGNING_KEY`、`JUHE_AI_ACCOUNT_HEALTH_INPUT_SIGNING_KEY_ID`；J1 唯一输入为 `JUHE_AI_ACCOUNT_HEALTH_INPUT_POSTGRES_URL` 的 PG 直读。
- 连接串内的 `?application_name=...`：删除查询参数，改由进程 `PGAPPNAME` 设置（`POSTGRES_PASSWORD`/`REDIS_PASSWORD` 已自动注入，URL 内密码也可删除）。

### 存储配置限制

运行环境统一使用 PostgreSQL 与 Redis，见[存储设计](../../docs/functions/PostgreSQL与Redis高性能模式设计.md)和 [D-130](../../docs/decisions/D-130-统一存储形态.md)。以下变量不再读取，须从 `.env` 和进程环境移除，以免误判配置。

- 运行模式四开关：`JUHE_AI_RUNTIME_MODE`、`JUHE_AI_DATABASE_DRIVER`、`JUHE_AI_CACHE_DRIVER`、`JUHE_AI_RUNTIME_STATE_DRIVER`。
- SQLite 路径族：`JUHE_AI_DATABASE_PATH`、`JUHE_AI_BUSINESS_DATABASE_PATH`、`JUHE_AI_CHAT_DATABASE_PATH`、`JUHE_AI_DATASET_DATABASE_PATH`、`JUHE_AI_RUNTIME_LOG_DATABASE_PATH`、`JUHE_AI_USAGE_CATALOG_DATABASE_PATH`、`JUHE_AI_STATS_DATABASE_PATH`、`JUHE_AI_ACCOUNT_BALANCE_DATABASE_PATH`、`JUHE_AI_AUDIT_LOG_DATABASE_PATH`、`JUHE_AI_OPERATION_LOG_DATABASE_PATH`、`JUHE_AI_ACCOUNT_HEALTH_DATABASE_PATH`、`JUHE_AI_ACCOUNT_HEALTH_JOBS_OUTCOME_SQLITE_PATH`、`JUHE_AI_MAINTENANCE_J3B_SQLITE_PATH`。
- 分片族：`JUHE_AI_USAGE_SHARD_ROOT`、`JUHE_AI_USAGE_SHARD_COUNT`、`JUHE_AI_CODEX_CONTEXT_STATE_SHARD_ROOT`、`JUHE_AI_CODEX_CONTEXT_STATE_SHARD_COUNT`。
- store 选择族：`JUHE_AI_AUDIT_LOG_STORE`、`JUHE_AI_OPERATION_LOG_STORE`、`JUHE_AI_RUNTIME_LOG_STORE`、`JUHE_AI_J3B_STORE`、`JUHE_AI_ACCOUNT_HEALTH_STORE`、`JUHE_AI_ACCOUNT_BALANCE_STORE`、`JUHE_AI_ACCOUNT_HEALTH_INPUT_SOURCE`（输入源恒 PG 直读）。

同步退役的命令形态：maintenance 全部存储型命令收敛为 `--dsn` 单形态（`--driver` / `--paths` 旗标已删）；gateway `--migrate-audit-log-legacy-sqlite` / `--migrate-operation-log-legacy-sqlite`、jobs `--migrate-runtime-log-legacy-sqlite`、maintenance `--apply-j3b-model-check-sqlite` 等一次性 sqlite 命令已物理删除。`JUHE_AI_DATA_DIR` 及其派生（logs、audit-blob）保留，仍是普通文件目录契约（chat-assets 已随 AI 问答退役删除，不再产生内容；`codex-context` 派生目录已随 Chat bridge 退役删除，磁盘历史目录不自动清理，备份后人工删除）。演练场产物存放于业务库 `juhe_business.playground_artifacts`（bytea，24h 惰性清理），不再写 `<DATA_DIR>/playground-artifacts`；旧目录不自动删除，可按需人工清理。

## 系统设置键（DB `system_settings`，非 env；M2 媒体批次新增）

- `audioFirstResponseTimeoutSeconds`：默认 `120`（单位秒），音频车道（`/v1/audio/*` 同步 TTS/STT）单次 attempt 首响应超时；`videoCreateTimeoutSeconds`：默认 `60`（单位秒），`POST /v1/video/generations` 创建请求超时。两键合法区间均为 `10..3600` 整数，归属管理面系统设置 `gateway-core` section（与其他 `*TimeoutSeconds` 车道键同组）。
- **存量库自动补齐**：键行由 maintenance `--seed` 播种（`pgSeedSystemSettings`）；存量库在例行发布 `--ensure-schema --seed` 前缺行时，gateway（`compatibleSystemSettingDefaults` 兜底）与 jobs（`jobssettings.DefaultSystemSettings`）按同默认值（120/60）运行，行为一致、无需手工补行；重新播种后键行自动落库。非环境变量，compose 与直跑形态同源。

## 运行观测

运行时观测使用 [Prometheus 指标](monitoring/README.md)。J3a 代理延迟检测状态以 jobs `/health` 的 `proxyLatencyEnabled/Ready/OwnerHeld` 为准，可从宿主回环 `127.0.0.1:3305` 查询。
