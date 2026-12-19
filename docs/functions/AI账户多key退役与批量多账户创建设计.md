# AI 账户多 key 退役与批量多账户创建设计

## 文档状态

- 设计定稿（2026-12-10），依据 2026-12-10 用户裁决：**彻底退役「AI 账户内多上游 API Key」机制**（含调度、状态、表、字段，不做任何向下兼容），多 key 场景改由「批量创建多个单 key 账户」承接；存量多 key 账户上线窗一次性刷数据拆分为多账户。
- **§14 五项裁决点已确认（2026-12-10 用户「按建议」）**：原账户就地转 `原名-1`、批量上限 20、编号格式 `名称-N`、粘贴识别泛化、授权来源跟随第 1 把 key。
- 本文是多 key 退役与批量创建的唯一目标契约；实施进度见 [计划-20261210T000000000Z](../plans/计划-20261210T000000000Z-账户多key退役与批量多账户创建.md)。
- 行号引用为设计取证时点（2026-12-10 HEAD）的当前事实，实施时以当时源码为准。

## 1. 背景与裁决依据

### 1.1 使用事实（2026-12-10 生产统计）

生产 `juhe_business.accounts` 在册 1145 个（另有已删除 166 个），解密 `credentials_encrypted` 统计：

- 单 key：1103 个（96.3%）；多 key：41 个（3.6%），其中 2 把 24 个、3 把 7 个、4~6 把 6 个、8+ 把 4 个，最大 13 把。
- 41 个多 key 账户中 active 仅 5 个；`last_used_at` 7 天内 0 个、7~30 天 3 个、超 30 天 32 个、从未使用 6 个。
- 结论：真实使用集中在 3~4 个 GPT 中转账户，机制整体处于「配置了但没跑起来」状态。

### 1.2 维护成本实证

多 key 在账户维度内部引入了一个平行的子调度域，近年缺陷与修复集中付费：

- 账户内轮换循环、三策略（failover / round_robin / weighted_round_robin）、全局轮换游标（Redis `route-state:account-api-key:*`）；
- key 级故障隔离：本地屏蔽阶梯 + Redis 瞬态避让（TTL 48h）+ 持久运行态表 + 专用恢复 worker；
- key 级会话黏性（绑定记录 `upstreamApiKeyFingerprint` + 两轮 CAS 写回）；
- keyModel 短屏蔽按 `CapabilityKey.KeyFingerprint` 记账（近期 BUG-0379/0380/0384 均落在此域）；
- J1 逐 key 环回探测 + 池探针游标表 + `account-api-key-cooldown-retest` worker；
- 手动测试多 Key 池化（commit `21e76023e`，2026-12-09 刚交付）、余额逐 key 并发查询与全池摘要。

该子域对外不可见（账户列表只有池摘要），排查问题时「本次请求用了哪把 key、为什么」难以追溯；且「多 key 想要的能力」（轮询分摊、故障转移、权重倾斜）分组内多账户调度全部原生支持，并自带状态、探针、熔断与错误语义的完整管理面。

### 1.3 裁决

1. 单账户多 key 机制**全链路彻底退役**：代码、凭证字段、运行态表、Redis 键族、专用任务全部删除；不为兼容保留冗余字段、双载体读取或回落分支（`docs/architecture/功能开发指导.md` §5.1 迁移纪律）。
2. 多 key 场景由**批量创建多账户**承接：创建时粘贴识别多把 key → 明确告知将创建 N 个账户 → 名称加编号 → 批量前预校验重名（冲突整批报错）→ 整批创建。
3. 存量不向后兼容：上线停写窗内一次性刷数据，把多 key 账户拆分为多个单 key 账户。
4. 请求级 64 次真实上游 attempt 预算（`JUHE_AI_GATEWAY_REQUEST_REAL_ATTEMPT_LIMIT`）**保留**：它是跨账户/跨分组的请求级安全上限，与账户内 key 池无关。
5. **2026-12-12 一期设计**：多 Key 的创建/管理体验由 [AI 账户父子账户与多 Key 容器设计](AI账户父子账户与多Key容器设计.md) 承接。父账户是无 API Key 的容器/汇总行，子账户是普通单 Key 账户；创建复用本文的批量多账户创建，表单不显示账户关系，多 Key 提交确认时选择“多账户 / 父子账户”。父账户有族档位，子账户优先级只在族内排序；候选池只放子账户，父账户永远不进入调度候选，不做二级调度。本文的单 Key 凭证契约、批量创建语义与退役结论继续有效。

## 2. 术语与边界澄清

- **账户内多上游 Key**（本次退役对象）：`accounts.credentials_encrypted` 加密 JSON 内的 `api_keys` / `api_key_strategy` / `api_key_weights` 及其调度、状态、探针、前端体系。
- **客户端 API Key 实体**（`juhe_business.api_keys` 物理表）：API Key → 路由策略 → 分组的入口鉴权域，**同名不同物，本次一律不动**。涉及其列（`client_ip_concurrency_limit`、`scheduling_preference_id`、availability_schedule_gate）的既有机制不在本设计范围。
- **会话亲和三层**：组亲和、账户亲和**保留**；账户内 key 黏性（第三层的 key 指纹部分）随多 key 退役。
- **keyModel 短屏蔽**：按「账户（凭据来源）× key × 模型 × 协议形态」记账的精确模型屏蔽。本设计裁决其 **key 维度收口为账户维度**（§5.6），机制本体保留。

## 3. 目标与非目标

### 目标

1. 凭证契约收口：解密后 JSON 只保留单 `api_key`，三键从写入 allowlist、读取面、管理面、导入导出、克隆全部消失。
2. 调度链收口：账户选中后直接使用唯一 key，账户内 key 轮换/黏性/状态过滤/记账整层删除；账户失败语义回归既有账户级流水线（错误策略 → 冷却/熔断/切账户/切分组）。
3. 探针与健康收口：J1 单 key 探测；key 级冷却复测 worker、池探针游标、key 级运行态两表删除；keyModel 收口为账户维度。
4. 批量创建：管理面新增整批原子创建接口与前端交互（识别、确认、编号、预校验）。
5. 存量迁移：一次性 maintenance 命令把多 key 账户拆分为多账户，含子资源继承、运行态清理与 Redis 键清理。

### 非目标

1. 不改客户端 API Key 域、路由策略、分组/超级分组调度、账户级冷却复测、时间计划闸门、错误策略账户级语义、64 次请求预算。
2. 不改 `usage_records` / 审计历史数据（`usage_records` 本无账户内 key 维度列；历史审计中已写入的 key 指纹 metadata 原样保留，仅停止新增写入）。
3. 公开面 `my-accounts`（外部来源系统）不提供批量创建，维持单账户语义。
4. 不提供「多 key 账户」只读兼容视图；编辑旧数据一律经迁移完成，迁移后不存在多 key 凭证。

## 4. 凭证契约（收口后）

解密后 JSON 允许键集（写入面 allowlist 同步收窄，`credentials_normalize.go:29-39`）：

| 键 | 约束 | 说明 |
| --- | --- | --- |
| `api_key` | 必填，trim 非空 | 唯一上游凭据 |
| `base_url` | 必填，安全 URL | 现状不变 |
| `supported_endpoint_modes` | chat 域按 preset 派生 | 现状不变 |
| `service_tier_override` / `reasoning_effort_override` | 可选 | 现状不变 |
| `error_handling_rules` / `error_handling_rule_overrides` / `response_inspection_rules` / `quota_recovery_policy` | 可选 | **删除 key 作用域动作**（见 §5.7） |
| `speech_appid` / `speech_token` | 仅 volcengine | 现状不变 |

- 删除：`api_keys`、`api_key_strategy`、`api_key_weights` 三键及 `normalizeAPIKeyStrategy` / `normalizeAPIKeyWeights` / `normalizeAPIKeyCredentialList` 池解析（`credentials_normalize.go:148-304`）；单账户 Key 上限常量 `accountAPIKeyListMaxItems = 10` 一并删除（批量创建上限另行定义，§6）。
- 现状「写面缺省归一 failover、读面缺省 round_robin」的双口径不一致（`credentials_normalize.go:270-280` vs `apikeyrotation.go:76-85`）随字段删除自然消失。
- `credential_fingerprint` / `credential_mask`：现状即按首把 key 派生（`write.go:89-109`），单 key 化后改为直接取 `api_key`，列语义不变。
- 授权 revision 凭据身份：`apiKeyPoolFingerprint`（全池 HMAC，`authzrevision/revision.go:328-361`）收敛为单 key HMAC。算法变化使授权修订指纹整体重算，随迁移在停写窗内完成（授权实例按既有 revision 机制自然刷新，无兼容分支）。

## 5. 行为契约

### 5.1 创建流（批量创建）

前置交互沿用现状：Base URL 粘贴/键入 → 名称自动跟随生成（`followBaseUrlAccountName`）。

1. **识别**：API Key 输入框粘贴内容时自动识别多把 key。识别规则泛化（现 `extractOpenAIApiKeys` 只匹配 `sk-` 前缀，不覆盖 GLM/Anthropic 等前缀）：多行 / 常见分隔（逗号、分号、空白）切分 → trim → 去重 → 过滤明显非 key 片段（长度阈值 + 字符集启发）；`sk-` 前缀匹配保留为增强规则。
2. **告知**（2026-12-10 用户裁决修订——告知时机收敛到提交动作）：识别到 N ≥ 2 把 key 时，表单内**不**常驻预览卡片；点「创建」时弹出确认对话框，列出「将创建 N 个账户」与编号预览名（`名称-1` … `名称-N`），确认后提交、取消中止。
   - **录入形态**（2026-12-10 用户裁决补充）：创建态 API Key 区域为**多行录入**——识别后每把 key 独占一行输入框，行右侧提供删除按钮（≥ 2 行时可用）、列表底部提供「添加」按钮追加空行；创建态行输入为**明文**（便于核对，2026-12-10 用户裁决），编辑态单框保持密码掩码；识别与提交契约不变（内部仍以空白分隔聚合为单一 `api_key` 表单值）。编辑态仍为单个输入框（§8.1 增删行删除仅指编辑态调度面）。
3. **预校验**（提交时后端执行，前端仅提示）：N 把 key 去重后逐把校验；生成 N 个编号名，与同 `system_account_id` 下未删除账户名及批内名称比对，任一冲突整批拒绝（400，返回冲突名称清单），不落任何行。
4. **整批创建**：单事务内创建 N 个账户。每个账户除 `api_key` 外共享全部表单配置（Base URL、协议面、支持模型、检查模型、探针/余额/并发/RPM/时间计划等）；各自走既有创建语义（`pending_test` + 后台激活检查投递、客户端默认 API Key 预置、操作日志）。任一账户失败回滚整批，返回可读错误。
5. **单 key**：识别结果为 1 把时行为与现状完全一致（普通单创建，不加编号）。

### 5.2 编辑流

- 编辑表单 API Key 区域退化为**单个输入框**；策略选择、权重输入、主从拖拽、增删行、批量删除、key 级运行态展示全部删除。
- 编辑态粘贴多把 key：阻止提交并提示「检测到多个 Key：请使用批量创建；编辑仅支持单 Key」。后端写入面同步拒绝多 key 凭证（400）。
- PATCH 凭据成员变化检测（`patch.go:1352-1383` 池成员比较 → `pending_test` 联动）简化为「`api_key` 是否变化」：变化即按既有账户级凭据变更语义进入 `pending_test` + 激活检查。

### 5.3 调度链（/v1 派发）

- `Engine.SelectAccountApiKeyForDispatch` 及池构建、池隔离判定 `isAccountApiKeyPoolIsolationEnabled`（6 处同源副本，`accountpreparation.go:356-641` 等）、`selectAccountRuntimeApiKeyEntry` 策略内核（`apikeyrotation.go` 全文件）、`ContinueAfterFingerprint` continuation、会话黏性读、Redis/进程内轮换计数器（`chain_apikey_rotation_redis.go`）**整体退役**。
- `dispatchSingleAccount` 的账户内 key 轮换循环（`dispatchsingle.go:333-376, 487-530`）、`retryAccountApiKey` 重入臂、keyModel busy/blocked 的换 key 臂（`:573-578, 924-1047`）删除；每账户每轮次固定使用唯一 key。
- 失败路径：账户唯一 key 失败 → 直接进入既有账户级失败流水线（错误策略匹配 → 账户冷却/熔断/请求内切账户/切分组）；「同账户兄弟 key 成功才确认失败」的 pending 记账链（`attemptoutcomes.go:607-619,1018-1036`、`enginehelpers.go:275-333`、来源 `same_account_api_key_rotation_confirmed`）删除。
- 派生可用性：`account_api_key_pool_unavailable` 跳过原因、`account_api_key_request_pool_exhausted` / `failover_scheduled` 审计事件删除；账户可承接性回归纯账户状态（status / schedulable / 到期 / 时间计划 / 授权 / 模型 / 并发）。
- 请求级 64 次真实 attempt 预算、墙钟、跨账户物理凭据去重**全部保留**，语义不变（预算计数不再包含账户内维度，行为上只会更少触发）。
- 出站鉴权头构造（`chain_driver.go:1108-1121`）保留三协议分支，`credential` 恒为 `account.APIKey`（`APIKeys` 水合字段与 `[0]` 回落删除）。

### 5.4 会话亲和

- 组亲和、账户亲和（含同层单向 latch、lease、流量迁移）不变。
- key 黏性退役：`SessionBinding.UpstreamApiKeyFingerprint` 字段、`StickyOpenAIApiKeyFingerprintAsync` / `RememberOpenAIApiKeyFingerprintAsync` 端口与两驱动实现、`chain_v1_loop.go` 最终协议成功的 key 指纹写回、`dispatchsingle.go` 黏性读全部删除。
- 存量 Redis 绑定记录中的残留指纹字段随解析器删除被忽略；绑定 TTL 1h（本地 map 24h）自然过期，无需清理。

### 5.5 key 级故障隔离（删除）

- `gatewayaccounteffects` 的 `apikeyguard.go`（本地屏蔽阶梯）、`apikeytransient.go`（Redis 瞬态避让，键 `state:gateway-account-api-key-transient-avoidance:*`）、`apikeyeffects.go`（效果门面）、`apikeyauthority.go`（持久写授权）删除。
- `gateway/internal/accountkeystates/` 包整体删除（store / states / probe / summary / details / revalidate / credentials）。
- 管理面删除：`GET /accounts/{id}/api-key-runtime`、`POST /accounts/{id}/api-key-runtime/revalidate`（`m11_reads.go` / `m11_routes.go` / `api_key_runtime_revalidate.go`）、列表 `apiKeyRuntime` overlay（`list_runtime_overlay.go`）、行菜单「重新验证 Key 池」、运行态重置的池清理段（`accountsreset/runtime_reset.go:1404-1440`）、后台探测关闭的 key 运行态联动（`background_probe_disable_effects.go`）。
- Redis 键族 `gateway-account-api-key-transient-avoidance:*`、`route-state:account-api-key:*` 迁移窗清理（§8）。

### 5.6 keyModel 短屏蔽（收口为账户维度）

- `CapabilityKey` 删除 `KeyFingerprint` 字段（`keymodelruntime.go:56-64`），capability 身份变为「凭据来源账户 × 客户端模型 × 协议形态 × 最终上游模型 × dispatchRevision」；`CapabilityHash` 算法随之变化。
- Redis 键族 `gateway-account-circuit-key-model:*`（state/due/closed/receipt/admission/lease/wake/mainProbeFence/j1Confirmation/capacity）存量键因 hash 失配全部作废，迁移窗按前缀清理；key-model 熔断状态为可重建运行态，冷启动可接受。
- `keymodelcapability.go` 的指纹来源（`account.SelectedAPIKeyFingerprint`）改为账户维度；`j1-confirmation` 哨兵指纹与 MainProbe fence 的获胜者指纹清理逻辑相应简化。
- jobs `keymodelrecovery` 恢复探针目标同步去 key 维度（`exactkeyprobe.ProbeExactKeyModel` 的池匹配输入收口为单 key）。T312（许可结算可观测性）语义不受影响，实施时核对涉及文件。
- 账户维度收口后，keyModel 前台准入边界从多 key 池账户扩大到全部账户（池专属准入旧边界随池退役）：同账户同模型前台并发许可（`KeyModelForegroundLimit=4`，2026-12-14 T347 续由 2 上调）与账户×模型 5s→15s→1m→5m 短屏蔽对所有账户生效；busy 前台 10,000ms 有界等待保留（2026-12-13 T347 起，原 1200ms；M-3 契约不回退，见 [AI账户主探测与Key模型短屏蔽修复设计](AI账户主探测与Key模型短屏蔽修复设计.md) §4.7/§8.4），普通非流式首发让位后共享等待，其余按 §8.4.1 保留候选内等待，原「释放槽换 Key 轮换重试」语境随池退役。

### 5.7 探针、人工测试与错误策略

- **J1 周期健康检查**：单 key 探测（既有单 key 路径保留）；`account_api_key_pool_probe_cursors` 表、逐 key 环回游标、`WinnerKeyFingerprint` / `WinnerIndex` 字段、人工禁用 key 指纹剔除读取（`direct_input_reader.go:326-335`）删除。
- **`account-api-key-cooldown-retest` worker 退役**（jobs `worker_probe_jobs.go:40-135` + `accountquality/cooldown.go` 的 key 级 Runner + `proberepo` mutation 的 key 级写面）。账户级冷却复测机制保留不动。
- **精确探针**：`exactkeyprobe` 的池化输入、key 集合指纹、disabled 指纹剔除收口为单 key。
- **手动测试**：池化批测退回单 key——`manualtest/draft.go` 池解析与按 index 选 key、`executor.go` 池摘要信封（`apiKeyPoolResult`）、`accountprobe/probe.go` 池并发探测（`probe_pool_concurrency`）删除；测试结果 `keyIndex` 字段删除。commit `21e76023e` 的池化并发部分随本次退役（90s 超时治理中与池无关的队列化部分保留），属裁决代价，明示。
- **错误策略**：key 作用域动作与 `KeyScoped` 决策（`chain_ports.go:630-647` 等）退化为账户级；凭证 JSON 内错误/配额规则如存在 key 动作维度，一并删除（实施时核对字段结构）。

### 5.8 余额查询、数据通道与造数

- **余额查询**：`EffectiveAPIKeys` 池回落、逐 key 并发查询（`accountbalance/multi_key.go`）、全池 input digest（`input_digest.go`）收口为单 key；余额逐 key 提示、多 key 合计与自动停用判定（前端 `accountBalanceQuery.ts`）同批删除。迁移后同账户 digest 变化，旧余额快照按既有失效机制自动重算，无需清理。
- **导入协议**：导入凭证含 `api_keys` 一律报错（提示拆分为单 key 账户行），不做池搬运；CCS 导入强制 `failover` 的改写（`import_source.go:779-780`）与导出白名单三键（`export.go:160-163`）删除。
- **克隆**：`api_key_count` / `api_key_strategy` / `api_key_weights` 上下文字段删除（`clone.go:24-26, 480-540`），克隆语义为单 key 元数据回显，用户重建时单 key 填入。
- **modelcheckowner**：`firstAPIKeyFromPool` 与四键白名单（`business_source.go:1004-1030`）收口为单 `api_key`。
- **mockdata**：多 key 池种子分支删除（`domain_business.go:1668-1674`）；Mockdata 造数设计同步。
- **authzrevision**：见 §4。
- **熔断**：`gatewaycircuit` 的 `ScopeKindKey` 消费/持久化路径（`bridge.go` durable incident 的 key 指纹投影、jobs `casScopeKinds` 的 `"key"`）退役；Go 派发面现状只新建 `protocol_model` 作用域，行为不变。存量 key 作用域 incident 行随迁移统计并清理（§8）。

## 6. 批量创建接口契约

- 端点（管理面，owner-scoped 与现有创建一致）：`POST /accounts/batch`。
- 请求体：`{ <与现有创建一致的账户表单字段>, apiKeys: [string, ...] }`；`apiKeys` 与表单 `apiKey` 语义合并为「待创建 key 列表」，服务端去重。
- 校验顺序（任一失败整批 400，返回结构化错误清单）：
  1. key 列表去重后长度 2..N（上限见裁决点，默认建议 20）；1 把时等价普通创建（本接口退化为单创建或前端直接走现有 `POST /accounts`）。
  2. 每把 key 非空、长度与字符集校验（复用单 key 凭证校验）。
  3. 编号名生成：`<基础名>-1` … `<基础名>-N`（半角连字符 + 十进制序号）；基础名超长时按名称长度上限截断后编号。
  4. 编号名唯一性：与同 `system_account_id` 未删除账户名比对（大小写不敏感，与分组命名约束同口径）+ 批内互查；冲突返回全部冲突名。
- 创建：单事务 N 账户 + 各自子资源与既有创建副作用；响应返回 N 个账户摘要（id / name）。整批成功或整批失败，无部分成功形态。
- 成功信封：HTTP 201，信封 `data` 内键 `accounts` 为账户摘要数组（每项含 `id` / `name` / `status` / `configRevision`）。
- 操作日志：记录一次批量创建操作（含 N 个账户 id）。
- 错误语义遵循项目中文文案规范；错误码新增 `account_batch_name_conflict`（名称冲突）与 `account_batch_key_invalid`（key 校验失败）。

## 7. 存量数据迁移

### 7.1 迁移命令

- 新增 maintenance 一次性命令（命名参照 `migrate-key-client-ip-limit` 风格，建议 `migrate-account-apikey-split`）：`--dry-run` 显式声明只读盘点，且强制携带 `--manifest-out`（manifest 是 dry-run 唯一写入）输出拆分明细；正式落库**不设 `--apply` flag**，不带 `--dry-run` 即执行 apply，要求 `--stop-write-confirmed --backup-confirmed` 双确认 flag 才落库——与 maintenance upgrade 编排相同的确认门禁约定（停写窗内串行 + 可恢复备份确认）；幂等（无池键即 no-op）；**仅在停写窗口与其他 credentials 改写命令串行执行**（`upstreambaseurlmigration` 的旧密文 CAS 与拆分迁移交错会互相拒绝覆盖，属安全失败，但仍须排期互斥）。
- 一次性离线脚本，不进入运行时代码，执行完成后删除挂载（§5.1 迁移纪律）。

### 7.2 拆分规则

仅历史拆分命令在有待拆账户时检查 `accounts.proxy_profile_id` 是否存在。存在时新账户按原值继承（包括 NULL），供后续代理池迁移使用。删列后的库不读写旧列。两种形态均继承 `proxy_pool_id`，探测或复制失败中止整批操作，运行时仍只支持代理池。

对每个 `deleted_at IS NULL` 且凭证含非空 `api_keys`（去重后 ≥2）的账户：

1. **原账户就地转为第 1 把 key 的账户**（保留 id，历史 usage / 审计 / `last_used_at` 归属不碎）：凭证重写为 `api_key = 首把`（删三键），名称改为 `<原名>-1`，`credential_fingerprint` / `credential_mask` 按首把重算（值不变，写入以对齐新路径），`config_revision + 1`。
2. **新建 N-1 个账户**（`<原名>-k`，k = 2..N）：继承原账户全部列（status / schedulable / 探针与恢复开关 / 余额配置 / 并发与 RPM / 优先级 / 到期 / 时间计划 / 备注 / capability_domain / protocol_face / connection_driver_code / system_account_id 等），凭证为对应单把 key + 共享配置；子资源复制：`account_supported_models`、`account_connections`（新账户自己的副本，`health_check_connection_id` / `health_check_supported_model_id` 外键指向新账户自己的副本）、`account_entry_mappings`（账户级模型改名映射，新账户同 Base URL 同协议，改名规则必须等价继承——2026-12-10 收口裁决，从 W1 初版的仅披露改为复制）、`group_accounts` 绑定行（同 group / 同 enabled）；`credential_fingerprint` / `mask` 按 key 重算；`created_at` 用迁移时刻，`last_used_at` 置空。
3. **已删除账户**（166 个中命中者）：不拆账户，仅剥除凭证内三键（消除死数据），名称不改。
4. **授权来源账户**：若多 key 账户被授权实例引用（`authorization_instance_source_account_id`），实例跟随原账户（即第 1 把 key）；其余 key 拆出的新账户不进入授权实例。迁移命令必须统计命中量并在 dry-run 明示（生产命中情况待核实）。
5. **key 级运行态**：两表随 schema 破坏相 DROP（§7.3），数据不保留；人工 disabled 的 key 不做特殊继承（拆出的新账户如需停用由用户在管理面操作，dry-run 明细中标注原 key 状态供参考）。
6. **熔断 key 作用域存量 incident**：迁移命令统计生产行数，存在则在破坏相一并删除（durable incident 为运维诊断数据，非账务事实）。

### 7.3 schema revision

- 新增一个 revision（当前基线 45 → 46），破坏相（单机停写窗形态，无需 expand/contract）：
  - `DROP TABLE IF EXISTS juhe_business.account_api_key_runtime_states`（含 5 索引，`pg_schema_business_indexes.go:534-561`）；
  - `DROP TABLE IF EXISTS juhe_business.account_api_key_pool_probe_cursors`（`pg_schema_business_tables.go:1132-1145`）；
  - 删除触发器 `account_list_availability_api_key_runtime`（随表 DROP，`pg_schema_business_tables.go:2548-2550`）；
  - jobs 私有表 `juhe_jobs.account_health_key_cursors`（逐 Key 探针轮询游标）不再建表（`accounthealth/store.go` 已删 DDL），存量表由停写窗运维序列 `DROP TABLE IF EXISTS` 清理（jobs 私有运行态，非账务事实）；
  - golden 语句数与 schema 钉值测试同步。
- 无新增列、无新增表；`accounts` 物理列集合不变（多 key 从来只活在加密 JSON 与上述两表）。

### 7.4 Redis 清理（停写窗内，运维手册收录）

| 键族 | 处置 |
| --- | --- |
| `route-state:account-api-key:*`（轮换计数器） | SCAN + 删除 |
| `state:gateway-account-api-key-transient-avoidance:*`（瞬态避让，TTL 48h） | SCAN + 删除（或等待自然过期，二选一，推荐显式清理） |
| `gateway-account-circuit-key-model:*`（capability hash 算法变更，全族失配） | SCAN + 删除；key-model 熔断状态可重建 |
| 会话绑定记录内 `upstreamApiKeyFingerprint` 残留字段 | 不清理：解析器已删除该字段，TTL 1h 自然过期 |

## 8. 前端变更

### 8.1 退役删除（文件:行 为取证时点）

- `AccountApiKeySection.vue`：策略 radio（:39-43）、多输入行/拖拽/权重/运行态前缀（:46-115）、多 key 余额提示（:117-123）、刷新运行态与批量删除按钮（:25-38）、多 key computed 与增删行/权重/拖拽/运行态渲染逻辑（:354-558）；保留单 key 输入、Base URL 与名称跟随（:145-187, :440-453）、粘贴识别函数（:560-579，迁出为共享模块并泛化）。
- `AccountEditModal.vue` 运行态 props/事件透传（:92-96 等）；`useAccountEditForm.ts` 运行态快照与加载（:1355-1400 等）。
- 表单模型/默认值/组装/回填：`accountFormTypes.ts:50-53`、`accountFormDefaults.ts:80-83`、`accountCredentials.ts:40-76`、`accountEditPatch.ts:130-136`、`accountEditFormLoaders.ts` 多 key 段。
- 展示与菜单：`AccountUsageCell.vue` 逐 key 余额、`accountRules.ts` / `useAccountMenuActions.ts` 「重新验证 Key 池」、`accountTestTaskHelpers.ts`、`accountBalanceQuery.ts` 多 key 分支。
- API/类型：`api/domains/accounts.ts:162-163,212-213`（runtime 两接口）、`types/domain/accounts.ts` 多 key 凭据与运行态类型（:73-77, :871-906 等）。
- 回归脚本：`account-api-key-runtime-*` 3 个（删除/重写）、`account-balance-query-regression.ts`、`account-import-protocol-regression.ts`、`account-background-probe-toggle-regression.ts`、`account-gpt-request-overrides-regression.ts`、`account-test-display-formatters-regression.ts` 等多 key 段落改写。

### 8.2 批量创建交互

- 创建态：粘贴识别 N ≥ 2 → 内联提示 + 编号名预览 → 提交走 `POST /accounts/batch` → 成功展示 N 账户结果；失败按后端结构化错误逐条呈现。
- 编辑态：粘贴多 key 阻止并提示走批量创建。
- 识别函数泛化（§5.1）并抽为共享模块；`ACCOUNT_API_KEY_BATCH_CREATE_LIMIT` 常量语义更新为批量创建上限。

## 9. 明确保留清单（防误伤）

| 对象 | 处置 |
| --- | --- |
| 客户端 API Key 域（`juhe_business.api_keys` 表、路由绑定、配额、IP 并发、调度偏好） | 不动 |
| 组亲和 / 账户亲和 / 同层 latch / 流量迁移 | 不动 |
| 请求级 64 次 attempt 预算与 env | 不动 |
| 账户级冷却复测、账户级错误策略、时间计划闸门 | 不动 |
| keyModel 机制本体（账户维度收口后） | 保留 |
| `usage_records` / 审计历史数据 | 不动 |
| `credential_fingerprint` / `credential_mask` 列 | 保留，语义不变 |

## 10. 边界与风险

1. **热路径大删改**：调度内核（dispatchsingle / attemptoutcomes / enginehelpers / chain_v1_loop）是 /v1 主链高危文件，删除轮换层必须按项目惯例走独立复审 + fullchain 回归（含 64 次预算、墙钟截断、池穷尽终态矩阵）。
2. **刚交付能力部分回退**：`21e76023e` 的多 Key 池化批测随退役删除，用户已裁决接受。
3. **授权来源账户拆分语义**：授权实例跟随第 1 把 key；若生产命中需在 dry-run 明示并由用户确认后再 apply。
4. **keyModel Redis 状态冷启动**：hash 算法变更致全族失配，清理后短暂全冷，熔断状态按既有恢复节奏重建。
5. **迁移与其它凭证改写命令互斥**：停写窗内串行排期，写入运维手册执行序列。
6. **验证码/自动登录**：批量创建 E2E 用 dev 环境自动登录，禁用验证码路径按项目测试规范。
7. **keyModel 前台准入全账户生效的调度语义**：同一精确能力已有 4 个未提交请求时再申请返回 busy（前台许可上限 4，2026-12-14 T347 续由 2 上调，原第 3 个起）；busy 进入 10,000ms 前台有界等待（2026-12-13 T347 起，原 1200ms）（受请求剩余 wall budget 扣最终响应预留收口，普通非流式首发优先让位，其余沿用原等待规则），等待后仍 busy 的候选按预备期跳过，其单次上游失败即写 5s→15s→1m→5m 短屏蔽——对原本无此准入边界的单 key 存量账户是新增调度行为，需观察误屏蔽率。

## 11. 验收标准

1. 凭证写入面：多 key 提交（管理面 / PATCH / 导入 / 克隆上下文）一律 400；单 key 全链路（创建、编辑、探针、余额、人工测试、/v1 派发）凭证写入面与调度结果语义一致（既有单 key 回归全绿）；keyModel 短屏蔽按 §5.6 对所有账户生效，不在此一致性承诺内。
2. 批量创建 E2E：粘贴 3 key → 3 账户编号正确；重名冲突整批拒绝且无落库；上限拒绝；单 key 等价普通创建。
3. 迁移：dry-run 明细完整（含授权命中与 key 状态标注）；apply 后原账户 = 首把 key、新账户继承列与子资源核对；重复执行 no-op；迁移后调度/探针/余额/测试对拆分账户正常。
4. schema：新库 `--ensure-schema` 不再创建两表；rev46 upgrade 破坏相在真库执行成功；golden 一致。
5. Redis：三键族清理后无残留；会话绑定残留字段被忽略且账户级亲和回归通过。
6. 门禁：`pnpm test:affected` / `pnpm test:baseline` 按测试策略执行；前端 `pnpm lint` / `pnpm typecheck` / `pnpm build`；Go 三项目 build + 定向测试。
7. 文档：§12 清单同批同步。
8. 主探测验收矩阵（[AI账户主探测与Key模型短屏蔽修复设计](AI账户主探测与Key模型短屏蔽修复设计.md) §17）：W3b 删除 `api_key_pool_failover` 子测试（F6）后矩阵编号留洞、不重排——子测试名即计划编号，保留洞位可与原计划对照追溯删除项。

## 12. 文档同步清单（实施同批）

- 删除/改写：`账户内APIKey故障隔离设计.md`、`账户内APIKey会话亲和设计.md`（标记退役，指针指向本文）；`AI账户主探测与Key模型短屏蔽修复设计.md`、`AI账户多模型能力健康与精确隔离设计.md`（key 维度收口）；`AI账户检查模型与人工测试设计.md`、`AI账户批量编辑设计.md`、`AI账户上游余额查询设计.md`、`AI账户导入协议.md`、`核心功能设计.md`、`接口契约与权限矩阵.md`、`安全与日志策略.md`、`策略路由设计.md`、`PostgreSQL与Redis高性能模式设计.md`、`Mockdata造数设计.md`、`升级兼容与迁移账本设计.md`（rev46）中多 key 表述。
- 新增/更新：本文（权威）；`docs/functions/README.md` 索引与归属规则（原「账户内 API Key 专题」归属条目改为退役指针）；运维手册执行序列（`.local` 私有层，发布窗前更新）。
- `docs/待办与阻塞事项.md`：登记本设计待确认裁决点与实施排期条目。

## 13. 实施分期建议

1. **P1**：用户确认裁决点（§14）→ 建实施计划（docs/plans/）。
2. **P2 后端**：凭证收口 + 批量创建接口；调度链/效果链/accountkeystates 退役；keyModel 账户维度收口；jobs 探针收口与 worker 退役；schema rev46 + 迁移命令（dry-run）。
3. **P3 前端**：表单收口 + 批量创建交互 + 回归脚本改写。
4. **P4**：门禁全绿 + 独立复审（按 orchestrate 规则派独立复审实例）。
5. **P5 发布窗（用户授权）**：停写 → 迁移正式执行（双确认 flag 落库，§7.1）→ 部署新镜像（upgrade rev46 破坏相）→ Redis 清理 → 验证清单执行。

## 14. 待用户确认的裁决点

1. **拆分命名与原账户**：推荐「原账户就地转第 1 把 key，名称改 `<原名>-1`，其余新建 `<原名>-2..N`」（保留 id 使历史用量/审计归属不碎）。替代方案是原账户保留原名不编号、新建账户从 `-1` 编号。
2. **批量创建单批上限**：建议 20（现状多 key 池上限为 10；批量创建面向真实多账户场景，20 覆盖粘贴场景且限制误粘贴损害）。
3. **名称编号格式**：`<基础名>-<序号>`（半角连字符，从 1 起）。
4. **粘贴识别规则**：泛化为分隔切分 + trim + 去重 + 长度/字符集启发（不要求 `sk-` 前缀），`sk-` 匹配保留为增强。
5. **授权来源账户命中拆分**：默认「实例跟随第 1 把 key」，dry-run 命中时逐户确认。
