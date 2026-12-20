# juhe-ai（聚合 AI）

**juhe-ai 是一个自托管的 AI 网关，让 Codex、Claude Code 和使用 OpenAI SDK 的应用共用一组上游账户。**

客户端只需配置网关地址和本地 API Key。以后轮换供应商密钥、增加备用账户，或把流量切到另一组账户，都可以在管理后台完成。

[单机部署](docs/deploy/部署指南.md) · [接入客户端](#接入客户端) · [本地开发](#本地开发) · [功能文档](docs/functions/README.md) · [常见部署问题](docs/deploy/troubleshooting/README.md)

## 一个账户被限流时，会发生什么？

假设你给 Codex 配了两个支持 Responses 的上游账户。一次请求命中了账户 A，账户 B 可作备用。

| 发生了什么 | 网关如何处理 |
| --- | --- |
| A 在输出前返回限流错误 | 如果错误策略允许切换，且还有时间和尝试次数，网关可以改用 B。 |
| A 已经输出了半段回答，随后断流 | 网关不会把 B 的回答拼到已有内容后面，避免重复输出或重复调用工具。 |
| A 进入冷却 | 后台探针按策略复测，恢复后 A 可以重新参与调度。 |

想知道一次请求为什么失败？先在**使用记录**里找到请求。如果开启了原始审计，还可以对照上游返回的内容和客户端收到的结果。

## 快速开始

**自己部署** · 按 [Docker Compose 单机部署指南](docs/deploy/部署指南.md) 完成初始化和验证。单机环境使用 PostgreSQL 和 Redis，常驻服务为 Go 编写的 `gateway` 和 `jobs`。配置项见 [单机部署参考](docker/single-server/README.md)。

**已有网关** · 如果管理员已经给你网关地址、API Key 和模型名，可以直接跳到[接入客户端](#接入客户端)。

### 配置第一个账户

1. 在管理后台创建**对话账户**，填写上游 Base URL、API Key 和支持模型。勾选客户端要用的协议，再选择检查模型和检查协议。
2. 将账户加入一个**普通分组**。添加备用账户时，确认它也支持客户端要用的协议和模型。
3. 创建**普通路由策略**，选择这个分组。
4. 创建**本地 API Key**，绑定路由策略并选择调度偏好。

### 接入客户端

以本机开发环境中的 OpenAI 兼容客户端为例。连接远程网关时，将下面的地址换成管理员提供的地址。

| 客户端设置 | 填写内容 |
| --- | --- |
| Base URL | `http://127.0.0.1:3000/v1` |
| API Key | 管理后台签发的本地 API Key |
| Model | 当前分组可用的模型名或模型别名 |

供应商密钥只保存在网关侧。**模型别名只能在同一协议内改名**。例如，客户端使用 Responses 时，上游也需要支持 Responses，仅支持 Chat Completions 的账户无法承接该请求。

## 管理后台能做什么？

| 你想做的事 | 可以怎么配置 |
| --- | --- |
| 给不同项目分配资源 | 分别签发本地 API Key，设置授权范围、额度和到期时间，按用量核对消耗。 |
| 让主力账户优先处理请求 | 用故障回退安排备用分组，或按权重、轮询分配流量。要把多个普通分组当作同一个目标，可创建[超级分组](docs/functions/超级分组设计.md)。 |
| 在成本和响应速度之间取舍 | 为 API Key 选择调度偏好，多个 Key 可以共用同一套路由策略。 |
| 让连续对话尽量走同一账户 | 会话亲和会优先选择仍然可用的原账户，同时遵守授权、额度和并发限制。 |
| 直接试用模型 | 在[演练场](docs/functions/演练场设计.md)用真实 API Key 测试模型。请求照常计入用量，并受限流规则约束。 |

<details>
<summary>查看账户调度流程图</summary>

![账户选择、失败切换与冷却恢复流程](resources/images/scheduling-engine.svg)

</details>

### 支持的上游

支持 OpenAI、Anthropic、Gemini、xAI（Grok）、DeepSeek、智谱 GLM、MiniMax、火山方舟、通义百炼和 Kimi。对话账户默认使用通用中转（`generic`），填写中转服务的 Base URL 即可。非对话账户按能力域选择上游协议。

上游账户仅支持 API Key 接入。具体协议和模型能力见[供应商与上游协议说明](docs/functions/供应商与上游协议面重构设计.md)。额度用于授权和用量管理，项目不提供充值、支付或配额售卖功能。

## 本地开发

准备 Go 1.26.x、Node.js 22+ 和 pnpm 9+。先按[开发运行说明](docs/develop/运行说明.md)配置仓库根目录的 `.env`，确认 PostgreSQL 和 Redis 指向开发环境，再从仓库根目录运行以下命令。

```sh
pnpm install
pnpm dev
```

启动器会先检查 Go 网关是否就绪，再启动后台任务和 Vite 前端。启动完成后，打开[本地管理后台](http://127.0.0.1:5173/__aisys__/) 配置账户。

[架构总览](docs/architecture/架构总览.md) · [Go 后端](backend-go/README.md) · [Vue 前端](docs/architecture/frontend/README.md) · [测试与验证](docs/develop/测试与验证说明.md) · [文档索引](docs/README.md)

## 交流与许可

欢迎加入 QQ 群 **1105515344** 交流使用问题和建议。

<details>
<summary>扫码加入 QQ 群</summary>

![QQ 群二维码](resources/images/qq.png)

</details>

项目采用 [Apache-2.0](LICENSE) 许可证。请仅使用合法持有且获授权的 API Key，遵守服务商条款和当地法律法规。使用者自行承担因使用方式产生的责任。
