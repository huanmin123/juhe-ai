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

一次性回填命令（成功成本历史回填）：`juhe-ai-maintenance --apply-success-cost-backfill [--dry-run] --dsn "$JUHE_AI_POSTGRES_URL"`—— 六表 success_cost_usd 历史回填的唯一执行者，先 `--ensure-schema` 建好 `juhe_stats.backfill_progress` 标记表再执行（表缺失时显式报错不建表；ensure 后目标 marker 缺失或非 done 时在结果摘要提示待回填表，不自动迁移）；幂等可重入（done 表零触碰、重复执行零批秒完），中断从持久化主键游标续跑；stdout 单行 JSON 报告六表批数/命中行数。仅限维护窗口（`docker compose stop jobs` 后）执行，完整窗口序列见下"更新发布"节。

一次性迁移命令（AI 账户能力域拆分 M1，存量库赋域 + 声明裁剪）：`juhe-ai-maintenance --migrate-account-capability-domain --account-capability-domain-stage=m1 --node-stopped --go-stopped --backup-confirmed --dsn "$JUHE_AI_POSTGRES_URL"` —— `accounts.capability_domain` 赋域的唯一执行者；赋域同时把每行声明（`credentials_encrypted` 内 `supported_endpoint_modes`）裁剪至落域 lane 集（`declared ∩ 落域 lane 集`，仅混合声明行回写凭据密文，同批次事务执行），stdout 报告逐行列明被裁值及其建议归属域，操作者据报告为被裁能力同凭据另建归属域账户承接（未承接前该能力无候选账户）；加列本身随例行 `--ensure-schema` 幂等生效（只加列不赋域），赋域必须在停写窗口（`docker compose stop gateway jobs` + 已验证可恢复备份）执行，三确认门禁缺一拒绝；失败清单非空零写入 exit 3，不得上线。只读核验 `juhe-ai-maintenance --verify-account-capability-domain --account-capability-domain-stage=m1 --account-capability-domain-check=preflight|postflight ...`。顺序契约：先迁移并核验通过，后启动依赖该列的新版 gateway/jobs。完整窗口序列见下"更新发布"节。

一次性迁移命令（超级分组 M1，`merge` 策略→超级分组）：`juhe-ai-maintenance --migrate-merge-super-groups --migration-batch-id <id> --dry-run --manifest-out <path> --dsn "$JUHE_AI_POSTGRES_URL"`—— 存量 `route_strategies.mode='merge'` 的唯一迁移执行者；dry-run 只扫描并写出可复核 manifest（允许 blocked 非零，exit 0）；正式执行去掉 `--dry-run` 并带 `--node-stopped --go-stopped --backup-confirmed`（三确认缺一 exit 2），在单个业务库事务内把每条策略改写为绑定新生成超级分组的 `normal` 策略并替换绑定，任一校验失败整笔回滚；apply 后 `blocked>0` exit 1，不得带 blocked 上线。迁移器与事务语义为单一实现。manifest 记录源策略/绑定、目标超级分组与成员、`target_route_mode=normal` 和阻断原因。此命令用于旧版策略到超级分组的专项迁移，执行前核对适用版本。现行合并路由见[合并路由设计](../../docs/functions/合并路由设计.md)。

一次性迁移命令（调度偏好独立实体 P2，存量库绑定回填）：`juhe-ai-maintenance --migrate-scheduling-preferences --node-stopped --go-stopped --backup-confirmed --dsn "$JUHE_AI_POSTGRES_URL"`—— 普通键调度绑定回填与等值偏好生成的唯一执行者，须在停写窗口（`docker compose stop gateway jobs` + 已验证可恢复备份）执行，三确认门禁缺一拒绝（exit 2）；行为：`speed_first` 且带有效配置的策略生成等值偏好（name=`{策略名}·速度优先`，owner 内重名自动加序号 `-2/-3`），`cost_first`/缺省策略不建偏好（NULL 普通 Key 回填内置 ID `schpref-builtin-chat-cost-first`）；**仅更新 `scheduling_preference_id IS NULL AND purpose='general'` 的 Key**；显式绑定 Key 一律不动，chat Key 不回填（绑定列恒 NULL）；存量 studio Key 在退场清理命令（`--apply-studio-retirement`）执行前保留——迁移排除、绑定列恒 NULL，预检/执行报告单独计数 `apiKeysStudioExcluded`，清理命令执行后随退场删除；只读 `route_strategies.config_json`（不回写，作回滚 oracle）；速度运行态不迁移（P2 设计门裁决：瞬态自愈）。断点恢复 = 同命令重跑（NULL 判定天然幂等，确定性偏好 ID 复用）；完成记录写 `global_settings` key `scheduling_preferences_migration`（`{"stage":"completed","ruleVersion":1,...}`），后检有残留时拒绝写记录 exit 3。只读核验 `juhe-ai-maintenance --verify-scheduling-preferences --scheduling-preferences-check=preflight|postflight ...`（preflight=迁移前报告，退出码恒 0；postflight=完成态核验，未就绪 exit 3）。顺序契约：先迁移并核验通过，后启动 P2 版 gateway/jobs。完整窗口序列见下"更新发布"节。

一次性迁移命令（上游 Base URL 版本根语义 v3；生产执行需用户单独授权）：`juhe-ai-maintenance --migrate-upstream-base-url-version-root [--dry-run] --dsn "$JUHE_AI_POSTGRES_URL" --secret "$JUHE_AI_SECRET" --manifest-out <path>`——按账户协议族等价回填 `account_connections.base_url` 与 `accounts.credentials_encrypted.base_url` 到版本根语义：openai 族空路径补 `/v1`（GLM 官方根、gemini-openai 根、已含 `/v1` 的不动，其他非空路径进人工复核桶）；anthropic 族空补 `/v1`、以 `/v1` 结尾不动；gemini 原生空补 `/v1beta`；qwen 按行能力域回填服务根（chat/embedding 行裸 origin 补 `/compatible-mode/v1`、video/audio/rerank 行补 `/api/v1`，保留行内 scheme+host 只补路径；已正确域根不动，对侧服务根与其他非空路径进人工复核桶，空值按域默认回填）；volcengine 空补 `/api/v3`、已含不动。含 dry-run manifest 与 preflight/postflight 核验，幂等可重入；执行前先停写并完成可恢复备份。**`--secret` 必传（生产实证）**：该命令只读 flag 不回读环境变量，缺省回落 Node 开发默认密钥，生产凭据会 100% `credential_decrypt_failed` 进 review 桶、凭据内待回填值无法回填，随后 upgrade postflight 以同一检查失败；补 `--secret` 重跑 apply 即收敛（幂等）。**`--manifest-out` 建议写挂载路径 `/app/backend/data/<文件名>`**（maintenance 容器 起挂载 data，manifest 落宿主机 `data/app/data/` 可事后复核；此前无挂载时 manifest 随 `run --rm` 容器销毁）。`upgrade` 的 postflight `upstream-base-url-version-root` 检查失败时，先跑本命令 apply 再重跑 upgrade。**升级不自动执行 v3 回填**：本命令 RuleVersion 已升 3，但 revision 8 账本行（applied@impl1）会让 `upgrade` 计划期短路跳过该步骤——生产/已迁移库的 qwen 反转回填必须显式跑本命令（先 dry-run 出 manifest 人工复核，后 apply）；新二进制对未回填的 qwen origin 行按 origin 直拼出站（打 `origin/chat/completions` 必错），首跑 `upgrade` 时 postflight 会以该残留中止，属预期闸门（deploy.sh 失败语义保持旧容器可回启）。**qwen 复核桶行必须人工改 base_url 后才能启动新二进制**：对侧服务根与其他非空路径（含自建代理前缀形态）在旧二进制靠剥根兜底可用，新二进制直拼后出站必错；复核桶不阻断退出码是既有契约，发布窗内须逐行核对 manifest 的 review 清单。**回滚口径**：回填后回退旧二进制数据面安全（旧链路先剥根再加全路径），但旧连接域写面校验会拒绝保存带服务根的 qwen chat 连接、旧 postflight v2 规则会把版本根行判为待剥根残留（旧 `upgrade` 无法过闸）；数据回退用旧版本命令（v2 规则逆向剥回 origin）或恢复停写备份。

一次性迁移命令（高并发分组退役，revision 22）：`juhe-ai-maintenance migrate-group-policy --dry-run --manifest-out /app/backend/data/group-policy-<批次>.json --global-max "${JUHE_AI_CONCURRENCY_GLOBAL_MAX:-5000}" --dsn "$JUHE_AI_POSTGRES_URL"` 只读盘点 `groups` 与 `group_authorization_settings`，输出逐行 `targetGroupType`/`targetPolicy`、`needsReview`、`queueOverflowRows`、`imageLaneRows` 与分布；人工核对后正式执行由 `upgrade` 的 `retire-high-concurrency-groups` 步骤承载（单事务、`needs_review` 零写入并以非零退出停账本；独立 `migrate-group-policy` apply 为 exit 3，不更新 `updated_at`）。`--check=preflight|postflight` 用于只读核验；`--global-max` 必须与旧 gateway 实际运行的 `JUHE_AI_CONCURRENCY_GLOBAL_MAX`（1-50000）一致，upgrade 步骤读取同一 env（缺失/非法/越界回落 5000）。空超级分组收敛为 `personal` + NULL，不阻断迁移；回滚只能恢复停写后的整库备份。契约见 `docs/functions/普通分组可选调度策略设计.md` §5。同一停写窗口的 `upgrade` 还会执行 revision 23 `retire-usage-shard-catalog`（DROP usage shard 目录四表，见下方 revision 23 条目）；执行前先记录四表行数并完成可恢复备份。revision 25 之后该命令的完成态谓词已接受单键策略，独立重跑不会把单键写回两键。

一次性迁移命令（单 IP 并发限制迁至 API Key，revision 25）：`juhe-ai-maintenance migrate-key-client-ip-limit --dry-run --manifest-out /app/backend/data/key-client-ip-limit-<批次>.json --dsn "$JUHE_AI_POSTGRES_URL"` 只读盘点全部 API Key 的可达分组（配置拓扑全量，含超级分组成员），收集旧 `groups.scheduling_policy_json.clientIpConcurrencyLimit` 正值并输出逐 Key 目标值、`conflicts`/`needsReview` 与分组重写计划；人工核对后正式执行由 `upgrade` 的 `migrate-key-client-ip-limit` 步骤承载（单事务、`needs_review` 零写入并停账本；独立 apply 为 exit 3，且必须带 `--stop-write-confirmed --backup-confirmed`，缺一 exit 2）。只填充当前值为 `-1`（不限制；未发布版本遗留的 `0` 按未设置归一为 `-1`）的 Key，已有正值不覆盖；多个不同正值默认 `block`，显式 `--conflict-policy=min` 才取正值最小值；超级分组成员策略不一致进入 `needs_review`，不静默选边。`--check=preflight|postflight` 用于只读核验；迁移幂等，重跑零写入。契约见 `docs/functions/APIKey单IP并发限制设计.md` §4。

一次性迁移命令（非对话媒体统一价格，revision 26）：`juhe-ai-maintenance migrate-media-pricing --dry-run --manifest-out /app/backend/data/media-pricing-<批次>.json --dsn "$JUHE_AI_POSTGRES_URL"` 只读盘点 `source='manual-override'`、`media_pricing_json` 为空且 legacy 媒体价非空的行；正式执行去掉 `--dry-run` 并补 `--stop-write-confirmed --backup-confirmed`，单业务库事务写入、持有升级编排锁、重复执行幂等。只换算 `models` 表真实存在的 `output_usd_per_image`、`image_output_usd_per_1m`、`audio_output_usd_per_1m`、`audio_input_usd_per_1m`；STT 的 token×25 还需与生成目录同 provider/model 秒价一致才自动换算；视频秒/次价、TTS 字符/秒价、STT 秒价只在静态层，不在本命令范围。无法自动换算的行保持 NULL，在 manifest `manual_review` 中列出，由维护者人工补价；不得用目录价静默覆盖人工价。执行位置固定在 `upgrade` 完成之后（`--phase=all`/`--phase=expand` 均可，列已建出）、启动新二进制之前；库缺 `media_pricing_json` 列时命令拒绝并提示先升级。契约见 `docs/functions/非对话媒体统一计费设计.md` §9.2/§9.3。

统计滚动前缀回填命令（统计读面切换批次）：`juhe-ai-maintenance backfill-usage-scope-prefix --stop-write-confirmed --dsn "$JUHE_AI_POSTGRES_URL" [--timezone Asia/Shanghai]` 在停写窗口内清空并全量重建 `juhe_stats.usage_scope_daily_prefix`（白名单 scope × 最近 35 天，每天一行累计值），并清理 `usage_scope_daily_prefix_dirty` 中统计今日及以前且无未来日桶的脏行（晚于今日的脏标记、以及同日与未来日桶混合的脏行保留，等未来日期到达后再刷新）；数据源是 `usage_stats_daily`，不触碰业务事实表。命令持有升级编排锁，从 `system_settings.usageStatsTimezone` 解析统计日切（`--timezone` 可覆盖），输出单行 JSON（`scopes/rows/activeScopes/prefixScopes/incompleteScopes/driftScopes`），完整性检查失败或漂移非零以 exit 1 阻断发布。执行位置固定在 `upgrade` 建表之后、gateway/jobs 启动之前（`deploy.sh upgrade` 已自动执行）；重跑幂等。增量维护由 jobs 的 `usage-scope-prefix-refresh` 任务承担（60s 一轮，脏范围刷新 + 今日 carry-forward + 35 天 prune），无需产品开关。契约见 `docs/functions/统计指标与分层聚合设计.md` §任意日期范围汇总。

升级存量库时，账户 vendor/driver CHECK 由 `ensure-schema` / `upgrade` 幂等补齐。若有不兼容数据，应先处理阻断项，不运行已停用的清退工具。

一次性搜索索引退役命令（账户名称搜索去索引化，T119）：先**构建/上传**含该子命令的 maintenance 镜像（不重启 gateway/jobs）；直查代码发布、备份与清退按下方同一停写窗口顺序执行。窗口内执行 `docker compose --profile tool run --rm maintenance drop-retired-account-name-search-index --dsn "$JUHE_AI_POSTGRES_URL" --stop-write-confirmed --backup-confirmed`——单事务清退 `juhe_business.account_name_search_terms` / `account_name_search_documents` / `account_list_availability_projection_search_terms` 三张派生表、`account_list_availability_projection_index.search_index_complete` 列与残留触发器函数 `account_list_availability_name_search_dirty_trigger()`；幂等可重跑，两个确认均必填（缺一 exit 2）；只读预检用 `--dry-run`（不要求确认，输出目标库与各对象存在状态）。**执行顺序固定为同一停写窗口：停 gateway/jobs → 备份并验证（此时旧代码已停止、派生索引完整，是回滚恢复点）→ 发布/升级直查代码 → dry-run → 退役命令 → 拉起 gateway/jobs → 验证搜索**；回滚 = 恢复该备份 + 回退旧镜像，DROP 后只换二进制不可行。新库由 `--ensure-schema` 直接建出无索引层形态，无需执行本命令。
```

- Redis `queue` 是 Node 时代残留概念，Go 代码不读 `JUHE_AI_REDIS_QUEUE_URL`，无需第三个实例。
- 存量库按 `upgrade` 编排收敛，不通过新建空库后导入旧业务的方式升级。
- 6 个 PG schema：4 个由 `maintenance --ensure-schema` 建（business/dataset/usage/stats）；`juhe_jobs`、`juhe_j3b` 需手工 `CREATE SCHEMA AUTHORIZATION juhe_ai` 后由 maintenance `--apply-j3a-proxy-latency-postgres` / `--apply-j3b-model-check-postgres` / `--apply-account-balance-postgres --dsn "$JUHE_AI_POSTGRES_URL"`（J2 account_balance 四表）建表（完整序列见 `.local/project-resources/prod/runbooks/国内单机Docker部署与运维.md`）。手工建 schema 只针对**直接调用**这些 `--apply-*` 一次性命令的路径；走 `maintenance upgrade` 时 `j3a`/`j3b`/`account_balance` 三个 target 由编排器 `CREATE SCHEMA IF NOT EXISTS` 自动创建（升级账本 §8.3），无需手工建。
- **存量库运行 `--ensure-schema` 前必须停写并完成可恢复备份。** 除建表、补列、建索引和内置行补种外，ensure 还可能执行破坏性 DROP TABLE。studio 行、列、表需单独执行 `--apply-studio-retirement`（见「更新发布」）。ensure 尾部执行 `usage_records` **存量分区 autovacuum reloptions 幂等回填**（`autovacuum_vacuum_scale_factor=0.05 / vacuum_threshold=5000 / analyze_scale_factor=0.02`，逐分区 `ALTER TABLE ... SET`，重复执行结果不变）：分区首次获得 reloptions 的 ALTER 取毫秒级 AccessExclusiveLock 元数据锁（修改已有 reloptions 则为 ShareUpdateExclusive 不阻塞读写），因此同样只在停写窗内随发布窗执行；该回填不进 schema 语句清单，**不出现在 `upgrade --dry-run` 报告中**，核实生效用 `SELECT relname, reloptions FROM pg_class/juhe_usage 分区`。`--online` expand 路径不执行该回填（避免在线瞬时排它锁），走 online 升级的库由下一次 `--ensure-schema` 补齐终态。
- 如存量库仍有未维护的 `juhe_chat` schema，清理必须另行获得维护窗口授权。
- 模型检测题库内置题：`model_check_question_bank` 新增 `is_builtin` 列（`--ensure-schema` 幂等补列，PG `ADD COLUMN IF NOT EXISTS`），8 道系统内置公开题（草莓字母计数、9.11 vs 9.9、糖果多步算术、牛奶稀释等）由 seed 幂等写入（固定 id 条件 upsert：新行插入、存量内置行题面随 seed 版本恢复权威值）。生效方式：发版后跑 `maintenance --ensure-schema --seed`——只跑 ensure-schema 会补列但不写内置题数据；seed 幂等可重入，对用户自拟题无副作用。
- 账户"特供"恢复标记：业务库加法式两列——`accounts.expedited_recovery_enabled`（integer 0/1，DEFAULT 0）与 `system_accounts.expedited_account_limit`（可空 integer 0–100，NULL 读侧默认 3），随发版执行既有 `--ensure-schema` 幂等补列生效（PG `ADD COLUMN IF NOT EXISTS`），无额外命令、无新增环境变量；回滚上一版二进制无需处理该列（加法式变更，旧代码不读）。契约见 docs/functions/AI账户特供快速恢复通道设计.md。
- 模型检测题库提交门禁：业务库加法式一表两列——新表 `model_check_question_tests`（题目可用性测试记录，含 `(created_by, created_at)` 与 `draft_hash` 索引）与 `model_check_question_bank` 的 `last_test_id`/`last_test_json` 两列，随例行 `--ensure-schema` 幂等建表/补列/建索引生效（加法式 schema，无需手工迁移），无额外命令、无新增环境变量；回滚上一版二进制无需处理（加法式变更，旧代码不读）。契约见 docs/functions/模型检测设计.md §5.7。
- 成功成本历史回填治理：`juhe_stats` 新增 `backfill_progress` 回填标记表（table_name 主键 + status/cursor_json/updated_at），随例行 `--ensure-schema` 幂等建表。六张统计表的成功成本回填由 `--apply-success-cost-backfill` 在维护窗口执行，详见「更新发布」。迟到且符合条件的行由扣减事务内 CASE 补正。回滚可保留标记表。旧写者运行后再次升级时须重置六表完成态并重跑。
- 账户能力域列（AI 账户能力域拆分 M1）：业务库 `accounts` 新增 `capability_domain`（`TEXT NOT NULL DEFAULT 'chat'` + CHECK 四值 `chat`/`video`/`audio`/`image`）。新库建表含列；存量库随例行 `--ensure-schema` 幂等补列（PG `ADD COLUMN IF NOT EXISTS`，列已存在时仍做类型/NOT NULL/DEFAULT/CHECK 四值形状校验），**只加列不赋域**；赋域与存量声明裁剪只由 `--migrate-account-capability-domain` 停写窗口执行（赋域同时把声明裁剪至落域 lane 集，仅混合声明行回写 `credentials_encrypted`，报告列明被裁值与建议归属域；见"拓扑"节命令与下"更新发布"节窗口序列），阶段记录存 `global_settings` key `account_capability_domain_migration`。新版 gateway/jobs 启动对该列做只读形状校验，缺失 / 形状不符 fail-fast，只校验不 ALTER。**M2 启动阶段门禁**：形状校验之上还要求阶段记录已封存 `m2_finalized`——记录缺失 / 停在中间阶段 / ruleVersion 不符即 fail-fast，错误信息直接给出迁移命令序列；全新空库由 `--ensure-schema` **自动封存**该记录，`accounts` 非空的存量库一律不自动写记录，升级 M2 版本前必须按下"更新发布"节窗口序列显式迁移。契约见 docs/plans/计划-20261011T141004000Z-AI账户能力域拆分.md。
- 调度偏好独立实体（调度偏好独立实体与 API Key 绑定 P1）：业务库加法式一表一列一内置行——新表 `scheduling_preferences`（`id` text 主键、`system_account_id` 可空（内置行恒 NULL）、`name` NOT NULL、`chat_mode` CHECK 两值 `cost_first`/`speed_first`、`chat_speed_first_config_json` 可空、`built_in` integer 0/1 词表（默认 0）、`created_at`/`updated_at` NOT NULL；索引：`idx_scheduling_preferences_owner_name_unique[_lower]`（`(system_account_id, name)` 精确 + lower 归一，均挂 `WHERE built_in = 0`）、`idx_scheduling_preferences_builtin_id_unique`（`UNIQUE(id) WHERE built_in = 1`）、`idx_scheduling_preferences_owner`）、`api_keys.scheduling_preference_id` 绑定列（text 可空，PG `ADD COLUMN IF NOT EXISTS` 幂等补列，列级 `REFERENCES scheduling_preferences(id)` 无 ON DELETE 子句仅作 belt，存在性/owner 校验以事务内校验为主）与固定 id 内置行 `schpref-builtin-chat-cost-first`（`默认调度偏好`，`built_in=1`/`chat_mode='cost_first'`/owner NULL；P1 名称「对话·成本优先」随 v2 更名退役，seed / ensure 臂幂等恢复权威名）。**内置行落库通道**：`--seed` 链在系统内置资源顺序位恢复式幂等 upsert；`--ensure-schema` ensure 臂同源补种（固定 id 冲突时仅在目标行仍是 `built_in=1` 时恢复权威字段，`updated_at` 不在更新列、重复执行不漂移；固定 id 被自定义行占用时不触碰）——**存量库升级 = 跑 `--ensure-schema` 即得内置行**。**新版 gateway/jobs 启动对其做只读四臂校验（臂 1：表形状 8 列 + `chat_mode`/`built_in` 两组 CHECK，v2 起无 `enabled`；臂 2：api_keys 绑定列；臂 3：内置行存在且 `built_in=1`、`chat_mode` 合法；臂 4：P2 起要求 `global_settings` key `scheduling_preferences_migration` 存在且 `stage=completed`），缺失或不符 fail-fast，只校验不 ALTER 不补种，错误信息给出 `juhe-ai-maintenance --ensure-schema` 与 `juhe-ai-maintenance --migrate-scheduling-preferences` 运维动作**。存量库在停写并验证备份后执行 `--ensure-schema` 补种，再运行调度偏好迁移和 postflight，确认通过后启动新版 gateway/jobs。全新空库由 `--seed` 建表并自动封存完成记录。依赖 `enabled` 的旧版使用九列校验，回滚前须先恢复匹配的表结构，见「更新发布」。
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

当前交付要求 schema revision 52（独立池健康探测退役批：`proxy-pool-health-retirement` revision 52）。`SchemaRevision` 和 `MinRequiredRevision` 均为 52，业务契约为 `business-postgres-gateway-v37`。该步骤 `Destructive=true` + `RequiredBeforeStartup=true`：单事务先以 fresh 单源重装 `proxy-pool-dirty-triggers`（`AFTER UPDATE OF name, type, enabled, test_status`，仅在 `test_status` 进入/离开 `failed` 布尔跃迁时按池成员关联绑定账户标脏）再 `DROP INDEX idx_proxy_profiles_pool_health_due` 与 `DROP COLUMN proxy_profiles.pool_health_status/pool_health_failure_streak/pool_health_checked_at`；`DestructiveTargets` 为 `juhe_business.proxy_profiles` 三列，由 `poolhealthretirement` 包导出。Preflight 只读统计并输出 `test_status='failed'` 池成员的代理档案数、涉及池数与全成员不可分配启用池及其绑定账户数（升级后立即不可用的面；查询错误 fail-closed，统计不阻断）。fresh schema 不再创建三列/索引；contracts `proxy_profiles` 契约移除三列/索引并纳入 `test_status`。本批无新增/变更 env；gateway/jobs/frontend 必须同批发布；jobs `proxy-pool-health` 任务与 Redis 成员健康键 `juhe-ai:{<namespace>}:proxy-pool:member-health:*` 同批退役（历史键按 TTL 自然过期，不再读写）。发布窗纪律：停写窗口（默认 `--phase=all`，不可滚动 `deploy.sh all`）+ `JUHE_AI_DEPLOY_FULL_BACKUP=1` 全量整库备份（`print-destructive-targets` 对本批只披露 `proxy_profiles` 宿主表，删列并重装触发器后旧二进制不可运行，定向备份不满足回滚），备份在停写后、升级前完成并经 `pg_restore -l` 核验；发布后 24–72h 观察：池绑定 `proxy_pool_unavailable` 占比、preflight p95/p99、每次尝试进入完整解析次数（阈值按 Preflight failed 成员所在启用池与全成员不可分配启用池的发布前 72 小时请求量占比折算预期增量，见[监控接入](../../docs/deploy/monitoring/README.md) §7），并观察 AccountListDirty 2s 放弃与 55P03。验证：`/health` 的 `schemaRevision=52`；只读核验三列与索引不存在、dirty 触发器函数文本不含池健康标识且含 `NEW.test_status` failed 判定与 `proxy_pool_members` 分支；抽检池成员 `assignable` 按 `test_status != 'failed'` 生效。回滚 = 恢复升级前全量备份 + 旧镜像（升级后旧二进制因 `MinRequiredRevision=52`/契约 v37 fail-fast，不可仅回退镜像）。契约口径见[代理池设计](../../docs/functions/代理池设计.md) §6.2/§7/§11 与[升级兼容与迁移账本设计](../../docs/functions/升级兼容与迁移账本设计.md) revision 52 条目。

### 按待执行步骤核对升级条件

- **代理池迁移（revision 50–52）**：50 将直绑代理的账户与家庭配置迁到池，并创建成员和租约。51 删除 `accounts.proxy_profile_id` 和相关约束，保留 `accounts_proxy_pool_id_fkey`。两项均为 `Destructive` 和 `RequiredBeforeStartup`。从 49 升级必须在同一停写窗口连续执行 50、51、52，完成并核验全量备份后才能改写。不得在步骤之间启动旧二进制。逐项预检、抽查及停止判据见[部署指南 §9.2](../../docs/deploy/部署指南.md#9-日常更新与升级)。
- **模型检测迁移（revision 49，`model-check-composite-single-profile`）**：**破坏性 DDL**：单事务 `DROP COLUMN` 8 列——`model_quality_policies.profile`/`timeout_penalty_enabled`、`model_quality_schedules.profile`/`timeout_penalty_enabled`、`account_quality_enforcements.profile`（juhe_business 三表）与 `account_quality_health_hourly.profile`、`model_check_runs.trusted_comparison_enabled`/`trusted_comparison_available`（juhe_j3b，内联列 CHECK 随列删）；`model_check_runs.profile` **保留作历史判别列**（新运行写 `standard`，历史 `quick`/`full` 值供健康重试信任回放与信任报告合并判别）。无数据迁移，历史 `quality_decision_json` 原样保留只读（`timeoutPenaltyEnabled`/`timeoutCoreUnavailableException`/`timeoutPenaltyTriggered` 等退役键新代码不再读取）。契约口径见[模型检测综合计分与单档检测设计](../../docs/functions/模型检测综合计分与单档检测设计.md) §5.2 与[升级兼容与迁移账本设计](../../docs/functions/升级兼容与迁移账本设计.md) revision 49 条目。 停写前须统计受影响的计划及账户，再按部署指南 §9.2 执行 Gemini 验证门。若继续升级到 52，五张宿主表的定向备份不满足整库恢复要求。
- **软删账户（跨 revision 48）**：软删满一个月的账户由新版 jobs 分批清除凭据和运行配置，清敏后无法从当前库恢复凭据。回退数据库时保持旧 jobs 停止，以免旧清理规则再次删除历史。

- **其他前置条件**：若跨 revision 46，请计入两张账户内多 Key 运行态表的删除。跨 47 时核实 `juhe_business.account_families` 和 `accounts.family_id`。成片分块归档到 PostgreSQL，备份和容量规划须计入每位用户最多 4 GiB 的归档空间。每个进行中的 ZIP 导出在 gateway 系统临时目录最多占用 1 GiB 加 16 MiB。

### 升级与备份机制

- **gateway/jobs 启动即检查升级状态**（只读）：库未被本二进制的 `upgrade` 收敛时 fail-fast，错误文案给出 `juhe-ai-maintenance upgrade` 命令；**系统绝不自动迁移**，升级时机由使用者决定。
- **升级入口**：`./deploy.sh upgrade`（本机执行）＝ build 新镜像 → revision 37 connector dry-run（库为 36 时，产物落 `data/app/data/`）→ 停写 → 定向备份（默认）或全量备份确认（`JUHE_AI_DEPLOY_FULL_BACKUP=1`）→ 容器内 `maintenance upgrade --manifest-in`（账本编排，断点可重跑）→ 拉起 → 发布后验证。跨版本升级同一条命令，`--dry-run` 可预演。库已在 37/38 时跳过 connector dry-run；revision 39 不需要 manifest，但必须在同一停写窗口执行，且 `upgrade` 自身的零写入 preflight 会硬阻断非 API Key/OAuth 残留/`glm_coding_openai_v1` 存量。**revision 50/51 批与 revision 52 批（独立池健康探测退役）必须使用 `JUHE_AI_DEPLOY_FULL_BACKUP=1` 全量备份（停写后、升级前完成并核验可读），默认定向/零备份不满足回滚要求。**
- 定向备份先载入 `.env` 并导出本次 `JUHE_AI_IMAGE_TAG`，再独立检查 `print-destructive-targets` 的退出状态。准备或查询失败时保持停写，仅查询成功且无目标时跳过转储。历史独立命令 `migrate-account-apikey-split` 在旧库保留直绑代理，在已删列库沿用池绑定，无新增升级步骤。
- **停写窗备份策略**：每日核心业务备份（账户/授权/路由/配置纳入、usage/stats 流水排除，7 份轮转），发布窗不默认整库备份。`deploy.sh upgrade` 停写后默认执行**定向最小备份**：新版 maintenance 镜像随镜像带的只读子命令 `maintenance print-destructive-targets --dsn "$JUHE_AI_POSTGRES_URL"` 披露本次升级的破坏性目标（ensure 清单的 `schema.DestructiveTargets()` + 升级步骤声明的 `upgradepipeline.Step.DestructiveTargets`，逐行空格分隔 `schema table column`；步骤型 DROP 也纳入披露），Go 侧按库内现状过滤（表级目标参数化 `to_regclass` 探测表存在性，列级目标 `information_schema.columns` 探测列存在性——已删列=已升级，零目标；探测失败非零退出 → 发布中止，不当作零目标），deploy.sh 对现存目标的宿主表 `pg_dump -Fc -t schema.table` 落 `backup/juhe_ai-pre-upgrade-targeted-<ts>.dump` 并经容器内 `pg_restore -l` 核验（列级目标按宿主表整表转储，列数据随表覆盖）；无现存目标即零备份直接放行。**全量整库备份退化为显式授权通道**：`JUHE_AI_DEPLOY_FULL_BACKUP=1` 时保留原 24h dump 校验（`JUHE_AI_DEPLOY_BACKUP_CONFIRMED=1` 非交互旁路）或交互 YES 门；该模式下 `backup/juhe_ai-pre-upgrade-*.dump` 仍满足旁路校验的文件名约定。回归见 `docker/single-server/deploy-upgrade-mock-test.sh`。**例外（revision 50/51 与 revision 52 代理池批）**：rev50 改写账户行/家庭 `shared_config` JSON 并新建池/成员/租约，rev51 `DestructiveTargets` 仅登记 `accounts.proxy_profile_id`，默认定向备份只覆盖宿主表 `accounts`，不覆盖数据改写；rev52 删 `proxy_profiles` 三池健康列并重装池 dirty 触发器（`DestructiveTargets` 只披露 `proxy_profiles` 宿主表），删列并重装触发器后旧二进制不可运行；两批发布窗都必须执行 `JUHE_AI_DEPLOY_FULL_BACKUP=1` 全量整库备份并核验可读，不能以默认零备份/定向备份放行。回滚 = 恢复该全量备份 + 旧镜像。
- **存量库首次升级门禁迁移顺序**：账本引入后的第一个发布起，未 upgrade 的库会被门禁拦下——发布顺序固定为 停写 → 备份 → `deploy.sh upgrade` → 启动。开发环境同理：dev 库首次以含门禁的代码启动前，先对 dev 库跑一次 `upgrade --dry-run` + `upgrade`。
- 常规发布（all）的前置核验已换成新版 maintenance 镜像的 `upgrade --dry-run`，blocked 即中止发布并指引 `deploy.sh upgrade`。

### 老库迁移检查清单

仅核对预演报告和实际库结构涉及的步骤。各项的兼容范围只适用于对应迁移，不可将中间版本当成当前发布目标。

- **revision 13（T91-3）**：升级链新增 `account-schedulable-normalization` 步骤——`status='active' AND schedulable=0` 的存量账户归一为 `schedulable=1`（`schedulable` 自本版起由账户状态派生，创建/编辑接口不再接受该字段）。语句幂等、只命中该组合、不写 `config_revision`/`updated_at`；完成态 `Satisfied` 即 adopt，重跑零写入。升级后 `schema_state.schema_revision = 13`；该步只由 `upgrade` 执行，`--ensure-schema`/`--seed` 不触发。
- **revision 14（AI 账户每分钟请求上限）**：业务库加法式一列 `accounts.rpm_limit integer NOT NULL DEFAULT 0`（`0` = 不限制），随升级链加法相幂等补列，**无一次性数据步骤**；`schema_state.schema_revision` 升至 14（纯 DDL 空号，注册表最高步骤仍为 13）。网关与 jobs 运行时读取该列，旧库缺列会被启动门禁 fail-closed，发布前 `upgrade --dry-run` 会因 `dbRevision < 14` 拒绝，须先走 `./deploy.sh upgrade`。回滚上一版二进制无需处理该列（加法式，旧代码不读）。契约见 `docs/functions/AI账户每分钟请求上限设计.md`。
- **revision 15（时间计划闸门与账户状态解耦）**：业务库加法式两列——`accounts.availability_schedule_gate` 与 `api_keys.availability_schedule_gate`（integer 可空；NULL = 无计划恒开 / 1 = 时段内 / 0 = 时段外），随升级链加法相幂等补列，**无一次性数据步骤**（存量补齐由排程同步任务在升级后第一轮内建自愈）。`schema_state.schema_revision` 升至 15（纯 DDL 空号，不写 `schema_migrations`）。gateway 派发候选、Key 鉴权、探测候选与列表状态机读取该列，旧库缺列按查询报错暴露，发布前 `upgrade --dry-run` 会因 `dbRevision < 15` 拒绝。**发布窗口需人工启用一次**：升级前由时间计划写成 `status='disabled'` 的账户 / Key 不会被自动恢复（新语义只补闸门、不改写 `status`），按《时间计划闸门与账户状态解耦设计》§7.1 逐条确认后在页面上启用；启用只写 `status='active'`，闸门随计划自动重算。回滚上一版二进制无需处理该列（加法式，旧代码不读），但旧二进制会重新按计划改写 `status`。契约见 `docs/functions/时间计划闸门与账户状态解耦设计.md`。
- **revision 16（BUG-0345 统计消费水位）**：`juhe_usage.usage_records` 加法式两列 `usage_stats_aggregated_at` / `client_ip_stats_aggregated_at` 与两条部分索引（`(created_at, id) WHERE <列> IS NULL`），纯 DDL 增量、无升级数据步骤，`schema_state.schema_revision` 升至 16（空号，不写 `schema_migrations`；与 revision 15 同窗口一次 upgrade 补齐）。两个统计聚合器由「按 `(created_at, id)` 游标消费」改为「消费未消费行」，晚到写入的用量记录不再被游标永久越过。**存量结算自动完成**：聚合器首次运行发现「表内无任何已标记行且旧游标已存在」时，先把 `(created_at, id) <= 旧游标` 的行标记为已消费再恢复正常消费——统计写入是增量累加，缺少这一步会把历史整体重算一遍。因此发布无需额外命令、无需停写窗口；`upgrade --dry-run` 因 `dbRevision < 16` 仍会要求先走 `./deploy.sh upgrade`（只做加法补列）。这两列本身是加法式、旧代码不读，但**回滚二进制会被启动门禁拦下**：库 revision=16 > 旧二进制 schemaRevision=15，`schemagate` 判「二进制版本低于数据库结构」并 fail-fast。回滚必须先恢复升级前备份，或显式把 `schema_state.schema_revision` 降到旧二进制认识的值（回滚到上一版生产二进制是 14；门禁只比对 revision 与账本行，不校验 digest）。**回滚后再升级**还必须补一次结算：回滚期间旧代码按游标消费、不写水位，重新升级后这些行会被再消费一次（重复累加）；升级前按 `usage_stats_aggregation` 游标把 `usage_stats_aggregated_at IS NULL AND created_at <= cursor_created_at` 的行补齐（`client_ip_stats_aggregated_at` 对 `client_ip_stats_aggregation` 同理，执行前备份）。只回滚不再升级时无需补结算。口径见 `docs/functions/统计指标与分层聚合设计.md`「增量写入策略」。
- **revision 17 / 20**：核对账户 vendor/driver CHECK，清退与收紧约束不可逆。跨 20 还会删除非合规映射及 `juhe_codex_context` schema，须停写备份并从 `.env` 删除 `JUHE_AI_CODEX_CONTEXT_ROOT`。
- **revision 18（代理池）**：核对池、成员、租约表和租约 generation 序列。迁移至 52 后按代理 `test_status` 判定可用性，无需独立池健康任务或 204 探测端点。
- **revision 19（API Key 安全策略）**：业务库与 usage 库加法批次——`juhe_business` 新增 `security_policies` 表（含 owner 名称双唯一索引、内置行唯一索引与 owner 索引）与 `api_keys.security_policy_id` 加法列（外键 NO ACTION 仅作 belt）；`juhe_usage.usage_records` 加法两列 `security_policy_applied integer NOT NULL DEFAULT 0` / `pii_hits_json text`。`schema_state.schema_revision` 升至 19（纯 DDL 空号，不写 `schema_migrations`）；`maintenance upgrade` 加法相幂等补齐，`--ensure-schema` 同批补种内置行「默认安全策略」（`secpol-builtin-default`，恢复式 upsert）。**无新环境变量、无数据步骤、无停写窗口要求**（与既有功能同批发布时窗口纪律按整体发布计划执行）。旧二进制因 revision 门禁无法直接启动；回滚 = 恢复升级前备份 + 回退旧镜像（新表与三列均为加法式，旧 jobs 不读新列，回滚后新写入的策略行/绑定/命中数据被旧代码忽略）。契约见 `docs/functions/APIKey安全策略与出站内容脱敏设计.md` 与 `docs/functions/接口契约与权限矩阵.md`「安全策略」章。
- **revision 21（安全策略防护次数写后缓存）**：`juhe_business.security_policies` 加法列 `protection_count bigint NOT NULL DEFAULT 0`（revision 20 之后又一纯 DDL 空号，不写 `schema_migrations`；`maintenance upgrade` 加法相幂等补列，`--ensure-schema` 同批补齐）。gateway 在请求终态把原始命中数 INCRBY 进 Redis 键 `juhe-ai:{<namespace>}:state:security-policy-protection:v1:<policyID>`（routestate 域，namespace 与既有运行态键同源），进程内刷写任务每 5 分钟 SCAN（有界 500 键/轮）+ GETDEL 合并入列。跨 22 或 23 时仍须停写并完成可恢复备份。任务无 owner lease 也安全（GETDEL 原子 + UPDATE 求和幂等），单轮失败 WARN 下轮继续。旧二进制因 revision 门禁无法直接启动；回滚 = 恢复升级前备份 + 回退旧镜像（加法式列，旧代码不读；Redis 残键无 TTL，由刷写 UPDATE 找不到行自然丢弃）。计数口径与故障语义见 `docs/functions/APIKey安全策略与出站内容脱敏设计.md` §4.3.1。
- **revision 22（高并发分组退役）**：`retire-high-concurrency-groups` 是数据/破坏步骤（不新增 DDL 列）：`juhe_business.groups` 全部行迁为 `personal`，旧 16 键策略按执行环境 `JUHE_AI_CONCURRENCY_GLOBAL_MAX`（1-50000，缺失/非法/越界回落 5000）映射为 `defaultSoftConcurrency`/`clientIpConcurrencyLimit` 两键，两项都默认存 NULL；`group_authorization_settings` 的 `group_type`/策略覆盖清为 `personal`/NULL；超级分组自身行按首成员重算（空超级分组收敛为 `personal` + NULL）。畸形 JSON/未知键/未知 group_type 行进入 `needs_review`，独立 `migrate-group-policy` apply 以退出码 3 零写入阻断，upgrade 步骤则以 exit 1 停账本于 running（detail_json 记录 needsReview），人工修正后重跑；不更新 `updated_at`。升级前建议在停写窗口先跑只读盘点：`maintenance migrate-group-policy --dry-run --manifest-out /app/backend/data/group-policy-<ts>.json --global-max "${JUHE_AI_CONCURRENCY_GLOBAL_MAX:-5000}" --dsn "$JUHE_AI_POSTGRES_URL"`，核对 `needsReview`/`queueOverflow`/`imageLane` 行后再 `deploy.sh upgrade`；`--check=postflight` 可核验完成态。`schema_state.schema_revision` 升至 22；旧二进制因 revision 门禁无法直接启动，回滚只能恢复升级前备份（已迁移 `personal` 行无法恢复 `high_concurrency` 语义）。契约见 `docs/functions/普通分组可选调度策略设计.md` §5。
- **revision 23（usage shard 目录四表退役）**：`retire-usage-shard-catalog` 是 Destructive 步骤，按 FK 依赖顺序 `DROP TABLE` `juhe_usage.usage_record_shard_entries` / `usage_record_account_shards` / `usage_record_api_key_shards` / `usage_record_shards`。生产 gateway/jobs 写入链路只写 `juhe_usage.usage_records`，列表与保留清理均直接读日分区表；四表不再由任何生产代码写入，预期为空或仅有历史造数残留。升级前必须在停写窗口用 psql 记录四表 `count(*)` 并完成可恢复备份；`schema_state.schema_revision` 升至 23，DROP 不可逆，回滚只能从备份整体恢复。`--ensure-schema` 不再创建这四张表。
- **revision 24（熔断 outbox 终态 failed，T207 收口 BUG-0363）**：`juhe_business.account_circuit_outbox` 的 status 词表 CHECK 与状态不变式 CHECK 放宽 `'failed'` 终态臂并具名（`account_circuit_outbox_status_check` / `account_circuit_outbox_status_invariant`），新增幂等约束替换 DO 块（`account-circuit-outbox-status-failed-pg-check`）在 upgrade 加法相把存量表旧约束按「表 + conkey 列 + 定义文本」定位替换；`schema_state.schema_revision` 升至 24（纯 DDL 空号，不写 `schema_migrations`），无数据步骤、无新增 env。jobs 与 gateway 的 ReleaseForReplay 在 attempt 达 8 次上限时写 `failed` 终态。新约束是旧约束超集（旧二进制不写 failed，新旧约束对其等价），回退镜像即可；但回滚窗口内旧 jobs 的 record_maintenance Dequeue 无 status 过滤（`failed` 行重新参与轮询）、旧 gateway 恢复接收未校验 kind，只作应急。**发布窗口纪律**：`MinRequiredRevision=24` 使新 gateway/jobs 在 upgrade 前无法启动，本批必须走 `./deploy.sh upgrade` 停写窗口；同批还有两处运行时自建表 DDL（`juhe_dataset.record_maintenance_jobs` 加 `attempt_count`/`next_attempt_at_ms`/`status` 三列、`juhe_jobs.account_health_outcomes` 加 `projection_consumed_at` 水位列与部分索引），随进程启动自升级，不占 revision。
- **revision 25（单 IP 并发限制迁至 API Key）**：`migrate-key-client-ip-limit` 是 Destructive 数据步骤，并由加法相补列 `juhe_business.api_keys.client_ip_concurrency_limit integer NOT NULL DEFAULT -1`（`-1` 不限制，`1..1000000` 生效；`0` 不是合法配置值）。数据步骤按 API Key 的路由策略可达分组（配置拓扑全量，含超级分组成员、合并路由窗口组）收集旧 `groups.scheduling_policy_json.clientIpConcurrencyLimit`：只填充当前值为 `-1` 的 Key（唯一正值写入、无正值保持 `-1`；未发布版本遗留的 `0` 归一为 `-1`），已有正值不覆盖且与推导值不符时进入 `needs_review`；多个不同正值默认进入 `needs_review` 并以 exit 3 零写入阻断，显式 `--conflict-policy=min` 才取正值最小值并记录冲突；随后把分组策略重写为单键 `defaultSoftConcurrency` 或 `NULL`，超级分组成员策略不一致进入 `needs_review`（不静默选边），一致但自身行不一致时按首成员重算；不更新 `updated_at`，迁移幂等可重跑。升级前在停写窗口先跑只读盘点：`maintenance migrate-key-client-ip-limit --dry-run --manifest-out /app/backend/data/key-client-ip-limit-<ts>.json --dsn "$JUHE_AI_POSTGRES_URL"`，核对 `needsReview`/`conflict` 行后再 `deploy.sh upgrade`；`--check=postflight` 核验分组策略无 `clientIpConcurrencyLimit`、所有 Key 列值为 `-1` 或 `1..1000000`、超级分组自身行一致。`schema_state.schema_revision` 升至 25，`BusinessSchemaVersion` 升至 `business-postgres-gateway-v24`；旧二进制因 revision 门禁与单键策略无法直接启动，回滚只能恢复升级前备份。新 Key 默认 `-1`，不自动继承旧分组值。**本步骤标记 `RequiredBeforeStartup`**：新二进制直接读 Key 列且不读旧分组键，`upgrade --phase=expand` 若检测到它未 applied 且 `Satisfied=false`、或账本残留 `running`/`outdated-impl` 行，会直接 blocked，必须用 `--phase=all`（停写窗口）完成；禁止用 expand 跳过。契约见 `docs/functions/APIKey单IP并发限制设计.md` §4 与 `docs/functions/普通分组可选调度策略设计.md` §5.4。
- **revision 26（非对话媒体统一计费）**：加法相为 `juhe_business.models.media_pricing_json text CHECK (media_pricing_json IS NULL OR jsonb_typeof(media_pricing_json::jsonb) = 'object')`，纯 DDL 空号、无数据步骤、无新增 env；`schema_state.schema_revision` 升至 26，`BusinessSchemaVersion` 升至 `business-postgres-gateway-v25`。本批 `MinRequiredRevision=26`，发布方式按目标库当前 revision 分流：①**库仍在 revision 24**（同时含 revision 25 启动前必需迁移）→ 必须 `upgrade --phase=all`（`deploy.sh upgrade` 默认即是），rev25 数据迁移与 rev26 加法列同一窗口完成，`minReadable=26`，回滚只能恢复停写备份；此前 `--phase=expand` 会被管线 blocked，不再出现「schema_state=26 但 rev25 未迁移、Key 全落默认 -1」的静默窗口。②**库已在 revision 25**（仅剩 rev26 加法列）→ 可用 `upgrade --phase=expand`，`schema_state` 推进到 26（账本最高步骤仍为 25）而 `min_readable_binary_revision` 保持 25，旧二进制仍可启动并忽略新列、按 legacy 价结算；观察稳定后再 `upgrade --phase=contract --old-writers-drained --backup-confirmed`。窗口内媒体存量换算：`deploy.sh upgrade` 在 upgrade 成功后、拉起前自动执行 `migrate-media-pricing`（幂等，manifest 落 `data/app/data/`）；手工窗口则在 upgrade 后按第 32 行命令执行（存量 manual-override 行换算，必须在启动新二进制前）→ `--ensure-schema --seed` → 启动新二进制。seed 对 `source='manual-override'` 且仍有 legacy 媒体价、`media_pricing_json` 为空的行保持 NULL，继续 legacy 口径；不得用目录价覆盖人工价。契约见 `docs/functions/非对话媒体统一计费设计.md` §9.2/§9.3。
- **revision 27（向量/重排协议补齐）**：两个具名 CHECK 的 `endpoint_mode` 词表从 25 值扩到 27 值——`juhe_business.account_endpoint_modes.endpoint_mode`（`account_endpoint_modes_endpoint_mode_check`，幂等 DO 块 `account-endpoint-mode-pg-check` 按「表 + conkey 列 + 定义文本」替换存量约束）与 `juhe_business.accounts.health_check_endpoint_mode`（`accounts_health_check_endpoint_mode_check`，同批替换），新增 `embeddings_json`、`rerank_json`；纯 DDL 空号、无数据步骤、无新增/变更 env，`BusinessSchemaVersion` 保持 `business-postgres-gateway-v25`（无新表/列/索引/外键）。**发布方式**：revision 27 已并入当前 revision 28 合并基线，不单独提供 expand 发布窗口；库在 revision 26 也必须按 revision 28 的 `--phase=all` 停写窗口执行（revision 28 `RequiredBeforeStartup=true`）。历史上 revision 27 自身的新 CHECK 是旧词表超集，仅新增两个可选值，无存量行需要回填；contract 后旧二进制被启动门禁拒绝，回滚只能恢复停写备份。契约见 `docs/functions/对外协议面对齐new-api设计.md` §4.4/§4.5。
- **revision 28**：从 27 或更早版本升级时，仍须执行 `authz-recipient-consent-governance`，包括 legacy 回填、快照、复核通知及外键收紧。其审批、确认等对象由 31 收敛删除。授权语义见[授权发送与领取](../../docs/functions/授权发送与领取设计.md)。
- **revision 29（AI 账户能力域向量/重排拆分）**：DDL 面= `juhe_business.accounts.capability_domain` CHECK 四值（chat/video/audio/image）→六值（+embedding/+rerank），幂等 DO 块 `account-capability-domain-vector-rerank-pg-check`（按「表+conkey+定义文本」替换存量约束，revision 27 先例同构）；`BusinessSchemaVersion` 保持 `business-postgres-gateway-v26`（无新表/列/索引）。数据步骤 `capability-domain-vector-rerank`（`RequiredBeforeStartup=true`，必须 `--phase=all` 停写窗口 + 可恢复备份，`--secret` 必填）：账户能力域阶段记录（global_settings `account_capability_domain_migration`）ruleVersion 1→2（stage 保持 m2_finalized，经 `UpgradeRecordRuleVersion` 专用通道升级），随后按 DeriveDomain v2 全量重推导——纯 `embeddings_json` 声明落 embedding 域、纯 `rerank_json` 落 rerank 域、与对话生成形态混合声明列入失败清单并 exit 阻断人工拆分（不得猜测静默删除），其余照 v1；二次执行幂等。升级完成后 chat 域锚集合 13 值（不再含 `embeddings_json`/`rerank_json`），旧二进制被启动门禁拒绝，回滚只能恢复停写备份。dev 库已演练收敛（含 2 个安全审计残留坏行处置后 postflight 全 ok）；生产发布与验证窗口登记 `docs/待办与阻塞事项.md` T222；契约见 `docs/functions/AI账户能力域向量重排拆分设计.md`。**revision 27/28/29 均未发布，现随下方合并基线一次执行。**
- **revision 30（五域上游接口能力声明退役）**：无 DDL 纯数据步骤 `capability-domain-declaration-retirement`（`RequiredBeforeStartup=true`，必须 `--phase=all` 停写窗口 + 可恢复备份，停写窗口 upgrade 存在待执行步骤即需 `--secret` 或 `JUHE_AI_SECRET`；注册表现为 23 步骤）；清洗 image/audio/video/embedding/rerank 五域未删除账户的加密凭据 `supported_endpoint_modes` 键（键不存在即跳过）与 `account_endpoint_modes` 中五域账户连接行（chat 域账户与连接一律不动），输出清洗报告；不触碰表结构与 `config_revision`/`dispatch_revision`/`updated_at`。失败清单 fail-closed：凭据解密失败行先全量扫描入清单、清单为空才进写阶段，修复后同步骤重跑收敛；fresh 库（表不存在）按 0 行处理。`BusinessSchemaVersion` 保持 `business-postgres-gateway-v26`，无新增/变更 env。**回滚安全**：本步骤不标 destructive——旧二进制读空声明 = 不受限（五域运行时声明投影恒空、上游不支持时 4xx 原样透传），清洗后状态向前兼容；但库 revision 30 高于旧二进制认识的 29 仍会被启动门禁拒绝，回滚仍只能恢复升级前备份。契约见 `docs/functions/AI账户上游接口能力设计.md` §3。**revision 27/28/29/30 均未发布，现随下方合并基线一次执行。**
- **revision 31（授权大简化：直发 + 领取）**：`authz-claim-simplification` 是单事务 Destructive 数据步骤（`Destructive=true` + `RequiredBeforeStartup=true`，必须 `--phase=all` 停写窗口 + 可恢复备份；DROP 不可回滚），把未上生产的 revision 28 治理体系整体退役并收敛为「直发 + 领取」目标形状：`DROP TABLE` ×4（`resource_authorization_group_accounts` 范围快照、`authorization_notifications`、`resource_authorization_offer_cooldowns`、`system_account_authorization_suspensions`）、`DROP COLUMN` ×29（grants 12 列、sources 10 列、runtime 4 列、settings 3 列，含 `limits_json` 额度基列）、显式 DROP 9 条退役 CHECK、存量状态收敛为 7 值词表（grants `pending_owner_approval`/`pending_team_approval`/`pending_member_acceptance` → `pending`；sources `dormant`/`needs_review` → `pending`、`superseded` → `returned` 补 `ended_at`；runtime `needs_review` → `pending`）、重建 3 个 7 值 status CHECK、DELETE `request_quota_hourly_window_scope_bindings` 授权来源行（api_key 来源行不动）。schema 定义层已按未发布退役先例原位删除退役对象，fresh 库 ensure 即目标形状、`Satisfied` 即刻为真；`Satisfied`/`Verify` 同源（四表缺席 + grants status CHECK 无旧审批词表 + 退役列缺席 + 授权 quota binding 清零），幂等、重复执行零写入。`BusinessSchemaVersion` 保持 `business-postgres-gateway-v26`，无新增/变更 env，无 compose/Caddyfile/Dockerfile.runtime 变化。升级完成后 `schema_state.min_readable_binary_revision=31`，旧二进制被启动门禁拒绝，只能前向修复或恢复停写备份。契约见 `docs/functions/授权发送与领取设计.md`，登记见 `docs/functions/升级兼容与迁移账本设计.md` §6.4。**revision 31 执行时点仓库 `contracts.SchemaRevision=37`、`MinRequiredRevision=37`（现行已推进至 revision 39）。revision 27-36 是本次迁移的前置基线：生产必须先以独立窗口完成到 36 并验证，再以 revision 37 独立窗口执行（dry-run → 停写 → 备份 → `upgrade --manifest-in`），不得与 27-36 同窗口叠加。**
- **revision 32（授权团队历史成员退役）**：`team-member-history-retirement`（`Destructive=true` + `RequiredBeforeStartup=true`，必须 `--phase=all` 停写窗口 + 可恢复备份）——授权团队不记录历史成员，成员移除即硬删除：单事务 DELETE `status='removed'` 历史行、`DROP COLUMN` 成员表 `status`/`removed_at`、重建全列唯一索引（partial 唯一索引退役）；`Satisfied`/`Verify` 同源（两列缺席 + 新唯一索引在位）。DROP 不可回滚，升级后旧二进制被启动门禁拒绝，只能前向修复或恢复停写备份。
- **revision 33（授权归还退役与状态词表收敛）**：`authz-return-retirement`（`Destructive=true` + `RequiredBeforeStartup=true`，必须 `--phase=all` 停写窗口 + 可恢复备份）——接收方终止使用只保留「停用」（可逆），授权方终止走「回收」：三表存量 `status='returned'` 归并 `paused`（grants/sources 清 `ended_at`/`ended_reason`，runtime 只翻状态；sources 另清归还时间/归还人）、`DROP COLUMN` `sources.returned_at`/`returned_by`、`ADD COLUMN` `runtime.grantee_paused_at`、重建 3 个 6 值 status CHECK 与 grants/sources 两条终态三分支 `ended_at` CHECK。DROP 不可回滚，升级后只能前向修复或恢复停写备份。
- **revision 34（演练场视频集工作台加法批）**：新增视频集、素材、分镜、generation 与 request 去重表；纯加法 DDL、无数据迁移步骤，`upgrade` 在 schema revision 落后时执行 additive ensure，不写 `schema_migrations`。
- **revision 35（演练场视频集续接版本加法批）**：新增项目 Key、素材描述与归档标记、分镜标题、剧本片段、采纳版本、拆镜请求账本与归档表；旧行保留原字段和素材，新增可补字段初始为空。纯加法 DDL。
- **revision 36（视频集生成设置加法列）**：`juhe_business.playground_video_sets` 新增可空 `generation_settings jsonb`；存量集不回填，升级无需推断旧集规格。纯加法 DDL。
- **revision 37（账户连接器与自由模型名改造）**：`account-connector-free-model-names`（`Destructive=true` + `RequiredBeforeStartup=true`，必须 `--phase=all` 停写窗口 + 可恢复备份；停写窗口 upgrade 存在待执行步骤即需 `--secret` 或 `JUHE_AI_SECRET`）。单事务九步：前八步交换 `account_supported_models` 改 identity 形状 `(account_id, id, upstream_model, match_mode, catalog_model_id)`、`account_entry_mappings.target_model_id` → `target_supported_model_id`（复合外键锁定本账户支持项）、`accounts.health_check_model` → `health_check_supported_model_id`（复合外键 + 提交时生效的 `DEFERRABLE INITIALLY DEFERRED` 约束触发器）、个人模型行与 `models.system_account_id`、`vendors.default_supported_models_json` 退役、账户可用性脏标记触发器改读新列；第 9 步收敛生产 revision 26 存量漂移：补建运行时交接表 `account_circuit_reconcile_cursors`/`account_health_probe_request_outbox`（含 pending 索引）、退役旧唯一索引 `account_api_key_runtime_states_account_fingerprint`、六个授权域外键重建为 `ON DELETE RESTRICT`。收敛与交换同事务提交/回滚，升级后 `PostgresActualShapeDigest` 等于 fresh（生产 revision 26 复跑实测 `sha256shape:v1:8799c770…`）。**manifest 强制**：停写窗口前紧贴执行 `maintenance migrate-account-connector --dry-run --dsn "$JUHE_AI_POSTGRES_URL" --manifest-out /app/backend/data/account-connector-<ts>.json`（只读，连续两次 manifest 字节一致）；`blockingCount>0` 时按 items 逐项决策（`map_to`/`set_prefix`/`add_exact_anchor`/`discard`/`keep_existing`/`replace_target`）后，再以 `upgrade --phase=all --manifest-in /app/backend/data/account-connector-<ts>.json` 执行。`Preflight` 在 `MarkRunning` 之前复算差异哈希，不一致时零写入退出（旧二进制可直接启动）；只有进入 `Apply` 事务后的失败才按备份恢复。`deploy.sh upgrade` 已内置：库真实 revision（账本 `schema_migrations` applied 最高值与 `schema_state.schema_revision` 取最大值，T254；投影在升级过程中随账本推进，取最大值兼容历史滞后库）为 36 时自动 dry-run 并把无阻塞 manifest 传给 `--manifest-in`，有阻塞差异则中止并提示用 `JUHE_AI_DEPLOY_CONNECTOR_MANIFEST=<data/app/data 下文件名>` 复跑；库已 ≥37 时跳过；无 `juhe_business.schema_state` 时按形状分流：无任何业务表（全新库）或已是 revision 37 目标形状（单独跑过 `--ensure-schema`，典型）均跳过 dry-run，由 upgrade 按 fresh adopt；形状判定已含第 9 步收敛对象（运行时两表/索引、旧索引缺席、六个 RESTRICT 外键）；无账本且形状落后（pre-ledger/旧形状库）按旧库中止，不做 fresh 猜测。dry-run exit 3（库已是新形状，典型为上次 Apply 提交后、账本/`schema_state` 推进前中断）仅在账本 revision 37 为 `none`/`applied` 时由 `deploy.sh` 按 adopt 继续、不要求 manifest；账本仍为 `running`（Apply 提交后 Verify/记账未收尾）时停写前中止，先修复数据契约违规。**无双写、无双读、无兼容构建**；`BusinessSchemaVersion` 升至 `business-postgres-gateway-v27`，升级后 `min_readable_binary_revision=37`，旧二进制被启动门禁拒绝，回退 = 恢复停写备份 + 旧二进制。库低于 36 时不得执行本迁移（先把 27-36 作为独立窗口完成并验证）。
- **revision 38（账户协议身份最终收敛）**：`account-schema-final-convergence`（`Destructive=true` + `RequiredBeforeStartup=true`，必须 `--phase=all` 停写窗口 + 可恢复备份）——条件 `RENAME COLUMN type TO account_type`（含 `accounts_type_not_null` 约束随列更名）、`DROP COLUMN protocol_code/protocol_version`、`DROP TABLE protocol_endpoint_families/protocols`、六条 `account_type` 索引单源补建（fresh DDL 为列守卫 DO 块，加法相在旧形状库可执行）、账户可用性脏标记触发器刷新；fresh DDL 直接建目标形状。`BusinessSchemaVersion` 升至 `business-postgres-gateway-v28`、升级后 `min_readable_binary_revision=38`；不可回滚，回退 = 恢复停写备份 + 旧二进制。
- **revision 39（OAuth 账户退场与协议单选改造）**：`account-type-dimension-retirement`（`Destructive=true` + `RequiredBeforeStartup=true`，必须 `--phase=all` 停写窗口 + 可恢复备份）。Preflight 在 MarkRunning 之前零写入硬校验：`accounts.account_type <> 'api_key'`、`oauth_type`/`oauth_refresh_token_present`/`oauth_access_token_expires_at` 任一残留、`account_connections.connection_preset_code = 'glm_coding_openai_v1'` 三者计数必须全为 0，任一非零即中止且不写账本。Apply 单事务：删除非 API Key 测试任务、`openai_codex`/`xai_grok`/`anthropic_claude` 用量快照行、pending `account_usage_snapshot_upsert` 队列行与四个 `oauthAccessTokenRefresh*` settings 键；TRUNCATE 两张可重建可用性投影缓存；DROP `accounts.account_type`/`oauth_type`/`oauth_access_token_expires_at`/`oauth_refresh_token_present`、`account_test_tasks.account_type`、两张投影表类型列、`idx_accounts_type_lookup`/`idx_accounts_system_account_type_lookup`；重建健康检查/冷却重测×2/余额自动探测四条无类型谓词部分索引；`account_usage_snapshots.kind` CHECK 收窄为 `relay_balance`；同事务替换可用性脏触发器。`BusinessSchemaVersion` 升至 `business-postgres-gateway-v29`、`SchemaRevision=39`、`MinRequiredRevision=39`；旧 revision 38 二进制读写面引用已删除列，升级后不可启动，回退 = 恢复停写备份 + 旧二进制。导入导出协议同批升 v3（`protocolFamily` + `baseUrl`，无 `type`/`connections`），v1/v2 仅兼容 API Key 行、OAuth 行拒绝，属破坏性外部契约，必须与 gateway/jobs/frontend 同批发布。这个版本没有新增/变更环境变量；被删除的是数据库 `system_settings` 中四个 `oauthAccessTokenRefresh*` 键（升级步骤清理），不是 `.env` 变量。
- **revision 40（账户协议面选择）**：`account-protocol-face` 为 `accounts.protocol_face` 增加可空列与 `accounts_protocol_face_check`，不回填存量 NULL。后续 revision 41 负责回填并收紧约束。跨 41 时不能仅走在线 expand。仅运行 `--ensure-schema` 补列不会推进账本，须执行 `upgrade`。以 `--phase=all` 推进到 40 后，旧 revision 39 二进制会被启动门禁拒绝。
- **revision 41（账户协议单选与协议全名）**：`account-single-protocol`（`Destructive=true` + `RequiredBeforeStartup=true`，必须 `--phase=all` 停写窗口 + 可恢复备份；执行器 `internal/accountsingleprotocol`）。每个账户仅允许一个协议。Preflight 在 MarkRunning 之前零写入硬校验：全部账户行（含软删除行）必须能推导协议——chat 行能解析连接 preset（单连接直取 / `health_check_connection_id` 消歧）且 NULL 面取该 preset 声明的首个协议（多协议档案恒为 `chat_completions`）；授权实例行没有本地连接行（开通链只写 accounts 行，运行时投影到来源连接），不按本地连接解析——先递归解析来源账户，NULL 面继承来源协议，协议能力集取来源已解析的面能力集（来源缺失 / 不可解析 / 成环阻断）；面在九值内且与能力域一致，`ProtocolFaceModes` 非空，非空凭据信封可解密；失败清单（账户 ID + 分类 + 脱敏原因）非空即中止且不写账本。Apply 单事务：删旧四面 CHECK → `protocol_face` 回填（chat NULL → preset 首个声明协议；五域 → 能力域名 `video`/`audio`/`image`/`embedding`/`rerank`；实例 NULL → 继承来源）→ chat 账户 `account_endpoint_modes` 与凭据影子 `supported_endpoint_modes` 重写为所选协议的完整能力集（`ProtocolFaceModes(preset, face)`：多协议档案只保留所选协议的 mode，单协议档案保留 `message_token_counting` / `count_tokens` / `interactions` 等附属能力；授权实例行没有本地连接时 mode 段空跑，其凭据影子与自身检查形态拷贝同样按继承面的能力集收敛），检查形态不在集合内时回落该协议 SSE 形态 → 重建九值具名约束 `accounts_protocol_face_check` + `SET NOT NULL`；不触碰 `config_revision` / `dispatch_revision` / `updated_at`。`BusinessSchemaVersion` 升至 `business-postgres-gateway-v31`、`SchemaRevision=41`、`MinRequiredRevision=41`；fresh DDL 直接建 NOT NULL 九值 CHECK 目标形状。同批外部契约：创建载荷 `protocolFace` 为账户唯一协议（管理面与公开 API `/__aipublic__/account/add` 缺省取 preset 首个声明协议；非法 400「协议无效」）；导入导出协议升 v4（对话域账户行 `protocolFace` 必填，v3 及更早导入包整体拒绝），属破坏性外部契约，必须与 gateway/jobs/frontend 同批发布。升级后旧 revision 40 二进制把 NULL 读作全部面且不识别五域面值，不可启动，回退 = 恢复停写备份 + 旧二进制。这个版本没有新增/变更环境变量。**判据修正（[BUG-0378](../../docs/bug/问题-0378-升级postflight凭据影子判据窄于多协议写法致发布被拦.md)，随携带该修正的镜像发布时生效）**：多协议支持（revision 42 起）上线后该步骤现行实现不再把 mode 与影子重写为所选协议能力集——Apply 只删除 preset 词表外 mode、补齐测试协议面能力集（只增不删）、把越界影子改写为测试协议面能力集、检查形态回落；Verify（每次 `upgrade` 的 postflight 对全库复核）判据为「测试协议面能力集 ⊆ 影子 ⊆ 账户已声明 mode、测试协议 ∈ 连接 mode 派生的支持协议集合、连接 mode 属于 preset 词表、检查形态 ∈ 测试协议面能力集」，授权实例行（`protocol_face` / 检查形态为开通时拷贝）豁免来源支持集合要求。 采用 ImplVersion 2 的 Verify 判据。已到 41 的库由 `upgrade` 重求值，合规时 adopt，存在漂移时重跑幂等 Apply。
- **revision 42（通用中转供应商种子）**：`generic-vendor-seed`（加法、非 Destructive、非 RequiredBeforeStartup）——幂等 upsert `juhe_business.vendors` 的 `generic` 行（`code='generic'`、`name='通用中转'`、`enabled=1`），满足去供应商化后管理面新建账户缺省身份 `accounts.vendor_code='generic'` 的外键与供应商读取面；`Satisfied`/`Verify` 同源（行存在且启用），重复执行零差异写入。fresh 库由 `pgSeedProviders` 直接种入，空 schema 在 `Satisfied` 中按未满足处理、由 `Apply` 在建表后补种。无表结构变更、无数据迁移、无新增/变更 env；`SchemaRevision=42`、`MinRequiredRevision=42`，`--ensure-schema` 不推进账本、不能替代 `upgrade`。执行路径：库已在 41 时可用 `upgrade --phase=expand --online --backup-confirmed --secret ...` 在线执行（expand 仍要求备份确认与 secret，`--online` 免停写）；默认 `--phase=all` / `deploy.sh upgrade` 始终要求 `--stop-write-confirmed` + `--backup-confirmed`，停写窗执行同样正确。纯种子行对旧二进制向前兼容，但旧 revision 41 二进制会被启动门禁拒绝（库 revision 高于二进制认识值），回退 = 恢复升级前备份，或显式把 `schema_state.schema_revision` 降到 41 并确认 `min_readable_binary_revision` 不高于 41（默认 `--phase=all` 会把它抬到 42，必须一并降低）后回退镜像（generic 行保留不影响旧代码）。同批账户域契约见 `docs/plans/计划-20261201T173717314Z-账户去供应商化与多协议支持.md`。
- **revision 43（统计滚动累计前缀）**：`stats-usage-scope-prefix`（加法、非 Destructive、非 RequiredBeforeStartup）——新增 `juhe_stats.usage_scope_daily_prefix`（PK `system_account_id + scope_type + scope_id + stat_date`，每 scope 保留 35 天累计前缀）与 `usage_scope_daily_prefix_dirty`（PK `system_account_id + scope_type + scope_id`，含 `min_changed_date` / `generation`），以及 `idx_usage_scope_daily_prefix_end`（范围读锚点）、`idx_usage_scope_daily_prefix_date`（carry-forward/prune）、`idx_usage_scope_daily_prefix_dirty_changed`（脏 scope 按最早变更日领取）三条索引；纯加法 DDL、无数据步骤、无新增/变更 env。升级后、启动 gateway/jobs 前必须执行 `maintenance backfill-usage-scope-prefix --dsn "$JUHE_AI_POSTGRES_URL" --stop-write-confirmed`（`deploy.sh upgrade` 已内置，失败即中止发布）；命令在停写窗口内清空前缀并清理无未来日桶的今日及以前脏行后逐 scope 全量重建，失败可重跑（幂等），完成后执行完整性/漂移校验并以非零退出暴露缺口。`SchemaRevision=43`、`MinRequiredRevision=43`；旧 revision 42 二进制会因库 revision 更高被启动门禁拒绝。本批无数据步骤；回退旧 gateway 需把 `schema_state.schema_revision` 与 `min_readable_binary_revision` 都降到 42（两张前缀表保留不影响旧代码），或恢复升级前备份——默认 `--phase=all` 会把 minReadable 抬到 43，只降 schema_revision 仍会被启动门禁拒绝；旧 gateway 读日桶、jobs 可继续刷新前缀，不构成双读。
- **revision 44（旧范围窗口表退役 + rev41 ImplVersion 2）**：`usage-scope-range-retirement`（DDL-only 空号，无 schema_migrations 步骤）——`usage_scope_range_windows` 与空的 `usage_range_window_requests` 在读面切换到前缀（revision 43 批）并观察一个发布周期无运行时读方后整体退役：ensure DDL 删除 2 条 CREATE TABLE、7 条范围窗口索引与 5 条媒体 ALTER（`media-stats-pg-columns` 收敛为 11 表 × 5 列），新增 2 条 `DROP TABLE IF EXISTS`（Source `usage-scope-range-retirement`，破坏相执行，实际目标以 `print-destructive-targets` 输出为准）。settings 键 `usageHotWindowRefreshIntervalSeconds` 同批从种子/白名单/回退表/前端类型退场（孤儿行不可见、无需清理）；`usage-hot-window-refresh` registry 条目更新为 eliminated 记录。同批 revision 41 提升到 `ImplVersion=2` 且 `Satisfied` 扩为 Verify 同判据（[升级兼容与迁移账本设计](../../docs/functions/升级兼容与迁移账本设计.md) §7.4）：生产 rev41 已 adopt 的库在下次 `upgrade` 重求值——合规库即 adopt 更新 impl_version、影子漂移库重跑幂等 Apply 自愈；**`RequiredBeforeStartup` 破坏性步骤使 expand 相 blocked，本批发布必须在 `--phase=all` 停写窗口内一次执行**（原 `upgrade --phase=expand --online` 在线窗口关闭）。`SchemaRevision=44`、`MinRequiredRevision=44`，golden 语句总数 698→686（juhe_stats 239→227）。两表 DROP 不可回滚：回退 = 恢复停写备份；DROP 前旧二进制不读这两表仍可运行，默认 `--phase=all` 把 minReadable 抬到 44 后旧 revision 43 二进制被启动门禁拒绝。
- **revision 45（账户模型系列筛选与 vendor_code 列退役）**：`accounts-vendor-code-drop`（`Destructive=true` + `RequiredBeforeStartup=true` + `ImplVersion=1`，必须 `--phase=all` 停写窗口 + 可恢复备份）。Apply 单事务：DROP CONSTRAINT `accounts_vendor_driver_consistency_check` → `ALTER TABLE accounts DROP COLUMN vendor_code`（FK 随列删）→ 以 fresh 单源重装 `account-list-projection-pg-dirty-triggers` 语句组（删列后旧函数体 ROW() 比较引用 `vendor_code` 会让下一次账户 UPDATE 报 42703，rev39 同款；形状自适应语句按删列后形状安装 rev45 臂文本）；全部语句 IF EXISTS / CREATE OR REPLACE 幂等，重跑零变化；`Verify`（postflight）为三向复核：列不存在 + 一致性 CHECK 不存在 + dirty 触发器函数源码不含 `vendor_code`，比 `Satisfied` 的单列判据更严。fresh DDL accounts 建表同步删列、删 CHECK、删 FK，fresh 库直接得到终态形状。**两向都强制先升级后换二进制**：新写链不再写 `vendor_code`，新版二进制先于步骤启动会被 CHECK（`vendor_code IS NOT NULL`）拒绝 INSERT；旧版二进制在删列后因 contracts `business-postgres-gateway-v32` 清单 fail-fast——**旧版 gateway 在删列后无法启动，升级顺序不可颠倒**。`BusinessSchemaVersion` 升至 `business-postgres-gateway-v32`、`SchemaRevision=45`、`MinRequiredRevision=45`；无新增/变更 env。升级后旧 revision 44 二进制不可启动，回退 = 恢复停写备份 + 旧二进制。账户域契约（筛选 `modelPrefix`、读通道 `driverCode`、provider-counts 与排序键退役、写侧 `providerCode` 键保留）见 `docs/functions/账户列表模型系列筛选与vendor_code退役设计.md`。**rev45 定向备份覆盖（扩展，取代终审 K1 的零备份告警）**：rev45 的 DROP 位于升级步骤内、不在 ensure DDL 清单中；`upgradepipeline.Step.DestructiveTargets` 声明式登记步骤型 DROP 目标，`print-destructive-targets` 合并披露（ensure 清单 + 步骤声明），rev44 生产库上输出 `juhe_business accounts vendor_code` → deploy.sh 自动对 `accounts` 表做定向整表备份（列数据随表转储，`pg_restore -l` 核验）；`--dsn` 对列级目标改按 `information_schema.columns` 判列存在性（已删列库零目标，不再白备份整表）。仍可选 `JUHE_AI_DEPLOY_FULL_BACKUP=1` 全量加固；回退 = 恢复停写备份 + 旧二进制。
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
bash docker/single-server/deploy.sh all          # gateway + jobs + maintenance 一同发布（默认）
bash docker/single-server/deploy.sh gateway      # 单服务发布仅限 maintenance（见下方同批发布约束）
```

脚本固定执行：**部署配置预检**（先在服务器用生产 Compose 版本执行 `docker compose config -q`，校验 compose.yml/.env 插值与 `extra_hosts` 映射形式；失败即中止，尚未构建、未停容器）→ **前端漏发门禁**（见下）→ **无条件全量重编译**（不信任 `build/bin` 既有产物，防止 shared 模块修复后旧产物上线）→ 上传 → **md5 三点闭环校验**（本地新编译 = 服务器 build/bin = 容器内运行二进制）→ **部署配置同步**（compose.yml / Caddyfile / Dockerfile.runtime 与远端逐文件 md5 比对，漂移即自动 tar 上传并复核——远端 compose 资源契约不再依赖人工记忆补传）→ **迁移前置核验**（只读核验 `maintenance upgrade --dry-run`（新版 maintenance 镜像，设计 §11.3）：升级门禁未就绪（库落后/升级中断/需手工步骤）一律 blocked/3 立即中止并指引 `./deploy.sh upgrade`；maintenance 单独发布与 **`upgrade` 模式**除外——前者维护窗口先更镜像、后迁移，后者的唯一工作场景就是库落后，dry-run blocked 属预期，硬核验会让 upgrade 模式入口自死锁）→ `docker compose build` + `up -d`（maintenance 为一次性 CLI 只重建镜像不 up，`up -d` 会等其入口退出而挂起）→ 逐容器等待 healthy → 公网健康检查 → **发布后验证**（`verify-release.sh`，见下；含 gateway GOMEMLIMIT/mem_limit 内存限制断言）。任一环节失败立即退出并给出回滚提示——服务器侧 `docker compose build`/`up -d` 失败同样使发布立即中止（远端命令显式 pipefail，构建失败不会继续用旧镜像滚动更新）。**all 含 maintenance**：schema/seed 变更必须随发版落地——否则发布后 `--ensure-schema` 用旧清单"幂等成功"却漏建新表；ensure 后应核对 `StatementCount` 与本地清单期望一致。

**maintenance 单独发布**：只更新该 CLI 镜像，校验本地二进制、服务器产物与镜像内二进制 MD5 一致。镜像校验通过 `compose run --no-deps --entrypoint md5sum` 完成，不执行 maintenance 业务入口，也不启动 gateway/jobs；此次目标没有常驻进程，因此不执行迁移前置核验（维护窗口的既定顺序就是先更 CLI 镜像、后跑迁移，门禁未就绪属预期）、公网健康检查或 `verify-release.sh`。这允许 jobs 保持停止直到回填完成。恢复新版 gateway/jobs 的发布仍必须通过原有健康与 spool/drain 验证；镜像校验失败立即中止，不启动写者。

**有状态服务定义变化时先处理存量容器。** `postgres` 的 `stop_grace_period` 为 `120s`，覆盖慢盘上的关停检查点。旧容器首次切换仍使用原宽限。`deploy.sh` 中带 `--no-deps` 的独立预检不会重建依赖，但实际升级的 `compose run` 与常规 `up -d gateway jobs` 可能连带重建 PostgreSQL、Redis 等依赖。普通发布前先按[部署指南 §9](../../docs/deploy/部署指南.md#9-日常更新与升级)在维护窗口单独同步目标配置，备份、导出日志并停写，以 `docker stop -t 120 juhe-ai-postgres` 停旧库。确认干净退出后单独重建，核实健康、`StopTimeout=120` 及两条路径均不再重建数据库。异常时中止。其他有状态服务定义变化也须先按各自备份与停机要求单独处理。

**gateway 与 jobs 必须同批发布、同批回滚**：两者二进制源自同一 shared 包构建，发布一律走 `./deploy.sh all`（回滚同样整体回上一版 build/），禁止只发布或只回滚其中之一。账户余额锁语义版本（3d3ab1e32+）落地后尤其如此——「新 gateway + 旧 jobs」混跑期间，旧 jobs 的账户租约接管分支会抢占 gateway 手动刷新在途的账户租约，导致手动刷新 500。**有 schema 迁移的批次（如 revision 50/51）按停写窗口 `deploy.sh upgrade` 序列执行，回滚恢复发布前全量备份 + 旧镜像，不可仅回退 `build/`。**

**前端发布门禁（deploy.sh 第 [0/6] 步，仅在发布包含 gateway 时执行）**：`Dockerfile.runtime` 通过 `COPY build/frontend-dist` 打包前端。必须在构建镜像前确认前端产物与源文件一致。

- **判据**：读取线上正在服务的前端版本（gateway 容器内 `/app/frontend/dist/build-info.json` 的 `buildId`），与本地 `frontend/` 做差异比对——线上版本以来已提交的差异、已跟踪文件的未提交修改、未跟踪新文件三段并集。任一非空即判定"前端有改动"。读取失败或该 commit 在本地仓库不存在时直接中止发布（版本未知不得放行）。
- **有改动时自动补齐**：`pnpm build`（产物 `buildId` 必须等于当前 HEAD，且构建期间不得再有前端源文件改动写入，否则中止；`frontend/tsconfig.tsbuildinfo` 为 vue-tsc 增量构建缓存（gitignored 构建产物），不计入“源文件改动”判定——首次触发误报修复）→ 服务器旧目录备份为 `build/frontend-dist.bak-<时间戳>` → 上传 → 服务器产物 `buildId` 复核。新前端随本次 gateway 镜像重建生效，发布后额外校验容器内前端 `buildId` 与 HEAD 一致，防止"目录更新了但镜像没重烤"。
- **无改动时**：沿用服务器现有前端产物，不重建。`jobs` / `maintenance` 单独发布不触碰前端，不执行本门禁。
- 前置：`frontend/node_modules` 必须已安装（缺失即中止并提示 `pnpm install`）。回滚前端 = 恢复服务器 `frontend-dist.bak-*` 后重新 `docker compose build gateway && docker compose up -d gateway`。

手动流程（等价于脚本内部步骤，仅排障时用）：构建（见上节命令）→ 上传 `build/` 与配置三件（compose.yml / Caddyfile / Dockerfile.runtime，脚本发布时自动同步）→ `docker compose build gateway jobs maintenance` → `docker compose up -d`。**手动流程不含前端漏发门禁**，发布前必须自行确认 `frontend/` 相对线上前端版本无差异，或已重新 `pnpm build` 并上传 `build/frontend-dist`；也**不含迁移前置核验**——新版启动门禁涉及的迁移（capability domain / 调度偏好）必须先按下文维护窗口完成，否则 `up -d` 后新版进程 fail-fast 循环。存量库上的 `--ensure-schema` / seed **必须在停写窗口内、拉起前执行**（`deploy.sh upgrade` 已按此顺序内置账本 upgrade；ensure 尾部还含 `usage_records` 分区 reloptions 幂等回填，其 ALTER 为 AccessExclusiveLock 元数据锁，同样只在停写窗内执行）；发布后勿在写者运行时补跑，漂移核验用只读 `upgrade --dry-run` 或 `/health` 的 `schemaRevision`。ensure 可能执行破坏性 DROP TABLE。先用新版 maintenance 的 `print-destructive-targets --dsn` 核对实际目标，停写并验证可恢复备份后再执行。回滚（无 schema 变更的普通批次）= 上传上一个版本的 build/ 并重新 build+up；**revision 50–52 等破坏性迁移批次不适用本手动流程：必须停写 + `JUHE_AI_DEPLOY_FULL_BACKUP=1` 全量备份 + `deploy.sh upgrade`（或等价手工 `--phase=all`），回滚 = 恢复发布前全量备份 + 旧镜像，不可仅回退 build/ 或镜像**。

**发布后验证（`verify-release.sh`，deploy.sh 第 [6/6] 步自动上传并在服务器运行；也可手动 `cd /opt/juhe-ai && bash verify-release.sh`）**。强制断言（无凭据）：gateway 容器 env 含 `GOMEMLIMIT` 且 `mem_limit` 非 0（BUG-0313，双限缺一会让流量高峰 RSS 无封顶膨胀拖死整机，只断言已配置、不锁定数值）。容器内端口拓扑：3000=业务链路（`/v1/*`），3306=health+metrics 专用（无 `/v1` 路由）；gateway 3306 / jobs 3305 已宿主回环发布供 Prometheus 抓取（见"拓扑"节与 `monitoring/README.md`）。发布后冒核（生产机宿主执行）：`curl -sf http://127.0.0.1:3306/__aisys__/metrics | head -n 5` 与 `curl -sf http://127.0.0.1:3305/health`。真实请求受上游实时可用性影响，不作为发布门禁。发布后通过 `audit_logs` 和 `usage_records` 的新增行核验字段。

**模型质量检测数据库约束**：业务库和 J3b 的 CHECK 分属两条迁移通道。适用时须分别执行和核验，存量库在停写并验证备份后操作。
1. `maintenance --ensure-schema`（业务库，例行幂等）：迁移 `model_quality_schedules.interval_minutes`（`10..10080` → `1..10080`，对应定时检查间隔下限放宽到 1 分钟）。实现方式：ensure-schema 内用 DO 块替换约束。
2. `maintenance --apply-j3b-model-check-postgres`（j3b 库，读 `--dsn`，幂等可重入，与 ensure-schema 相互独立）：迁移 `juhe_j3b.model_check_runs.trigger_kind`（取值域加 `schedule_now`，计划立即执行）。`--ensure-schema` 不包含该迁移；未执行时存量三值 CHECK 不变，首个 `schedule_now` run 插入会因 CHECK 约束写入失败（用户侧表现为"已发起"后静默无记录）。

升级后验证（PG，`docker compose exec postgres psql -U juhe_ai juhe_ai`）：

```sql
-- interval_minutes 相关约束定义应显示 PG 规范化形态 ((interval_minutes >= 1) AND (interval_minutes <= 10080))
SELECT conname, pg_get_constraintdef(oid) FROM pg_constraint
 WHERE conrelid = 'juhe_business.model_quality_schedules'::regclass;
-- trigger_kind 约束应包含 schedule_now
SELECT pg_get_constraintdef(oid) FROM pg_constraint
 WHERE conrelid = 'juhe_j3b.model_check_runs'::regclass
   AND pg_get_constraintdef(oid) LIKE '%trigger_kind%';
```

也可直接经管理面创建/编辑一条 `intervalMinutes=5` 的定时检查计划做写入面验证（管理面写入下限自 BUG-0309 起为 5 分钟；DB CHECK 约束仍放宽到 1..10080，1 仅存量兼容——存量 `intervalMinutes=1` 计划照常运行，新建/编辑一律不得低于 5）。回滚提示：约束放宽向后兼容（旧二进制接受的取值是新约束的子集），回滚上一版二进制时**无需回滚约束**，直接按常规流程回滚即可。

**成功成本历史回填维护窗口（一次性命令）**：`--ensure-schema` 不再回填六表 success_cost_usd。必须先停 jobs 写者，保持停写直到回填完成；迁移前禁止用 `deploy.sh all/jobs` 启动新版 jobs。gateway 可持续将用量交付持久 spool，已落盘记录在 jobs 恢复后追平；进程内尚未落盘记录仍受原有优雅停机/崩溃边界约束，不能承诺进程崩溃时零丢失。窗口只运行一个回填实例，并避开 04:00–07:00 备份窗口。

```sh
cd /opt/juhe-ai
# 1) 目标服务器先停聚合/扣减/清理写者；完成本次数据库备份
docker compose stop jobs
# 2) 本机构建发布新版 maintenance（deploy.sh maintenance，只更新镜像，不启动 jobs）
# 回到目标服务器 /opt/juhe-ai，用宿主 .env 的应用 DSN，先 ensure 建 marker
docker compose --profile tool run --rm maintenance --ensure-schema --dsn "$JUHE_AI_POSTGRES_URL"
# 3) 只读预检；行数以实际报告为准，不预设零
docker compose --profile tool run --rm maintenance --apply-success-cost-backfill --dry-run --dsn "$JUHE_AI_POSTGRES_URL"
# 4) 一次性回填（stdout 单行 JSON 报告六表批数/命中行数；重复执行零批秒完）
docker compose --profile tool run --rm maintenance --apply-success-cost-backfill --dsn "$JUHE_AI_POSTGRES_URL"
# 5) 先复核六行全 done；再执行一次命令，应零批完成
docker compose exec postgres psql -U juhe_ai juhe_ai -c "SELECT table_name, status FROM juhe_stats.backfill_progress;"
# 6) 本机再按发布流程更新 gateway/jobs（deploy.sh all），确认 jobs 为新版健康容器
# 若本版还有其他前置迁移，先完成对应迁移，再恢复新版 jobs；随后检查 spool 追平
```

回退旧二进制可保留 marker 表，但旧版仍会执行原全表回填，性能问题会恢复；旧 jobs 的扣减也可能重新产生待补行。经历旧写者运行后再次升级，须先停 jobs 并备份，在窗口将六目标 marker 重置为 `status='running', cursor_json='{}'`，然后完整回填和核验，最后启动新版 jobs。重置只针对本子命令的六个 `usage_stats_*` 目标，不删除 marker 表或其他状态。

```sql
UPDATE juhe_stats.backfill_progress SET status='running', cursor_json='{}', updated_at=CURRENT_TIMESTAMP::text
WHERE table_name IN ('usage_stats_totals','usage_stats_minute','usage_stats_hourly','usage_stats_daily','usage_stats_weekly','usage_stats_monthly');
```

**存量库 provider 字段只读核验**：下列查询应返回 0 行。若仍有残留，先核对升级基线，现行 ensure 不会删除这些列。

```sh
cd /opt/juhe-ai
docker compose exec postgres psql -U juhe_ai -d juhe_ai -c "SELECT table_schema, table_name, column_name FROM information_schema.columns WHERE (table_schema='juhe_codex_context' AND column_name='provider_code') OR (table_schema='juhe_business' AND column_name IN ('provider_code','provider_protocol_profile_id') AND table_name IN ('account_list_availability_projections','account_list_availability_projection_index')) OR (table_schema='juhe_business' AND column_name IN ('provider_code','provider_protocol_profile_id') AND table_name IN ('account_test_tasks','media_jobs'));"
#   account_test_tasks 和 media_jobs 同时核验 provider_protocol_profile_id 与 provider_code，期望均为 0 行。
```

行为核验（可选）：受理一条媒体任务后，`/v1/video/generations/{task_id}` 与管理面 `providerCode` 应显 vendor 值（gpt 账户为 `"gpt"`）。回滚前须恢复旧二进制依赖的列和数据。

**账户能力域迁移维护窗口（AI 账户能力域拆分 M1，一次性赋域；M2 升级沿用同一停写窗口）**：`--ensure-schema` 只对存量库幂等补 `accounts.capability_domain` 列，不赋域；赋域必须在停写窗口按下述序列执行（顺序契约：**先停写、完成并验证可恢复备份，再在窗口内跑 ensure 与迁移并核验通过，最后启动依赖该列的新版 gateway/jobs**——新版启动对该列做只读形状校验，缺列 / 形状不符 fail-fast，且 M2 起还要求阶段记录已封存 `m2_finalized`；停写不能用"低峰"或未观察到请求代替；窗口前置：服务器 maintenance 镜像已含本迁移命令，本机 `deploy.sh maintenance` 只更镜像、不启动写者）：

```sh
cd /opt/juhe-ai
# 1) 停写窗口第一步：停止旧版写者（schema 变更与迁移一律不在写者运行时执行）
docker compose stop gateway jobs
# 2) 完成并验证可恢复备份（必须先于 ensure：ensure 之后才备份，备份就失去了回滚价值）
# 3) 例行 ensure-schema（幂等补列 + 形状校验；只加列不赋域）
docker compose run --rm maintenance --ensure-schema --dsn "$JUHE_AI_POSTGRES_URL"
# 4) 只读预检（可选；域列尚不存在时也允许执行，报告预计赋域账户数）
docker compose run --rm maintenance --verify-account-capability-domain --account-capability-domain-stage=m1 --account-capability-domain-check=preflight --dsn "$JUHE_AI_POSTGRES_URL"
# 5) 执行迁移（--node-stopped --go-stopped --backup-confirmed 三确认缺一拒绝；分批事务写域列、被裁剪行的凭据声明与阶段记录，报告列明被裁值与建议归属域；失败清单非空零写入 exit 3，保持停写修复后同阶段重跑）
docker compose run --rm maintenance --migrate-account-capability-domain --account-capability-domain-stage=m1 --node-stopped --go-stopped --backup-confirmed --dsn "$JUHE_AI_POSTGRES_URL"
# 6) 停写核验（要求域列存在、全表域值合法、授权实例与源账户域一致、失败清单清零）
docker compose run --rm maintenance --verify-account-capability-domain --account-capability-domain-stage=m1 --account-capability-domain-check=postflight --dsn "$JUHE_AI_POSTGRES_URL"
# 7) 核验通过后才启动新版 gateway/jobs，恢复写入
docker compose start gateway jobs
```

阶段记录存 `global_settings` key `account_capability_domain_migration`，已 `m1_complete` 的重复执行只报告完成、不再重算；失败清单非空不得上线（部分成功不满足上线门禁）。迁移报告含声明裁剪明细（账户 × 被裁值 × 建议归属域）：被裁能力需由操作者同凭据另建归属域账户承接，未承接前该能力无候选账户。**M2 切换（升级 M2 版本前，同一停写窗口）**：M1 步骤 5/6 完成后，在同一停写窗口继续执行 `docker compose run --rm maintenance --migrate-account-capability-domain --account-capability-domain-stage=m2-cutover --node-stopped --go-stopped --backup-confirmed ...`（停写全量重算）并以 `--account-capability-domain-check=postflight` 核验，通过后才启动新版 gateway/jobs——M2 版启动门禁要求已封存 `m2_finalized`；全新空库由 `--ensure-schema` 自动封存，非空库一律不自动写记录。回滚 = 上传上一版 build/ 重新 build+up（加式列与阶段记录保留，回滚保留 `m2_finalized`，旧代码不读；不执行删列）。若迁移已裁剪混合声明行，回滚不恢复被裁值（凭据已收敛域内），被裁能力需按报告另建归属域账户承接。契约见 docs/plans/计划-20261011T141004000Z-AI账户能力域拆分.md。

**调度偏好迁移维护窗口（调度偏好独立实体 P2；P1 建表与 P2 迁移同一停写窗口）**：新版 gateway/jobs 启动对 `scheduling_preferences` 表形状 / `api_keys.scheduling_preference_id` 绑定列 / 内置行 `schpref-builtin-chat-cost-first` 做只读校验，并**要求 `global_settings` key `scheduling_preferences_migration` 已完成（`stage=completed`）**——任一不符 fail-fast，错误信息给出 `juhe-ai-maintenance --ensure-schema` 与 `juhe-ai-maintenance --migrate-scheduling-preferences`（三确认门禁）运维动作。升级顺序（在 M1/M2 能力域窗口之后、启动新版 gateway/jobs 之前；窗口前置：服务器 maintenance 镜像已含本迁移命令，本机 `deploy.sh maintenance` 只更镜像、不启动写者）。**停写与备份必须先于 ensure**，以免破坏性 DDL 打断旧写者，或使备份失去回滚价值。

```bash
# 1) 停写窗口第一步：停 gateway/jobs（schema 变更与迁移一律不在写者运行时执行）
docker compose stop gateway jobs
# 2) 完成并验证可恢复备份（先于 ensure，保住 P1 回滚价值）
# 3) 执行 ensure-schema，建表、补列并补种内置行，核对预检披露的破坏性目标
docker compose run --rm maintenance --ensure-schema --dsn "$JUHE_AI_POSTGRES_URL"
# 4) 预检（只读报告，退出码恒 0；Blocking>0 表示存在阻断迁移的坏数据，先修复）
docker compose run --rm maintenance --verify-scheduling-preferences --scheduling-preferences-check=preflight --dsn "$JUHE_AI_POSTGRES_URL"
# 5) 迁移（三确认门禁缺一 exit 2；失败清单非空零写入 exit 3，不得上线；断点恢复=同命令重跑）
docker compose run --rm maintenance --migrate-scheduling-preferences --node-stopped --go-stopped --backup-confirmed --dsn "$JUHE_AI_POSTGRES_URL"
# 6) 完成态核验（未就绪 exit 3）
docker compose run --rm maintenance --verify-scheduling-preferences --scheduling-preferences-check=postflight --dsn "$JUHE_AI_POSTGRES_URL"
# 7) 核验通过后才启动新版 gateway/jobs，恢复写入
docker compose start gateway jobs
```

行为要点：`speed_first` 且带有效配置的策略生成等值偏好（name=`{策略名}·速度优先`，owner 内重名自动加序号 `-2/-3`）；`cost_first`/缺省策略不建偏好（NULL 普通 Key 回填内置 ID）；**仅更新 `scheduling_preference_id IS NULL AND purpose='general'` 的 Key**；显式绑定 Key 一律不动，chat Key 不回填（绑定列恒 NULL）；存量 studio Key 在退场清理命令（`--apply-studio-retirement`）执行前保留——迁移排除、绑定列恒 NULL，报告单独计数 `apiKeysStudioExcluded`，清理命令执行后随退场删除；`route_strategies.config_json` 只读不回写（回滚 oracle）；速度运行态不迁移（降级 TTL 与慢样本停写后瞬态自愈，属明示行为变化）。全新空库由 `--seed` 链自动封存完成记录（counts 全零），存量库一律由上述迁移命令写记录；已 `completed` 的重复执行只报告完成。升级后验证（PG）：`SELECT id, name, chat_mode, built_in FROM juhe_business.scheduling_preferences WHERE id = 'schpref-builtin-chat-cost-first';` 应返回一行 `默认调度偏好 / cost_first / 1`（v2 起 8 列无 `enabled`，期望名随 v2 更名）；`SELECT COUNT(*) FROM juhe_business.api_keys WHERE scheduling_preference_id IS NULL AND purpose = 'general';` 应为 0；`SELECT value_json FROM juhe_business.global_settings WHERE key = 'scheduling_preferences_migration';` 的 `stage` 应为 `completed`。**回滚到需要 `enabled` 的旧二进制时**，若表中没有该列，**不能仅换二进制重新 build+up**——P1 旧代码对 `scheduling_preferences` 做 9 列形状校验并读写 `enabled` 列，删列后旧二进制启动即失败。回滚须二选一：恢复迁移前备份，或手工补列后回滚——`ALTER TABLE juhe_business.scheduling_preferences ADD COLUMN IF NOT EXISTS enabled integer NOT NULL DEFAULT 1;`（`integer NOT NULL DEFAULT 1`，0/1 整数承载布尔语义，非 PG `boolean`；补列值恒 1 与 P1 种子 DEFAULT 一致，无数据损失）。契约见 docs/functions/接口契约与权限矩阵.md「调度偏好」章。

**studio 退场清理维护窗口（一次性命令）**：`--ensure-schema` 不负责清理 studio 遗留对象（studio 四表已从建表清单移除、`idx_api_keys_studio_purpose_unique` 不在创建清单）；存量库的 studio 遗留——4 张 studio 表（`studio_assets` / `studio_tasks` / `studio_operations` / `studio_user_asset_usage`）、`api_keys` 中 `purpose='studio'` 的 Key 行与 `studio_domains_json` 列、遗留索引 `idx_api_keys_studio_purpose_unique`——由一次性显式命令统一清理：

```sh
cd /opt/juhe-ai
# 1) 停写窗口：停 gateway/jobs，完成并验证可恢复备份（回滚唯一依赖就是该备份——
#    清理动作不可逆，普通 ensure 不执行该清理）
docker compose stop gateway jobs
# 2) 显式退场清理（--node-stopped --go-stopped --backup-confirmed 三确认缺一拒绝；
#    完成后 stdout 报告执行前/后的对象计数；若 studio Key 仍关联 OpenAI-compatible
#    文件或向量资源，会在任何写入前拒绝并在 stderr 给出计数。命令清理 4 张 studio
#    表 + purpose='studio' Key 行 + studio_domains_json 列 + 遗留索引；幂等可重入）
docker compose run --rm maintenance --apply-studio-retirement --node-stopped --go-stopped --backup-confirmed --dsn "$JUHE_AI_POSTGRES_URL"
# 3) 命令成功后核对执行报告，再启动新版 gateway/jobs
docker compose start gateway jobs
```

窗口纪律与能力域/调度偏好窗口相同：先停写、后备份、再执行。命令会在写入前统计 studio Key 和其关联的 OpenAI-compatible files、vector stores、vector store files、chunks；关联资源任一非零即拒绝清理，先由维护者迁移或单独处理这些资源，再重试。因 stdout 报告在执行后输出，其中 preflight 字段是执行前计数，可供留档但不是 dry-run 审批材料。命令由多个幂等语句组成，不是全命令原子事务；中途失败后可在修复原因后重跑收敛，无法原地回滚的删除仍只能恢复发布前备份。

`purpose` CHECK 在清理前允许保留历史形状：新库三值，ensure 会把旧二值扩为三值。应用写路径已拒绝新建 studio Key，显式清理后 studio Key 行随之删除。回滚 = 恢复发布前备份。

**退役监控表清退维护窗口（一次性命令）**：系统指标统计与表监控子系统下线后，12 张退役监控表由一次性显式命令 `--drop-retired-monitoring-tables` 幂等清退（探测 + `DROP TABLE IF EXISTS`）：统计库 9 张（`system_metrics_*` / `process_event_loop_*` 6 张 + `go_runtime_metrics_*` 3 张）+ 表监控库 3 张（`database_storage_snapshots`、`table_storage_snapshots`、`table_monitor_owner_leases`）。命令本身不负责停进程，三确认门禁缺一拒绝（exit 2）；退出码 0 含重跑的「只报告已清退」，1 为运行失败（任一表失败或目标库不可达，stdout 报告始终列出已成功与已缺席清单）。

```sh
cd /opt/juhe-ai
# 1) 停写窗口：停 gateway/jobs，完成并验证可恢复备份（DROP 不可逆，
#    无备份表可回填，回滚唯一路径是整体恢复该备份）
docker compose stop gateway jobs
# 2) 清退（--node-stopped --go-stopped --backup-confirmed 三确认缺一拒绝；
#    PG 单 --dsn 覆盖 juhe_stats schema 全部 12 张，历史独立 metrics 库
#    以该库为 --dsn 重跑本命令即可，缺席表是良性 no-op；幂等可重入）
docker compose run --rm maintenance --drop-retired-monitoring-tables --node-stopped --go-stopped --backup-confirmed --dsn "$JUHE_AI_POSTGRES_URL"
# 3) 命令成功后核对 stdout 报告，再启动 gateway/jobs
docker compose start gateway jobs
```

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
- 本地发布机 `docker/single-server/.env`（gitignore，不入库）：须含 `JUHE_AI_DEPLOY_SERVER=<user>@<服务器IP>`——`deploy.sh` 的 ssh 目标，环境变量同名导出优先，`.env` 次之，均缺时脚本 fail-fast 并提示取值位置。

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
