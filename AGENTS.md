# AGENTS.md

## 根文档职责

- 本文件只承担项目级导航、核心业务边界和高频事件入口，不复制专题文档正文。
- 具体架构、功能、前后端实现、测试、问题、重构、迁移和报告规则以 `docs/` 下对应权威文档为准。
- 本文件不自动触发生产部署或线上运维流程；只有用户主动提出生产操作并明确提供适用资料后，才读取和执行对应范围内的外部操作规范。
- 后端为 Go 三项目（`backend-go/projects/{gateway,jobs,maintenance}`）；原 Node 后端已于 2026-09-05 完成全量迁移并清零，2026-09-30 Node 足迹清理后仓库内不再保留归档（git 历史可溯），不得恢复，运行事实以 Go 实现为准。现行生产形态为国内单机 Docker go-only（服务器与凭据见 `.local/project-resources/prod/assets/国内单机-103.36.63.105.md`，部署配置在 `docker/single-server/`，运维入口见 `.local/project-resources/prod/runbooks/国内单机Docker部署与运维.md`）；PG/Redis 为云机本机 compose 容器，出海代理隧道为用户自管外部资产；多机/滚动发布为打底能力（dev 演练验收，生产未启用），部署物完全隔离在 `docker/cluster/`，口径见 [docker/cluster/README.md](docker/cluster/README.md)；旧 Mac + K3s + Edge 混合形态已下线，平台配置仓 `F:\k8s` 中 juhe-ai 现役配置已清理（历史报告类文档保留），残留核查另行任务。

## 文档与代码一致性

- **文档优先于代码**：文档是第一生产要素，承载项目当前的架构、契约与行为事实；代码是文档的实现。任何情况下不得让文档与代码各自演化。
- **始终一致**：任何改变可观察行为、契约或部署事实的变更（接口、字段、存储、流程、任务、配置、部署），必须在同一次交付内同步更新对应权威文档；文档未同步不得宣称任务完成。
- **文档先行**：新功能、新契约先落文档（设计、契约、验收标准）再实现；交付时若行为与文档不符，按文档回正代码。
- **冲突不静默选边**：发现代码与文档不一致时，先取证定位偏差方向；文档过时或有误则先修正文档并说明，再调整代码——禁止在无文档依据的情况下改变行为，也禁止保留与文档相悖的实现。
- **未完成事项必须登记**：工作中发现的未完成、被阻塞、待确认或需观察事项，必须在当次交付内登记到 [docs/待办与阻塞事项.md](docs/待办与阻塞事项.md)（带证据、归属、建议动作与完成判定）；事项解决后删除对应条目，不留历史。开工前先通读该清单。
- 各领域权威文档入口见"事件导航"；部署域的同步细则见下文"部署变更文档同步"。

## 项目定位

- 这里是 `juhe-ai`，定位为轻量级 OpenAI 兼容中转与账号管理项目。
- 前端使用 Vue 3 + TypeScript + Ant Design Vue；后端使用 Go：`gateway`（管理面、公开面与 `/v1` 网关链主入口）、`jobs`（后台任务与探针/统计/retention 任务族）、`maintenance`（schema/seed 一次性 CLI）。
- 供应商与账户创建：接入 gpt、xai（Grok）、anthropic、gemini、deepseek、glm、minimax、volcengine、qwen、moonshot（Kimi）十家真实厂商，以及 2026-12-02 起登记为 vendor 的 `generic` 通用中转行（管理面新建账户缺省、Base URL 用户自填；不是 `generic_http` 通用连接器）；`openai` 兼容、混合供应商与 `generic_http` 通用连接器已于 2026-11-05 退役，未知厂商一律拒绝，不提供自定义协议连接。**账户创建只支持 API Key**：OAuth / Google OAuth 账户已于 2026-11-30 全量退场，不保留任何 OAuth 入口、任务、路由或数据列；账户形态 = 厂商 + 协议族（OpenAI / Anthropic / Gemini / 媒体）+ 单协议连接（Base URL）+ API Key + 支持模型 + 单一检查模型。协议族与能力域唯一解析 registry preset，端点形态自动派生，用户不选（[供应商与上游协议面重构设计](docs/functions/供应商与上游协议面重构设计.md) §2、[计划-OAuth账户退场与协议单选改造](docs/plans/计划-20261130T030430596Z-OAuth账户退场与协议单选改造.md)）。

## 核心业务边界

- 当前项目事实以 `docs/architecture/架构总览.md` 和 `docs/functions/README.md` 为准，历史计划不替代当前架构和功能文档。
- 路由层级固定为 `API Key -> 路由策略 -> 分组（普通 / 超级）-> AI 账户 -> 供应商 / 协议能力`。
- API Key 并列绑定路由策略与调度偏好：路由策略只负责路由拓扑（路由模式与分组绑定）；调度偏好自 v1 起为独立实体与独立菜单，内置「对话·成本优先」行不可删改；分组协调 AI 账户；AI 账户和供应商管理真实上游语义。路由拓扑配置是会话盲的；组级会话黏性（[策略路由分组会话亲和设计](docs/functions/策略路由分组会话亲和设计.md)）是网关在策略拓扑之内的软调度偏好，与账户亲和同级，不改配置面。
- 普通路由只绑定一个分组；权重、故障回退和轮询规则由策略路由维护。路由目标可以是普通分组或超级分组（[超级分组设计](docs/functions/超级分组设计.md)）：超级分组属于分组域，把多个普通分组组合成一个分组目标，不新增路由模式。
- 客户端画像由网关内部自动识别，不作为 API Key、路由策略、分组或普通 AI 账户的用户配置项。
- 跨协议映射已退役：账户入口映射强制同族（`source_endpoint_family = target_endpoint_family`），只保留 7 个协议等价 pair（含 Gemini `stream_generate_content → generate_content` 同族归一例外）；混合供应商、`openai` 兼容与 `generic_http` 已退役，不写成 API Key 或路由策略里的显式协议桥接规则。

## 本地管理页面测试

> 2026-10-28 用户裁决：不再要求隔离子库/独立 schema，本地管理页面测试直接使用 dev 环境（真实 dev PostgreSQL / Redis）；旧的"隔离实例"条款已按此收窄。

- 需要通过项目管理页面执行 AI 账户、模型、探针或其他本地联调测试（含视觉自查 / E2E）时，直接使用 dev 环境：仓库根 `.env` 已绑定 `shared.env`，根目录 `pnpm dev` 一键拉起 gateway → jobs → 前端 vite，连接真实 dev PostgreSQL / Redis；开发自动登录与验证码关闭由 dev profile 提供。不得把截图、识别或人工输入验证码作为默认测试步骤。
- 浏览器打开前必须完成预检：gateway 管理面 API 可达（如 `/auth/captcha` 返回 `required: false`），登录后页面为配置的开发账户；任一检查失败先修复启动配置，禁止把登录页当作目标页面继续操作。
- 后端代码改动后必须重启 gateway 进程（vite 热更新只覆盖前端），否则页面渲染的是旧后端响应。
- 端口被占用或进程冲突时，先向用户说明并获得许可再重启其进程；用户已明确授权"随便搞"的会话内可直接重启 dev 实例。
- 只有自动登录功能本身就是被测对象，或自动登录经上述预检确认不可用时，才允许测试登录流程；仍不得尝试破解验证码。
- 测试凭据只能从用户明确指定的本地文件或当次消息读取，不写入源码、文档、日志或测试产物；输出、审计检查和最终报告必须脱敏。

## 部署变更文档同步

- 凡涉及部署行为的变动，必须在**同一次交付内**同步更新用户部署文档，未同步不得宣称任务完成；交付说明中列出已同步的文档清单。触发范围包括但不限于：
  - `docker/single-server/` 下 `compose.yml` / `Caddyfile` / `Dockerfile.runtime` 的任何变更（working_dir、卷挂载、健康检查、端口、镜像参数等）；
  - 环境变量契约变化：新增、删除、改名、默认值、必填性或取值约束（gateway/jobs/maintenance 全部进程）；
  - 运行时目录/路径契约、进程工作目录、日志与 DATA_DIR 派生路径；
  - 初始化与迁移序列（maintenance 命令、schema 预置）、部署/更新/回滚/验证步骤；
  - systemd/裸进程直跑等非 compose 形态的差异。
- 同步去向：总览入 `docs/deploy/部署指南.md`，配置契约权威入 `docker/single-server/README.md`，直跑差异入 `docs/deploy/linux/README.md`；HTTPS、代理等专题入 `docs/deploy/` 对应子目录。
- 只影响当前实例的私有运行事实（服务器路径、密钥留档、当前 env 全集、发布记录）同步到 `.local/project-resources/prod/`，不进公开文档；公开/私有边界以"可复用规则进 docs、实例事实进 .local"划分。

## 私有环境资源

- `/.local/` 是当前工作区的私有环境资源根目录，已由 `.gitignore` 忽略；其中的任何文件都不得 `git add`、提交、打包进发布产物或复制到 `docs/`。
- `.local/project-resources` 只保存当前最新事实（现行部署形态、现行配置与凭据、现行手册），不留存历史备份、日期流水账（发布记录、操作时间线、巡检记录）或一次性过程产物；过期即删，不设归档。
- 开发与生产资料统一放在 `.local/project-resources/`，仅供本机维护者和 Agent 在用户授权的范围内读取：

  ```text
  .local/project-resources/
  ├── dev/                 # 本机开发环境变量 + 历史演练实例资料（演练形态当前未部署，见下）
  │   ├── env/             # shared.env（本机 dev）/ server.env（演练服务器）/ admin.env（管理侧）
  │   ├── accounts/        # SSH、Grafana、juhe-ai 管理员凭据索引
  │   ├── database/        # PostgreSQL / Redis 事实、库/角色/namespace、每日备份
  │   ├── deploy/          # 演练部署拓扑、目录、端口、更新回滚、备份脚本
  │   ├── monitoring/      # Prometheus/Grafana 接入说明（核心应用指标已接入）
  │   ├── runbooks/        # 初始化与验证、数据库生命周期、备份恢复
  │   ├── logs/            # 演练运行日志（按需生成）
  │   └── runtime/         # 演练实例运行时文件（按需生成）
  └── prod/                # 生产资料：国内单机 Docker 103.36.63.105（唯一形态）
      ├── README.md         # 范围、导航与当前待办
      ├── assets/           # 服务器资产台账（含 SSH 密钥）
      ├── database/         # 单机 PostgreSQL/Redis 事实与密钥留档
      ├── backup/           # 生产备份机制与脚本镜像（203 主动拉）
      ├── logs/             # 日志查询口径
      └── runbooks/         # 国内单机 Docker 部署与运维（唯一手册）
  ```

- `dev` 使用远端 dev 服务器的 PostgreSQL 专用库 `juhe_ai_dev`（本机开发用 `juhe_ai_dev_local`）与共享 Redis namespace `dev`（本机 `devlocal`）；应用角色 `juhe_ai_dev` 拥有两库。真实连接配置在 `dev/env/shared.env` 与 `dev/env/server.env`，初始化、验证和数据库生命周期在 `dev/runbooks/`；服务器地址、角色口令与监控凭据只在 `.local`。共享 Redis 禁止 `FLUSHDB`/`FLUSHALL`，只按 `juhe-ai:{dev:*` / `juhe-ai:{devlocal:*` 前缀清理。
- `dev/` 保存本机开发环境变量：`shared.env` 是本机 `pnpm dev`（development）的权威配置，连 `192.168.1.203` 的开发库（`juhe_ai_sub2api_dev`），开发自动登录与验证码关闭由 development 配置提供。**2026-11-08 用户裁决：生产演练实例退役**——历史记录中的「192.168.40.195」演练实例为误记 IP（该服务器不存在），`docker/dev-server` 内网生产演练形态从未在此可及的任何机器落地（203 实测无部署实物），相关待办 T154/T155/T156 已按裁决删除，`docker/dev-server/` 目录随退役清理；如未来需要生产演练形态，按 `docker/single-server/` 变体重新立项。
- `F:\juhe-ai-public-welfare\.local` 仅供目录设计参考；当前项目不读取或复用其中的数据库、Redis、连接串或命名空间。
- `prod` 只保存当前唯一生产形态（国内单机 Docker，`103.36.63.105`）的私有资料：资产台账 `assets/国内单机-103.36.63.105.md`（含 SSH 密钥）、数据库事实 `database/国内单机-postgresql-redis.md`、唯一运维手册 `runbooks/国内单机Docker部署与运维.md`。旧 Mac + K3s + Edge 形态资料已清理，不另留备份。单机形态的变更通过 `docker/single-server/` 配置 + 上传发布；在当前任务获得明确授权时，允许在目标服务器上以受控方式执行限定的数据修复、回填和向前兼容的加法式 schema 变更（执行前先备份）。不允许把 Secret、env、logs、releases、backups 数据复制到本目录之外的任何位置。
- **当前检出已包含 `.local/project-resources/prod/`**（2026-11-07 核实）：资产台账、数据库事实与运维手册在位，`docker/single-server/deploy.sh` 发布路径可执行；生产发布/备份仍须用户发布窗授权，执行清单见 `docs/待办与阻塞事项.md` T178。
- 操作 `.local` 后必须验证 `git check-ignore -v --no-index .local/<探针路径>` 命中忽略规则，并确认 `git ls-files -- .local` 没有输出。

## 事件导航

| 事件 | 必读入口 |
| --- | --- |
| 开工、交付或发现任何未完成 / 阻塞 / 待确认 / 需观察事项 | `docs/待办与阻塞事项.md`（开工前必读；解决即删，不留历史） |
| 文档结构、新增文档、重命名或引用调整 | `docs/README.md` |
| 项目定位、模块边界、数据关系或网关主流程变化 | `docs/architecture/架构总览.md` |
| 新功能、字段、接口、存储、脚本或关键流程 | `docs/architecture/功能开发指导.md` 和 `docs/functions/README.md` |
| 前端页面、布局、样式、交互、文案或品牌 | `docs/architecture/frontend/README.md` |
| 后端接口、存储、网关、后台任务或队列 | `backend-go/README.md` 与 `docs/architecture/Go三项目架构基线.md` |
| 需求计划、执行进度或关联文档 | `docs/plans/README.md` |
| 本地安装、运行、联调、测试或验证 | `docs/develop/README.md` |
| 部署相关变动（compose/env/参数/运行时目录/初始化与验证步骤） | `docs/deploy/README.md` 与 `docker/single-server/README.md`（同步约束见上文"部署变更文档同步"） |
| bug、异常、测试失败或数据不一致 | `docs/architecture/问题修复指导.md`，必要时记录到 `docs/bug/README.md` |
| 大文件拆分、职责调整或重复逻辑收敛 | `docs/architecture/大文件重构指南.md`，复盘记录到 `docs/refactors/README.md` |
| 压测、性能分析、容量或验证报告 | `docs/reports/README.md` |


## CodeGraph 与 RTK

- 涉及跨模块/跨文件依赖，或公共函数、接口、类型、路由、存储、任务队列、依赖升级、删除重命名的开发、修复、重构或复审，必须先用 CodeGraph MCP 查询依赖、调用链或影响范围，再以当前源码、`rg`、未跟踪文件和刚修改文件复核。
- 单文件且不改公共契约的局部修复、文档/注释、格式化和低风险机械整理可以跳过 CodeGraph 查询。
- 对只读且输出量大的命令，优先使用匹配的 `rtk` 子命令：`git`、`rg`、`log`、`diff`、`test`、`mvn`、`npm`、`pnpm`、`read`、`find`、`ls`、`tree`。未列出的只读命令先用 `rtk rewrite "<command>"` 或 `rtk --help` 核实；写操作和精确排障使用原生命令。
- 只有工具注册表或 `--help` 未列出目标命令时，才能判定该命令不存在；其他工具错误保留原始输出，不得归因于能力缺失。
- 安装、配置修复、初始化或修复索引、健康检查、升级审查和回滚使用全局 `$agent-toolchain`；不得在日常开发中自行安装、升级、重配或维护工具链。
