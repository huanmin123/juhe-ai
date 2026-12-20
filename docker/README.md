# Docker 部署

**当前唯一生产形态：国内单机 Docker Compose（go-only）**，配置与构建/更新流程见 `single-server/README.md` 与 `docs/deploy/部署指南.md`：PostgreSQL + Redis + gateway/jobs/maintenance + Caddy（自动 HTTPS），出站代理为宿主机侧常驻代理（当前主用本机 sing-box + 择优控制器 + 每小时订阅更新，常驻隧道为备用，见 `docs/deploy/部署指南.md` 第 5 节）。

集群模板位于 [cluster/](cluster/README.md)，与[单机部署](single-server/README.md)隔离，生产未启用。部署范围及取舍见 [D-005](../docs/decisions/D-005-单机与集群部署边界.md)。

单机镜像使用 `single-server/Dockerfile.runtime`。`Dockerfile.go-project` 仅供 `scripts/regression/docker-go-project-isolation-regression.mjs` 验证 Go 项目隔离构建。
