# Linux 直跑（systemd / 裸进程）差异

> 生产形态是 [部署指南](../部署指南.md) 的 Docker Compose；本页只说明**不用 Docker、直接在 Linux 上跑三个 Go 二进制**时的差异与等价操作。通用步骤（构建、配置、验证、升级、备份）以部署指南为准。

当前交付要求 schema revision 48（2026-12-15，T344）。`SchemaRevision` 和 `MinRequiredRevision` 均为 48，业务契约为 `business-postgres-gateway-v34`。本次只增加可空列 `juhe_business.accounts.deleted_data_cleared_at`、待清敏部分索引 `idx_accounts_deleted_redaction_pending` 和手动测试账户索引 `idx_account_test_tasks_account_id`，不回填历史用量。

升级前停写，停止旧 jobs 并等待在途任务退出。按既有备份策略核对恢复范围。核心业务备份不包含用量与统计。若回退时也要恢复这些历史，需经授权在停写窗口单独完成并核验包含历史的全量备份。

先执行新版 `juhe-ai-maintenance upgrade`（默认 `--phase=all`），确认 `schema_revision` 和 `min_readable_binary_revision` 均为 48。先启动新版 jobs，再启动新版 gateway。即使只执行 `--phase=expand` 也不得混跑旧 jobs。已软删且满一个月的账户从新版任务首轮起分批清除凭据和运行配置。核对成功数、失败目标和待清敏数量，旧消息只应移除任务标记。清敏后无法从当前库恢复凭据。优先向前修复。如需回退数据库，停写后按恢复范围使用升级前备份，并保持旧 jobs 停止，直到可部署遵循 T344 的版本。旧 jobs 会再次按旧规则清除历史，恢复备份无法阻止这种行为。

此前 revision 47 新增 `juhe_business.account_families` 与 `accounts.family_id`（父子账户容器，纯加法 DDL，`business-postgres-gateway-v33`）；revision 46 为账户内多 Key 运行态两表退役批，DDL-only 空号；revision 45 为 2026-12-08 账户模型系列筛选与 vendor_code 退役批 `accounts-vendor-code-drop`：`Destructive=true` + `RequiredBeforeStartup=true`，必须 `--phase=all` 停写窗口 + 可恢复备份，单事务 DROP CONSTRAINT `accounts_vendor_driver_consistency_check` → DROP COLUMN `accounts.vendor_code` → 重装账户列表投影 dirty 触发器语句组，contracts 升至 `business-postgres-gateway-v32`——**先 `maintenance upgrade` 后换二进制：旧版 gateway 在删列后因 contracts 清单 fail-fast 无法启动**；revision 44 为旧范围窗口表退役 DDL-only 空号批；revision 43 为统计滚动累计前缀批，`upgrade` 后、启动 gateway/jobs 前必须执行 `backfill-usage-scope-prefix --stop-write-confirmed`；revision 42 为通用中转供应商种子 `generic-vendor-seed`：幂等种入 `vendors.generic` 行，纯加法、可在线执行，无需停写或 `--stop-write-confirmed`；revision 41 为账户协议单选与协议全名批，`Destructive` + `RequiredBeforeStartup`，生产已升级；revision 40 为账户协议面选择改造加法列，库在 39 时同窗顺带补列；`--ensure-schema` 只幂等补列、不推进升级账本，不能替代 `upgrade`）。revision 45 升级后旧 revision 44 二进制不可启动，回退 = 恢复停写备份 + 旧二进制。revision 37 仍是前置基线：生产必须先以独立窗口完成 revision 27-36 并验证到 36，再做 revision 37（账户连接器迁移：停写前 `migrate-account-connector --dry-run` 产出 manifest，`upgrade --manifest-in` 消费；不得与 27-36 同窗口叠加）；revision 38 完成协议身份收敛；revision 39 为 OAuth 账户退场与协议单选改造（Destructive + RequiredBeforeStartup），必须停写 + 可恢复备份，`upgrade` 在写账本前零写入硬校验非 `api_key` 账户、OAuth 三列残留与 `glm_coding_openai_v1` 连接行计数，任一非零即中止。升级后旧 revision 38 二进制不可启动，回退 = 恢复停写备份 + 旧二进制。直跑形态将成片归档保存在 PostgreSQL。每个进行中的 ZIP 导出在 gateway 系统临时目录最多占用 1 GiB 加 16 MiB。**rev45 定向备份覆盖（2026-12-08 扩展，取代终审 K1 的零备份告警）**：rev45 的 DROP 位于升级步骤内、不在 ensure DDL 清单中；2026-12-08 起 `upgradepipeline.Step.DestructiveTargets` 声明式登记步骤型 DROP 目标，`print-destructive-targets` 合并披露（ensure 清单 + 步骤声明），rev44 生产库上输出 `juhe_business accounts vendor_code` → deploy.sh 自动对 `accounts` 表做定向整表备份（列数据随表转储，`pg_restore -l` 核验）；`--dsn` 对列级目标改按 `information_schema.columns` 判列存在性（已删列库零目标，不再白备份整表）。仍可选 `JUHE_AI_DEPLOY_FULL_BACKUP=1` 全量加固；回退 = 恢复停写备份 + 旧二进制。

## 1. 适用与边界

- 适用：单机 systemd / 裸进程部署，自备 PostgreSQL 与 Redis。
- Compose 为 PostgreSQL 配置的 120 秒停止宽限不作用于直跑。自管数据库时在服务管理器核对等效停机预算，维护前备份并导出日志、停写，等待旧实例干净退出，启动后确认数据库健康再恢复写入。强杀或异常退出时中止升级，详见[部署指南 §9](../部署指南.md#9-日常更新与升级)。
- 不适用：Windows/macOS 直跑（发布包支持，但本文只写 Linux systemd 形态）。
- 不再支持 SQLite / 内存模式：`--dsn` 是 maintenance 的唯一存储形态，`--driver` / `--paths` 已删除。

## 2. 进程与目录

三个二进制：

| 二进制 | 角色 |
| --- | --- |
| `juhe-ai-gateway` | 管理面 + `/v1` 网关 |
| `juhe-ai-jobs` | 后台任务 / 探针 / 统计 / retention |
| `juhe-ai-maintenance` | 一次性 CLI（schema、seed、upgrade、迁移、核验） |

**cwd 契约（必须）**：gateway/jobs 的 `data/`、gateway 的 `logs/` 等相对路径以进程 cwd 为基准。systemd 必须设置 `WorkingDirectory=` 到含 `data/` 的目录，或显式配置 `JUHE_AI_DATA_DIR`（gateway/jobs）或 `JUHE_AI_LOG_DIR`（gateway）绝对路径；否则写入 systemd 临时工作目录，进程重建即丢数据。用量记录自 2026-11-09 T188 起由 gateway 直投 PG，不再依赖 gateway↔jobs 目录同源。

## 3. systemd 单元示例

`/etc/systemd/system/juhe-ai-gateway.service`：

```ini
[Unit]
Description=juhe-ai gateway
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=app
Group=app
WorkingDirectory=/opt/juhe-ai/run
EnvironmentFile=/opt/juhe-ai/.env
ExecStart=/opt/juhe-ai/bin/juhe-ai-gateway
Restart=always
RestartSec=3
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
```

`/etc/systemd/system/juhe-ai-jobs.service` 同理（`ExecStart=/opt/juhe-ai/bin/juhe-ai-jobs`）。两个单元必须使用同一个 `WorkingDirectory` / `JUHE_AI_DATA_DIR`。

首次启用：

```sh
groupadd --gid 1000 app 2>/dev/null || true
useradd --uid 1000 --gid 1000 --home /opt/juhe-ai/run --shell /usr/sbin/nologin app 2>/dev/null || true
mkdir -p /opt/juhe-ai/{bin,run/data,run/logs,backup}
chown -R 1000:1000 /opt/juhe-ai/run
systemctl daemon-reload
systemctl enable --now juhe-ai-gateway juhe-ai-jobs
```

> 若机器上 UID/GID 1000 已被占用，改成实际服务用户并在 `.env`/单元中统一；关键是 gateway/jobs 对 `data/` 的读写权限一致。

## 4. 配置

- `.env` 变量与 Docker 形态同源（见[配置参考](../config/README.md)）；区别是连接串指向**真实 PG/Redis 地址**而不是容器名，三个进程启动时自动设置 `PGAPPNAME`（慢 SQL 归因用），不需要也不应在 URL 内写 `application_name`。
- `JUHE_AI_HOST` / `JUHE_AI_PORT` 默认 `127.0.0.1:3000`；对外暴露需在前面放 Caddy/Nginx（见 [https](../https/README.md)）。
- `JUHE_AI_FRONTEND_DIST_PATH` 指向前端 `dist` 绝对路径（不配则不挂管理 SPA）。
- `JUHE_AI_LOG_DIR` 指向 gateway 本地 JSONL 日志目录；F1 jobs 运行日志索引器已于 2026-11-09 退役，jobs 不再读取该目录。
- 直跑形态没有内置 Caddy：HSTS 必须由前置反代（Caddy/Nginx）提供，等价 `Strict-Transport-Security: max-age=31536000`（不要贸然加 `includeSubDomains`）；compose 的 `read_only`/`cap_drop` 容器基线不适用，需用 systemd 沙箱或主机加固替代。
- 应用层请求体上限与 `ReadTimeout`（主监听默认 10 分钟、J3b 管理别名 5 分钟、健康监听 30 秒；64MiB 图片/音频车道路由在监听层延长到 30 分钟，最多 8 个并发，超出 503；原 `/v1/files` 60 分钟车道随 2026-11-09 openai-compatible files 本地运行时退役删除）在直跑形态同样生效，不依赖 Docker。

## 5. 首次初始化（直跑）

```sh
cd /opt/juhe-ai/run
set -a && . ./.env && set +a

# 1) 全新库：upgrade 会执行 ensure-schema + seed + 全部迁移，并推进账本
/opt/juhe-ai/bin/juhe-ai-maintenance upgrade \
  --dsn "$JUHE_AI_POSTGRES_URL" --secret "$JUHE_AI_SECRET" \
  --stop-write-confirmed --backup-confirmed </dev/null

# 2) J3b 账户电路运行态索引基线（gateway 启动硬性要求 ready）
/opt/juhe-ai/bin/juhe-ai-gateway -init-account-circuit-runtime-index

# 3) 启动
systemctl start juhe-ai-gateway juhe-ai-jobs
```

已有库升级：

```sh
# revision 37 前置（停写前紧贴执行；只读，仅写 manifest）：账户连接器 dry-run。
# 要求库已在 revision 36——低于 36 时必须先把 revision 27-36 作为独立窗口完成并
# 验证到 36，不得与 revision 37 同窗口叠加。连续两次 manifest 应字节一致。
/opt/juhe-ai/bin/juhe-ai-maintenance migrate-account-connector --dry-run \
  --manifest-out /opt/juhe-ai/data/account-connector-$(date +%Y%m%d-%H%M).json \
  --dsn "$JUHE_AI_POSTGRES_URL" </dev/null
# blockingCount>0 时按 items 逐项决策（map_to/set_prefix/add_exact_anchor/discard/
# keep_existing/replace_target），处置完再停写；停写前发生账户/目录配置写必须重跑。
# exit 3 = 库已是新形状（典型为上次 Apply 后账本/schema_state 未推进的中断）：
# 账本 revision 37 为 none/applied 时跳过 manifest，直接 upgrade 由 Satisfied 判定
# adopt；账本仍为 running（Apply 后 Verify 未收尾）时先修复数据契约违规，不得跳过。
systemctl stop juhe-ai-gateway juhe-ai-jobs
# 备份并验证可恢复（pg_dump -Fc + pg_restore -l）
# revision 22 可选只读盘点：核对 needsReview/queueOverflow/imageLane 后再 upgrade；
# --global-max 必须与旧 gateway 实际运行的 JUHE_AI_CONCURRENCY_GLOBAL_MAX（1-50000）一致。
# revision 23 会在同一 upgrade 停写窗口 DROP usage shard 目录四表（不可逆）；
# 执行前用 psql 记录四表 count(*) 并确认备份可恢复。
# revision 25 会在同一窗口把旧分组 clientIpConcurrencyLimit 迁到可达 API Key 并单键化
# 分组策略；多个不同旧值默认阻断，先跑只读盘点核对 conflicts/needsReview。
# revision 26 为 models.media_pricing_json 加法列；revision 27 把两个 endpoint_mode
# CHECK 词表扩到 27 值（纯 DDL）；revision 28 为授权接收方确认与来源治理（随后被
# revision 31 整体退役），RequiredBeforeStartup=true，必须停写 + 可恢复备份并执行
# 数据回填，不能靠 --phase=expand 跳过；revision 29 为向量/重排独立能力域批
# （capability-domain-vector-rerank：accounts.capability_domain CHECK 四值→六值 +
# 阶段记录 ruleVersion 1→2 升级与存量账户推导 v2 重推导）；revision 30 为五域
# 上游接口能力声明退役（capability-domain-declaration-retirement，凭据键与五域
# 连接行清洗）；revision 31 为授权大简化（authz-claim-simplification：单事务 DROP
# 四张退役表 + 29 条退役列 + 状态收敛为 7 值词表 + quota binding 清零，DROP 不可回滚）。
# revision 28/29/30/31/32/33/37 均 RequiredBeforeStartup=true。
# revision 32 为授权团队历史成员退役（Destructive：删 removed 行 + DROP 两列）；
# revision 33 为归还退役（Destructive：returned 归并 paused + DROP 归还两列 +
# ADD grantee_paused_at）；revision 34/35/36 为视频集工作台加法表/列；
# revision 37 为账户连接器与自由模型名改造（单事务九步：八步交换 + 存量形状收敛；支持项 identity、
# 映射/检查模型外键化、个人模型与 models.system_account_id 退役），必须带上面
# dry-run 产出的 --manifest-in，Preflight 在写账本前复算差异哈希。
# revision 38 为账户协议身份最终收敛（type→account_type、protocol_code/version 与两张
# 旧协议表退役；Destructive + RequiredBeforeStartup）。
# revision 39 为 OAuth 账户退场与协议单选改造（account-type-dimension-retirement；
# Destructive + RequiredBeforeStartup）：停写前用只读 SQL 确认三项计数全为 0——
# accounts.account_type <> 'api_key'、OAuth 三列（oauth_type / oauth_refresh_token_present /
# oauth_access_token_expires_at）任一残留、account_connections.connection_preset_code =
# 'glm_coding_openai_v1'；upgrade 自身也会在写账本前做同一硬校验。本步骤删除账户类型列、
# 类型索引/投影/触发器分支、三种 OAuth 用量快照 kind 与四个 oauthAccessTokenRefresh*
# settings 键，并把 account_usage_snapshots.kind 收窄为 relay_balance；升级后旧 38
# 二进制不可启动，回退 = 恢复停写备份 + 旧二进制。导入导出协议 v3 为破坏性变更。
# 发布方式按库当前 revision 分流：
#   库低于 revision 26 → 必须用 --phase=all（含 revision 25 启动前必需迁移；expand 会被 blocked）；
#   库已在 26/27/28/29/30 且本批包含 revision 28-33/37/38/39 → 仍必须用 --phase=all 完成
#   RequiredBeforeStartup 步骤，不存在仅靠 expand 的回滚窗口；revision 37 另要求库先到 36；
#   库已在 37 或 38 时不再传 --manifest-in，revision 39 本身不需要 manifest。
/opt/juhe-ai/bin/juhe-ai-maintenance migrate-group-policy --dry-run \
  --manifest-out /opt/juhe-ai/data/group-policy-$(date +%Y%m%d-%H%M).json \
  --global-max "${JUHE_AI_CONCURRENCY_GLOBAL_MAX:-5000}" \
  --dsn "$JUHE_AI_POSTGRES_URL" </dev/null
/opt/juhe-ai/bin/juhe-ai-maintenance migrate-key-client-ip-limit --dry-run \
  --manifest-out /opt/juhe-ai/data/key-client-ip-limit-$(date +%Y%m%d-%H%M).json \
  --dsn "$JUHE_AI_POSTGRES_URL" </dev/null
# 本批包含 revision 28 授权接收方确认与来源治理、revision 29 向量/重排独立能力域、
# revision 30 五域声明退役、revision 31 授权大简化、revision 32/33 授权历史退役；
# 均 RequiredBeforeStartup=true，必须用 --phase=all 停写执行，并先备份、
# 核对 legacy source/grant 盘点（revision 31/32/33 DROP 前确认备份可恢复）。
# revision 37 必须传停写前 dry-run 产出的 manifest。
/opt/juhe-ai/bin/juhe-ai-maintenance upgrade --phase=all \
  --dsn "$JUHE_AI_POSTGRES_URL" --secret "$JUHE_AI_SECRET" \
  --manifest-in /opt/juhe-ai/data/account-connector-<停写前文件名>.json \
  --stop-write-confirmed --backup-confirmed </dev/null

# revision 26 存量 manual-override 媒体价换算：仅从 revision ≤25 升级时需要
# （库已在 26 时跳过本段）
/opt/juhe-ai/bin/juhe-ai-maintenance migrate-media-pricing --dry-run \
  --manifest-out /opt/juhe-ai/data/media-pricing-$(date +%Y%m%d-%H%M).json \
  --dsn "$JUHE_AI_POSTGRES_URL" </dev/null
/opt/juhe-ai/bin/juhe-ai-maintenance migrate-media-pricing \
  --manifest-out /opt/juhe-ai/data/media-pricing-<上一步文件名>.json \
  --stop-write-confirmed --backup-confirmed \
  --dsn "$JUHE_AI_POSTGRES_URL" </dev/null
/opt/juhe-ai/bin/juhe-ai-maintenance --ensure-schema --seed \
  --dsn "$JUHE_AI_POSTGRES_URL" --secret "$JUHE_AI_SECRET" </dev/null
systemctl start juhe-ai-gateway juhe-ai-jobs
```

> `--phase=expand` 只适用于没有未完成的 `RequiredBeforeStartup=true` 步骤、且本批只剩纯加法 DDL 的库。revision 28 的 `authz-recipient-consent-governance`、revision 29 的 `capability-domain-vector-rerank`、revision 30 的 `capability-domain-declaration-retirement`、revision 31 的 `authz-claim-simplification`、revision 32 的 `team-member-history-retirement`、revision 33 的 `authz-return-retirement` 与 revision 37 的 `account-connector-free-model-names` 均是启动前必需步骤，必须走 `--phase=all`（含 revision 25、revision 28 与 revision 29 的数据回填；revision 37 另要求库先到 36 并带 `--manifest-in`）；管线只对 `RequiredBeforeStartup=true` 的未完成步骤（未 applied 且 `Satisfied=false`，或该步骤账本残留 `running`/`outdated-impl`）直接 blocked，其余破坏性步骤进 `plan.skippedDestructive` + stderr WARN，不能靠 expand 当成已完成。

## 6. 端口与防火墙

| 端口 | 用途 | 暴露范围 |
| --- | --- | --- |
| 3000 | gateway 业务面（`/v1` + 管理面） | 仅本机/反代可达 |
| 3306 | gateway 健康 + metrics + pprof | 仅回环 |
| 3305 | jobs 健康 + metrics | 仅回环 |

- 只放行 22/80/443（及 443/udp 若用 HTTP/3）。
- 不要把 3306/3305 或 pprof 暴露到公网或加入反代。
- 若 health 监听需要绑 `0.0.0.0`（跨机抓取），gateway 必须设 `JUHE_AI_GATEWAY_HEALTH_ALLOW_NON_LOOPBACK=true`，公网地址仍会被拒绝。

## 7. 升级门禁与回滚

直跑不经过 `deploy.sh` 的定向备份分支，手工核对目标时也必须先确认 `print-destructive-targets` 成功。历史独立命令 `migrate-account-apikey-split` 在旧列仍存在时继承直绑代理，删列后仅沿用池绑定，不要求额外迁移。

直跑环境的主探测确认协议也要求 gateway 与 jobs 同批切换。先停止旧 gateway 的新请求，确认新版 jobs 已能消费新旧两种格式，再开放新版 gateway 流量。回滚时先停止新版 gateway 投递，保留新版 jobs，确认 `account_health_probe_request_outbox.source_fence` 中含 `key_model_fence` 的待处理行已排空后再切回旧版本。无需新增表列。见[主探测确认约定](../../functions/AI账户主探测与Key模型短屏蔽修复设计.md)。

- gateway/jobs 启动时只读比对库 revision；落后于二进制认识的值会 fail-fast 并提示 `upgrade`。
- 回滚二进制时若库 revision 高于旧二进制认识的值，启动门禁会拒绝：恢复升级前备份（当前合并基线 revision 42；revision 17 的清退与 accounts CHECK、revision 20 的映射/schema 删除、revision 22 的分组行迁移、revision 23 的四表 DROP、revision 25 的单键化与 Key 值迁移、revision 28 的来源确认/快照/约束收紧、revision 31 的四表与 29 列 DROP 及状态收敛、revision 32 的历史成员两列 DROP、revision 33 的 returned 归并与归还列 DROP、revision 37 的支持项/映射/检查模型交换与个人模型退役、revision 38 的协议身份收敛（`type→account_type`、`protocol_code`/`protocol_version` 与两张旧协议表退役）、revision 39 的账户类型维度退场（OAuth 四列、测试任务类型列、类型投影/索引/触发器分支与退役用量快照 kind 删除）、revision 41 的账户协议单选（`protocol_face` 全表回填 + `SET NOT NULL` + mode 集重写）均不可逆或需前向修复，不支持只下调 revision 后启动旧二进制；revision 42 仅幂等种入 `vendors.generic` 行（纯加法），回退镜像时可保留该行，或显式把 `schema_state.schema_revision` 降到 41）。revision 26 的 `media_pricing_json` 为加法列：库在 25 时用 `--phase=expand`，minReadable 仍为 25，旧二进制可回退并忽略新列、按 legacy 价结算；观察稳定后执行 `upgrade --phase=contract --old-writers-drained --backup-confirmed` 关闭窗口，此后旧二进制不可启动。revision 27 的两个 CHECK 词表为旧词表超集、纯 DDL，但已并入合并基线，不单独提供 expand 回滚窗口；库在 26 也随合并基线的 `--phase=all` 执行，回滚只能恢复停写备份。**revision 28/29/30/31/32/33/37/38/39/41 不提供 expand 回滚窗口**：均 `RequiredBeforeStartup=true`（revision 28 数据回填和约束收紧、revision 29 阶段记录 ruleVersion 升级与存量重推导、revision 30 凭据/连接行清洗、revision 31 DROP 与状态收敛、revision 32/33 历史成员与归还退役、revision 37 单事务九步：八步交换 + 存量形状收敛、revision 38 协议身份收敛、revision 39 账户类型维度退场、revision 41 账户协议单选回填与 NOT NULL），必须停写执行；一旦产生新版授权状态或相关 DROP 完成，禁止回滚旧二进制，只能前向修复或恢复停写备份；gateway/jobs/frontend 必须同批。
- 直跑没有 compose 的健康等待：升级失败保持两个 unit 停止，修复后重跑 `upgrade`（账本断点续跑）。

## 8. 日志与排障

- `journalctl -u juhe-ai-gateway -f` / `journalctl -u juhe-ai-jobs -f`。
- 文件日志在 `JUHE_AI_LOG_DIR`，由 `processlog.FileSink` 自行轮转与清理（默认最多 500 个文件 / 30 天）；文件路经 `processlog.AsyncWriter` 有界异步队列写入，队列满丢弃日志，慢盘不阻塞请求。
- 统计恒 0：先查 gateway 日志是否有 `usage_record_delivery_failed` / `usage_record_delivery_unavailable`，再看 PG `juhe_usage.usage_records` 是否持续无新行。
