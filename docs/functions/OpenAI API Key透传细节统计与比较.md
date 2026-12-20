# OpenAI API Key 透传细节统计与比较

> 对比资料取自 2026-05-08 的调研快照，仅用于解释协议语义和账户隔离。
> 关联文档：[中转透传机制调研与定位修正](中转透传机制调研与定位修正.md)、[OpenAI 账号接入](OpenAI账号接入.md)

本文比较常见中转项目对 API Key、请求头和请求体的处理。调研结论限于协议正确性、账号隔离、异常噪声收敛和可观测性，不能用于规避平台限制、绕过风控或伪造身份。

## 透传边界

参考项目主要在请求头边界上采取限制措施。`one-api` 默认只转少数通用头，`new-api` 即使支持 header passthrough 也会跳过危险头，Portkey 把 OpenAI 组织 / 项目 / Beta 放在 provider options，LiteLLM 对 OpenAI org 转发有显式开关并会过滤 SDK 噪声。

普通 API Key 请求在无需适配或改写时保留原始请求体字节。模型映射与 Codex 请求等例外遵循[OpenAI 账号接入](OpenAI账号接入.md)。

网关替换上游认证，过滤本地网关、代理链路、SDK 追踪和账号上下文头，避免将调用方提供的组织或项目信息带到另一个上游账户。

## 参考项目

| 项目 | 关键文件 | 对 API Key 透传的启发 |
| --- | --- | --- |
| `one-api` | `relay/adaptor/common.go`、`relay/adaptor/openai/adaptor.go`、`relay/adaptor/proxy/adaptor.go` | 常规 OpenAI adaptor 只设置 `Content-Type` / `Accept` 并重写认证；proxy adaptor 才复制更多头，但仍删除 `Host`、`Content-Length`、`Accept-Encoding`、`Connection` |
| `new-api` | `relay/channel/api_request.go`、`relay/channel/openai/adaptor.go` | 支持 header override / passthrough 规则，但 wildcard / regex 透传会跳过 hop-by-hop、cookie、认证、长度、压缩和 WebSocket 握手头 |
| `portkey-gateway` | `src/providers/openai/api.ts`、`src/handlers/handlerUtils.ts` | OpenAI `Authorization`、`OpenAI-Organization`、`OpenAI-Project`、`OpenAI-Beta` 来自 provider options；额外客户端头必须显式 `forwardHeaders` |
| `litellm` | `litellm/proxy/litellm_pre_call_utils.py`、`litellm/llms/openai/common_utils.py` | 企业网关默认不做全量裸转；OpenAI org 之类跨账号字段要通过配置控制，且会过滤 `x-stainless-*` 等 SDK 噪声 |
| `sub2api_source` | OpenAI 透传链路 | 更接近账号池中转：保留客户端语义头，但剔除本地认证、代理链路和内部头 |
| `proxify` / `relayplane-proxy` | proxy / streaming 入口 | 可参考“body 原样流转”和简单代理模型，但缺少账号调度、多租户隔离和使用统计边界 |

### 官方边界

OpenAI OpenAPI spec 当前公开 base URL 是 `https://api.openai.com/v1`；`POST /responses` 示例使用 `Content-Type: application/json` 和 `Authorization: Bearer $OPENAI_API_KEY`。`OpenAI-Organization`、`OpenAI-Project`、`OpenAI-Beta` 属于公开 API 可用的附加头，但在账号池中转里不应默认相信任意下游客户端传入的组织 / 项目头，也不应要求普通账号维护者猜测这些值。

## 统计摘要

| 维度 | 统计结论 |
| --- | --- |
| 本项目是否保留原始请求体 | 普通透传路径保留，协议适配或模型映射按各自契约改写 |
| 参考项目是否普遍全量复制所有 Header | 否。成熟项目要么只设置少数通用头，要么支持显式透传规则但跳过危险头 |
| 认证头如何处理 | 全部参考实现都会重写上游认证，不把本地 API Key 直接传给上游 |
| 组织 / 项目头如何处理 | Portkey 按 provider options 写入；LiteLLM 有显式配置；不建议把客户端 `OpenAI-Organization` / `OpenAI-Project` 默认透给账号池 |
| SDK / 平台噪声如何处理 | LiteLLM 明确处理 `x-stainless`；企业网关通常不让 `x-litellm` / `x-portkey` / 部署平台 tracing 头直接泄露 |
| `Idempotency-Key` 是否应保留 | 保留客户端语义，不保证不同上游账号能共享幂等状态 |

## 请求体策略比较

| 项目 | API Key 请求体做法 | 风险 / 取舍 |
| --- | --- | --- |
| `juhe-ai` | 普通透传路径使用原始请求体 | 本地统计和调度仍需解析请求 |
| `one-api` | 传统 relay 通常读取 OpenAI 请求对象并转发或转换 | 易做模型映射和计费，但不是严格原始字节透传 |
| `new-api` | 按 channel / relay mode 读取、转换或转发 | 能兼容多厂商，但 body 会经过更多中间处理 |
| `Portkey` | 网关 body 会进入 provider / hooks / cache / retry 流程 | 企业能力强，但不是轻量 raw passthrough |
| `LiteLLM` | 代理层注入 metadata、团队、路由、预算等上下文 | 适合企业治理，不适合把 API Key 账号定义成低干预透传 |

## 请求头策略比较

| 项目 | 默认 Header 策略 | 对我们的启发 |
| --- | --- | --- |
| `juhe-ai` 当前实现 | 过滤危险头、代理链路、本地认证、本地画像、`OpenAI-Organization` / `OpenAI-Project`、tracing 与常见噪声前缀；保留客户端 API 语义头与 Codex / Claude Code 客户端身份头（如 `originator`、`session-id`、`x-openai-subagent`、`X-Stainless-Runtime`）；不提供账号级组织 / 项目 / Beta 输入项 | 保留真实请求语义，同时避免把不可解释字段交给用户 |
| `one-api` 常规 OpenAI adaptor | 只设置 `Content-Type`、`Accept`，再写 `Authorization` | 稳，但对客户端语义透传较少 |
| `one-api` proxy adaptor | 复制更多客户端头，但删除 `Host`、`Content-Length`、`Accept-Encoding`、`Connection` | 即使 proxy 模式也不是无条件裸转 |
| `new-api` | Header override 支持 `*` / regex passthrough，但统一跳过不安全头 | 适合借鉴“显式透传也要有不可绕过的安全跳过集” |
| `Portkey` | provider headers 来自 provider options；客户端额外头来自 `forwardHeaders` | 组织、项目、Beta 在企业网关里通常属于管理员配置；本项目当前不把这些高级项放进普通账户表单 |
| `LiteLLM` | 通过代理配置决定 OpenAI org 是否转发，并过滤 SDK 噪声 | 对账号池中转来说，默认不信客户端跨账号头更稳 |

## API Key 请求头规则

### 必须替换

- `Authorization`
- `x-api-key`
- `x-goog-api-key`
- `api-key`
- `openai-api-key`
- `anthropic-api-key`

这些都是本地调用方或其他供应商认证语义，不能进入 OpenAI API Key 上游请求。

### 必须过滤

- HTTP hop-by-hop：`connection`、`keep-alive`、`proxy-authenticate`、`proxy-authorization`、`te`、`trailer`、`transfer-encoding`、`upgrade`
- 由 HTTP 客户端重算或不适合转发：`host`、`content-length`、`expect`
- 压缩与解析风险：`accept-encoding` 必须由网关覆盖为 `gzip`，不能透传客户端偏好（如 `zstd,gzip`），否则上游会返回网关解码器不支持的 `zstd`；网关响应解码器负责解压，显式头使 Go transport 不做自动解压，审计可保留上游 `Content-Encoding`/`Content-Length` 事实。`content-encoding` 必须与压缩请求体成对处理——当前网关不解压请求体，单独删除该头会让上游按明文解析压缩字节，因此请求方向保留、由上游按原编码解析；只有未来实现请求体解压或重写后，才按“解压后删除该头”处理。
- 本地会话 / 管理态：`cookie`、`set-cookie`、`x-juhe-client-profile`
- 代理链路：`x-forwarded-*`（按前缀）、`x-real-ip`、`forwarded`、`via`、`cf-connecting-ip`
- tracing / 部署平台：`traceparent`、`tracestate`、`baggage`、`x-amzn-trace-id`、`x-cloud-trace-context`、`x-request-id`、`x-vercel-*`
- SDK / 内部实现噪声：`x-stainless-*`、`x-openai-*`。**例外**：承载 Codex / Claude Code 客户端身份的字段（如 `originator`、`session-id`、`x-openai-subagent`、`X-Stainless-Runtime`）必须保留，不能按通用 SDK 噪声删除；本项目内部 `x-juhe-client-profile` 不属于例外，必须过滤。
- 账号上下文头 `chatgpt-account-id` 必须过滤，API Key 链路不注入该头，防止客户端伪造。

### 默认不信客户端的 OpenAI 账号头

- `OpenAI-Organization`
- `OpenAI-Project`

原因：这两个头决定上游账号归属上下文。账号池中转里，下游客户端只拥有本地 API Key，不应该能用自己的请求头影响被调度上游账号所属组织或项目。服务端也不凭空生成或从账号凭据写入这两个头，避免把用户不知道来源的字段变成错误配置。

### 可保留

- `OpenAI-Beta`

原因：`OpenAI-Beta` 更多是公开 API 功能语义，例如启用某些 beta API。客户端确实知道自己要请求的 beta 能力时可以显式传入；服务端不生成默认 Beta，也不从账号凭据覆盖。

### 当前保留

- `Idempotency-Key`
- `Content-Type`
- `Accept`
- `Accept-Language`
- `User-Agent`
- 普通业务自定义头，例如 `x-custom-header`

保留 `Idempotency-Key` 以兼容公开 API 幂等语义。不同上游账号通常不共享幂等状态，不能用相同键推断跨账号重试不会重复执行。

## API Key 账号配置边界

OpenAI API Key 账号凭据只保留当前必要字段：

| 字段 | 上游 Header | 默认值 | 用途 |
| --- | --- | --- | --- |
| `api_key` | `Authorization` | 必填 | 被调度上游账号的 API Key |
| `base_url` | 请求 URL | `https://api.openai.com/v1` | OpenAI compatible 上游地址 |

不新增 `openai_organization`、`openai_project`、`openai_beta` 这类普通表单字段。组织 / 项目 ID 不能由服务端生产；用户不知道来源时也不应被要求填写。API Key 上游 Header 只来自客户端允许集和当前账户必需凭据。

## 方案比较

| 维度 | 他们更好 | 我们更好 | 结论 |
| --- | --- | --- | --- |
| Header 边界 | `one-api`、`new-api`、Portkey、LiteLLM 的默认边界都很克制 | 当前已接近成熟项目边界 | Header 按账号池语义收敛 |
| Body 透传 | 多数成熟网关会读取和转换 body | 我们的 API Key raw body 更接近真透传 | 保持原始字节透传，不重序列化 |
| 账号池隔离 | Portkey / LiteLLM 的企业治理更成熟 | 我们轻量、直接，适合本地账号调度 | 当前版本不引入重型策略，但关键边界要有 |
| 前端复杂度 | 企业网关配置更多 | 我们只保留 API Key 和 Base URL，不暴露用户难以判断的 OpenAI 账号上下文字段 | 保持轻量，把复杂边界留在后端策略里 |

## 后续打磨建议

| 优先级 | 建议 | 触发条件 |
| --- | --- | --- |
| P1 | 原始审计日志增加 `header_policy` / `filtered_header_names` 摘要 | 如果后续继续排查“透传不对劲”，需要快速定位被过滤的头 |
| P1 | API Key 自动重试前评估 `Idempotency-Key` | 如果实现跨账号请求级重试，必须避免幂等语义误导 |
| P2 | 增加只读 Header 策略摘要 | 如果后续继续排查“透传不对劲”，可在测试结果里展示脱敏后的保留 / 过滤摘要 |
| P2 | multipart / upload 场景回归 | 如果后续重点支持文件上传、图片编辑等 multipart 接口，需要补 raw body + boundary 验证 |
| P2 | 按 provider 拆 Header policy 单元 | 后续新增 Anthropic、Gemini 等供应商时，不能复用 OpenAI 的 Header 规则 |

## 验证建议

| 测试类型 | 用例 | 预期 |
| --- | --- | --- |
| 单元 / 脚本 | API Key 请求带复杂 JSON raw body | 上游 body 与 `rawBody` 字节完全一致 |
| 单元 / 脚本 | 客户端带本地认证、cookie、代理链路、tracing、SDK 噪声头 | 上游 Header 不包含这些字段 |
| 单元 / 脚本 | 客户端带 `OpenAI-Organization` / `OpenAI-Project` | 上游不包含组织 / 项目头 |
| 单元 / 脚本 | 客户端带 `OpenAI-Beta`，账号未配置 | 上游保留客户端值 |
| 单元 / 脚本 | 客户端带 `OpenAI-Beta`，账号凭据不包含 header 覆盖字段 | 上游仍使用客户端值，不被账号凭据覆盖 |
| 单元 / 脚本 | 客户端带 `Idempotency-Key` | 上游保留 |
| 回归 | Codex API Key 请求 | 走 Codex Responses 适配链路，不受普通 API Key Header 策略影响 |
| 类型检查 | 前后端类型 | TypeScript 通过 |
