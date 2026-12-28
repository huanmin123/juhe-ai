# Linux 直跑（systemd / 裸进程）差异

> 生产形态是 [部署指南](../部署指南.md) 的 Docker Compose；本页只说明**不用 Docker、直接在 Linux 上跑三个 Go 二进制**时的差异与等价操作。通用步骤（构建、配置、验证、升级、备份）以部署指南为准。

目标版本和迁移前置条件见[部署指南 §9.2](../部署指南.md)。`v1.6.0` → `v1.7.0` 均为 revision 53，不需要停写升级、额外备份或迁移。替换同批二进制和前端后验证版本、健康与审计开关。回退前先关闭审计，再换回 `v1.6.0`。以下停写要求仅适用于需要执行数据库迁移的升级。

升级前停写，停止旧 jobs 并等待在途任务退出。按[备份范围](../../decisions/D-006-升级备份范围.md)核对恢复目标。核心业务备份不包含用量与统计。若回退时也要恢复这些历史，需经授权在停写窗口单独完成并核验包含历史的全量备份。

先执行新版 `juhe-ai-maintenance upgrade`（默认 `--phase=all`），确认 `schema_revision` 和 `min_readable_binary_revision` 均为目标版本。先启动新版 jobs，再启动新版 gateway。即使只执行 `--phase=expand` 也不得混跑旧 jobs。已软删且满一个月的账户从新版任务首轮起分批清除凭据和运行配置。核对成功数、失败目标和待清敏数量，旧消息只应移除任务标记。清敏后无法从当前库恢复凭据。优先向前修复。如需回退数据库，停写后按恢复范围使用升级前备份，并保持旧 jobs 停止，直到可部署遵循 T344 的版本。旧 jobs 会再次按旧规则清除历史，恢复备份无法阻止这种行为。

其余适用的前置条件见[单机升级门禁](../../../docker/single-server/README.md)。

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

**cwd 契约（必须）**：gateway/jobs 的 `data/`、gateway 的 `logs/` 等相对路径以进程 cwd 为基准。systemd 必须设置 `WorkingDirectory=` 到含 `data/` 的目录，或显式配置 `JUHE_AI_DATA_DIR`（gateway/jobs）或 `JUHE_AI_LOG_DIR`（gateway）绝对路径；否则写入 systemd 临时工作目录，进程重建即丢数据。用量记录由 gateway 直投 Redis Stream（`juhe-ai:{<ns>:usagequeue}:queue:usage-events`），jobs `usage-events-consumer` 消费落库 PostgreSQL；不再写本地溢出/死信目录（历史目录仅旧版遗留，清理前需人工核对并取得授权）。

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

直跑时审计同样按[单机配置](../../../docker/single-server/README.md)读取业务库中的采样和完整正文阈值。未指定热搜索目录时，读写都使用审计 blob 目录同级的 `search-hot`，运行用户应具备读写权限。

单个 gateway 直跑时沿用[单机审计文件容量](../../../docker/single-server/README.md#单机审计文件容量)，两目录合计 15 GB。为运行用户保留目录遍历和删除权限。部署前核对存量，即使停采，超限的正文和热搜索内容也可能被提前清理。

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

已有库升级（多模型版本 53 → 56，先准备同批二进制与前端）：

```sh
systemctl stop juhe-ai-gateway juhe-ai-jobs
# 备份并验证可恢复（pg_dump -Fc + pg_restore -l）；本批默认零备份放行，
# 需要升级前恢复点时先做全量整库备份。
# 只读预演：从 53 核对 revision 54、55、56。中断续跑时按已有账本确认剩余步骤
/opt/juhe-ai/bin/juhe-ai-maintenance upgrade --dry-run \
  --dsn "$JUHE_AI_POSTGRES_URL" </dev/null
/opt/juhe-ai/bin/juhe-ai-maintenance upgrade --phase=all \
  --dsn "$JUHE_AI_POSTGRES_URL" --secret "$JUHE_AI_SECRET" \
  --stop-write-confirmed --backup-confirmed </dev/null

# 随窗幂等命令（库已推进时秒完；失败即修复后重跑，不得带病拉起）
/opt/juhe-ai/bin/juhe-ai-maintenance backfill-usage-scope-prefix \
  --stop-write-confirmed --dsn "$JUHE_AI_POSTGRES_URL" </dev/null
/opt/juhe-ai/bin/juhe-ai-maintenance migrate-media-pricing \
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

直跑多模型版本按 §5 停写升级。确认 revision 54 `account-model-health-state`、55 `model-quality-targets`、56 `account-model-health-hourly` 和 57 `idx_usage_records_system_account_account_model_created_sort` 已应用或采纳。按[部署指南 §9.2](../部署指南.md)核对路径状态、验证任务三列、目标计划唯一约束、小时表索引和 usage 活动索引。四项均为启动前必需的加法迁移，无新增环境变量。默认 `--phase=all` 会把最低可读版本升至 57，升级后不能只回退旧二进制。

jobs 自动恢复使用现有业务主库连接，需读写 `account_model_health_states` 和 `account_model_health_hourly`，并按保留策略清理小时数据。检查两个 unit 使用同批版本、`schemaRevision=57`，jobs 无数据库权限或结构错误。缺表、缺字段或 usage 活动索引未完成须修复升级，不在运行期补建。

直跑不经过 `deploy.sh` 的定向备份分支，手工核对目标时也必须先确认 `print-destructive-targets` 成功。

直跑环境的主探测确认协议也要求 gateway 与 jobs 同批切换。先停止旧 gateway 的新请求，确认新版 jobs 已能消费新旧两种格式，再开放新版 gateway 流量。回滚时先停止新版 gateway 投递，保留新版 jobs，确认 `account_health_probe_request_outbox.source_fence` 中含 `key_model_fence` 的待处理行已排空后再切回旧版本。无需新增表列。见[主探测确认约定](../../functions/AI账户主探测与Key模型短屏蔽修复设计.md)。

- gateway/jobs 启动时只读比对库 revision；落后于二进制认识的值会 fail-fast 并提示 `upgrade`。
- 库 revision 超过旧二进制支持范围时启动会被拒绝。存在数据改写、DROP 或新版授权状态时，只能向前修复或恢复停写备份，不能仅下调 revision 或直接回退二进制。gateway、jobs 与前端必须同批。仅当升级工具明确允许纯加法 expand 且旧二进制仍可读取该库时，才有旧版回滚窗口。执行 `upgrade --phase=contract --old-writers-drained --backup-confirmed` 后，窗口关闭。
- 直跑需手工执行[部署指南 §8](../部署指南.md#8-部署后验证)的回环就绪核对。每次启动、更新或回退后，按目标二进制 `--version` 核实 `version`、`commit`、`schemaRevision`。每个服务最多等 5 分钟，HTTP 200 且 `ready=true` 才算就绪。jobs 的 `degraded=true` 单列告警。超时或身份不符时停止验收并核查组件状态。
- 直跑没有 compose 的健康等待：升级失败保持两个 unit 停止，修复后重跑 `upgrade`（账本断点续跑）。

## 8. 日志与排障

- `journalctl -u juhe-ai-gateway -f` / `journalctl -u juhe-ai-jobs -f`。
- 文件日志在 `JUHE_AI_LOG_DIR`，由 `processlog.FileSink` 自行轮转与清理（默认最多 500 个文件 / 30 天）；文件路经 `processlog.AsyncWriter` 有界异步队列写入，队列满丢弃日志，慢盘不阻塞请求。
- 统计恒 0：先查 gateway 日志是否有 `gateway_usage_xadd_dropped` / `gateway_usage_circuit_open`、Redis Stream `juhe-ai:{<ns>:usagequeue}:queue:usage-events` 的 XLEN/lag/pending、jobs `usage-events-consumer` 日志，再看 PG `juhe_usage.usage_records` 是否持续无新行。
