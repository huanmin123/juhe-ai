# 主机初始化与前置条件

> 本文说明部署前对服务器、Docker、防火墙和内核参数的要求；整体部署顺序见[部署指南](../部署指南.md)。主机层治理脚本是仓库内的 [`docker/single-server/host-init.sh`](../../../docker/single-server/host-init.sh)，幂等可重复执行。

## 1. 服务器规格

| 项 | 要求 | 说明 |
| --- | --- | --- |
| CPU / 内存 | 4 核 8G 起步 | 本项目生产实测规格；gateway、PG、Redis、jobs、Caddy 共享 |
| 系统盘 | ≥ 60G | PG 数据 + 备份 + 日志；审计 blob 会持续增长 |
| 系统 | Debian 12/13 或 Ubuntu 22.04+，x86_64 | 其他发行版需自行确认 Docker 与内核参数路径 |
| 公网 | 固定公网 IP | 域名 A 记录指向它 |
| 安全组/防火墙 | 放行 `22`、`80`、`443`（TCP），可选 `443/udp` | PostgreSQL/Redis/指标端口一律不放行 |

## 2. 安装 Docker

要求 Docker Engine 29.9+ 与 Docker Compose v2，`docker compose version` 可用。29.8.1 的 dockerd 存在常驻烧核问题（生产单机实测约 1.9 核，升级到 29.9.2 后归零），不要停留在该版本。

```sh
# Debian/Ubuntu 官方脚本
curl -fsSL https://get.docker.com | sh
systemctl enable --now docker
docker version
docker compose version
```

国内网络拉取镜像失败时，在 `/etc/docker/daemon.json` 配置镜像加速（生产实测可用的三个源）并一并写上容器日志轮转，然后 `dockerd --validate --config-file /etc/docker/daemon.json` 校验、`systemctl restart docker` 生效：

```json
{
  "registry-mirrors": ["https://docker.1ms.run", "https://docker.m.daocloud.io", "https://docker.1panel.live"],
  "log-driver": "json-file",
  "log-opts": { "max-size": "20m", "max-file": "3" }
}
```

`compose.yml` 的构建基础镜像已指向 `docker.m.daocloud.io` 并固定 digest。如果 BuildKit 解析基础镜像 HEAD 返回 502，先手动 `docker pull docker.m.daocloud.io/library/alpine:3.20@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc` 预热再重试。

## 3. 域名与 DNS

- 准备一个域名（示例 `<domain>`），A 记录指向服务器公网 IP。
- 默认由 compose 内置 Caddy 自动申请/续期证书；使用 Nginx 时先按 [Nginx 部署](../nginx/README.md) 完成证书引导。
- 首次验证可以临时用服务器 IP + 80 端口，但需要单独改 Caddyfile 与 compose healthcheck，不属于标准流程；正式入口必须 HTTPS。

## 4. 主机层治理（`host-init.sh`）

在仓库根目录执行：

```sh
scp docker/single-server/host-init.sh <user>@<server>:/tmp/host-init.sh
ssh <user>@<server> 'sudo bash /tmp/host-init.sh'   # 已是 root 可去掉 sudo
```

脚本完成五项治理：

1. **4G swap**：`/swapfile`，fstab 持久，`vm.swappiness=10`；仅作内存耗尽兜底。
2. **防内存冻结 sysctl**：`vm.min_free_kbytes=262144`、`vm.watermark_scale_factor=125`、`vm.overcommit_memory=1`，写入 `/etc/sysctl.d/99-juhe-ai.conf`。
3. **journald 日志上限 500M**。
4. **Docker 容器日志轮转 20m×3**（2026-12-19 起）：PG 慢日志的可追溯窗口依赖它；缺配置时容器 json-file 日志无上限，有写满系统盘的同类风险。`daemon.json` 不存在时脚本写入最小配置（只有 `log-driver` / `log-opts`）；已存在但缺轮转项时只告警、不改写，以免覆盖你的 `registry-mirrors` 等配置——需要镜像加速的新机建议直接按 §2 的完整 `daemon.json` 一次写好。新写入后若本机没有任何运行中容器，脚本立即重启 dockerd 使其生效；有容器在跑则只提示，由你在维护窗口执行 `systemctl restart docker`（会重启全部容器）。注意 `daemon.json` 只对之后新建的容器生效：重启后还须重建存量容器（`docker compose up -d --force-recreate <服务>`）才会应用，自检看到配置项已存在会转为 SKIP，发现不了存量容器仍未轮转。
5. **系统时钟同步检查**（2026-12-19 起）：`systemd-timesyncd` 默认只查 Debian 池，部分国内网络到池服务器与 Cloudflare 的 UDP 123 全部超时，时钟自装机起不同步（生产曾因此慢 66 秒；租约、超时、跨机日志对齐都依赖墙钟）。未同步时脚本写入 `/etc/systemd/timesyncd.conf.d/50-juhe-ai.conf`（`NTP=ntp.aliyun.com ntp.tencent.com`，可用环境变量 `JUHE_AI_NTP_SERVERS` 覆盖），但**不自动重启 timesyncd**——首次同步会把时钟一次跳正。收尾命令：

   ```sh
   systemctl restart systemd-timesyncd && sleep 5 && timedatectl | grep -E 'synchronized|NTP service'
   ```

   新机在启动容器前执行无影响；运行中的主机选维护窗口，或先停 gateway / jobs 再校时。

验证：

```sh
swapon --show
sysctl vm.min_free_kbytes vm.watermark_scale_factor vm.overcommit_memory
journalctl --disk-usage
grep -c '"max-size"' /etc/docker/daemon.json     # 应 ≥ 1
timedatectl | grep synchronized                  # 应为 yes
```

`deploy.sh` 每次发布都会自动自检这五项，单项失败只告警、不阻塞发布。新机建议先手工确认一次，再启动容器。

## 5. 目录与属主

```sh
mkdir -p /opt/juhe-ai/{backup,data/app/{data,logs}}
chmod 600 /opt/juhe-ai/.env
chown -R 1000:1000 /opt/juhe-ai/data/app
```

- 容器以 UID/GID `1000` 的 `app` 用户运行；`data/app` 属主必须匹配，否则 logs / audit-blob 写不进去。
- `data/postgres`、`data/redis` 由容器自身管理，不需要 chown 给 app。
- 目录结构完整说明见[部署指南 §4](../部署指南.md)。

## 6. 出站代理（可选）

AI 上游需要出海时，先在服务器准备出站代理（sing-box 或常驻隧道），见 [proxy/](../proxy/README.md)。没有代理且上游可直连时可跳过。

## 7. 验证清单

```sh
# Docker
docker run --rm hello-world

# 端口
ss -lntp | grep -E ':(80|443)\b' || echo 'ports free'

# 主机治理
swapon --show
sysctl vm.min_free_kbytes vm.watermark_scale_factor vm.overcommit_memory
grep -c '"max-size"' /etc/docker/daemon.json
timedatectl | grep synchronized

# DNS（在本地或服务器执行）
getent hosts <domain>
```

全部符合预期后，回到[部署指南](../部署指南.md)继续上传与首次部署。
