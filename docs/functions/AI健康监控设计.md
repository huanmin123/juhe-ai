# AI 健康监控设计

> 状态：已确认并实施。功能只监控账户能否正常使用，不判断失败责任归属。
> 读写取舍见 [D-092](../decisions/D-092-健康监控小时投影.md) 与 [D-143](../decisions/D-143-健康监控小时条带成功信号口径.md)。

## 1. 目标

以账户列表展示最近最多 31 天的健康检查结果，每小时一个状态槽位，支持账户名搜索、分页和自适应高度。

默认展示账户汇总，选择一个对话模型后可横向查看各账户在该模型上的检查结果和真实成功信号。

页面不判断失败来自账户、供应商、中转平台还是网络，也不维护供应商错误码词典。

## 2. 三态口径

| 状态 | 颜色 | 页面文案 | 判定 |
| --- | --- | --- | --- |
| `success` | 绿色 | 可用 | 该小时存在成功信号：模型独立检查成功、连通性检查成功，或该小时无健康检查结果但存在成功用量记录。 |
| `failure` | 红色 | 不可用 | 该小时最终健康检查结果失败（模型独立检查或连通性检查）。余额、Key、权限、模型、服务器和网络问题均属于不可用；同一小时存在健康检查结果时以该小时最终健康检查结果为准（同小时多次健康检查按 newest-wins 收敛），健康检查失败不被成功用量记录覆盖。 |
| `unknown` | 灰色 | 无记录 | 该小时既没有健康检查结果，也没有成功用量记录。 |

同一小时多次健康检查按写侧 newest-wins 收敛，最终行成功即成功，失败不跨健康检查记录黏滞；只有最终健康检查行为失败时才优先于成功用量记录。

失败原因只用于详情展示，不参与颜色分类。能取得 `statusCode`、`errorCode` 或 `errorMessage` 时原样返回；没有具体原因时显示通用提示。

“不可用”不等于“供应商服务器故障”，只表示该账户当时不能完成健康检查。

### 2.1 对话模型筛选

沿用 [多模型检测设计 §6.1](AI账户多模型检测与按需恢复设计.md#ui) 和现有两个监控入口。下文原有账户汇总口径保持不变。模型视图不拆分旧账户历史，不从账户成功、其他模型、普通手动测试、质量诊断或未完成的真实业务推导证据。

- 列表 `/stats/ai-health`、`/my-stats/ai-health` 支持 `modelOptions=1`。此时 `keyword` 是按字面包含匹配的模型关键词，响应 `data={items:string[],hasMore:boolean}`，返回当前权限内对话账户的精确支持模型，去重排序，最多 50 个。前缀规则不展开。
- 列表和对应小时详情接受 `model` 精确名。列表仍按账户名搜索、能力域筛选和分页，仅展示支持该模型的对话账户。只按当前系统账户可见范围取数。授权实例在授权有效期内共享物理来源事实，不返回来源标识。无权访问或未支持的详情返回 404。
- 模型行额外给出当前可用性 `availabilityStatus`（`normal/partial/isolated/unverified`，与模型健康摘要的路径合并规则一致）和 `qualityIsolated`（该模型存在质量隔离目标），二者分列，不据此改写历史。最近检查和最近成功只取当前窗口该模型的时间，不返回账户级下次检查时间。
- 仅有证据的模型小时点和详情返回 `source`。同一模型各精确路径保留独立观察，展示时取该小时最后一次有效验证（`health_check`），无验证时取该模型最近一次真实业务成功（`usage_success`），两者都无显示 `unknown`。同一观察时刻的冲突优先保留失败。普通测试、过期和被取消的验证都不产生模型小时记录。
- `juhe_business.account_model_health_hourly` 以物理账户、请求模型、入口协议族、最终上游模型、上游模式、统计时区小时为键。与有效的健康写回在同一事务中按时间更新末次检查、简短失败原因和最近成功时间。只写有证据的小时，不存报文。列表仅批量查询当前页与窗口，失败原因仅在详情读取。随现有小时健康统计保留任务按相同截止小时清理。

## 3. 账户小时聚合

- 迁移前历史取 `traffic_source = account_health_check` 的使用记录，并按统计时区聚合到 `account_health_hourly`。
- `account_health_hourly` 是列表与详情的健康检查结果读面。写入臂与 [模型价格与用量统计口径](模型价格与用量统计口径.md) §2.9 的健康率口径统一：
  - jobs 按 J1 outcome 滚动投影小时条：同一账户同一小时取最新的质量 outcome；`complete_success` 写 `success`，质量终态失败（`upstream_failure`、`probe_task_failure` 等）写 `failure`，非质量终态（`upstream_http_failure` 及历史别名 `framing_complete_neutral`、`opaque_upstream`、`gateway_capacity`、`gateway_policy`、`downstream_closed`、`stale`）不写小时条，该小时由后续质量终态 outcome 决定或保持无条（读面显示 `unknown`）。写侧名单与 [模型价格与用量统计口径](模型价格与用量统计口径.md) §2.9 两处成对同步。
  - jobs 连通性健康检查（J2）在账户健康事实写入成功后写同表：成功写 `success`，认证失败、瞬态失败与探测执行失败写 `failure`，stale / 无可用探测规格等未形成账户观测的结果不写；条带写失败只记录 warn，不阻塞账户状态更新，后续探测可覆盖重试。
  - statsagg 聚合臂（`account_health_check` 使用记录）只消费成功行与真实账号失败行：失败行须带 `account_upstream` / `account_dependency` 归因才写 `failure`，`proxy_link`、`opaque_upstream` 等非质量归因与无归因失败（探针补记的 `upstream_http_failure`）不计入。
- 成功用量记录回退：列表与详情在 `account_health_hourly` 无该小时行时，读取 `usage_stats_hourly` 的 `system_account_id='global'`、`scope_type='account'`、`scope_id=account_id`、`stat_hour` 对应行的 `success_count`；`success_count > 0` 时该小时按 `success` 展示，详情来源为 `usage_success`。`usage_stats_hourly` 的账户小时聚合不区分 `traffic_source`，包含真实请求及健康检查、手动测试等探针产生的成功用量记录，均视为成功信号；不为此新增过滤维度。已有 `account_health_hourly` 行的小时一律以该小时最终健康检查行为准（同小时多次健康检查按 newest-wins 收敛），不被成功用量记录覆盖。该回退不扫描 `usage_records`，依赖 statsagg 60 秒聚合节拍，当前小时最多约有 1 分钟延迟。
- jobs 小时条写入排在投影消费水位打标**之前**——写入失败停轮保留消费水位，下轮 drain 重放重试（条带 upsert newest-wins 幂等），消费过的 outcome 小时条必不丢失。取舍：stats 库故障期间 J1 投影消费暂停（current_state 滞后），恢复后从队头自动续跑；`account_health_hourly_record_failed` warn 事件即该停轮信号。
- 同一账户同一小时的多次健康检查结果在写侧 upsert 时收敛：newest-wins 按 `last_observed_at`（毫秒 UTC），平局取较大 `last_record_id`。J1 与连通性通道候选集合不重叠，statsagg 历史臂与直写臂共用同一收敛规则。
- 健康检查成功写入 `success`，失败写入 `failure`；没有健康检查行时由查询层用成功用量记录回退，仍无成功信号则补为 `unknown`。
- 页面请求不扫描使用记录分片，也不直读 outcome store：先取业务库当前页账户快照，再按账户 ID 分块批量读条带行与当前页账户的成功用量小时（`usage_stats_hourly` 按 `(system_account_id, scope_type, scope_id, stat_hour)` 主键范围读取）；表头「最近检查 / 下次检查」恒取 `accounts` 业务投影字段。J1 条带端到端延迟 ≈1-2s（探针落 outcome → 投影器 1s tick 消费、单轮 100 条），成功用量记录回退延迟由 statsagg 60 秒节拍决定。

可用率口径：

```text
账户可用率 = 可用小时数 / (可用小时数 + 不可用小时数)
```

无记录不进入分母；没有有效检查时显示 `--`。

## 4. 数据结构

小时表 `account_health_hourly` 保留：

```text
account_id
system_account_id
provider_code
stat_hour
status
last_observed_at
last_record_id
status_code
error_code
error_message
updated_at
```

列表小时点只保留 Canvas 绘制所需字段：

```ts
interface AiHealthHourPoint {
  statHour: string
  status: 'success' | 'failure' | 'unknown'
  source?: 'health_check' | 'usage_success' // 列表仅在按模型筛选且有证据时提供
}
```

用户点击非 `unknown` 小时槽后，详情接口才返回：

```ts
interface AiHealthHourDetail extends AiHealthHourPoint {
  lastObservedAt?: string
  statusCode?: number
  errorCode?: string
  errorMessage?: string
}
```

`source` 标识状态来源：`health_check` 来自 `account_health_hourly`，`usage_success` 来自成功用量记录回退；`unknown` 缺省。回退小时的 `lastObservedAt` 取 `usage_stats_hourly.last_used_at`，它是该小时最近一条用量记录的时间（可能是失败请求时间），不是最近成功时间；页面以「最近使用时间」展示，健康检查来源仍为「检查时间」。

上述取值说明适用于账户汇总。模型模式下两种来源都从 §2.1 的模型小时投影读取，`lastObservedAt` 分别是验证时间或真实业务成功时间。

不新增失败分类、供应商来源、规则 ID、证据等级或第四种状态。

## 5. API

管理端：

```text
GET /api/stats/ai-health
```

用户端：

```text
GET /api/my-stats/ai-health
```

单点小时详情：

```text
GET /api/stats/ai-health/hour-detail?accountId=...&statHour=YYYY-MM-DDTHH
GET /api/my-stats/ai-health/hour-detail?accountId=...&statHour=YYYY-MM-DDTHH
```

列表响应只返回当前页面渲染字段以及 `items / hasMore / page / pageSize` 分页信息，不执行总数查询，也不以渐进下界伪装真实 `total`；页面只展示明确的上一页 / 下一页交互。不返回时区、范围重复元数据、所有者内部字段或小时错误正文。详情读取先按当前管理 / 自助作用域确认账户可见性；不可见统一返回 `404`。`unknown` 槽位直接由前端展示“无记录”，不发详情请求。

查询参数：

| 参数 | 默认值 | 边界 |
| --- | --- | --- |
| `hours` | `168` | `1..744` |
| `keyword` | 空 | 账户名搜索。候选模式下搜索模型名 |
| `modelOptions` | 不启用 | 列表传 `1` 时返回模型候选，最多 50 个，见 §2.1 |
| `model` | 空 | 列表与详情传精确模型名时进入模型模式，见 §2.1 |
| `domain` | 空（不过滤） | `chat` / `embedding` / `rerank` / `video` / `audio` / `image`；`all` 与空缺省一致，其他值返回 `400` |
| `page` | `1` | 正整数 |
| `pageSize` | `20` | `10..50` |

列表行回显 `capabilityDomain`（六值，直接取 `accounts.capability_domain`），供页面在账户名称旁展示能力域标签；行内标签与 `domain` 筛选同源，不改变筛选缺省值（默认仍为全部账户）。

列表读取先按权限、账户名搜索和最近使用时间稳定分页取得当前页账户，再按账户 ID 分块（900/块）批量读取窗口内 `account_health_hourly` 行（PK `(account_id, stat_hour)`），只投影 `account_id / stat_hour / status / last_observed_at` 四列；同时按当前页账户读取 `usage_stats_hourly` 的 `global` / `account` 成功小时（PK `(system_account_id, scope_type, scope_id, stat_hour)`，只取 `success_count > 0`），仅用于补齐没有健康检查行的小时。仍无成功信号的小时由查询层补 `unknown`，不直读 J1 outcome store，也不扫描使用记录。表头「最近检查 / 最近健康成功 / 下次检查」恒取 `accounts` 业务投影字段（jobs 探针终态投影、连通性健康检查与真实成功写回维护）。本地小时桶按 15 分钟采样构建：DST 过渡的局部小时可见，fall-back 重复的本地小时取最后一次出现去重（展示桶序可能非单调）。详情先读取 `statHour` 对应小时的单行条带（含 `status_code / error_code / error_message` 详情列），存在时返回 `source=health_check`；无条带行时按同一账户 `usage_stats_hourly` 的 `success_count > 0` 返回 `status=success`、`source=usage_success` 与该小时 `last_used_at`；两者都没有时返回 HTTP 200 且 `status=unknown`（无详情字段），由前端按「无记录」展示，不返回 404。

后端先按权限、账户名搜索和最近使用时间稳定分页，再批量读取当前页账户的小时结果。账户名包含搜索直读 `accounts.name`：`accounts.name COLLATE "C" ILIKE '%' || escaped(keyword) || '%' ESCAPE '\'`，先落 `system_account_id` 作用域；所属人视图由 `(system_account_id, name, id)` 索引承接，全局管理员视图由 `pg_trgm` GIN 索引 `idx_accounts_name_c_trgm_lookup` 兜底，不再维护派生词项表。默认按 `accounts.last_used_at DESC NULLS LAST` 的等价跨存储表达式排序，最后按 `name, id` 兜底，没有近期使用记录的账户自然排在后面。列表排序只读取业务库账户快照，并由管理 / 自助作用域各自的窄排序索引承接，不跨库读取质量统计，也不扫描使用记录明细。

## 6. 页面

从侧栏「统计与监控」进入「账户健康」。管理入口为 `/ai-health`，用户入口为 `/my-ai-health`；旧路径仍可直达。
- 标题旁注明「全部账户」或「我的账户」。筛选栏保留独立的最近检查窗口。

页面使用账户卡片列表，不使用表格：

- 工具栏提供账户名搜索、能力域、时间范围和刷新。全部或对话域可搜索并选择一个模型，切换到其他域清除模型筛选。
- 图例位于刷新按钮同一行最右侧，显示“可用、不可用、无记录”。
- 页面不显示内部统计时区。
- 中间账户列表占用剩余高度并独立滚动。
- 底部上一页 / 下一页保持可见，翻页、搜索和切换范围后列表回到顶部；不展示未经总数查询证明的伪总数。
- 每张账户卡片保持两段结构（标题标签区 + 小时状态条），桌面呈现为两行；窄屏沿用现有响应式换行。第一行为账户名称、供应商、能力域（对话 / 向量 / 重排 / 视频 / 音频 / 图像）、账户状态、最近可用状态、感叹号信息图标与可用率；第二行为小时状态条。能力域标签与筛选器同源，便于在「全部」筛选下直接区分账户能力域。
- 最近检查、最近健康成功信号、下次检查（手动模式为主动探测状态）和可用 / 不可用 / 无记录计数收进感叹号图标的悬浮描述，不再占用独立信息行；状态条下方不展示时间窗起止日期，避免重复展示用户已知的当前时间。
- 感叹号悬浮描述同时解释页面口径：①小时条带每格 1 小时，绿色表示该小时有成功信号（模型独立检查成功、连通性检查成功，或该小时无健康检查结果但存在成功用量记录），红色表示健康检查失败，灰色表示既无健康检查结果也无成功用量记录；同一小时已有健康检查结果时以该小时最终健康检查结果为准，检查失败不被成功用量记录覆盖；成功用量记录按分钟聚合，当前小时聚合前可能短暂显示灰色；可用率只按可用 / 不可用小时计算；②正常启用账户按活跃度分档主动检查（基础间隔默认 1 小时；1–3 / 3–7 / 7–14 / 14–30 / 30–90 天依次为 2 / 4 / 8 / 12 / 24 小时且不低于基础间隔；超过 90 天停止主动检查），最近 1 小时有真实请求成功或连通性检查成功时跳过本轮检查；③向量、重排、视频、音频、图像等非对话账户走连通性检查，同样适用活跃度策略，检查结果写入小时条带（成功绿色、失败红色）。
- 最近 / 下次检查取 `accounts` 业务投影字段（jobs 探针终态投影维护）。冷却推迟（`cooldown_defer` / `cooldown_failure`）期间 `next_health_check_at` 停留在入冷却时刻——退避节奏从第 1-5 次 3/6/12/24/48 秒、第 6 次起 60 秒基准，到长期降频道 1 小时/轮，观察期最长 7 天，期间页面「下次检查」展示偏旧值；调度实际使用 `cooldown_until`，不受影响。
- 正常账户按真实活跃度分档主动检查：最近 1 小时已有成功信号不探测；最近 1 天内基础间隔（默认 1 小时），随后按 2 / 4 / 8 / 12 / 24 小时降频，超过 90 天停止主动探测；成功后按全局被动调度策略追加非负偏移，每轮重新采样。小时状态条是展示粒度，不要求所有账户在同一分钟执行。停止主动探测的账户 `next_health_check_at` 为空，隐藏“下次检查 / 下次独立检查”行，不显示手动标签或“主动探测已关闭”（该文案仅属于手动模式）。
- 手动模式账户（账户级「后台自动探测」总开关关闭，见 [AI 账户后台自动探测总开关设计](AI账户后台自动探测总开关设计.md)）显示「手动」标签；最近 / 下次独立检查收进感叹号悬浮描述，手动模式显示「主动探测」为「已关闭」；历史小时条与可用率保留，并标注「关闭后无新检查」。
- 小时状态使用单个 Canvas 绘制，避免 31 天产生 744 个 DOM 节点。
- 鼠标悬停只显示列表已有的小时与状态；点击非缺测状态槽后按需加载详情，展示来源（健康检查 / 成功用量记录）、时间（健康检查为检查时间，成功用量记录为最近使用时间）、状态、HTTP 状态、错误码和错误原因。
- 页面隐藏时不发起首屏请求，并取消仍在途的列表读取；页面不建立自动轮询，仅用户主动刷新。

## 7. 性能边界

- 单次最多返回 50 个账户、每账户最多 744 个小时点。
- 查询只读取当前页账户，不加载全部账户后前端分页。
- 小时结果通过账户 ID 分块批量查询，禁止逐账户查询。
- 列表小时查询只投影 `account_id / stat_hour / status / last_observed_at`；状态码和错误正文只允许单点详情查询读取。
- 条带直读性能边界：列表条带查询走 PK `(account_id, stat_hour)`，账户 ID 分块（900/块）批量执行，禁止逐账户查询；成功用量记录回退走 `usage_stats_hourly` PK `(system_account_id, scope_type, scope_id, stat_hour)`，仅查当前页账户窗口内 `success_count > 0` 的小时；详情为单行 PK 点查。
- 读面语义边界（直读退役后的可见行为）：①新探针结果经投影写入条带有 ≈1-2s 延迟（探针落 outcome → 投影器 1s tick、单轮 100 条），窗口内该小时暂显 `unknown`，下轮刷新可见；②stats 库故障或投影积压期间条带停更，页面如实反映投影健康（不再被 outcome 直读遮盖），`account_health_hourly_record_failed` warn 停轮信号见 §3 T218 段；③投影停轮超过 outcomes 35 天保留窗时未消费 outcome 被清理，对应小时条永久丢失（极端故障场景，读面窗 31 天内无法回补，接受）；④表头恒取 `accounts` 业务投影字段，冷却推迟窗（退避 3-60 秒至长期道 1 小时/轮，观察期最长 7 天）内 `next_health_check_at` 展示层偏旧，见 §6；⑤成功用量记录回退依赖 statsagg 60 秒聚合节拍，当前小时可能短暂保持灰色/无记录，下一轮聚合后转绿；⑥连通性检查结果写入小时条失败只 warn，不影响账户健康事实与状态转换，该小时可能缺条或被后续检查覆盖。
- 保留窗口：`juhe_jobs.account_health_outcomes` 是只增探针遥测——gateway 读面退役后 jobs 写侧/诊断/清理仍是唯一消费者，超窗行无读面路径消费，生产备份亦把该表列为排除项（可重新探测累积）。jobs `accounthealth.CleanupOutcomesBefore` 按 `observed_at` 滚动 35 天窗口（读面窗 + 4 天排查余量）最旧优先批删（单批 5000 行、最多 200 批，ctid 批删压锁面；子查询走 `idx_account_health_outcomes_observed` 索引），随 `data-retention-cleanup` 节拍（10min fixedDelay、storage-maintenance lane）执行；稳态写入 ≈7000 行/天，收敛远快于节拍。清理 SQL 归 accounthealth 包（表归属 juhe_jobs schema 不动），窗口天数与批次在组合根常量。
- 回滚兼容：覆盖索引 `idx_account_health_outcomes_read_cover` 与 `account_health_outcomes.next_due_at` 实体列（旧 gateway 直读时代的 Index Only Scan 载体）已由 jobs schema 幂等 DROP，写侧 INSERT 回到 payload JSONB 单份存储——payload 是投影解码 Outcome（含 NextDueAt）的权威来源，`account_health_current_state.next_due_at` 等调度字段不受影响。`ADD COLUMN IF NOT EXISTS next_due_at` 语句保留：旧版回滚时其 schema 只执行 ADD，列被加回后旧版 INSERT 正常写入。
- 状态条使用 Canvas；页面不为小时点创建大量组件或监听器。
- 原始使用记录继续由 stats worker 增量聚合，接口请求不做临时统计。

## 8. Mockdata

Mockdata 默认覆盖：

- 超过一页的账户数量。
- 最近最多 31 天的逐小时记录。
- 可用、不可用和无记录三种状态。
- 带 HTTP 状态、错误码和错误消息的失败样本。
- 可按 `造数-` 搜索的账户名。

Mock 必须通过真实使用记录聚合器写入 `account_health_hourly`（或经 `usage_stats_hourly` 成功用量记录回退），不能在前端硬编码状态。

## 9. 明确不做

- 不判断失败是谁的责任。
- 不识别官网、中转平台或供应商来源。
- 不维护错误码白名单、黑名单或动态规则引擎。
- 不增加“账户受限”“已排除”等额外状态。
- 不把失败用量记录单独判为不可用；成功用量记录只提供成功信号回退，失败由健康检查结果表达。
- 不根据单次监控结果自动停用账户。
- 不把健康监控变成供应商故障诊断系统。

## 10. 验收标准

- 模型模式按 MM-AC-35 / 41 验收。同一小时多个模型的验证、业务成功与无证据分别显示，当前质量隔离和可用性独立可辨。普通测试不能补齐模型小时。切回账户汇总，保留原先的账户级结果。

- 成功显示绿色“可用”：健康检查成功、连通性检查成功，或无健康检查记录但存在成功用量记录；失败显示红色“不可用”；两者都无显示灰色“无记录”。
- 同一小时最终健康检查结果为失败时保持红色，不被成功用量记录覆盖；同小时后续健康检查成功按 newest-wins 覆盖旧失败。
- 余额、Key、权限、模型、服务器或网络导致的失败均保持红色，但详情可以展示实际错误原因；成功用量记录回退小时详情展示来源为成功用量记录，时间为该小时最近使用时间。
- 最近最多查看 31 天，账户名搜索和分页由后端执行。
- 列表自适应剩余高度，分页始终可操作。
- 图例与刷新按钮同行且不显示时区。
- 点击小时槽可以查看来源与失败原因。
- 感叹号悬浮描述说明成功信号、健康检查失败、灰格、活跃度降频与 90 天停止、最近 1 小时成功跳过及连通性检查写入小时条带的口径。
- Mockdata 至少产生两页账户及三态小时记录。
- 页面查询不扫描使用记录明细，31 天状态条不展开为 744 个 DOM 节点。
