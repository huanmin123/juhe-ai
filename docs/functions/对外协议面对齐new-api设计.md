# 对外协议面对齐 new-api 设计

> 视频只提供 `/v1/video/generations` 任务族，统一使用 `metadata` 扩展参数。协议取舍见 [D-023](../decisions/D-023-统一视频协议.md)。未实施范围见 §7.3。
> 调研基线：`new-api` @ `0409deccfff2b0e8babc28ca552af44d526375bf`。文中每条 new-api 事实均给出文件路径，未给出官方文档出处的厂商报文一律按《媒体上游协议契约与Mock上游规格》§1 置信度规则标注，接入前必须回填。
> 本文是 `/v1` **对外协议面**（路径、请求体、响应体、扩展通道、错误语义）的目标契约；媒体域内部实现（IR、adapter、`media_jobs`、受理边界、零存储）仍以 [音频视频模型接入与统一媒体网关设计](音频视频模型接入与统一媒体网关设计.md) 与 [媒体上游协议契约与Mock上游规格](媒体上游协议契约与Mock上游规格.md) 为权威。
>
> 候选与 404/503 按可达资源账户的可见支持项（`exact` 或 `prefix`）及允许的映射源判定。目录只作元数据与计价提示。详见[自定义模型与模型映射设计](自定义模型与模型映射设计.md)和[同族映射矩阵](供应商与上游协议面重构设计.md)。

## 1. 接入概览

1. 视频通过 `POST /v1/video/generations` 创建，`GET /v1/video/generations/{task_id}` 轮询，`GET .../{task_id}/content` 下载。列表与取消也使用此路径族。
2. **统一面的请求体以 new-api 宿主层接受的结构为基线、再取超集**：new-api 统一面实际只接 `model/prompt/mode/image/images/size/duration/seconds/input_reference/metadata` 十个字段（§3.3），我们在此基础上额外接受 `width/height/fps/seed/n/response_format/user/audio/negative_prompt/resolution` 并放开「有图可省 prompt」（§4.2），并保留 `params_applied`/`params_ignored` 回显。
3. 视频任务返回顶层 `task_id`、`status`、`url`、`format`、`metadata`、`error` 等字段，不附加 `code/data` 包装或渠道、额度等内部信息。
4. **扩展通道只留一个：`metadata`。** 公开契约不再有 `provider_options`（不保留别名/双写）：视频、语音、长音频创建面统一用 `metadata`（new-api 同形），回显字段合并为 `metadata_applied`。代价与风险见 §5.1/§8（不再按 provider 命名空间隔离，靠「模型→厂商确定」与厂商自身校验兜底）。
5. 重排与向量的规范入口分别为 `/v1/rerank` 与 `/v1/embeddings`，图像规范化、音频 `stream_format` 与 `/v1/models/{id}` 尚未实施。

## 2. 网关入口

### 2.1 我们当前的 `/v1` 对外协议面

| 路径族 | 方法 | 状态 | 实现位置 |
| --- | --- | --- | --- |
| `/v1/chat/completions`、`/v1/responses`（含 SSE） | POST | 已实施 | 协议门 `backend-go/projects/gateway/internal/gatewayopenai/endpoint.go:63` |
| `/v1/models`、`/v1beta/models` | GET | 已实施 | 同上 + gemini 原生族 |
| `/v1/messages`（Anthropic native） | POST | 已实施 | `gatewayanthropic.IsNativeRequest` |
| `/v1beta/models/*`（Gemini native） | POST | 已实施 | `gatewaygemini.IsNativeRequest` |
| `/v1/images/generations`、`/v1/images/edits` | POST | 已实施（**上游透传**，无厂商 adapter） | 协议门 + 通用 openai 族出站 |
| `/v1/embeddings`（规范面；精确路径，按 `embeddings_json` 闸门） | POST | 已实施（OpenAI 形态透传，qwen 走兼容模式适配） | `gatewaypreauth/metadata_endpointmodes.go` + `chain_embeddings.go` |
| `/v1/embeddings/multimodal`（ark 私有子路径） | POST | 已实施（私有透传，不闸门、不归一） | 同上（精确路径排除） |
| `/v1/rerank`（Cohere/Jina 形态） | POST | 已实施（qwen DashScope 适配 + 响应归一） | `gatewayrerank` + `chain_rerank.go` |
| `/v1/audio/speech`、`/v1/audio/transcriptions`、`/v1/audio/translations` | POST | 已实施（adapter） | `backend-go/projects/gateway/internal/gatewaymedia/speechir.go` |
| `/v1/video/generations`（创建/列表/轮询/content/DELETE） | POST/GET/DELETE | 已实施（adapter） | `backend-go/projects/gateway/cmd/juhe-ai-gateway/chain_media_video.go` |
| `/v1/audio/jobs`（长音频任务族） | POST/GET/DELETE | 已实施（adapter） | 同上（kind 泛化） |
| `/v1/realtime`、`/v1/realtime/client_secrets` | GET WS / POST | 已实施 | `chain_realtime.go` |
| `/v1/files`、`/v1/containers`、`/v1/vector_stores` | * | 不支持 | 404 JSON（网关不做文件/向量库存储） |
| `/v1/moderations`、`/v1/completions`、`/v1/models/{id}` | — | **缺失** | 协议门不识别 → 404 `{"message":"资源不存在"}` |

#### Responses 与 Chat Completions 非 POST 请求

网关保留所有 Responses 与 Chat Completions POST 路径的既有处理。对 `/v1/responses`、`/v1/chat/completions` 与其子路径（含无版本前缀的入口和尾斜杠；无版本根形态由入口适配器补 `/v1` 后与 `/v1` 同义命中同一判定——responses 族无版本注册含 `/responses/{rest...}`，其尾斜杠与子路径进链按本表拒绝；chat 族无版本面只注册精确 `/chat/completions`，其尾斜杠变体 `/chat/completions/` 与无版本子路径未注册、到不了链，维持 kernel 404 兜底），仅按路径匹配，忽略查询串。预认证、用户请求限流、客户端 IP 熔断与 Key 可用性检查优先。通过后，非 POST 请求在选组前本地终止，返回 OpenAI 错误信封；405 响应是显式方法契约，kernel 不做 405→404 改写。

| 请求 | HTTP 状态与 `error.code` | 客户端行为 |
| --- | --- | --- |
| `/v1/responses` 根路径 GET，`Connection` 包含 `Upgrade` 且 `Upgrade` 包含 `websocket` | 426 `responses_websocket_unsupported` | 供 Codex 回退到 HTTP POST，可用 SSE。网关不升级连接，也不发送 WebSocket 升级头。 |
| `/v1/responses` 根路径其余非 POST、`/responses/compact` 的所有非 POST | 405 `responses_method_not_allowed`，附 `Allow: POST` | 改用 POST。 |
| `/v1/responses` 其他子路径的非 POST | 404 `responses_resource_unsupported` | 网关不支持 Responses 资源取回、轮询或删除。 |
| `/v1/chat/completions` 根路径（含尾斜杠）非 POST，含 WebSocket 握手 | 405 `chat_completions_method_not_allowed`，附 `Allow: POST` | 改用 POST。chat 族无 WebSocket 426 特例。 |
| `/v1/chat/completions` 其他子路径的非 POST | 404 `chat_completions_resource_unsupported` | 网关不支持 Chat Completions 资源取回、轮询或删除。 |

验收时每次拒绝只记一条失败用量，不推进组选择，不准备账户或调用上游。`request.accepted`、失败 endpoint 和请求快照只保留规范路径，资源子路径统一记为 `/v1/responses/{resource}`、`/v1/chat/completions/{resource}`，不记录原始资源 ID、查询参数或 User-Agent。客户端画像只允许已知枚举值。模型列表、媒体任务、Realtime 维持原有行为；messages 族非 POST 由协议门在认证前返回 404（协议门对 messages 方法敏感，非 POST 本就不属于已承接协议入口；chat 属 OpenAI 兼容族主入口、方法不收口会落进派发链产生误导 503，故纳入本拦截面）。

## 3. new-api 协议对照（调研基线）

### 3.1 协议面全清单

> 证据：`router/relay-router.go`、`router/video-router.go`、`router/task-router.go`、`router/task-plugin-protocol-router.go`、`pkg/jsplugin/routing.go`。只列对外的协议路径，管理面 `/api/*` 不在范围。

| 路径 | 方法 | new-api 行为 |
| --- | --- | --- |
| `/v1/models`、`/v1/models/{model}` | GET | 列表 / 单模型详情（按 header 切换 openai/anthropic/gemini 形态） |
| `/v1beta/models`、`/v1beta/openai/models` | GET | Gemini 形态列表 |
| `/v1/chat/completions`、`/v1/completions` | POST | OpenAI 对话 / 遗留补全 |
| `/v1/responses`、`/v1/responses/compact`、`/v1/responses`(WS) | POST/GET | Responses 协议、压缩、WebSocket |
| `/v1/messages` | POST | Anthropic native |
| `/v1beta/models/*` | POST | Gemini native（`:generateContent` 等） |
| `/v1/embeddings`、`/v1/engines/{model}/embeddings` | POST | 向量 |
| `/v1/images/generations`、`/v1/images/edits` | POST | OpenAI Images（`openai_image` host protocol） |
| `/v1/images/variations` | POST | 501 未实现 |
| `/v1/audio/speech`、`/transcriptions`、`/translations` | POST | OpenAI Audio |
| `/v1/rerank` | POST | 重排（Jina/Cohere 形态） |
| `/v1/moderations` | POST | OpenAI 审核 |
| **`/v1/video/generations`** | **POST** | **统一视频创建（本文重点）** |
| **`/v1/video/generations/{task_id}`** | **GET** | **统一视频轮询** |
| `/v1/videos`、`/v1/videos/{id}`、`/v1/videos/{id}/content` | POST/GET/HEAD | OpenAI 视频（`openai_video` host protocol） |
| `/v1/videos/{id}/remix` | POST | OpenAI 视频重混 |
| `/v1/realtime` | GET WS | 实时语音 |
| `/v1/tasks/{key}`、`/v1/tasks/{key}/artifacts[/{artifact_key}/content]` | POST/GET | 插件任务通用面（JS 插件声明路由） |
| `/v1/tools/search`、`/v1/tools/fetch` | POST | DeepSeek 搜索/抓取 |
| `/v1/alpha/search` | POST | Codex 独立搜索 |
| `/v1/files`、`/v1/vector_stores`、`/v1/fine-tunes` 等 | * | 未实现（`RelayNotImplemented`） |
| `/mj/*`、`/:mode/mj/*` | * | Midjourney 提交/查询 |

### 3.2 视频：两套面并存

| 面 | 端点 | 提交响应 | 轮询响应 | 产物 |
| --- | --- | --- | --- | --- |
| 统一面 | `POST /v1/video/generations` | `{id, task_id, status:"queued", model, created_at}`（`controller/relay.go` `presentTaskSubmission` 的 host fallback） | `{"code":"success","message":"","data":{…TaskDto}}`（`relay/relay_task.go` `videoFetchByIDRespBodyBuilder`，非 `/v1/videos/` 前缀都走这里） | 只有 `data.result_url`（上游直链，无代理） |
| OpenAI 面 | `/v1/videos`（`openai_video` host protocol，`pkg/jsplugin/routing.go`） | OpenAI video 对象（`presentTaskSubmission` 里 `Protocol=="openai_video"` 分支 → `task.ToOpenAIVideo()`） | `adaptor.ConvertToOpenAIVideo` → OpenAI video 对象 | `GET /v1/videos/{id}/content` 代理 |

路由注册（`router/video-router.go`）：统一面 `POST /v1/video/generations` 走 `PinTaskPluginEndpoint` → `PrepareTaskPluginEndpoint` → `Distribute` → `RelayTask`；`GET /v1/video/generations/:task_id` 直接 `RelayTaskFetch`；另有 `POST /v1/videos/:video_id/remix` 归 `RelayTask`。

**结论**：new-api 的 `/v1/video/generations` 不是 OpenAI 官方形态，而是 one-api 系的聚合层统一面（`dto/video.go` 的 `VideoRequest`/`VideoResponse`/`VideoTaskResponse` 即为该面的文档化定义）；它**没有**删除 `/v1/videos`，两者按客户端选择并存。juhe-ai 只提供统一面，取舍见 [D-023](../decisions/D-023-统一视频协议.md)。

### 3.3 统一视频请求体：宿主层的真实词表

> 证据：`relay/common/relay_info.go`（`TaskSubmitReq`）、`relay/common/relay_utils.go`（`ValidateBasicTaskRequest` / `validatePrompt` / `storeTaskRequest`）。统一面提交体在宿主层被反序列化为固定结构并存进 `task_request`，**未列字段直接丢弃**，随后才交给插件 `buildSubmitRequest`。

| 字段 | 类型 | 校验 / 语义 |
| --- | --- | --- |
| `model` | string | 路由与计费 |
| `prompt` | string | **必填**（`validatePrompt`：空 → 400 `invalid_request`「prompt is required」） |
| `mode` | string | 厂商模式（Kling `std`/`pro`） |
| `image` | string | 单图（URL/base64 字符串） |
| `images` | string[] | 多图；`len(images)==0` 时用 `image` 回填 |
| `size` | string | `"WxH"` 像素串（插件自行严格解析） |
| `duration` | int（或数字字符串） | 与 `seconds` 二选一，0..3600（`validateTaskDurationBounds`） |
| `seconds` | **string** | 同上；数字形态会因反序列化失败报 400 |
| `input_reference` | string | 图引用（与 `image` 同义） |
| `metadata` | object（或 JSON 字符串） | 厂商参数包；插件 `Object.assign(body, metadata)` 直接并入厂商请求体 |

**注意边界**：`width`/`height`/`fps`/`seed`/`n`/`response_format`/`user`/`resolution`/`generate_audio`/`vendorBody` 在 `plugins/tasks/*/plugin.js` 里确实被读取，但来源是 **native 路由与 `openai_video`（`/v1/videos`，原始 body 直通）**，**不是** `/v1/video/generations`（后者只得到上表十个字段）。把插件内部字段当成统一面协议字段是常见误读，本文不对齐它们。

### 3.4 响应形态：文档与运行时不符（必须知道的坑）

- **文档**（`docs/openapi/relay.json` 的 `VideoRequest`/`VideoResponse`/`VideoTaskResponse`）声明：提交 `{task_id,status}`；轮询 `{task_id,status,url,format,metadata{duration,fps,width,height,seed},error{code,message}}`，状态枚举 `queued|in_progress|completed|failed`。
- **运行时**：提交返回 host fallback `{id,task_id,status,model,created_at}`；轮询返回 `{code:"success",message:"",data:TaskDto}`，`TaskDto` 含 `user_id`/`channel_id`/`quota`/`properties`/`data`（上游原始快照）等内部字段，状态值是 `SUBMITTED|IN_PROGRESS|SUCCESS|FAILURE` 等任务词表。

- juhe-ai 使用 §4.2 的顶层响应结构，不镜像上游内部字段。

### 3.5 扩展机制：new-api 的三层做法

| 机制 | 位置 | 语义 | 网关支持范围 |
| --- | --- | --- | --- |
| `metadata: {…}` | 视频/音频请求体 | 厂商个例参数**直接并入厂商报文**（可覆盖同名规范字段） | **采纳为唯一扩展通道**（`provider_options` 退役），但收紧：只新增、不覆盖任何既有路径（含嵌套），冲突 400（§5） |
| `vendorBody: {…}` | 统一面请求体 | 整包厂商原生报文，绕过全部映射 | **不采纳**：绕过参数归一与审计，多厂商分组会串协议 |
| JS 插件协议声明 | `plugins/tasks/*/plugin.js` + `pkg/jsplugin` | 供应商以 JS 声明 `meta/routes/protocols`，宿主无需改代码即可新增原生路径、host protocol、查询与呈现 | **不采纳运行时**：我们以 Go adapter 注册表 + 模型目录 + endpoint mode 作扩展缝（§5.3） |

### 3.6 其它协议契约（new-api 事实）

**图像（`relaykit/dto/openai_image.go`）**：请求 `model/prompt/n/size/quality/response_format/style/user/background/moderation/output_format/output_compression/partial_images/stream/images/mask/input_fidelity` + 匿名字段透传（`Extra map[string]json.RawMessage`）；响应 `{created,data:[{url,b64_json,revised_prompt}],metadata?}`。

**向量（`relaykit/dto/embedding.go`）**：请求 `model/input(string|string[])/encoding_format(float|base64)/dimensions/user/seed/temperature/top_p/frequency_penalty/presence_penalty`；响应 `{object:"list",data:[{object:"embedding",index,embedding}],model,usage:{prompt_tokens,total_tokens}}`。

**重排（`relaykit/dto/rerank.go` + `relay/common_handler/rerank.go`）**：请求 `{model,query,documents[]（string|object）,top_n?,return_documents?,max_chunk_per_doc?,overlap_tokens?}`；响应 `{results:[{index,relevance_score,document?}],usage:{prompt_tokens,total_tokens}}`（非 OpenAI 上游按 Jina 形态归一）。

**音频（`relaykit/dto/audio.go`）**：`model/input/voice/instructions/response_format/speed/stream_format/metadata`（另含 vLLM-Omni 私有字段）；STT 为 multipart（`file/model/language/prompt/response_format/timestamp_granularities/temperature`）。

**错误信封（`relaykit/types/error.go` + `controller/relay.go`）**：`{"error":{"message","type","param","code"}}`，`type` 取 `openai_error|new_api_error|upstream_error|…`。

## 4. 对外协议契约

### 4.1 收敛表

> **"一套"的边界**：一条能力在一个协议族内只允许一套路径（视频：只留 new-api 统一面，删 Sora 面）。OpenAI / Anthropic / Gemini 三个**原生协议族**是不同客户端生态（`/v1/chat/completions`、`/v1/messages`、`/v1beta/models/*`），各自保留且互不替代——这不是"两套协议"，是三个生态各一条入口。

| 路径 | 是否提供 | 行为与边界 | 待补充 |
| --- | --- | --- | --- |
| `/v1/chat/completions` | 有 | 保持生成行为；非 POST 按 §2.1 在本地拒绝（根 405 + `Allow: POST`、子路径 404；无版本根形态同义，无版本子路径 kernel 404 兜底） | — |
| `/v1/responses`、`/v1/messages`、`/v1beta/models/*` | 有 | 保持生成行为，Responses 非 POST 按 §2.1 在本地拒绝（messages 非 POST 由协议门认证前 404） | — |
| `/v1/models` | 有 | 保持 | — |
| `/v1/models/{model}` | 无 | 采纳（列表同源的单模型投影，供 SDK 探测） | P2 |
| `/v1beta/openai/models` | 无 | 不采纳（`/v1/models` 已覆盖；仅 Gemini OpenAI 兼容前缀有需求时再加） | — |
| `/v1/images/generations`、`/v1/images/edits` | 有（透传） | 保持 + **规范化为统一图像面**（厂商 adapter 补齐、stream 语义显式化） | P2 |
| `/v1/images/variations` | 无 | 不采纳（上游几乎无对应能力） | — |
| `/v1/embeddings` | 有（透传） | 规范声明（`encoding_format`/`dimensions`/多模态子路） | — |
| `/v1/engines/{model}/embeddings` | 无 | 不采纳（Gemini 遗留形态） | — |
| `/v1/audio/speech|transcriptions|translations` | 有 | 保持（已是 OpenAI 形态）；`provider_options` → `metadata`，补 `stream_format` 语义声明 | `stream_format` |
| `/v1/audio/jobs` | 有（自有扩展） | 保持（OpenAI 无对应，平台自有异步面） | — |
| `/v1/rerank` | 有 | Cohere/Jina 形态 | — |
| `/v1/moderations` | 无 | 不采纳（仅 OpenAI 有；与内容安全策略重复） | — |
| `/v1/completions` | 无 | 不采纳（遗留补全；需要时按 OpenAI 族透传加法接入） | — |
| `/v1/video/generations`（`POST`/`GET`/`DELETE`）+ `/{task_id}` + `/{task_id}/content` | 有 | **唯一视频面**（new-api 统一面 + 同路径族的列表/取消/产物方法扩展） | — |
| `/v1/videos` 全套 | 无 | 404，不兼容转发 | — |
| `/v1/videos/{id}/remix` | 无 | 不采纳（随 `/v1/videos` 一并消失；低频，需要时再评估） | — |
| `/v1/realtime`、`/client_secrets` | 有 | 保持 | — |
| `/v1/tasks/*`（插件任务面） | 无 | 不采纳（我们无 JS 插件体系；`/v1/video/generations` + content 已覆盖） | — |
| `/v1/tools/search|fetch`、`/v1/alpha/search` | 无 | 不采纳（厂商私有能力，不是协议） | — |
| `/mj/*`、Suno | 无 | 不采纳（供应商不在注册表） | — |
| `/v1/files`、`/v1/vector_stores`、`/v1/containers` | 无 | 404 JSON | — |

### 4.2 统一视频面契约（`/v1/video/generations`）

#### 4.2.1 `POST /v1/video/generations`

- 认证：网关 API Key（`Authorization: Bearer` 或 `x-api-key`，与其余 `/v1` 一致）。
- 请求：`application/json` 对象。**不接受 multipart**（视频面不再有文件上传形态）；非 JSON → 400。
- 车道与候选：`video` lane；候选账户须启用 `video_create`，模型须属 `mode=video` 目录（§6.1）。

| 字段 | 类型 | 层 | 语义与校验 | 内部映射 |
| --- | --- | --- | --- | --- |
| `model` | string | L1 | 必填；目录/映射解析同其他媒体创建面 | dispatch model |
| `prompt` | string | L1 | **无图必填**；有 `image`/`images`/`input_reference` 时可省（省则厂商侧只带图）。new-api 统一面恒要求 prompt（§3.3），我们是其超集 | `Prompt` |
| `image` | string | L2 | 首帧图，公网 URL 或 base64 data URL；网关只透传不下载 | `InputReference` |
| `images` | string[] | L2 | 参考图数组；P0 仅接受 1 个，`len>1` → 400（能力边界，不静默截断） | `InputReference`（唯一元素） |
| `input_reference` | string | L2 | `image` 的同义别名（OpenAI 词）；同时给出且值不同 → 400 | `InputReference` |
| `duration` | number | L2 | 时长（秒，>0）；与 `seconds` 同时给出且不等 → 400 | `Seconds` |
| `seconds` | number \| string | L2 | 同义别名（`"4"` 与 `4` 等价） | `Seconds` |
| `size` | string | L2 | `"WxH"` 像素串（严格两段正整数、小写 `x`）；与 `width/height` 不一致 → 400；adapter 不支持尺寸入参（如 minimax）→ `params_ignored` 回显且**不进入计费快照**（`Size` 留空，不按未生效尺寸冻结分辨率档） | `Size`（capability 位 `SupportsSize`） |
| `width`/`height` | int | L2 | 必须成对；仅当无 `size` 时参与换算成 `"WxH"` | `Size` |
| `fps` | int | L2 | ≥1；adapter 不支持 → `params_ignored` 回显 | 新增 `FPS`（capability 位） |
| `seed` | int | L2 | 随机种子；不支持 → ignored | `Seed` |
| `n` | int | L2 | ≥1，默认 1；`n>1` 且 adapter 不支持 → 400 | `N` |
| `response_format` | string | L2 | **仅 `url`**（零存储不返回内联 base64）；其它值 → 400 | — |
| `user` | string | L2-接受 | 调用方标识，**只进审计**，不透传上游；当前进 `params_ignored`（不静默丢弃） | 新增 `User` |
| `audio` | bool | L2 | 原生音轨开关；不支持 → ignored | `Audio` |
| `negative_prompt` | string | L2 | 负向提示；不支持 → ignored | `NegativePrompt` |
| `resolution` | string | L2 | 档位（`480p`/`720p`/`1080p`…）；与 `size` 冲突 → 400；当前无 adapter 声明 `SupportsResolution`，单独传入只回显 `params_ignored`，待 adapter 实现后才作为换算输入 | 新增 `Resolution` |
| `mode` | string | L2-接受 | new-api 宿主词表字段（`std`/`pro` 等厂商模式）；当前无 adapter 映射 → 恒进 `params_ignored`（接受不丢弃、不静默） | 新增 `Mode`（P2 再给 adapter 映射） |
| `metadata` | object \| JSON 字符串 | L3（唯一扩展通道） | 厂商参数包（字符串形态按其 JSON 解析，行为与 new-api 一致）；**只新增路径，任何既有路径（含 `parameters.size` 等嵌套路径）冲突 400 `metadata_conflict`**；新增键并入厂商报文，未知键由厂商裁决 | 新增 `Metadata` |

规则要点：

0. **超集声明**：本表相对 new-api 统一面的十个字段是超集（多接受 `width/height/fps/seed/n/response_format/user/audio/negative_prompt/resolution`，并放开有图省 `prompt`）；new-api 客户端按其词表发请求可原样工作，我们多接受的字段对它们是加法。
1. **扩展只有 `metadata` 一条通道**：不分厂商、只做"补字段"；不再有 `provider_options`（退役，不保留别名、不做双写；旧请求携带该键按未知字段忽略）。多厂商混合分组下的参数串扰风险与缓解见 §5.1/§8。
2. 生效键名回显：`params_applied`（规范字段）、`params_ignored`（规范字段被忽略）、`metadata_applied`（metadata 实际并入的键名，取代原 `provider_options_applied`）。
3. 参数类错误一律 400 `invalid_request_error`，`message` 指明字段与原因；不降级、不猜测、不改写用户值（沿用媒体契约 §2.4）。

请求示例（文生视频）：

```json
{
  "model": "sora-2",
  "prompt": "宇航员站起身走了",
  "duration": 4,
  "size": "1280x720",
  "seed": 20231234,
  "metadata": { "camera_fixed": false }
}
```

图生视频（`prompt` 可省、用 `image`）：

```json
{
  "model": "glm-cogvideox-...",
  "image": "https://example.com/first-frame.jpg",
  "duration": 5,
  "size": "720x1280"
}
```

#### 4.2.2 提交响应（200）

```json
{
  "task_id": "video_3f9c1a2b4d5e6f708192a3b4",
  "status": "queued",
  "model": "sora-2",
  "created_at": 1763540000,
  "provider": "gpt",
  "provider_job_id": "video_abc123",
  "params_applied": ["model", "prompt", "duration", "size", "seed"],
  "params_ignored": [],
  "metadata_applied": ["camera_fixed"]
}
```

- 提交响应只有 `task_id`（new-api 文档字段）；**不再给 `id` 别名**（那是其运行时遗留字段，且原 `/v1/videos` 的 `id` 已随面删除）。
- `created_at` 为 Unix 秒。
- `provider`/`provider_job_id`/`params_*` 为既有诊断字段（媒体设计 §6 固定回显），对 new-api 客户端是**加法**，不影响解析。

#### 4.2.3 轮询响应（`GET /v1/video/generations/{task_id}`）

```json
{
  "task_id": "video_3f9c1a2b4d5e6f708192a3b4",
  "status": "completed",
  "url": "https://gateway.example.com/v1/video/generations/video_3f9c1a2b4d5e6f708192a3b4/content",
  "format": "mp4",
  "metadata": { "duration": 4.0, "fps": 24, "width": 1280, "height": 720, "seed": 20231234 },
  "model": "sora-2",
  "created_at": 1763540000,
  "completed_at": 1763540042,
  "provider": "gpt",
  "provider_job_id": "video_abc123",
  "params_applied": ["model", "prompt", "duration", "size", "seed"],
  "params_ignored": [],
  "metadata_applied": ["camera_fixed"]
}
```

- `status` 词表：`queued` / `in_progress` / `completed` / `failed`（new-api 文档词表）+ 本地终态 `cancelled` / `expired`（既有 `media_jobs` 词表，加法）。
- `url`：**只在 `completed` 出现**，恒为网关 content 端点绝对地址（§4.2.4）。不返回上游原始产物地址。
- `format`：产物扩展名；无法判定时 `"mp4"`。
- `metadata`：**响应侧元数据**（与请求侧扩展包同名不同义，new-api 文档如此）；`duration` 优先取终态实测秒（`media_jobs.usage.outputVideoSeconds`），无实测回落请求生效值；`fps`/`width`/`height`/`seed` 取创建时冻结的请求快照；无值字段省略。
- `error`：仅在 `failed`/`cancelled`/`expired` 出现，`{code,message}`（脱敏后的终态摘要，沿用 `media_jobs.error`）。
- 任务不存在或非本人 → 404（不区分两种情况）：任务族按 id 前缀给出 `video_not_found` / `audio_job_not_found`；`/v1/video/generations` 只服务 `kind=video` 行、`/v1/audio/jobs` 只服务 `kind=audio_transcription` 行，跨族拿同一 id 访问同样按不存在返回 404（不泄露归属）。

#### 4.2.4 产物下载（`GET /v1/video/generations/{task_id}/content`）

- 账户亲和直连、边收边转、零存储（复用现有 `serveMediaJobContent`）。
- 本地 `expired` 终态（retention 清理）优先返回 410 `media_artifact_expired`，不以 409「未完成」混淆；其余非 `completed` → 409 `media_job_not_completed`。上游 404/410、产物 URL 缺失或已被清理 → 410 `media_artifact_expired`。
- 轮询响应与列表项的 `url` 只在 `completed` 出现，构造时优先采用反代的 `X-Forwarded-Proto` / `X-Forwarded-Host`（各自取首个值），其次请求 scheme/host；scheme 仅保留 `http`/`https`，无 host 时回落相对路径。
- 该端点是 new-api 的**方法扩展**（new-api 只回上游直链，无代理）；对我们必需：产物地址可能内嵌上游凭据，且零存储不缓存。仍属同一路径族，不构成第二套协议。

#### 4.2.5 列表与取消（同一路径族的方法扩展）

| 端点 | 响应 | 语义 |
| --- | --- | --- |
| `GET /v1/video/generations?limit=20` | `{"object":"list","data":[<§4.2.3 统一 job 对象>]}` | 按当前 API Key（或系统账户）过滤；`limit` 默认 20、上限 100、非法回落默认 |
| `DELETE /v1/video/generations/{task_id}` | `204` | 非终态取消；上游无取消端点则本地收敛 `cancelled`（并发终态守卫不变）。已是终态（completed/failed/cancelled/expired）时幂等 204，不水合账户、不请求上游、不删除本地行或产物 |

两者复用现有 `serveMediaJobList` / `serveMediaJobCancel`，行为与错误码不变；**列表项改为统一 job 对象（`task_id` 取代 `id`、无 `object:"video"`）**，与轮询响应同形。

#### 4.2.6 唯一面（无兼容面）

- 视频只有这一套路径：`/v1/videos*` 在协议门移除，直接 404；不保留 301/410 转发、不保留旧响应字段别名（如 `seconds_length`）。
- 路径族内的非法形态（未定义方法、尾斜杠、多余路径段、未定义子路径）同样在网关本地收敛为 404 `not_found`，不落通用派发链、不请求上游；POST 仅精确匹配集合路径 `/v1/video/generations` 才是创建。
- 列表/取消/下载都在 `/v1/video/generations` 路径族内，是方法扩展而非第二套协议。

### 4.3 存量客户端与任务

使用 `/v1/videos` 的客户端需切换至 §4.2 的路径和响应字段。演练场内部调用统一路径，前端仍使用自身的 `/playground/videos` 管理接口。

**存量任务**：删除的是路径不是数据；已创建任务的 `video_*` id 仍可通过新路径查询与下载（`media_jobs` 按 id 定位，不依赖入站路径）。

### 4.4 重排协议（`POST /v1/rerank`）

> 事实校正：重排**不是 OpenAI 家族协议**（OpenAI 无 rerank 端点）；它的行业事实标准是 Cohere/Jina 的 `{query,documents,top_n,return_documents}` → `{results[{index,relevance_score,document}],usage}` 形态，new-api 只是沿用它并作为聚合层默认面。因此本节按 Cohere/Jina 形态定义，而非按 OpenAI。

请求（JSON 对象）：

| 字段 | 类型 | 必填 | 语义 |
| --- | --- | --- | --- |
| `model` | string | 是 | 重排模型（目录 `mode=rerank`） |
| `query` | string | 是 | 查询文本 |
| `documents` | array | 是 | 元素为 string，或 `{"text": "…"}`；DashScope 适配要求对象含非空 `text`，其它对象字段透传由上游裁决 |
| `top_n` | int | 否 | 返回前 N 条；缺省返回全部 |
| `return_documents` | bool | 否 | 是否回显原文，默认 false |
| `max_chunk_per_doc` | int | 否 | 兼容透传（Jina 词）；DashScope 无对应参数，适配时忽略（不报错） |
| `overlap_tokens` | int | 否 | 兼容透传（Jina 词）；DashScope 无对应参数，适配时忽略（不报错） |

响应（200）：

```json
{
  "results": [
    { "index": 0, "relevance_score": 0.9912, "document": { "text": "…" } }
  ],
  "usage": { "prompt_tokens": 128, "total_tokens": 128 }
}
```

- `document` 仅在 `return_documents=true` 出现；网关归一阶段再兜底一次：上游忽略 `top_n` 且返回条数超出时，先按 `relevance_score` 稳定降序再裁剪前 N 条；`return_documents=true` 而上游未回显 `document` 时，按结果 `index` 从请求原文回填（字符串文档归一为 `{text}`，对象文档保留原样）。上游回显 `null`、空串、空对象或仅含空 `text` 的对象均视为未回显；上游非标准回显字符串时同样归一为 `{text}`。
- 响应**不发明** `id`/`meta`（new-api OpenAPI 有、代码无；以代码为准）；上游 usage 兼容 `prompt_tokens`/`input_tokens`/`total_tokens` 与 Cohere `meta.billed_units.input_tokens`，统一输出 `{prompt_tokens,total_tokens}`。
- 车道：`text` lane（同步 JSON、无流式、无会话亲和）；候选账户须启用 `rerank_json` endpoint mode（见 §6.3），模型须属 `mode=rerank` 目录。
- 计费：按输入 token（`usage.prompt_tokens` 优先；仅 `total_tokens` 时按 total 回填，不启用请求侧文本自算），行项沿用文本输入 token；目录新增秒价/单价前不虚计。上游 2xx 无任何 usage 证据时 0 计费并标记 `usage_missing`（不猜测）。
- 上游映射：Jina/Cohere 等 Cohere 形态可直接透传（model 原值透传；重排可在账户内做 `rerank → rerank` 同域改名映射）；DashScope `text-rerank` 需 `{model,input:{query,documents},parameters:{…}}` 适配。`POST /api/v1/services/rerank/text-rerank/text-rerank`，请求 `{model,input:{query,documents[]},parameters:{top_n?,return_documents?}}`，响应 `{output:{results[]},usage:{total_tokens}}`；`gte-rerank-v2` 单请求 query+documents 上限 30000 tokens。百炼为当前唯一启用的重排上游；方舟仅有 `/api/v3/rerank` 代码引用但仓库官方口径未证实，GLM 无端点/价格证据，两者均不收录。
- 错误：OpenAI 信封；参数 400（`gatewayrerank.ParseRequest` 本地校验，禁止空 query/空 documents/非对象 body）、请求名无可见账户支持项/映射源 404 `model_not_found`（按账户声明与可见性判定，不按平台目录成员资格）、可见声明被硬过滤后无候选 503 `model_target_group_unavailable`。

### 4.5 图像 / 向量 / 音频

**图像**（OpenAI Images 为规范面）：

- 规范请求 `prompt/model/n/size/quality/response_format/style/user/background/moderation/output_format/output_compression/partial_images/stream`；响应 `{created,data:[{url,b64_json,revised_prompt}]}`。
- 现状：**纯透传**，只有上游本身就是 OpenAI 兼容图像端点（gpt、volcengine ark、xai）可用；qwen（DashScope 多模态生成）与 glm（CogView）图像域在能力矩阵中是关闭的（`backend-go/projects/gateway/internal/accounts/accountscore/capabilityallowed.go` 的 `capabilityDomainMatrix`）。
- 缺口：①两厂商 adapter（请求/响应归一）；②`stream: true`（partial images SSE）支持评估——当前图像走非流式 JSON 管道；③`response_format=b64_json` 在零存储下的透传边界（上游返回 base64 时不落盘，直接转发）。

**向量**：

- 规范面即 OpenAI Embeddings；`input` 支持 string / string[]；`encoding_format`/`dimensions` 透传。`POST /v1/embeddings` 精确路径按 `embeddings_json` 闸门做候选过滤，请求体不进入 chat 模型映射/兼容性改写链。
- 上游：OpenAI 兼容厂商走 base_url 版本根直拼规范小写 `/embeddings`（入站路径大小写不改变出站路径）；qwen 向量档 base_url 为 compatible-mode 版本根（`https://dashscope.aliyuncs.com/compatible-mode/v1`），同款直拼 `POST /embeddings`。
- 大 batch 响应体积随条数×维度增长；`/v1/embeddings` 与 `/v1/embeddings/multimodal` 的 2xx 响应不进入 1 MiB 全量协议校验，按有界透传发送（usage 由尾部捕获消费），避免合法大 batch 被 502 拒绝。
- 目录：qwen `text-embedding-v4` 的 `supportedAPIProtocols` 由 Gemini 原生 `embed_content` 回正为 `embeddings`；方舟 `doubao-embedding-vision-251215` 仅支持私有 `/api/v3/embeddings/multimodal`（标准 `/api/v3/embeddings` 报 400，实测证据见《火山方舟账号接入》），因此**不进入** `embeddings_json` 规范面，也不扩 ark account 词表。
- `/v1/embeddings/multimodal`（ark 私有子路径）保持现状，**不算规范面**，不闸门、不归一。
- 缺口：Gemini 原生 `:embedContent` 已在 Gemini native 面支持，但没有公开 `/v1/embeddings` → Gemini 的桥接，`:batchEmbedContents` 未见支持；维持"不默认新增跨协议转换"（同族约束）。

**音频**：

- 三个同步端点已是 OpenAI 形态，保持；新增声明：`stream_format`（speech SSE）当前不支持 → 400 而非静默降级（实施前按实际行为核实——现行透传链可能直接送上游）。speech 的扩展参数统一用 `metadata`（按 §5 规则）：gemini/minimax/volcengine adapter 合并进各自出站报文，glm/openai 直连面剥离网关通道键；`provider_options` 不再接受（退役，直连面剥离且不产生回显）。
- STT 的 `response_format` 非 JSON（`text`/`srt`/`vtt`/`verbose_json`）为透传语义，转换型 adapter（gemini/minimax）不支持时 400。

### 4.6 不采纳清单（结论与理由）

| 项 | 理由 |
| --- | --- |
| `/v1/completions` | 遗留补全协议；我们十家真实厂商与 `generic` 通用中转仅部分支持且已被 Chat/Responses 覆盖。按需以透传加法接入，不进入规范面 |
| `/v1/moderations` | 仅 OpenAI 有；平台侧内容安全由"安全策略"承担，重复建设 |
| `/v1/images/variations` | 上游几乎无对应能力 |
| `/v1/videos/{id}/remix` | 低频；且需引用原任务产物，零存储下语义复杂 |
| `/v1/tasks/*` 插件任务面 | 依附 JS 插件体系；我们以 `/v1/video/generations` + content 覆盖同类需求 |
| `/v1/tools/search|fetch`、`/v1/alpha/search` | 厂商私有能力（DeepSeek/Codex），不是可替换协议 |
| `/mj/*`、Suno | 供应商不在注册表（十家真实厂商 + `generic` 通用中转），接入即违背供应商边界 |
| `/v1/engines/{model}/embeddings` | Gemini 遗留形态，无客户端依赖 |
| `vendorBody` | 绕过参数归一/审计/多厂商隔离（§5.2） |
| JS 插件运行时 | 见 §5.3 |

## 5. 扩展机制

### 5.1 `metadata`（唯一扩展通道）

- 所有媒体创建端点接受：视频 `POST /v1/video/generations`、语音 `POST /v1/audio/speech`、长音频 `POST /v1/audio/jobs`；图像 adapter 落地时同规则开放。multipart 的 STT 不适用（无 JSON body）。
- 对象或 JSON 字符串两种形态（与 new-api 一致）。
- 只允许"新增路径"：与规范字段同名，或命中 adapter 声明的规范路径（**与基础报文本次是否写入无关**，如请求未传 size 时的 `parameters.size`、未传 seconds 时的 `parameters.duration`，以及 `contents` 等嵌套路径）→ 400（`code=metadata_conflict`，`message` 指明冲突路径），**不覆盖**。递归合并只新增叶子键，不覆盖任何既有值。这是相对 new-api「metadata 可覆盖 body」的唯一收紧，理由是静默覆盖会让 `params_applied`/计费快照/审计失真（低档位请求 + metadata 抬高上游分辨率/时长会形成计费绕过）。
- 逐键并入厂商报文，未知键由厂商裁决（可能被厂商 400，网关不改写、不丢弃、不重试）。
- 应用结果回显 `metadata_applied`（键名数组，不含值）；响应不再有 `provider_options_applied`。同步 `/v1/audio/speech` 的响应是音频字节、无 JSON 体，因此该面不回落显字段（键名以链内 metadata 合并日志与上游报文核对）。
- **`provider_options` 退役**：`gatewaymedia.ExtractProviderOptions` / `MergeProviderOptions` / `AppliedProviderOptionKeys` 的公开入口下线，内部参数合并改为「规范映射后按 `metadata` 只新增、不覆盖任何既有路径」；`media_jobs.request_snapshot_json.providerOptionsApplied` 停止写入也不再读取（历史行的该键不展示，不影响任务执行与轮询）。
- 风险与缓解：`metadata` 不再按 provider 命名空间隔离，混合分组下同一模型若跨厂商可能把 A 的参数发给 B。缓解：①模型目录/映射保证同模型同厂；②adapter 只消费自己认识的键，未知键交给厂商拒绝；③`metadata_applied` 回显让用户可核对。该风险是"直接抄生态"的代价，已记入 §8。

### 5.2 不采纳 `vendorBody`

new-api 的 `vendorBody` 是给"原生路由"客户端直接搬运厂商报文的逃生门。我们不采纳，原因：①绕过 L1/L2 归一，`params_applied`/能力裁决/计费口径全部失效；②同分组多厂商时把厂商 A 的报文发给厂商 B；③审计将无法区分"用户原始意图"与"网关改写"。需要原生报文的用户应直连厂商 API。

### 5.3 适配器边界

供应商接入使用 Go adapter 注册表、模型目录 seed、endpoint mode 和能力矩阵。适配器需通过编译期检查、单元测试与 Mock 上游验证。不执行用户上传的 JS 脚本。

### 5.4 新增一个协议面的接入清单（可重复流程）

后续任何新协议（如 video 之外的音频变体、视觉理解、批处理任务）按同一条流水线接入，避免又散落到各文档：

| 步 | 动作 | 产出 / 校验 |
| --- | --- | --- |
| 1 | 对外契约先落文档（本文新增节 + 接口契约与权限矩阵新节） | 路径、方法、请求/响应、错误码、状态词表、优先级 |
| 2 | 协议门与根形态注册 | `gatewayopenai.IsProtocolRequestPath` + `chain_gateway_root.go` |
| 3 | 车道与候选门 | `RequestLane`（尽量复用 text/image/audio/video）+ endpoint mode（新增 token 时评估 schema revision） |
| 4 | 目录与计费 | catalog `mode`、价格字段与行项（按《模型价格与用量统计口径》口径） |
| 5 | 执行面 | 能透传就透传（上游同形）；需要跨厂商归一时写 IR + adapter，禁止在组合根写 switch |
| 6 | Mock 与验收 | Mock 上游场景 + 单测 + fullchain E2E；错误码与状态机逐条验收 |
| 7 | 前端与文档 | 账户能力常量、`docs/functions/README.md` 维护规则、部署影响（如有） |
| 8 | 弃用策略 | 一套协议一个面：旧面直接删除（不做重定向/兼容层），字段重命名同样不做双写；破坏性变更写进发布说明与迁移示例 |

## 6. 内部映射与实现要点

### 6.1 复用面（零新机制）

| 关注点 | 复用 |
| --- | --- |
| 状态存储 | `media_jobs`（唯一视频面读写该表，job id 前缀 `video_`；存量行不迁移） |
| 调度 | `StatelessMediaDispatch`（受理边界：2xx + job id） |
| 车道 | `gatewaymedia.RequestLaneForPath` 增 `/v1/video/generations` → `LaneVideo` |
| 候选过滤 | `video_create`（POST）/ `video_get`（GET 轮询）/ `video_content`（GET content）——**无新 endpoint mode、无 schema 变更** |
| 账户映射 | `video_generation` 族（`POST /v1/video/generations` 创建形态） |
| 参数归一 | `gatewaymedia.ParseVideoParams`（扩字段） |
| adapter | 现有 `videoAdapters` 注册表（openai/gemini/glm/xai/minimax/volcengine/qwen） |
| 响应渲染 | 统一面渲染器（把 `chainVideoJobObject` 映射为 §4.2 命名：`task_id`/`url`/`format`/`metadata`），不再有第二套渲染 |
| 审计/计费 | 链路不变（终态轮询驱动回填）；计价口径以计费域权威文档为准 |

### 6.2 视频适配与验证

协议入口、演练场与媒体任务共用 §4.2 的路径和 `task_id`。快照使用 `MetadataApplied`，不再读取 `ProviderOptionsApplied`。

测试面：`gatewaymedia/videoparams_test.go`（新字段与冲突矩阵）、`chain_media_video_test.go`（形态判定、创建、轮询、content、错误码）、`gatewaypreauth/metadata_endpointmodes_test.go`（mode 映射）、`gatewayopenai` 协议门测试、Mock 上游 `media_video_*` 场景复用、fullchain E2E（`acceptance/fullchain_media_video_test.go`）加统一面用例。

### 6.3 目录 / 计费 / endpoint mode（rerank/embeddings）

| 项 | 改动 |
| --- | --- |
| endpoint mode | `rerank_json` 与 `embeddings_json`（两 mode 归属 embedding/rerank 独立能力域，chat 域锚集收回 13 值，见 [AI账户能力域向量重排拆分设计](AI账户能力域向量重排拆分设计.md) §3）：`shared/contracts/connector_registry.go`、`shared/platform/capabilitydomain`、`providers/endpoint_modes.go`、`accounts/endpoint_modes.go`（+ `accountscore`）、`gatewaypreauth/metadata_endpointmodes.go`、`gatewayopenai/endpoint.go`、`gatewayresponse/nonstreamjson.go`、`cmd/juhe-ai-gateway/chain_catalog.go`、`business/settings/settings.go`、`frontend` 类型/选项/能力域/供应商能力面 |
| schema | `accounts.health_check_endpoint_mode` 与 `account_endpoint_modes.endpoint_mode` 的 CHECK 词表均包含 `embeddings_json` 和 `rerank_json`。 |
| 目录 | `ProviderCatalogModeValues` 增 `rerank`（模型选择/管理面按文本分类展示，不新增 Tab）；`modelSeedProtocolEndpointModes` 增 `embeddings`→`embeddings_json`、`rerank`→`rerank_json`；qwen `gte-rerank-v2` 新增行（`mode=rerank`，输入 $0.11428571428571428/1M = 0.8 元/百万 ÷7.0，`maxInputTokens=30000`），qwen `text-embedding-v4` 协议回正为 `embeddings` |
| 计费 | 输入 token 行项（复用文本口径），无输出 token；usage 缺失不虚计。响应归一保证 `usage.prompt_tokens` 可用（total-only 上游按 total 回填） |
| 能力矩阵 | 向量与重排分别检查 `embedding` 和 `rerank` 能力域，按连接注册表选用协议。Gemini OpenAI Chat 只开放 chat 对，Gemini 向量由 native 档案 `embed_content` 承载。 |

## 7. 验收与未实施范围

### 7.1 统一视频面

1. `POST /v1/video/generations` 用 Mock 上游 `media_video_*` 场景创建成功，返回 `task_id`/`status=queued`/`created_at`；`media_jobs` 落一行，`kind=video`。
2. `GET /v1/video/generations/{task_id}` 在 queued/in_progress/completed/failed 四态各返回 §4.2.3 形态；completed 的 `url` 为网关绝对地址且可经 `GET /v1/video/generations/{task_id}/content` 取回字节。
3. `GET /v1/video/generations`（列表）与 `DELETE /v1/video/generations/{task_id}`（取消）行为与旧实现一致（仅路径变化）；取消后轮询返回 `cancelled`。
4. 创建时 `n=2`（不支持该能力的 adapter）→ 400；`images` 两个 → 400；`metadata` 键与 `prompt` 同名 → 400 `metadata_conflict`；`response_format=b64_json` → 400。
5. `metadata.camera_fixed` 被 adapter 消费且回显在 `metadata_applied`；请求携带 `provider_options` 时按未知字段忽略且不产生回显。
6. **`/v1/videos*` 全族 404**（协议门移除，不留重定向）；演练场视频页走新路径仍可用（内部派发断言 `/v1/video/generations*`）。
7. 存量视频账户无需改动即可命中候选（`video_create` 复用）；存量 `media_jobs` 行可用新路径轮询/下载。
8. 语音 `POST /v1/audio/speech` 与长音频 `POST /v1/audio/jobs` 用 `metadata` 传厂商参数生效，`provider_options` 不再生效且不回显。
9. 路径族边界：未定义方法、尾斜杠、多余路径段与未定义子路径在本地 404 `not_found` 且零上游出站；`/v1/video/generations` 与 `/v1/audio/jobs` 跨族拿同一 id 访问返回 404（`video_not_found`/`audio_job_not_found`）；本地 `expired` 任务 content 返回 410 `media_artifact_expired`；终态 DELETE 幂等 204（不水合账户、不请求上游）；反代请求的轮询 `url` 采用 `X-Forwarded-Proto`/`X-Forwarded-Host`。

### 7.2 向量与重排

连通性探测使用独立能力域，不执行 J1 真实模型探针，也不提供人工测试请求模板。完整 fullchain E2E 尚未验证。图像、音频及单模型查询的缺口见 §7.3 和[待办 T214](../待办与阻塞事项.md)。

- **协议门/候选过滤**：`gatewayopenai.IsProtocolRequestPath` 识别 `/rerank`；`gatewaypreauth.RequestSupportedEndpointMode` 把精确 `/v1/embeddings`、`/v1/rerank` 映射为 `embeddings_json`/`rerank_json`；`/v1/embeddings/multimodal` 不命中（维持私有透传）。
- **重排链**：`internal/gatewayrerank`（请求解析/校验、DashScope 报文构造、响应归一、`IsRequestPath`）；`chain_rerank.go` 负责 qwen 服务路径与通用直拼、model 原值透传、响应归一；响应变换在 Code Assist/通用映射之前短路。`gatewayresponse/nonstreamjson.go` 对 `/rerank` 增加 `results` 数组结构校验，`nonstream.go` 纳入已知非流式 JSON 路径。
- **向量链**：`chain_embeddings.go` 负责精确路径判定、qwen 兼容模式 URL、OpenAI 形态透传（不进入 chat 映射/兼容性改写链）。

- **请求边界**：`/rerank`、`/embeddings`、`/embeddings/multimodal` 仅接受 POST；`/embeddings/*` 未支持子路径与错误方法在协议门后返回既有 404 JSON，不进入派发链。重排响应读取上限 1 MiB，超限按上游协议错误处理；embeddings 2xx 响应不设 1 MiB 协议校验（合法大 batch 按有界透传）。
- **安全策略**：出站脱敏新识别 OpenAI Embeddings / Rerank 两族（家族总数七），扫描 `input`（字符串或数组，元素可为字符串或 `{text}`）、`query`、`documents`（字符串或 `{text}`）；向量族不注入占位符引导提示。

- `RequestSupportedEndpointMode` 路径统一小写后再匹配，`/v1/Embeddings`、`/v1/RERANK` 与协议门/链守卫行为一致；Gemini camelCase token 的匹配同步小写化。

- Gemini native secret 投影词表补 `embed_content`，并新增与 `accountscore.GeminiEndpointModeValues` 的逐值一致性测试；避免 legacy credentials 回退静默丢向量声明，或仅声明 `embed_content` 时被过滤成空集后按“无约束”放行。
- 输入-only 用量零计费：`gatewayopenai.ExtractUsage` 在输入、输出均为 0/缺失且 `total_tokens>0` 时把 total 回填为输入（输出非零时不回填，避免把 chat output 当输入）；rerank `normalizeUsage` 改为非零优先、全零保留，并补 `prompt_tokens:0`/`input_tokens:0`/仅 total/`total_tokens:0` 用例。

- rerank `return_documents=true` 时上游 `document:null`/空串/空对象按请求原文回填；`stream` 非布尔值（`"true"`/`1`）按非法流式 400；补用例。

### 7.3 P2 剩余：图像/音频规范化与厂商 adapter

按 §4.5 缺口逐项立项（qwen/glm 图像 adapter、gemini 向量桥接核实、speech `stream_format` 语义、`models/{id}`）。视频面**不再评估 multipart**（统一面 JSON-only 为固定约束）。向量与重排不按目录 `mode` 筛选候选，错误模型组合可能由上游返回 4xx。是否额外校验需先与账户支持项契约对齐。

## 8. 风险与边界

| 风险 | 影响 | 处置 |
| --- | --- | --- |
| new-api 客户端依赖运行时 `{code,data}` 而非文档契约 | 少数客户端解析失败 | 顶层按文档契约；**不提供** `data` 镜像，文档写明 |
| `url` 依赖 `Host`/`X-Forwarded-Proto` 构造绝对地址 | 反代配置异常时 URL 不可用 | 缺失回落相对路径；部署文档登记反代需透传 `Host` 与 `X-Forwarded-Proto`（`docker/single-server/Caddyfile` 已默认） |
| **破坏性变更**：`/v1/videos` 客户端直接失效 | 外部集成中断 | 发布说明标注 breaking + 迁移示例（路径与字段对照表）；不提供兼容层；如需过渡只能靠文档与通知 |
| `metadata` 不分厂商命名空间 | 混合分组下厂商参数串扰 | 模型目录/映射保证同模型同厂；adapter 只消费已知键；`metadata_applied` 可核对；厂商自身拒绝未知键 |
| 旧字段 `provider_options` 被静默忽略 | 老客户端参数失效 | 发布说明明确列出；不做别名/双写；`metadata_applied` 为空即提示未生效（可排查） |

| `metadata` 被当作"万能透传"滥用 | 协议面失控 | 明确只补字段、不覆盖任何既有路径、冲突 400、仅媒体创建面；文档与错误文案写明 |
| 原 Sora 客户端的 multipart 创建诉求 | 无法直接迁移（统一面 JSON-only） | 明确不支持；需要文件输入的客户端先自行转 base64/URL（零存储边界不变） |

## 9. 证据索引（new-api）

| 事实 | 文件 |
| --- | --- |
| 协议路由全表 | `router/relay-router.go`、`router/video-router.go`、`router/task-router.go`、`router/task-plugin-protocol-router.go` |
| host protocol 定义（`openai_video`/`openai_image`/`openai_responses`） | `pkg/jsplugin/routing.go` |
| 统一视频提交响应（host fallback） | `controller/relay.go`（`presentTaskSubmission`） |
| 统一视频轮询响应（`{code,data}` TaskDto） | `relay/relay_task.go`（`videoFetchByIDRespBodyBuilder`）、`dto/task.go`（`TaskDto`） |
| 文档化契约（与运行时不符） | `dto/video.go`、`docs/openapi/relay.json` |
| 统一视频请求字段（宿主层词表） | `relay/common/relay_info.go`（`TaskSubmitReq`）、`relay/common/relay_utils.go`（`ValidateBasicTaskRequest`） |
| 插件内部字段（native / `openai_video` 来源） | `plugins/tasks/*/plugin.js`（`buildSubmitRequest` / `decodeRequest`） |
| `metadata` 并入厂商报文 | `plugins/tasks/kling/plugin.js:526-568`；`plugins/tasks/doubao/plugin.js:802-854` |
| OpenAI 视频面响应 | `model/task.go`（`ToOpenAIVideo`）、`relaykit/dto/openai_response.go`（`OpenAIVideoResponse`） |
| 图像/向量/音频/重排 DTO | `relaykit/dto/openai_image.go`、`relaykit/dto/embedding.go`、`relaykit/dto/audio.go`、`relaykit/dto/rerank.go` |
| 重排响应归一（Jina 形态） | `relay/common_handler/rerank.go` |
| 错误信封 | `relaykit/types/error.go` |
