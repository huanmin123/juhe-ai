# GPT 请求服务等级与思考级别覆盖设计

> 状态：请求覆盖语义更新设计，待代码、回归、真实上游与生产验证。
>
> 调研日期：2026-07-10。
>
> 本文定义 GPT 供应商 AI 账户高级配置中的两个请求体字段覆盖能力，并区分 OpenAI API 可发送参数与 Codex 客户端的 Ultra 多代理模式。
>
> **2026-11-26 目标更新（账户连接器与自由模型名改造，P1-P5 已实施，P6 待切换）：** 请求覆盖的配置校验不依赖账户支持项目录成员资格；运行时仍按映射后的最终出站具体名与其目录能力执行降级/写入。映射目标字段在目标态为 `targetSupportedModel`（账户支持项名），不再使用 `upstreamModel`；支持项允许目录外名，目录缺失只影响能力声明，不阻断覆盖保存。

> `2026-07-19` 语义更新：账户选项按已选模型能力并集展示；API Key 与 OAuth 对 `service_tier` / reasoning effort 使用同一能力规则；覆盖在最终上游模型不支持时只跳过对应字段并保留客户端原值，不再因为模型能力交集为空而隐藏整块配置或让请求失败。
>
> `2026-10-17` 语义更新：两个字段覆盖的配置面按模型目录能力驱动，供应商白名单移除（此前只放行 `gpt`/`openai`/`anthropic`/`gemini` 四个供应商码）。保存校验要求所选支持模型中至少一个模型在当前供应商模型目录声明该精确值（服务等级看 `supportedServiceTiers`，思考级别看 `supportedReasoningEfforts`）；`service_tier_override=default` 需至少一个支持模型声明任何服务等级能力。保留 Gemini Interactions-only 守卫（`supported_endpoint_modes` 只含 `interactions_*` 的账户不能配置 GenerateContent 请求覆盖）与 `gpt` 供应商专属值域（`default|priority|flex` 与 `none|minimal|low|medium|high|xhigh|max`，`ultra` 仍不进入下拉）；非 `gpt` 供应商的覆盖值域是其目录声明的供应商原生字符串。运行时语义不变：按最终上游模型能力逐字段判断，命中才写入 wire，未声明或未知时保留客户端原值、不降级、不报错。
>
> `2026-10-18` 语义更新（取代上一条的目录断言与运行时口径）：两个字段的值域改为按协议族全集，单一真源在 Go `backend-go/shared/platform/requestoverride`，前端镜像 `frontend/src/views/accounts/accountRequestOverrideVocab.ts` 同源维护。openai 族（gpt/openai/deepseek/glm/xai/volcengine/qwen/minimax 与自定义 OpenAI 兼容供应商）思考级别为 `none|minimal|low|medium|high|xhigh|max`（不含 `ultra`）、服务等级为 `default|priority|flex`；anthropic 族思考级别为 `low|medium|high|xhigh|max`、不提供服务等级选项（空集）；gemini 族思考级别为 `minimal|low|medium|high`、服务等级为 `default|priority|flex`。值域不再按账户已选模型或供应商模型目录实时过滤；模型目录只在运行时决定降级。显示按供应商级能力：账户编辑与批量编辑的「上游请求覆盖」区块按该供应商是否存在声明对应能力的模型决定是否显示，不再与账户已选模型绑定，不再出现「当前配置不受已选模型支持」警告；存量值不在族集内时保留并可改选或清除；Gemini Interactions-only 账户仍不显示该区块。保存校验只做 token 形状与族集校验，`service_tier_override=default` 恒可保存（不再要求任何档位声明），删除「所选支持模型至少一个声明该值」的目录断言与批量 / OAuth 的重复值预检层；`gpt` 仍只接受既有 OpenAI 值（`ultra`/`fast`/`auto` 仍被拒）。运行时语义：思考级别向下兼容降级——最终上游模型不支持配置值时，取该模型声明值中档位序（`none<minimal<low<medium<high<xhigh<max`）不高于配置值的最高档，无可用档位则不改写该字段、保留客户端原值、不报错；服务等级不降级——`default` 恒删除客户端 `service_tier`，`priority`/`flex` 仅在最终模型声明支持时写入，否则保留客户端原值；compact 请求仍不注入 reasoning 覆盖。

## 1. 结论摘要

- Codex 的 Fast 模式最终发送 JSON 请求体字段 `service_tier: "priority"`，不是通过请求头开启。
- `priority` 是 OpenAI API 的服务等级值，不是 GPT 模型名，也不是 juhe-ai 内部调度优先级。当前服务等级覆盖语义按协议族值域与目标 endpoint family 生效；服务等级不降级，最终模型未声明支持时不写入并保留客户端原值。
- 账户高级配置新增两个可空覆盖项：
  - `service_tier_override`
  - `reasoning_effort_override`
- 两个字段默认都不存在。不存在表示不修改客户端请求；配置值只覆盖对应请求体字段，运行时按最终上游模型能力独立判断是否应用。
- `service_tier_override=default` 是本地“强制标准档”哨兵，运行时删除客户端 `service_tier`；`priority`、`flex` 则写入对应值。
- 思考级别值域按协议族全集配置，运行时以映射后的最终上游模型声明能力为准：不支持配置值时向下兼容降级到不高于配置值的最高可用档，无可用档位时保留客户端原字段。
- OpenAI API 请求级 reasoning effort 不包含 `ultra`。GPT-5.6 API 当前可发送值为 `none`、`low`、`medium`、`high`、`xhigh`、`max`。
- Codex 源码中的 Ultra 不是 OAuth 专属能力。当前 `gpt-5.6-sol` 和 `gpt-5.6-terra` 都标记为 `supported_in_api: true` 并提供 Ultra；`gpt-5.6-luna` 不提供 Ultra。
- Codex 选择 Ultra 时，上游请求实际发送 `max`，同时 Codex 客户端启用主动多代理编排。因此 Ultra 不进入账户“思考级别覆盖”下拉，也不能靠向上游发送 `reasoning.effort=ultra` 实现。
- OpenAI 公共 Responses API 另有独立的 Multi-agent Beta：通过请求体 `multi_agent.enabled=true` 和请求头 `OpenAI-Beta: responses_multi_agent=v1` 开启，当前支持全部 GPT-5.6 模型。它与 Codex Ultra 类似，但不是 reasoning effort，也不纳入本次两个覆盖字段。

## 2. 调研依据

### 2.1 OpenAI 官方语义

- [Priority processing](https://developers.openai.com/api/docs/guides/priority-processing) 使用请求体 `service_tier: "priority"` 开启 Priority processing。该能力按支持模型和端点生效，价格高于标准档，响应中的实际 `service_tier` 可能与请求值不同。
- [Using the latest model](https://developers.openai.com/api/docs/guides/latest-model.md) 当前列出 GPT-5.6 的 reasoning effort 为 `none`、`low`、`medium`、`high`、`xhigh`、`max`。
- [Multi-agent](https://developers.openai.com/api/docs/guides/tools-multi-agent) 当前说明全部 GPT-5.6 模型可使用 Responses Multi-agent Beta；原始 HTTP 请求需要 `OpenAI-Beta: responses_multi_agent=v1`，请求体使用 `multi_agent.enabled`。
- [Codex models](https://learn.chatgpt.com/docs/models) 将 Max 解释为给当前模型更多单任务思考时间，将 Ultra 解释为使用子代理并行处理复杂任务。
- [Codex Fast mode](https://learn.chatgpt.com/docs/agent-configuration/speed#fast-mode) 说明 Fast 提升速度并增加消耗；ChatGPT 登录按 Codex credits 计量，API Key 登录按 API 定价计量。

官方 Fast 页面当前列出的模型与最新 Codex 模型目录存在时间差。本项目不在前端硬编码“哪些模型支持 Fast”，以当前模型能力目录和真实上游验证为准。

### 2.2 Codex 源码语义

调研源码：

- 仓库：`F:\temp-project\agent\openai-codex-main`
- commit：`6138909d6ec58b2fbe635ef973e02caecad5a5aa`
- commit 时间：`2026-07-10T12:16:14Z`

关键结论：

- `codex-rs/protocol/src/config_types.rs`
  - `ServiceTier::Fast.request_value()` 返回 `priority`。
  - `fast` 和 `priority` 都解析为 Fast。
  - `default` 是显式标准路由哨兵，不是模型目录中的服务等级 ID。
- `codex-rs/codex-api/src/common.rs`
  - Responses 请求在 JSON 请求体中携带 `reasoning` 和可选 `service_tier`。
- `codex-rs/core/src/client.rs`
  - `ReasoningEffortConfig::Ultra` 在发送请求前转换为 `Max`。
- `codex-rs/core/src/session/multi_agents.rs`
  - Ultra 令 `MultiAgentMode` 进入 `Proactive`。
- `codex-rs/models-manager/models.json`
- `gpt-5.6-sol`：Codex 级别为 `low|medium|high|xhigh|max|ultra`，API 服务等级包含 `priority|flex`，`supported_in_api=true`。
- `gpt-5.6-terra`：Codex 级别为 `low|medium|high|xhigh|max|ultra`，API 服务等级包含 `priority|flex`，`supported_in_api=true`。
- `gpt-5.6-luna`：Codex 级别为 `low|medium|high|xhigh|max`，API 服务等级包含 `priority|flex`，`supported_in_api=true`。

因此：

| 能力 | 上游请求值 | 是否能做账户覆盖 | 是否依赖 OAuth |
| --- | --- | --- | --- |
| Fast / Priority | `service_tier=priority` | 可以 | API Key 与 OAuth 使用同一账户覆盖规则 |
| Max | reasoning effort `max` | 可以 | 不依赖，取决于模型和账户链路 |
| Ultra | 上游发送 `max`，客户端同时主动创建子代理 | 不可以作为单一请求字段覆盖 | 不依赖 OAuth；取决于 Codex 客户端、模型目录和多代理兼容 |
| Responses Multi-agent Beta | `multi_agent.enabled=true`，并带 Beta 请求头 | 不属于本次两个覆盖字段；后续可设计独立开关 | 公共 API Key 能力，当前适用于全部 GPT-5.6 |

## 3. 目标与非目标

### 3.1 目标

- 允许 GPT AI 账户统一覆盖客户端请求的服务等级。
- 允许 GPT AI 账户统一覆盖客户端请求的思考级别。
- 默认不覆盖，保持客户端原始行为。
- 按供应商级能力展示覆盖选项：该供应商存在声明对应能力的模型即显示字段，选项值域取账户协议族全集，允许配置统一请求覆盖值。
- 前端和后端使用同一模型能力事实，后端负责最终校验。
- API Key、OAuth、普通 JSON 和大 JSON 请求使用一致语义。
- Codex `/models` 返回真实模型能力，不再统一伪造 `minimal|low|medium|high` 和空服务等级。

### 3.2 非目标

- 不通过请求头开启 Fast。
- 不把 AI 账户 `priority` 调度字段与 OpenAI `service_tier=priority` 混用。
- 不把 `ultra` 发送到 OpenAI API。
- 不把账户 reasoning 覆盖扩展为服务端多代理编排。
- 不在本次实现中新增 Responses `multi_agent.enabled` 账户覆盖；如果立项，必须作为独立“多代理模式（Beta）”开关，而不是思考级别。
- 不根据模型名称前缀在前端临时猜测能力。
- 不因供应商或模型名自动套用 GPT 专属覆盖；覆盖仅由管理员显式配置且最终模型目录声明支持时写入。
- 不在客户端请求路径实时查询模型目录数据库。

## 4. 字段契约

### 4.1 账户覆盖字段

字段存放在账户 provider 配置 JSON 中，与 `supported_endpoint_modes`、错误处理策略等账户运行配置一起进入 `credentials_encrypted`。它们不是认证秘密，但复用当前账户配置读写、授权只读展示、缓存和导入导出链路。

```ts
type GptServiceTierOverride =
  | 'default'
  | 'priority'
  | 'flex'

type GptReasoningEffortOverride =
  | 'none'
  | 'minimal'
  | 'low'
  | 'medium'
  | 'high'
  | 'xhigh'
  | 'max'

interface GptAccountRequestOverrides {
  service_tier_override?: GptServiceTierOverride
  reasoning_effort_override?: GptReasoningEffortOverride
}
```

存储规则：

- 空值不存空字符串，直接省略字段。
- 未配置字段不修改客户端请求。
- `none` 是有效思考级别，表示显式关闭 reasoning，不能与空值混为一谈。
- `default` 是有效服务等级覆盖，表示强制标准档，不能与空值混为一谈。
- 不接受 `fast` 作为持久化值；界面可显示“Priority（Fast）”，落库统一为 `priority`。
- 不接受 `ultra` 作为 `reasoning_effort_override`。

### 4.2 模型 API 请求能力

现有 `supportsServiceTier: boolean` 无法表达具体支持 `priority` 还是 `flex`，也无法表达 reasoning 级别。模型目录需要增加精确能力：

```ts
type GptWireReasoningEffort =
  | 'none'
  | 'minimal'
  | 'low'
  | 'medium'
  | 'high'
  | 'xhigh'
  | 'max'

type GptServiceTier = 'priority' | 'flex'

interface GptModelRequestCapabilities {
  supportedServiceTiers: GptServiceTier[]
  supportedReasoningEfforts: GptWireReasoningEffort[]
  defaultReasoningEffort?: GptWireReasoningEffort
}
```

规则：

- `supportedServiceTiers` 和 `supportedReasoningEfforts` 是运行时降级判断与供应商级显示判定的唯一能力来源；配置值域的单一真源是协议族全集（Go `requestoverride` 包与前端镜像词表）。
- `supportsServiceTier` 如需保留给现有展示，应由 `supportedServiceTiers.length > 0` 派生，不允许两份数据独立维护。
- 空数组表示该模型当前没有可确认的能力，不参与运行时降级候选，也不支撑供应商级字段显示；同一供应商只要还有其他模型声明能力，覆盖字段保持可选。
- 日期快照、稳定别名和 `pricingModel` 别名必须继承已确认的规范模型能力，不能在前端做字符串前缀猜测。
- 当前官方 `gpt-5.6` 别名指向 `gpt-5.6-sol`，能力解析应落到 Sol 的规范能力。

### 4.3 Codex 客户端能力

Codex picker 级别与 OpenAI API wire effort 必须分开建模：

```ts
type CodexReasoningLevel =
  | GptWireReasoningEffort
  | 'ultra'

interface CodexModelCapabilities {
  codexDefaultReasoningLevel?: CodexReasoningLevel
  codexSupportedReasoningLevels: CodexReasoningLevel[]
  codexMultiAgentVersion?: 'v2'
}
```

- 账户高级配置只消费 `supportedReasoningEfforts`。
- Codex `/models` 只消费 Codex 专用字段。
- `ultra` 只能出现在 `codexSupportedReasoningLevels`。
- 当前 Sol、Terra 可配置 `ultra`；Luna 不配置。
- Codex API 登录可见性按 `supported_in_api` 决定，不能再把 Ultra 理解为 OAuth 专属。

### 4.4 自定义模型

自定义 GPT 模型必须允许维护 wire 能力；未声明能力时不参与供应商级显示判定和运行时降级候选，不能让其他已声明模型支撑的覆盖入口消失。

建议给 `custom_provider_models` 增加当前 schema 字段：

| 字段 | 类型 | 默认值 | 用途 |
| --- | --- | --- | --- |
| `supported_service_tiers_json` | TEXT | `[]` | `priority|flex` |
| `supported_reasoning_efforts_json` | TEXT | `[]` | OpenAI API 可发送 reasoning effort |
| `default_reasoning_effort` | TEXT NULL | `NULL` | 模型 API 默认 effort，仅用于说明和 Codex 默认值推导前的参考 |

第一版不允许自定义模型直接声明 `ultra`。Codex Ultra 需要额外确认多代理版本、客户端能力和网关透传行为，不能由用户仅勾选一个字符串开启。

项目不保留旧 schema 兼容分支。实现时直接更新 PostgreSQL 当前 schema、repository 和接口契约（历史双方言时期表述为更新 SQLite / PostgreSQL 双 schema，已随 2026-10-25 存储收口退役），部署数据同步由维护者按当前 schema 单独执行。

## 5. GPT-5.6 当前能力基线

账户覆盖使用 API wire 能力，Codex picker 使用 Codex 能力：

| 模型 | API reasoning effort | 服务等级 | Codex reasoning level | Ultra |
| --- | --- | --- | --- | --- |
| `gpt-5.6` / `gpt-5.6-sol` | `none, low, medium, high, xhigh, max` | `priority, flex` | `low, medium, high, xhigh, max, ultra` | 是 |
| `gpt-5.6-terra` | `none, low, medium, high, xhigh, max` | `priority, flex` | `low, medium, high, xhigh, max, ultra` | 是 |
| `gpt-5.6-luna` | `none, low, medium, high, xhigh, max` | `priority, flex` | `low, medium, high, xhigh, max` | 否 |

注意：

- API 默认 reasoning 与 Codex 产品默认 reasoning 可以不同。当前 Codex 源码中 Sol 默认 `low`，Terra 和 Luna 默认 `medium`。
- 账户覆盖字段为空时，不应用本表默认值，继续保留客户端值或上游默认值。
- 模型能力是带日期的外部事实，后续更新必须走 [厂商模型目录更新与清洗指南](厂商模型目录更新与清洗指南.md)。

### 5.1 请求与计费事实

使用记录直接保存四个服务档位事实，不保留旧的单一 `service_tier` 计费口径：

- `requested_service_tier`：客户端原始请求档位，缺失时为 `default`。
- `effective_service_tier`：账户覆盖、模型能力和协议适配后实际发往上游的档位。
- `reported_service_tier`：上游响应明确报告的档位，可以为空。
- `billed_service_tier`：上游有报告时使用报告值，否则使用实际上游档位。

成本计算只消费 `billed_service_tier`。Priority 与 Flex 平级，均使用模型精确档位价格；模型未提供对应档位价格时，统一 resolver 可继续找**同档位**的系列/品牌参考候选，仍没有则保持未定价，禁止按标准价格倍率猜测。普通缓存写入与 1 小时缓存写入分别选择各自的档位价格，不能用普通缓存写入档位价格替代 1 小时价格。

`service_tier_override=default` 的删档计费口径裁决（2026-10-19）：该覆盖值无条件删除客户端 `service_tier`、强制回标准档，对目录未声明服务档位的模型即从 priority 价回落为标准价；该结果与实际上游执行档位一致、方向为降价，作为长期计费契约保留，不额外公告，代码不调整。

### 5.2 Codex attestation 边界

- `x-oai-attestation` 只允许 GPT OAuth Codex 适配链路透传客户端当前请求原值。
- 服务端不生成、不缓存、不跨请求复用该值；包含换行、空字符或超过 32 KiB 时拒绝请求。
- GPT API Key 和其他通用上游链路必须过滤该头。
- 审计请求头、usage 快照和诊断捕获直接忽略该头，不写明文，也不写脱敏占位符。

## 6. 前端交互

### 6.1 展示位置

在 AI 账户编辑弹窗“高级配置”中新增 `AccountGptRequestOverridesSection.vue`：

- 按协议面与供应商级能力参与渲染：具备账户请求覆盖协议面且该供应商存在声明对应能力的模型时显示该区块，不再按供应商白名单或账户已选模型过滤；GPT API Key 与 OAuth 不区分服务等级能力。
- API Key 和 OAuth 账户都可以显示。
- 授权账户只读展示来源账户的有效覆盖值。
- 字段按供应商级声明能力分别显示：该供应商存在声明对应能力的模型时显示对应字段（目录加载中按未知处理、先显示），或账户已有存量覆盖值时保留该字段供改选/清除；该供应商无任何模型声明对应能力且无存量值时该字段不显示，区块在任一字段可见时显示。
- 配置任一字段后，“高级配置”已配置项计数增加。
- 目录加载时机（2026-11-03 口径）：账户编辑/克隆弹窗在供应商回填完成或切换供应商后自动加载该供应商模型目录，创建向导切换供应商同样即时加载；「上游请求覆盖」字段的显示判定不再依赖用户是否打开过模型下拉。编辑态详情回填前不按表单残留供应商发起加载。

### 6.2 服务等级

字段文案：

- 标签：`服务等级覆盖`
- 占位：`不覆盖客户端`
- 选项：
  - `标准（清除客户端 service_tier）` -> `default`
  - `Priority（Fast）` -> `priority`
  - `Flex` -> `flex`

显示规则：

1. 按账户协议族取服务等级全集：openai 族与 gemini 族为 `default|priority|flex`，anthropic 族不提供服务等级选项。
2. 字段显示按供应商级能力：该供应商存在声明服务等级能力的模型即显示字段并可选项全集，不与账户已选模型绑定。
3. API Key 与 OAuth 使用相同的服务等级集合，`flex` 两种账户都可以选择。
4. 该供应商没有任何模型声明服务等级能力且账户无存量服务等级值时，服务等级字段不显示；思考级别字段仍按自身声明独立显示，区块是否出现由仍可见的字段决定。
5. `default` 恒可保存；运行时 `default` 恒删除客户端 `service_tier`，`priority` / `flex` 仅在最终模型声明支持时写入，否则保留客户端原值。

不提供 `auto`。空值已经承担“不覆盖客户端”的语义。

### 6.3 思考级别

字段文案：

- 标签：`思考级别覆盖`
- 占位：`不覆盖客户端`
- 选项按账户协议族固定词表生成：
  - openai 族：`none`：关闭、`minimal`：最小、`low`：低、`medium`：中、`high`：高、`xhigh`：超高、`max`：最大
  - anthropic 族：`low`、`medium`、`high`、`xhigh`、`max`
  - gemini 族：`minimal`、`low`、`medium`、`high`

显示规则：

1. 按账户协议族取思考级别全集作为选项，不按已选模型目录实时过滤。
2. 字段显示按供应商级能力：该供应商存在声明思考级别能力的模型即显示完整族集选项。
3. 该供应商没有任何模型声明思考级别能力且账户无存量思考级别值时，思考级别字段不显示；服务等级字段仍按自身声明独立显示，区块是否出现由仍可见的字段决定。
4. 运行时针对最终模型向下兼容降级：最终模型声明值中不含配置值时，取档位序不高于配置值的最高可用档；无可用档位时保留客户端原值、不报错。
5. 永远不在该下拉中显示 `ultra`。

运行时降级示例：

- openai 族账户配置 `xhigh`，最终模型只声明 `low|medium|high`：实际发送 `high`。
- gemini 族账户配置 `max`，最终模型只声明 `minimal|low|medium|high`：实际发送 `high`。
- 最终模型没有声明任何可用档位：不改写该字段，保留客户端原值。

### 6.4 模型变化

- 选项值域不随 `supportedModels` 变化重算；用户修改已选模型不再触发覆盖字段联动或警告。
- 存量配置值不在当前协议族全集内时保留原值并可改选或清除，不静默清除账户配置；`gpt` 的 `ultra`、`fast`、`auto` 等非法存量值在下次保存时被后端拒绝。
- 前端展示不等于运行时放行，网关仍需按最终上游模型能力独立判断两个字段。

### 6.5 风险提示

服务等级下方：

`Priority（Fast）可能提高请求价格；上游最终实际服务等级以响应 service_tier 为准。`

思考级别下方：

`配置后将覆盖客户端传入值。较高级别通常增加延迟和输出 token 消耗。Ultra 属于 Codex 多代理模式，不在此处配置。`

## 7. 后端保存校验

### 7.1 语法校验

账户凭据归一化允许键增加：

- API Key：
  - `service_tier_override`
  - `reasoning_effort_override`
- OAuth：
  - `service_tier_override`
  - `reasoning_effort_override`

归一化规则：

- `undefined|null|''` 均归一为省略字段。
- 非法枚举直接返回中文 `400`。
- `fast`、`auto`、`ultra` 不作为持久化合法值。

### 7.2 值域校验

保存账户时必须同时取得：

- `providerCode` 与账户协议族
- `type`
- 覆盖字段

校验规则：

- 校验只做 token 形状与族集校验，不再读取供应商模型目录，也不要求任何已选模型声明该值；模型目录只在运行时决定降级。
- reasoning 覆盖值必须属于账户协议族的思考级别全集；`priority|flex` 必须属于该族服务等级全集，API Key 与 OAuth 不因认证方式分叉。
- `service_tier_override=default` 恒可保存，不再要求任何档位声明。
- 删除「所选支持模型至少一个声明该值」的目录断言与批量编辑 / OAuth 创建的重复值预检层，单次族集校验即最终结论。
- 保留 Gemini Interactions-only 守卫：`supported_endpoint_modes` 只含 `interactions_*` 的账户不能配置 GenerateContent 请求覆盖。
- `gpt` 供应商沿用专属值域限定：`ultra`、`fast`、`auto` 不作为持久化合法值。
- 轮换与重授权（`oauthmgmt.Store.RotateCredentials`，refreshToken / reauthorizeFromCode / reauthorizeFromRefreshToken 共用入口）落库前执行同一 token 形状与族集校验：非法值在事务内先拒绝、不写库；合法存量值按原样保留。存量非法值在下次轮换/重授权保存时同样被拒，与 §6.4 一致。

建议错误：

- `服务等级覆盖无效`（值不在协议族服务等级全集内）
- `思考级别覆盖无效`（值不在协议族思考级别全集内）

### 7.3 OAuth 创建与重新授权

OAuth 创建流程的 `credentialsPatch` 必须允许携带两个覆盖字段。重新授权只刷新 token 和 OAuth 元数据，不清除既有覆盖配置。

后台自动刷新（jobs `oauthrefresh` 的镜像落库入口）只做 token 轮换与保活，不承担覆盖字段值域守门：其合并写入保留存量值、不执行族集校验。值域的拒绝与修正由创建/编辑写入面（账户凭据归一化）与管理面轮换/重授权入口（`oauthmgmt.Store.RotateCredentials`）负责，存量非法值按 §6.4 在下次保存时被拒绝。

## 8. 网关运行时覆盖

### 8.1 优先级

统一优先级：

1. 账户已配置的覆盖值，按最终模型能力独立判断；思考级别按档位序向下兼容，服务等级不降级。
2. 客户端请求值。
3. 上游模型默认值。

也就是：

- 账户字段不存在：完全保留客户端。
- 账户字段存在：思考级别在最终模型支持配置值时原值写入，不支持时降级为声明值中档位序不高于配置值的最高档，无可用档位时保留对应客户端字段；服务等级 `default` 恒删除客户端 `service_tier`，`priority` / `flex` 仅在最终模型声明支持时写入，否则保留对应客户端字段。
- 任何字段无法应用时不让该字段阻断请求。
- 不允许采用“客户端有值就不覆盖”的合并方式。

### 8.2 生效时机

覆盖发生在：

1. 已选中真实上游账户。
2. 已完成下游模型到上游模型映射。
3. 已确定实际上游 endpoint family。
4. 协议桥接已生成目标协议请求体，或即将生成最终上游请求体。
5. 上游适配器字段清洗和 JSON 序列化之前。

这样可以保证能力校验和字段形态都针对真实上游模型与协议。

### 8.3 字段改写

思考级别按档位序向下兼容：最终模型不支持配置值时，取该模型声明值中不高于配置值的最高档；无可用档位时不改写该字段、保留客户端原值、不报错。`priority` 与 `flex` 是平级服务档位，不建立高低顺序，也不互相降级；最终模型未声明支持时不写入，保留客户端原值。两个字段独立解析，一个字段无法应用时不影响另一个字段。

Responses：

```json
{
  "service_tier": "priority",
  "reasoning": {
    "effort": "max"
  }
}
```

- `reasoning_effort_override` 只覆盖 `reasoning.effort`，保留客户端 `reasoning.summary` 等其他合法字段。
- 删除冲突的顶层 `reasoning_effort`。

Chat Completions：

```json
{
  "service_tier": "priority",
  "reasoning_effort": "max"
}
```

- 覆盖顶层 `reasoning_effort`。
- 不把 Responses 的 `reasoning` 对象原样发送到 Chat 上游。

服务等级：

- `default`：恒删除客户端 `service_tier`，强制回到标准档，不依赖模型档位声明。
- `priority`：设置 `service_tier="priority"`，仅在最终模型声明支持时写入。
- `flex`：设置 `service_tier="flex"`，仅在最终模型声明支持时写入。
- 最终模型未声明支持所选档位时不写入，保留客户端原值。
- 写面按最终 endpoint family 分支：跨协议映射目标为 `anthropic_messages` 时该族原生 wire 无 `service_tier` 字段（requestoverride 中 anthropic 族服务等级值域为空集），覆盖不写也不删；`gemini_*` 族词表非空（`default|priority|flex`），与 OpenAI 两族同样按能力门写入。判定只用最终 family，与账户 vendor 无关。
- 能力解析的模型判定与 endpoint family 同口径：命中模型映射时按映射右侧 `UpstreamModel` 的目录行解析（真实上游模型），未命中映射时按请求模型（账户 canonical 拼写优先）；无映射账户行为不变。

### 8.4 OAuth Codex

OAuth 与 API Key 对本期两个覆盖字段使用同一模型能力规则：

- `priority`、`flex` 和 `default` 只由最终模型能力与账户覆盖值决定，不因认证方式隐藏或拒绝。
- 普通 `/responses` 在最终模型支持时应用服务等级和 reasoning 覆盖。
- `/responses/compact` 保留客户端合法的 service tier 与 reasoning 字段；账户覆盖仍按该路径明确支持的字段边界执行，不能以 compact 为由静默过滤客户端字段。
- 如果 OAuth 上游实际返回参数不支持错误，应按上游真实错误处理；本地代码不能把未公开的认证差异写死成“OAuth 禁止 Flex”。

### 8.5 API Key 大请求体

- 两个覆盖字段都为空时，API Key 原生透传继续沿用现有请求体路径，不增加 JSON 解析成本。
- 任一覆盖字段存在时才进入结构化 JSON 改写。
- 大于内联解析阈值的请求必须复用现有 JSON worker，不允许在主线程完整解析大请求体。
- worker 输入需要携带已校验的覆盖值、实际上游模型和 endpoint family。

### 8.6 能力未知或不支持覆盖值

思考级别在最终上游模型没有任何不高于配置值的可用档位时，该字段保留客户端请求值；服务等级在最终模型未声明支持所选档位时保留客户端请求值。服务等级与思考级别独立处理，不把账户整体标记为不可用。

## 9. Ultra、Multi-agent 与 Codex `/models`

### 9.1 账户覆盖边界

- `ultra` 不是 OpenAI API wire effort。
- 账户配置无法要求任意客户端自动创建子代理。
- 将 `ultra` 偷换为 `max` 会丢失多代理语义，因此不做自动降级。
- 如果客户端自己选择 Ultra，Codex 会发送 `max` 并在客户端侧主动创建子代理；网关只负责承接这些请求。

### 9.2 当前项目缺口

`buildCodexModelInfo()` 当前对所有模型硬编码：

- 默认 reasoning 为 `medium`
- 支持 `minimal|low|medium|high`
- `service_tiers=[]`
- `multi_agent_version=null`

该返回会导致：

- GPT-5.6 的 `xhigh|max` 丢失。
- Sol、Terra 的 Ultra 丢失。
- Fast / Priority 不出现在 Codex 模型能力中。
- 自定义模型被错误声明为支持并不存在的 reasoning 级别。

实现时必须改为模型能力驱动：

- `default_reasoning_level` 使用 Codex 专用默认值。
- `supported_reasoning_levels` 使用 Codex 专用级别。
- `service_tiers` 使用模型 `supportedServiceTiers`。
- `additional_speed_tiers` 在支持 `priority` 时包含 `fast`。
- `multi_agent_version` 只在已确认 Codex 多代理兼容时返回 `v2`。

### 9.3 Ultra 上线前验证

当前 CLI 本地网关回归显式禁用了 `multi_agent` 和 `multi_agent_v2`，因此现有测试不能证明 Ultra 全链路可用。启用 Codex `/models` Ultra 前必须验证：

- API Key 登录可以看到 Sol / Terra Ultra，证明不受 OAuth 过滤。
- Codex 选择 Ultra 后，上游请求 reasoning effort 为 `max`，不是 `ultra`。
- Codex 实际创建子代理任务。
- `x-openai-subagent` 等 Codex 子代理元数据在 GPT API Key 与 OAuth 适配器中的处理符合上游要求。
- 多代理请求继续经过 API Key、路由策略、分组、账户调度、额度、并发、审计和使用统计。
- Luna 不显示 Ultra。

Ultra 验证完成前，可以先落地账户 `max` 覆盖和 Fast / Priority，不把 Ultra 误放进账户高级配置。

### 9.4 OpenAI Responses Multi-agent Beta

OpenAI 公共 API 当前提供与 Ultra 类似但契约独立的托管多代理能力：

```http
OpenAI-Beta: responses_multi_agent=v1
```

```json
{
  "model": "gpt-5.6-sol",
  "multi_agent": {
    "enabled": true,
    "max_concurrent_subagents": 3
  }
}
```

关键边界：

- 当前官方说明全部 GPT-5.6 模型都支持，包括 Sol、Terra 和 Luna。
- 该能力由 Responses API 托管 root agent 和 subagent 协作，应用不需要执行 `multi_agent_call`。
- 它不是 `reasoning.effort=ultra`，也不要求 reasoning effort 必须是 `max`。
- `/responses/compact` 不支持 Multi-agent。
- 启用 Multi-agent 时不支持 `reasoning.summary` 和 `max_tool_calls`。
- API 可能返回 `multi_agent_call`、`multi_agent_call_output` 和 `agent_message` 等新 item / SSE 事件，网关响应语义、审计、流式中断和客户端兼容都需要同步扩展。

如果后续要在 GPT 账户高级配置中提供该能力，建议单独立项并使用：

```ts
type GptMultiAgentOverride = 'enabled' | 'disabled'
```

- 空值：不覆盖客户端。
- `enabled`：强制写入 `multi_agent.enabled=true` 并补 Beta 请求头。
- `disabled`：删除或关闭客户端 Multi-agent 配置，并移除只为该能力添加的 Beta 请求头。
- 只在全部支持模型都声明 `supportsResponsesMultiAgentBeta=true` 且实际上游为 Responses 时显示。
- 不与 `reasoning_effort_override` 合成一个枚举，也不使用“Ultra”作为 API 字段名。

## 10. 接口与类型变化

### 10.1 供应商模型接口

`ProviderModelPricing` 和 `/providers/:code/models` 增加：

```ts
supportedServiceTiers: GptServiceTier[]
supportedReasoningEfforts: GptWireReasoningEffort[]
defaultReasoningEffort?: GptWireReasoningEffort
```

`/providers/models/options` 和账户模型选项也必须返回前两个能力数组，避免账户表单为了能力再逐模型请求详情。

### 10.2 账户接口

账户创建、更新、OAuth 创建 patch、草稿测试、导入和导出使用同一凭据字段：

```json
{
  "credentials": {
    "service_tier_override": "priority",
    "reasoning_effort_override": "high"
  }
}
```

账户详情对有权限用户返回两个非秘密字段。授权账户只读详情也应通过 `publicAccountCredentialKeys` 返回它们，让被授权方能看见实际请求行为。

### 10.3 审计

请求审计建议记录非敏感结构化字段：

- `clientServiceTier`
- `accountServiceTierOverride`
- `upstreamRequestedServiceTier`
- `upstreamActualServiceTier`
- `clientReasoningEffort`
- `accountReasoningEffortOverride`
- `upstreamReasoningEffort`
- `overrideApplied`
- `overrideNotApplicableReason`

不能仅记录一个最终值，否则无法排查是客户端请求、账户覆盖还是上游降级造成。

## 11. 测试矩阵

### 11.1 模型能力

- GPT-5.6 Sol / Terra / Luna wire reasoning、Codex reasoning 和服务等级准确。
- Sol / Terra 有 Ultra，Luna 无 Ultra。
- `gpt-5.6` 别名继承 Sol 能力。
- 自定义模型空能力数组时不参与运行时降级候选，也不支撑供应商级字段显示；同供应商其他已声明模型仍支撑覆盖字段。
- 自定义模型声明能力后参与供应商级显示判定；配置选项固定为协议族全集。
- Codex `/models` 不再给所有模型伪造统一 reasoning。

### 11.2 前端

- 默认两个字段为空，高级配置计数不增加。
- 选项按协议族全集显示，不按已选模型过滤；供应商存在声明能力的模型即显示字段。
- 供应商整体没有声明能力的模型且账户无存量值时，该字段不显示（不渲染禁用态）；任一字段仍可见时区块保持显示。
- 修改已选模型不再触发覆盖字段联动或警告；存量值不在族集内时保留并可改选或清除。
- Ultra 不出现在账户 reasoning 下拉。
- API Key 与 OAuth 都可显示 Priority / Flex；anthropic 族不显示服务等级字段。
- 授权账户只读展示来源覆盖值。

### 11.3 保存校验

- 空字段不落库。
- `none`、`default` 可正确保存，不能被当成空值。
- `fast`、`auto`、`ultra` 被拒绝。
- 保存校验只做 token 形状与族集校验：值属于账户协议族全集即接受，不再要求已选模型在目录声明该值。
- `service_tier_override=default` 恒可保存。
- 族集外的值被拒绝；anthropic 族提交服务等级覆盖被拒绝。
- OAuth `flex` 与 API Key 使用相同族集校验。

### 11.4 网关

- API Key Responses 未配置时完整保留客户端值。
- API Key Responses 配置后覆盖 `service_tier` 和 `reasoning.effort`。
- API Key Chat 配置后覆盖 `service_tier` 和 `reasoning_effort`。
- `default` 删除客户端 `priority`。
- `none` 显式覆盖客户端 `high`。
- reasoning 覆盖保留 Responses `reasoning.summary`。
- OAuth `/responses` Priority 和 reasoning 覆盖生效。
- OAuth `/responses/compact` Priority 生效、reasoning 标记不适用。
- 模型映射后按实际上游模型和 endpoint family 应用。
- 最终模型不支持思考级别配置值时按档位序降级到不高于配置值的最高可用档；无可用档位时保留客户端字段。服务等级不支持时保留客户端字段；另一个字段仍可独立应用。
- 大请求体走 JSON worker。
- 两个覆盖字段为空时不增加 API Key 请求体解析。
- 通用 OpenAI-compatible、Anthropic、GLM、DeepSeek、Gemini 和混合供应商链路按账户协议族全集校验、按最终模型能力运行时应用：思考级别向下兼容降级，服务等级不降级；无可写值时保留客户端原值。

### 11.5 Ultra

- Codex API Key 登录可见 Sol / Terra Ultra。
- Ultra 上游 wire effort 为 `max`。
- Proactive 多代理实际创建子任务。
- Luna 不显示 Ultra。
- 网关不接受账户 `reasoning_effort_override=ultra`。

### 11.6 Responses Multi-agent Beta 后续验证

- Sol、Terra、Luna 都可以通过公共 API Key 开启 `multi_agent.enabled`。
- 网关正确补充和过滤 `OpenAI-Beta: responses_multi_agent=v1`。
- `/responses/compact` 明确拒绝或关闭 Multi-agent。
- `reasoning.summary`、`max_tool_calls` 冲突在本地给出稳定中文指导。
- JSON 和 SSE 能保真承接 `multi_agent_call`、`multi_agent_call_output`、`agent_message` 和 agent attribution。

## 12. 发布与观测

- Priority 可能产生更高价格，发布前必须确认 GPT-5.6 当前价格数据是否包含 Priority 计价；不能继续按标准价格低估。
- 上游响应实际 `service_tier` 可能降级，统计和审计以响应实际值为事实，账户配置只表示请求意图。
- 本次请求成本按响应实际 `service_tier=default|priority|flex` 选择价格；响应未返回有效档位时按标准档计费。GPT-5.6 优先使用目录中的档位专用价格，超过 272K 输入后再应用长上下文输入、缓存和输出倍率。
- 系统设置不提供 Priority / Flex 通用倍率。模型目录必须维护精确档位价格；模型明确支持档位但缺少对应价格时，可由统一 resolver 找同档位的系列/品牌参考候选，仍没有则记录未定价，不能按标准价格乘倍率估算。
- Flex 能力只按价格源精确声明。当前纳入 GPT-5、GPT-5 Mini/Nano、GPT-5.4 全系列、GPT-5.5 全系列、GPT-5.6 Sol/Terra/Luna，以及 o3/o4-mini；未声明 Flex 的模型保持仅 Priority 或无服务档位能力。
- GPT 管理模型目录将请求能力拆为“服务等级”和“思考级别”两列并使用 Tag 展示；思考列只展示 OpenAI API 可发送的 `reasoning.effort`，不混入 Codex picker 级别、多代理版本或默认值标识。Codex 专用字段仅供 Codex `/models` 协议响应使用。
- `outputTokens` 是完整可计费输出，`thinkingTokens` 是其中的观测子集。OpenAI / Anthropic 不重复相加思考 Token；Gemini 将 `candidatesTokenCount + thoughtsTokenCount` 归一为完整输出。
- 首次发布建议观察：
  - 覆盖配置账户数。
  - Priority 请求数和实际 Priority 响应数。
  - 覆盖校验失败数。
  - 模型目录能力缺失数。
  - `account_request_override_unsupported` 数量。
- 发布异常时关闭或清空账户覆盖值即可恢复客户端原始参数行为；不需要引入旧字段兼容分支。

## 13. 关联文档

- [OpenAI 账号接入](OpenAI账号接入.md)
- [账户模型限制设计](账户模型限制设计.md)
- [厂商模型目录更新与清洗指南](厂商模型目录更新与清洗指南.md)
- [自定义模型与模型映射设计](自定义模型与模型映射设计.md)
- [请求处理分层设计](请求处理分层设计.md)
- [Codex Responses 转 Chat 协议转换设计](Codex%20Responses转Chat协议转换设计.md)
- [AI 账户导入协议](AI账户导入协议.md)
- [PostgreSQL 与 Redis 高性能模式设计](PostgreSQL与Redis高性能模式设计.md)
- [PLAN-20260710T235421000Z GPT 服务等级与思考级别覆盖](../plans/计划-20260710T235421000Z-GPT服务等级与思考级别覆盖.md)
