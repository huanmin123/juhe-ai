# AI 账户导入协议

> 当前协议版本：`5`（v5 父子账户嵌套导入导出与 `POST /accounts/batch` 的 `relationMode=family` 均已实施）。`version: 4` 与 `version: 5` 均可读取，读取侧拒绝 v3 及更早版本。账户唯一形态为 API Key 账户：`providerCode + capabilityDomain + protocolFamily + protocolFace/testProtocol + protocols + baseUrl + API Key + 支持模型 + 单一检查模型`。2026-12-18 代理池关系反转后账户只支持绑定代理池（`proxyPoolRef`/`proxyPoolId`）或无绑定直连，旧直连代理键 `proxyRef`/`proxyProfileId` 已退役。对话域支持一个或多个协议面：十家真实厂商只能同一协议族，`generic` 可跨协议族（每族一条连接）；`protocolFace` / `testProtocol` 表示测试协议，`protocols` 是支持协议集合；五域 `protocolFace` = 能力域。v4 账户行使用 `protocolFamily`、`protocolFace`、`protocols`、`testProtocol` 与 `baseUrl`，不再携带 `type` / `accountType` / `oauthType` / `connections[]` / `healthCheckConnectionPresetCode` / `healthCheckEndpointMode`；端点形态由协议 preset 自动派生。读取侧只接受 v4 与 v5；v3 及更早导入包没有 `protocolFace` / `protocols`（等价于已不存在的「全部协议」），明确拒绝并提示补齐。遇到 `oauth` / `google_oauth` 行明确报「OAuth 账户已退役」并拒绝该账户。v5 见下文「父子账户嵌套」。

## 定位

AI 账户导入弹窗支持 5 种来源模式：`native`（本协议自定义 JSON）、`sub2api`（Sub2API sub2api-data / sub2api-bundle v1）、`newapi`（NewAPI Channel JSON）、`oneapi`（One-API Channel JSON）和 `cpa`（CLIProxyAPI config.yaml / Codex auth JSON）。`native` 之外的来源模式只提取 OpenAI 平台条目，并按来源模型名推断真实厂商；无法推断的记录、OAuth 来源记录和非核心字段会在预览中跳过或计数忽略。无法直接映射的数据可先用 AI、脚本或表格工具整理为 `native` 协议后再导入。

当前协议：

- `type`: `juhe-ai-account-import`
- `version`: `4` 或 `5`（v5 为父子账户嵌套结构，v4 为扁平独立账户；两种都可读取）
- 单次请求受系统 API `256KB` JSON 请求体上限约束，按小批量导入设计。
- 单次最多导入 50 个账户（父子账户的成员计入）、20 个顶层代理（`proxies[]`；账户不再消费该段）；每族 1–20 个成员。
- 导入弹窗提供可复制 AI 提示词和“导出协议 Markdown”按钮；提示词配合本协议文件交给其他 AI 做格式转换。
- `native` 模式的导入接口只接受合法 JSON，不接受 Markdown、JSONL、CSV、带注释 JSON 或外部系统原始格式。

## 转换硬性规则

- 输出必须是一个 JSON 对象，不能包在 Markdown 代码块里，不能附带解释文字。
- 字段名严格使用本协议定义，不要把 `providerCode` 改成 `provider_code`，也不要把 `api_key` 改成 `apiKey`。
- 顶层 `type` 固定为 `juhe-ai-account-import`，`version` 固定为数字 `4` 或 `5`（v5 允许 `families[]` 嵌套；v4 不接受 `families`）。
- `accounts` 或 `families` 至少 1 条；`accounts[]` 每个账户必须显式填写 `name`、`providerCode`、`status`、`credentials`，以及 `groupId` 或 `groupName`；`baseUrl` 对 `generic` 必填，十家真实厂商可省略并回落 preset 默认值；对话域中十家真实厂商必须填 `protocolFace`（可另带同族 `protocols`），`generic` 必须提供 `protocolFace` 或非空 `protocols`（多协议可只填 `protocols`，`testProtocol` 可选）；五域账户的 `protocolFace` 可与 `capabilityDomain` 相同或省略。`families[]` 每族必须填写 `name`、`baseUrl`、`groupId`/`groupName`、`shared` 和 1–20 个 `members[]`；族 `baseUrl` 必填，不复用账户行“厂商可省略”的缺省。
- `protocolFamily` 只能是 `openai`、`anthropic`、`gemini`、`media`，可省略并由 `protocolFace` / `testProtocol` 或 vendor 默认 preset 推导；显式提交时必须与测试协议所属协议族一致，且与 `providerCode`、`capabilityDomain` 的 registry 组合匹配。
- `protocolFace` 是测试协议：十家真实厂商对话域必填；`generic` 对话域在 `protocols` 非空时可省略，缺省取 `protocols[0]`；必须属于账户支持协议集合与解析出的 preset 声明面。`protocols` 是对话域支持协议集合（`chat_completions` / `responses` / `messages` / `generate_content`），省略时等价于 `[protocolFace]`；十家真实厂商的集合必须属于同一协议族（单连接），`generic` 可跨 `openai` / `anthropic` / `gemini`（每族一条连接，共用 `baseUrl` 站点根）。`testProtocol` 必须 ∈ `protocols`，缺省取 `protocolFace`，再缺省取 `protocols[0]`。五域不接受 `protocols` / `testProtocol`，`protocolFace` = 能力域名。
- `capabilityDomain` 可省略，缺省 `chat`；其他值按六域词表（`chat` / `embedding` / `rerank` / `video` / `audio` / `image`）。五域账户不声明 `supported_endpoint_modes`；chat 域端点形态由 preset 自动派生。
- `baseUrl` 是账户连接的上游地址：十家真实厂商填版本根，可省略并回落 registry preset 默认值；`generic` 必填站点根（可含路径前缀，写面按协议族派生 `/v1` 或 `/v1beta`）。导入不接受 `connections` 数组、`providerProtocolProfileId`、`healthCheckConnectionPresetCode` 或 `healthCheckEndpointMode`。
- 账户代理只接受 `proxyPoolRef` 或 `proxyPoolId`（二者只能填一个）：`proxyPoolRef` 必须是 `"proxy-pool-<id>"` 形态，只复用目标环境已存在且启用的池，不创建池、不解析顶层 `proxyPools[]` 成员；`proxyPoolId` 直接按 ID 复用已存在且启用的池。引用无效/池不存在/池停用按该账户逐项失败并写明原因（`代理池引用无效`/`代理池不存在`/`代理池已停用`），不静默丢绑、不回落直连。顶层 `proxyPools[]` 只做数组形状校验（可读引用段），不据此创建池。账户行出现旧直连键 `proxyRef` 或 `proxyProfileId`（含 `null`、空串与任意值）逐项失败，HTTP 200，message 为「账户仅支持绑定代理池（proxyPoolRef/proxyPoolId）」，不整包 400、不删改导入数据。
- 每个账户必须至少有一个 `exact` 具体支持项，纯通配集合在预览阶段失败。`supportedModels` 每项为 `{ model, matchMode }`，`matchMode` 为 `exact` / `prefix`；`prefix` 只允许末尾单星。v3 及更早导入包整体拒绝，不存在旧字符串支持项的兼容读取。
- `healthCheckModel` 必须是账户最终支持项中的具体名（`matchMode=exact`），允许目录外，禁止通配；省略时由导入事务在最终 `exact` 支持项中按 registry 默认具体名、再退到首个 exact 项派生，无 exact 项该账户在预览中失败。
- `supportedModels` 省略时按 registry `vendor × domain` 默认 exact 具体名回填一次；无默认时该账户在预览中失败。
- `providerCode` 只能是十家真实厂商：`gpt`、`xai`、`anthropic`、`gemini`、`deepseek`、`glm`、`minimax`、`volcengine`、`qwen`、`moonshot`，或 `generic` 通用中转（2026-12-02 起，Base URL 由用户自填）。`openai` 兼容、`hybrid` 与 `generic_http` 已于 2026-11-05 退役，提交这些值会返回「不支持的供应商」。**所有厂商均只支持 API Key**；OAuth / Google OAuth 账户已退役，提交或导入即拒绝。
- `credentials` 只接受单 Key 形态：账户内多 Key 凭证（`api_keys` / `api_key_strategy` / `api_key_weights`）已随 2026-12-10 多 key 退役删除，导入记录含这些键时整条拒绝并提示「多 API Key 账户已退役：请将每把 Key 拆分为独立的单 Key 账户行后导入」，不做池搬运；原 CCS 来源强制 `failover` 的改写一并删除（见 [AI账户多key退役与批量多账户创建设计](AI账户多key退役与批量多账户创建设计.md) §5.8）。多 Key 场景由批量创建多账户承接。
- 来源模式没有可信厂商时，适配器按来源账户模型名/前缀推断十家真实厂商（`generic` 不支持按前缀推断，只能显式提交）：所有模型必须收敛到同一厂商，缺模型、零命中或跨厂商冲突一律跳过该来源记录并写入预览报告；不提供通用连接器兜底。OAuth 来源记录直接跳过并报告「OAuth 账户已退役，仅支持 API Key」。
- 账号导入不填写 `clientCompatibility`。下游客户端画像由网关运行时内部识别；`modelMappings` 只允许协议等价组合（同族改名 + Gemini `stream_generate_content → generate_content` 归一 + `images`/`embeddings`/`rerank` 同域改名），跨协议方向一律返回中文 400「客户端协议与上游协议必须一致」。账户 `capabilityDomain` 必须与目标 family 对应域一致。
- 不确定是否可立即调度时，`status` 填 `pending_test` 或 `disabled`，不要默认填 `active`；即使导入文件写 `active`，导入落库也会转为 `pending_test`，必须由后台激活检查成功后才参与调度，人工测试结果不能作为激活凭证。
- 不要编造缺失的 token、API Key、邮箱、账号 ID、代理密码或模型列表；不确定的信息写入 `notes`。
- 外部来源字段如果没有本协议对应字段，不要塞进 `credentials`，可以整理到 `notes`。

## 导入流程

1. 用户在 `我的 AI 账户` 直接导入到当前登录用户；管理员在 `AI 账户管理` 选择目标系统账户后可代该用户导入。
2. 打开“导入账户”，可复制右侧 AI 提示词，并点击“导出协议 Markdown”把本协议文件一并交给其他 AI 进行格式转换。
3. 点击“解析预览”，后端校验协议、账户、代理池/顶层代理段、分组引用和批内重复。
4. 预览无错误且至少有 1 个可创建账户时，允许“确认导入”。
5. 确认导入时重新解析并写入数据，导入结果返回创建、跳过、失败明细。

导入支持这些运行选项：

- 自动创建缺失分组：默认开启；关闭后，未知 `groupName` 会阻止对应账户导入。
- 自动创建缺失代理：默认开启；仅用于顶层 `proxies[]` 的创建/复用（普通用户只能复用已存在且启用的代理，不能新建；管理员可在管理侧导入时创建缺失代理）。关闭后，顶层 `proxies[]` 中尚不存在的新代理不创建（无其他错误时跳过并警告）。账户行不再消费 `proxyRef`/`proxyProfileId`，这两个旧键出现即按账户逐项失败；账户只能经 `proxyPoolRef`/`proxyPoolId` 复用已存在且启用的池。
- 导入时跳过重复账户：默认开启；同一用户下已存在同名账户，或导入批内出现同名账户时跳过对应账户。

## 来源模型映射

| 来源模式 | 来源模型字段 | 导入行为 |
| --- | --- | --- |
| `native` | 协议账户对象的 `supportedModels`、`healthCheckModel`、`modelMappings` | 按本协议字段直接导入。 |
| `sub2api` | 来源账户对象的 `supportedModels`、`healthCheckModel`、`modelMappings` | 透传为账户的支持模型 / 检查模型 / 模型映射配置；OAuth 来源记录拒绝。 |
| `newapi` / `oneapi` | Channel 的 `models` 字段（逗号 / 分号 / 换行分隔） | 映射为账户 `supportedModels`，去空白、去重、保序；`model_mapping` 字段不读取。 |
| `cpa` | 来源模型列表 | 作为厂商推断输入读取，不写入账户 `supportedModels`（合法形态不计入忽略字段）；Codex auth OAuth 条目拒绝。 |

厂商推断语义（适用于 `sub2api`、`newapi`、`oneapi`、`cpa`）：

- 来源记录没有显式真实厂商时，适配器用模型名匹配十家厂商：先精确匹配目标目录的 `public_model`/`upstream_model`，再按最长模型名前缀匹配，最后使用静态前缀表（`gpt-`/`o1`/`o3`/`claude`/`gemini`/`grok`/`deepseek`/`glm`/`qwen`/`doubao`/`minimax`/`kimi-`/`moonshot-` 等）。
- 所有模型必须指向同一厂商；缺模型列表、零命中或跨厂商冲突时跳过该来源记录，报告包含原因与模型样本。
- 推断成功后选择该厂商在 chat 域的 registry 首个协议族；来源显式协议信息可映射到 `protocolFamily` 时优先使用。

## 导出流程

`我的 AI 账户` 和 `AI 账户管理` 支持导出 JSON 文件，导出结果直接使用本协议：

- 导出文件顶层为 `type: "juhe-ai-account-import"`、`version: 4`（无父子账户）或 `version: 5`（含 `families[]`）。
- 纯独立账户导出单次最多 500 个自有 AI 账户；选择或筛选命中父行时按整族 v5 导出，与导入协议共用 50 个账户上限（父子账户成员计入），超过时提示分批导出。
- 顶部“导出 JSON”按当前账户列表筛选条件导出，纯独立账户最多处理前 500 条匹配结果；命中父行时上限按上一行的 50 个账户执行。勾选账户后，批量工具栏“导出 JSON”只导出当前勾选账户。子账户不按独立账户平铺导出：直接选择子账户 ID 会跳过并计入 skipped，子账户只能随父行 `families[]` 导出。
- 导出只包含当前用户或管理员目标作用域内有权查看凭据和编辑的自有账户；授权账户实例不导出。
- 账户代理绑定只导出 `proxyPoolRef`（`"proxy-pool-<id>"`）并在顶层 `proxyPools` 去重写入被引用池摘要（`ref/name/strategy/enabled/members[{proxyProfileId,enabled}]`）；导出恒不产出 `proxies[]` 与账户 `proxyRef`。导入只复用目标环境已存在且启用的池，不据此创建池。`proxyPools[]` 只做数组形状校验，不解析成员、不新增成员导入。
- 导出保留账户标签为 `tags` 字符串数组；再次导入时会在目标系统账户维度自动创建缺失标签并绑定到账户。
- 每个账户导出 `protocolFamily`、`protocolFace`、`capabilityDomain`、`baseUrl`、`credentials.api_key`、`supportedModels`（含 `matchMode`）与 `healthCheckModel`；`generic` 多协议账户额外导出 `protocols`（仅多于一个协议时），`protocolFace` 表示测试协议。不导出 `type`、`connections`、`healthCheckConnectionPresetCode`、`healthCheckEndpointMode`。
- 账户当前为 `pending_test` 时导出为 `status: "pending_test"`；账户当前为 `active` 且参与调度时导出为 `status: "active"`；其他运行态状态统一导出为 `status: "disabled"`。导入时 `active` 会按安全策略落成 `pending_test`，后台激活检查成功后才转为 `active`。
- 导出的 JSON 文件可以在“导入账户”弹窗中直接粘贴预览，再确认导入。
- 父子账户按 v5 嵌套导出：父行写入 `families[]`，成员写入 `members[]`，不把子账户平铺进 `accounts[]`，也不再提示“族关系丢失”。v5 先于族创建上线（2026-12-13 裁决）。

## 父子账户嵌套（v5）

> 2026-12-12 用户裁决：导出使用项目原生数据结构并保留父子关系，导入同样接受嵌套结构。2026-12-13 用户裁决：v5 先于族创建上线，v5 可用后才开放 `POST /accounts/batch` 的 `relationMode=family`（两者已按该顺序落地）。目标结构见[AI账户父子账户与多Key容器设计](AI账户父子账户与多Key容器设计.md) §10.4。

- `version: 5` 顶层新增 `families[]`，每族包含 `ref`、`name`、`baseUrl`、`groupId`/`groupName`、`familyTier`、族级特权、`lockEnabled`、`accountExpiresAt`、`shared` 与 `members[]`；`accounts[]` 仍承载独立账户。
- `families[].shared` 字段名与父编辑 `shared` 一致，并额外必带连接身份 `providerCode`、`protocolFamily`、`capabilityDomain`（可选时导入侧按 registry 与首个成员推导）；`connectionPresetCode` 不写 wire，由导入侧按同一 registry 重新派生。父表 canonical `shared_config` 不存连接身份（分别落 `provider_code` / `protocol_family` / `connection_preset_code` / `capability_domain` 顶层列），整包覆盖 `shared` 不会改动连接身份。代理绑定在 v5 wire 以 `proxyPoolRef`（导出侧）或 `proxyPoolId` 接受，解析后落父表 canonical `proxyPoolId`；`shared` 携带旧直连键 `proxyRef`/`proxyProfileId` 时整族 failed，message 为「账户仅支持绑定代理池（proxyPoolRef/proxyPoolId）」（不删改原数据）；v5 导出 `ExportFamilyShared` 只有 `ProxyPoolRef`，无 `ProxyRef`。
- 成员只带子账户专属字段：`ref`、`status`、`credentials.api_key`、`priority`、`concurrencyLimit`、`rpmLimit`、子账户特权、`notes`；连接、模型、分组、代理池、标签、时间计划、错误/响应规则、策略与模型都在族级 `shared`，成员不携带代理绑定。成员凭据只接受 `api_key`，重复携带 `baseUrl`、规则或端点声明会在严格读取侧被拒；锁死/余额查询/额度恢复等子账户配置当前不进入 v5 wire，不随导出/导入迁移。
- 单次上限按“独立账户 + 全部成员”合计 50 个账户；每族 1–20 个成员；逐族事务，族名/成员 Key/成员名任一冲突该族整体失败，其他族继续。
- 五域族 `shared.protocols` / `shared.testProtocol` 必须为空；出现非空值按字段非法处理，预览阶段整族失败、`canImport=false`，不会写出带协议的 canonical（协议由父表能力域决定）。
- 预览阶段任一族计划失败（字段非法、成员非对象、成员数越界等）时整份 `canImport=false`；执行阶段的族/成员冲突才按“该族失败、其他族继续”隔离。
- 父行可勾选导出整族；混选导出生成同时含 `families[]` 与 `accounts[]` 的 v5 文件。
- 导出父行写 `families[]` 并把成员嵌套在 `members[]`，`shared` 的代理池绑定写 `proxyPoolRef`；独立账户仍写 `accounts[]`；不再产生“族关系丢失”警告。
- v5 读取侧兼容 v4：v4 没有 `families`，按独立账户导入；v5 可只含 `accounts` 或只含 `families`。

## JSON 示例（v4 独立账户）

```json
{
  "type": "juhe-ai-account-import",
  "version": 4,
  "proxyPools": [
    {
      "ref": "proxy-pool-pool-hk",
      "name": "香港代理池",
      "strategy": "round_robin",
      "enabled": true,
      "members": [
        {
          "proxyProfileId": "pxe_hk_1",
          "enabled": true
        }
      ]
    }
  ],
  "accounts": [
    {
      "ref": "deepseek-anthropic-001",
      "name": "DeepSeek Anthropic 账号 1",
      "providerCode": "deepseek",
      "protocolFamily": "anthropic",
      "protocolFace": "messages",
      "capabilityDomain": "chat",
      "baseUrl": "https://api.deepseek.com/anthropic/v1",
      "status": "pending_test",
      "credentials": {
        "api_key": "sk-..."
      },
      "supportedModels": [
        { "model": "deepseek-chat", "matchMode": "exact" }
      ],
      "healthCheckModel": "deepseek-chat",
      "groupName": "默认分组",
      "proxyPoolRef": "proxy-pool-pool-hk",
      "tags": ["示例"]
    },
    {
      "ref": "generic-multi-001",
      "name": "通用中转多协议账号 1",
      "providerCode": "generic",
      "protocolFamily": "openai",
      "protocolFace": "chat_completions",
      "protocols": ["chat_completions", "messages"],
      "testProtocol": "chat_completions",
      "baseUrl": "https://relay.example.com",
      "status": "pending_test",
      "credentials": {
        "api_key": "sk-relay-..."
      },
      "supportedModels": [
        { "model": "gpt-5.2", "matchMode": "exact" }
      ],
      "healthCheckModel": "gpt-5.2",
      "groupName": "默认分组"
    }
  ]
}
```

## JSON 示例（v5 父子账户）

```json
{
  "type": "juhe-ai-account-import",
  "version": 5,
  "families": [
    {
      "ref": "family-1",
      "name": "生产主力池",
      "baseUrl": "https://api.openai.com/v1",
      "groupName": "默认分组",
      "familyTier": 2,
      "superPriorityEnabled": false,
      "fallbackEnabled": false,
      "lockEnabled": false,
      "shared": {
        "providerCode": "gpt",
        "protocolFamily": "openai",
        "capabilityDomain": "chat",
        "protocols": ["chat_completions"],
        "testProtocol": "chat_completions",
        "supportedModels": [{ "model": "gpt-4o-mini", "matchMode": "exact" }],
        "healthCheckModel": "gpt-4o-mini",
        "tags": ["示例"]
      },
      "members": [
        {
          "ref": "family-1-1",
          "status": "pending_test",
          "credentials": { "api_key": "sk-..." },
          "priority": 10,
          "concurrencyLimit": 20,
          "rpmLimit": 1000
        },
        {
          "ref": "family-1-2",
          "status": "pending_test",
          "credentials": { "api_key": "sk-..." },
          "priority": 20
        }
      ]
    }
  ],
  "accounts": []
}
```

- `families[]` 的 `shared` 不写 `apiKey`/`name`/`status`；成员只写自身 Key、状态与调度参数，不携带代理绑定。
- `connectionPresetCode` 不写 wire，由导入侧按 `providerCode + capabilityDomain + protocolFamily + protocolFace/testProtocol + protocols` 经同一 registry 重新派生。
- 族 `baseUrl` 必填；`groupId` 或 `groupName` 至少一个。`accountExpiresAt` 可省略。
- 账户行（含 `families[].shared`）旧的 `proxyRef`/`proxyProfileId` 已退役：v4 独立账户行出现时该账户逐项 failed，v5 族 `shared` 出现时整族 failed，message 均为「账户仅支持绑定代理池（proxyPoolRef/proxyPoolId）」，HTTP 200；不得以通用未知字段报错覆盖或静默改写旧键。
