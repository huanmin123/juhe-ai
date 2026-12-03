# Docker 部署

**当前唯一生产形态：国内单机 Docker Compose（go-only）**，配置与构建/更新流程见 `single-server/README.md` 与 `docs/deploy/部署指南.md`：PostgreSQL + Redis + gateway/jobs/maintenance + Caddy（自动 HTTPS），出站代理为宿主机侧常驻代理（当前主用本机 sing-box + 择优控制器 + 每小时订阅更新，常驻隧道为备用，见 `docs/deploy/部署指南.md` 第 5 节）。

旧的 K3s/Harbor 拓扑（`compose.yml`、`compose.performance.yml`）已于 2026-09-26 废弃删除；`Dockerfile.go-jobs-hotfix` 已删除，`Dockerfile.go-project` 仅作为 Go 项目隔离构建的回归测试输入保留（`scripts/regression/docker-go-project-isolation-regression.mjs` 读取，非现行发布链）。本目录保留 `single-server/` 与其运行时 `Dockerfile.runtime`。内网生产演练变体 `dev-server/` 已于 2026-11-08 随演练实例退役删除（用户裁决：演练实例从未在可及机器落地），不要恢复；当前部署口径以 `docs/deploy/README.md` 为准。
