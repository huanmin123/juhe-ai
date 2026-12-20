# 网关 Body 解析性能治理设计

网关入口由 `backend-go/projects/gateway/internal/gatewaybody` 负责原始字节读取与元数据扫描。请求硬上限为 64 MiB，文本请求默认上限 16 MiB，可在 1–64 MiB 内配置。

## 1. 目标

盘点请求接收、路由、账号适配、响应处理、SSE、审计、用量和运行日志中的 Body 解析，减少网关热路径上的重复 JSON 解码、重复 UTF-8 转换和纯日志目的结构扫描。

本设计不以“删除所有解析”为目标。模型改写、usage 计费、精确客户端响应语义和用户显式响应检查依赖结构化数据，必须保留。治理原则是：

- 原生透传不解析完整 Body。
- 同一请求或响应最多完成一次完整 JSON 解析，后续消费者复用结果。
- 只为日志、审计展示生成结构摘要的 Body 解析直接删除。
- 大 Body 优先使用已有顶层元数据扫描；只有确定要改写或解释协议时才完整解析。
- generic 客户端保持上游语义不透明，不为错误分类或状态副作用解析正文。

## 2. 请求和响应复用

- 请求读取后保留原始字节。优先扫描 model、stream、服务等级、思考级别、输出上限与生图提示，只有消费者确需结构时才物化。会话识别按客户端 Header 解析，内容指纹的有界扫描见 §5。
- 账户覆盖与模型映射应直接复用已有结构。未命中实际覆盖时无需读取正文。Anthropic 原生请求在实际发送前按最终 Header、URL 和 Body 规范化。
- 非流式成功响应按最终客户端协议解析，供响应检查、usage、fallback、图片探测、协议成功证明、Codex repair 和 Gemini affinity 共用。
- 失败响应按真实上游协议建立单次尝试上下文。策略、usage、摘要、账户副作用和最终错误共用解析结果，区分已解析但无摘要和未解析。generic opaque 无策略时不解析。
- SSE 检查、guard、协议 inspector 和诊断共享事件，诊断事件缓存受 256 KiB 预览上限约束。账户诊断、模型检测统一消费响应上下文。图片响应只扫描有界 envelope，不物化 base64。

`scanned_json` 元数据状态对应 `gatewaybody.JSONParseStatusScannedJSON`；256KB 内联阈值对应 `GatewayJSONBodyInlineParseMaxBytes = 256 * 1024`。

## 3. 解析条件

### 3.1 禁止为展示额外解析

- 审计 payload summary 的原始 Body JSON 解析。
- 审计 payload summary 的 JSON 前缀顶层 key 扫描。
- 任何仅用于写日志字段、但不影响业务结果的 Body 结构识别。

审计超限摘要继续保留原始 SHA-256、原始大小、content type、首尾窗口、遗漏字节数和文本预览。

### 3.2 一次解析、多方复用

- 下游请求按需完整解析。
- 非流式完整 JSON 上游响应解析。
- 同一 SSE event 的协议分类、usage、错误和响应检查。
- 账户测试、健康探针和模型检测对内存网关 JSON/SSE 解析结果的复用。

缓存必须绑定单个请求生命周期或单次 upstream attempt，Body 被改写时必须失效；不能跨请求或跨租户保存解析对象。单请求内跨账号复用时，必须把所有账号敏感输入纳入缓存键。

### 3.3 必须保留

- raw Body 字节读取、请求大小和在途容量限制。
- 模型映射和账户请求覆盖实际启用时的结构化解析。
- usage 计费所需字段提取。
- Codex、Claude Code、Gemini CLI 精确画像的协议完成、错误和重试语义。
- 用户显式开启的响应检查和混合质量检查。
- 余额、图片执行器等独立 HTTP 客户端对各自响应的单次协议解析。
- Redis、DB、JSONL、加密状态和 usage 直投 PG 的序列化边界解析。
- `json-metadata-scanner` 对单个 JSON string token 的反转义；它不构建或解析完整 Body。
- 审计裁剪器对自身已经生成的 summary 对象进行缩容；它不解析原始模型 Body。

## 4. 验收

- 原生 API Key raw passthrough 不新增完整 Body 解析。
- 小 JSON 原生 API Key raw passthrough 的完整 Body 物化次数为 0，按需消费者跨模块复用时为 1。
- 同一大 JSON 请求即使发生请求重建和多账号重试，也只完整解析一次下游 Body。
- 同一完整非流式 JSON 响应不被 usage、错误和协议校验重复解析。
- 审计、usage 和运行日志不为展示目的解析原始模型 Body。
- Body 改写后缓存失效，后续上游请求使用新 Body。
- 现有协议适配、计费、响应检查、错误处理和审计保全回归保持通过（现行回归入口为 `backend-go/projects/gateway/internal/gatewaybody` 各 `*_test.go` 及网关链路测试）。

## 5. 解析边界清单

| 边界 | 完整解析次数 | 说明 |
| --- | ---: | --- |
| 原生 API Key 请求透传 | 0 | 只做严格语法与路由元数据扫描，原始字节 直接上游发送 |
| 需要改写的原始请求 | 每个 `rawBody` 1 | request-scoped singleflight 缓存成功或 terminal failure；局部 waiter 取消不取消共享任务 |
| 非流式成功响应 | 每次 attempt 1 | 按最终客户端协议解释 |
| 非流式失败响应 | 每次 attempt 0 或 1 | generic opaque 无策略为 0；需要策略/副作用时按真实上游协议为 1 |
| SSE | 每个完整 event 1 | interceptor、guard、协议 inspector、账户诊断和模型检测共享 parsed event |
| 图片账户诊断 | 完整解析 0 | 有界 envelope scanner 识别成功、错误和缺失结果，不复制 base64 |
| 审计/公开日志/操作日志 | 原始模型 Body 0 | 只保留字节、hash、窗口和必要传输编码 |
| 协议与持久化 | 每个独立边界 1 | HTTP、Redis、DB、JSONL 分别属于独立正确性边界，审计由进程内 F3 提交 |
| 内容指纹会话身份锚点扫描 | 完整解析 0 | [内容指纹会话身份设计](内容指纹会话身份设计.md) §4.1：`gatewaybody.ScanConversationAnchors` 对 `RawBody` 做有界前向字节扫描（定位顶层 `messages` 数组收集 S/U1/A1/U2 原始字节锚点，四锚齐备后仅 skip 级跳读数组尾部统计元素数），非全量物化、无 worker 依赖；身份接缝（preauth 会话身份 + 来源标识阶梯）零 `ParseRequestJSONBody` 调用，扫描与哈希结果按 clientProfile 请求级记忆化（每请求每 profile 至多一次） |
