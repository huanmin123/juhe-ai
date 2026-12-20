# Linux 直跑（systemd / 裸进程）差异

> 生产形态是 [部署指南](../部署指南.md) 的 Docker Compose；本页只说明**不用 Docker、直接在 Linux 上跑三个 Go 二进制**时的差异与等价操作。通用步骤（构建、配置、验证、升级、备份）以部署指南为准。

目标版本和迁移前置条件见[部署指南 §9.2](../部署指南.md)。升级至 revision 52 时，从 49 连续执行 50、51、52，停写后先做全量整库备份并核验可读。按相同步骤核对池成员、触发器及告警，回滚须恢复整库、旧二进制和对应告警规则。

升级前停写，停止旧 jobs 并等待在途任务退出。按[备份范围](../../decisions/D-006-升级备份范围.md)核对恢复目标。核心业务备份不包含用量与统计。若回退时也要恢复这些历史，需经授权在停写窗口单独完成并核验包含历史的全量备份。

先执行新版 `juhe-ai-maintenance upgrade`（默认 `--phase=all`），确认 `schema_revision` 和 `min_readable_binary_revision` 均为目标版本。先启动新版 jobs，再启动新版 gateway。即使只执行 `--phase=expand` 也不得混跑旧 jobs。已软删且满一个月的账户从新版任务首轮起分批清除凭据和运行配置。核对成功数、失败目标和待清敏数量，旧消息只应移除任务标记。清敏后无法从当前库恢复凭据。优先向前修复。如需回退数据库，停写后按恢复范围使用升级前备份，并保持旧 jobs 停止，直到可部署遵循 T344 的版本。旧 jobs 会再次按旧规则清除历史，恢复备份无法阻止这种行为。

跨 revision 45 的库必须先完成 `accounts-vendor-code-drop`，再启用新版二进制。跨 revision 43 时，`upgrade` 后、启动 gateway/jobs 前必须执行 `backfill-usage-scope-prefix --stop-write-confirmed`。其余适用的前置条件见[单机升级门禁](../../../docker/single-server/README.md)。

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

**cwd 契约（必须）**：gateway/jobs 的 `data/`、gateway 的 `logs/` 等相对路径以进程 cwd 为基准。systemd 必须设置 `WorkingDirectory=` 到含 `data/` 的目录，或显式配置 `JUHE_AI_DATA_DIR`（gateway/jobs）或 `JUHE_AI_LOG_DIR`（gateway）绝对路径；否则写入 systemd 临时工作目录，进程重建即丢数据。用量记录由 gateway 直投 PG。队列溢出时写入 `<DATA_DIR>/usage-record-overflow-spool/gateway/`。自动回放要求 jobs 可读同一根目录。分盘时须人工移交溢出文件；独立的 `usage-record-dead-letter/` 不会自动回放。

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
- `JUHE_AI_LOG_DIR` 指向 gateway 本地 JSONL 日志目录，jobs 不读取该目录。
- 直跑形态没有内置 Caddy：HSTS 必须由前置反代（Caddy/Nginx）提供，等价 `Strict-Transport-Security: max-age=31536000`（不要贸然加 `includeSubDomains`）；compose 的 `read_only`/`cap_drop` 容器基线不适用，需用 systemd 沙箱或主机加固替代。
- 应用层请求体上限与 `ReadTimeout`（主监听默认 10 分钟、J3b 管理别名 5 分钟、健康监听 30 秒；64MiB 图片/音频车道路由在监听层延长到 30 分钟，最多 8 个并发，超出 503）在直跑形态同样生效，不依赖 Docker。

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
# 若迁移包含 revision 28 授权接收方确认与来源治理、revision 29 向量/重排独立能力域、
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

> 仅在没有未完成的 `RequiredBeforeStartup=true` 步骤且仅剩纯加法 DDL 时才可使用 `--phase=expand`。涉及启动前必需的迁移时，必须按 §5 在停写窗口执行 `--phase=all`。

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
- 库 revision 超过旧二进制支持范围时启动会被拒绝。存在数据改写、DROP 或新版授权状态时，只能向前修复或恢复停写备份，不能仅下调 revision 或直接回退二进制。gateway、jobs 与前端必须同批。仅当升级工具明确允许纯加法 expand 且旧二进制仍可读取该库时，才有旧版回滚窗口。执行 `upgrade --phase=contract --old-writers-drained --backup-confirmed` 后，窗口关闭。
- 直跑没有 compose 的健康等待：升级失败保持两个 unit 停止，修复后重跑 `upgrade`（账本断点续跑）。

## 8. 日志与排障

- `journalctl -u juhe-ai-gateway -f` / `journalctl -u juhe-ai-jobs -f`。
- 文件日志在 `JUHE_AI_LOG_DIR`，由 `processlog.FileSink` 自行轮转与清理（默认最多 500 个文件 / 30 天）；文件路经 `processlog.AsyncWriter` 有界异步队列写入，队列满丢弃日志，慢盘不阻塞请求。
- 统计恒 0：先查 gateway 日志是否有 `usage_record_delivery_failed` / `usage_record_delivery_unavailable`，再看 PG `juhe_usage.usage_records` 是否持续无新行。
