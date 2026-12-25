# IP 统计与封禁 / 白名单设计

> 面向 `juhe-ai` 后端、前端系统运维页面和后续 AI 维护者。
> 当前实现已经落地持久 IP 注册表、IP 统计聚合表、IP 策略表、`/__aisys__/api/ip-stats` 管理接口、系统运维 / IP管理页面、网关封禁缓存和后台内部接口白名单放行。IP 统计只作为后台运维能力，不再通过 `/__aipublic__` 对外提供聚合读取。

## 当前状态

- `client_ip_registry`、`client_ip_stats_daily`、`client_ip_usage_range_windows`、`client_ip_account_stats_daily`、`client_ip_account_usage_range_windows`、`client_ip_policies`、`client_ip_policy_hits`。
- 后台 `client-ip-stats-aggregation` job 按 usage shard 独立游标增量聚合 IP 统计，不在页面或网关请求路径扫描 `usage_records`。
- 管理员 `GET /__aisys__/api/ip-stats` 列表、`GET /__aisys__/api/ip-stats/:ipHash/detail` 账号详情、封禁 / 解封和加入 / 移出白名单接口。
- Go gateway 提供列表、详情和策略操作，Go jobs 从 daily 刷新 IP 与 IP+账号的预聚合窗口。
- 系统运维菜单新增 `IP管理` 页面，展示请求、Token、成本、失败率、活跃天数、速度、最近使用、账号详情、封禁状态和白名单状态。
- 网关请求入口按当前部署模式读取 active IP 封禁策略，standalone 模式只读 server 进程内快照，高性能 Redis cache driver 下按单个 `ip_hash` 读取 Redis shared cache，miss 后通过 stats-worker/PG 索引精确回源；请求路径不加载全量 active 策略。命中 active 封禁策略时本地返回 `403 client_ip_blacklisted`。封禁命中一律经 Lua 原子登记进 Redis hash `juhe-ai:{<ns>}:stats:ip-policy-hits`（field=`<ipHash>|<statDate>|<policyId>`，distinct field 上限 `5000`，超限的新 distinct 命中丢弃并计数，100ms 超时单次失败丢弃计数，命中请求路径零 PG 写，EXPIRE 48 小时活跃续期）；jobs `ip-policy-hits-consumer` 每 10s Lua 原子读删全量（≤5000 field）并按 500 行 chunk 批量 upsert `client_ip_policy_hits`（D-142），原进程内命中缓冲与定时 flush 退役；管理端封禁 / 解封会触发策略缓存清理。
- IP 管理白名单只放行后台管理 / 内部任务接口的 IP 和登录用户限流，不绕过认证、权限、网关 API Key 校验或网关封禁策略。
- 已移除：受保护外部来源 IP 聚合接口和 IP 消耗排行便利视图；`/__aipublic__` 不再提供 IP 维度消费聚合或排行。

## 设计目标

- 建立独立的 IP 统计事实层，支撑系统管理员在“系统运维 / IP管理”查看来源 IP 的请求次数、Token、成本、失败情况和活跃情况。
- 后台 job 按 `usage_records` 日分区游标增量处理新记录，不能在页面、接口或普通请求路径按 IP 全量 `GROUP BY usage_records`。
- 通过 IP 注册表和本进程懒加载分桶 Set 识别当前进程已见过的 IP，避免启动时全量预热造成 worker 长时间阻塞；最终正确性仍由 PostgreSQL 唯一约束兜底。
- 提供管理员可控的 IP 封禁、临时封禁、解封和后台内部接口白名单能力，作为 `juhe-ai` 自身运维能力。
- IP 统计只服务后台管理员运维排障，不再作为外部来源系统公开读取能力。

## 范围边界

### 本期包含

- IP 注册表：记录规范化 IP、聚合 key、hash、首次出现、最近出现和注册时间。
- IP 统计聚合：按 IP 聚合请求次数、成功 / 失败、Token、成本、活跃天数、首 token / 总耗时样本和、最大总耗时和最近使用时间。
- IP 账号详情：按 `ip_hash + account_id` 预聚合常用日期范围，管理员可以从某个 IP 查看涉及过的 AI 账户列表和每个账户在该 IP 下的使用情况。
- IP 运维页面：管理员在“系统运维 / IP管理”查看列表、筛选、排序和策略状态。
- IP 策略：支持封禁、临时封禁、解封和封禁命中记录。
- 后台 job：负责注册 IP、写入 IP 聚合、刷新范围窗口；管理端封禁 / 解封、加入 / 移出白名单会触发 server 清理策略缓存。后台 IP 聚合不能周期性全量推送 active IP 策略快照。

### 本期不包含

- 公益站用户与 IP 的映射：由 `juhe-ai-public-welfare` 自己维护。
- 公益榜快照、贡献榜、消耗榜和公开展示名称：由公益站自己快照汇总。
- 地区、国家、ASN、运营商、IP 段归属或代理标签封禁：容易误伤，不作为默认能力。
- 基于固定状态码 / 固定错误码的自动永久封禁：已有 IP 级错误熔断仍保持短 TTL 易失运行态。
- 浏览器、公网或外部来源系统读取 IP 统计：IP 统计只允许后台管理员读取。

## 核心结论

- IP 统计不再支撑公开来源接口；如后续重新评估对外聚合读取，需要重新立项并同步接口契约、鉴权和日志边界。
- `client_ip_registry` 长期保存 IP 身份。管理列表按所选统计窗口筛选，不在请求路径扫描 `usage_records`。
- IP 注册 Set 是懒加载性能优化，不是事实源；启动时不全量读取注册表，最终正确性依赖 PostgreSQL 唯一约束和 `ON CONFLICT DO NOTHING`。
- 首期只为 IP 写 `daily` 和范围窗口，避免把 IP 维度直接接入全套 `minute / hourly / weekly / monthly / totals` 造成写放大。
- 列表按 `ip_hash + start_date + end_date` 左连接统计窗口。全部状态和正常只返回 `request_count > 0` 的 IP，失败请求也计入。单选已封禁或白名单时保留对应有效策略，无窗口记录时用量为零，仍可解封或移出白名单。
- 当前 IP 管理只识别 IPv4；非 IPv4 来源不进入 IP 注册、统计和封禁策略。
- `usage_records.client_ip` 使用网关解析的来源地址。[kernel.ExtractClientIP](../../backend-go/projects/gateway/internal/kernel/ctx.go) 按可信跳数从 `X-Forwarded-For` 右侧取值。未启用代理信任、来源链不足或目标项无效时，使用连接对端地址。公网边界必须覆盖客户端传入的来源头，中间代理不得追加回环地址。
- IP 封禁是网关运行前置判断；standalone 请求路径只读 server 内存中的 active 策略快照和来源级运行态缓存，高性能 Redis cache driver 下按当前 `ip_hash` 读取单 IP shared cache，cache miss 只能走 `ip_hash` 索引回源，禁止加载全量 active 策略，也禁止把策略数组塞进 API Key runtime 响应。

## 数据流

```text
网关请求
  -> usage_records 只写入规范化 IPv4 client_ip，非 IPv4 来源写空
  -> 后台 IP 统计 job 按 usage shard cursor 增量读取新记录
  -> 再次规范化 IPv4，生成 aggregate_ip_key / ip_hash / bucket_no
  -> 查询本进程懒加载 bucket Set 判断是否已注册
  -> 未命中则 INSERT OR IGNORE 到 client_ip_registry
  -> 写入 client_ip_stats_daily
  -> 有 account_id 时同步写入 client_ip_account_stats_daily
  -> 按 dirty IP 增量刷新 client_ip_usage_range_windows 和 client_ip_account_usage_range_windows
  -> 管理列表按所选窗口筛选有请求的 IP，单选策略状态时保留对应有效策略
  -> IP 详情只读 IP+账号窗口表
```

Go gateway 的 `GET /ip-stats` 只读注册表、策略表和预聚合窗口，不写注册表、daily、range、dirty 或 stats state。

### 可信反向代理链路

- 使用 PROXY protocol v2 的 TLS 入口从受信边缘读取真实对端，并覆盖写入单值 `X-Real-IP` 与 `X-Forwarded-For`。
- 使用外层入口 Nginx 与本机性能槽位 Nginx 时，原样透传 `X-Real-IP`、`X-Forwarded-For` 和 `X-Forwarded-Proto`。性能槽位渲染必须使用 `$http_x_real_ip`、`$http_x_forwarded_for` 和 `$http_x_forwarded_proto`。
- 性能槽位禁止使用 `$remote_addr`、`$proxy_add_x_forwarded_for` 或 `$scheme` 重建这些头；其 socket 对端是外层本机代理，追加后会形成 `真实IP, 127.0.0.1`，使 信任一跳的网关 选择错误地址。
- 回归门禁必须覆盖管理、公开、内部和网关四类 location。代理层级或信任跳数变化时，必须同步审计入口覆盖规则、全部中间代理和 网关的可信跳数配置。

封禁流程：

```text
管理员封禁 / 解封
  -> 写 client_ip_policies 和操作日志
  -> 通知网关进程清理策略缓存
  -> 网关请求进入时按部署模式读取 server 内存快照或单 IP Redis shared cache
  -> 命中 active 封禁策略返回本地拒绝
  -> 异步记录封禁命中计数
```

## IP 规范化与聚合 key

IP 写入前必须先规范化：

- IPv4 去除端口后保存标准点分十进制；如果上游传入 IPv4 映射形式，先还原成 IPv4。
- 非 IPv4 来源在请求明细里写空，不注册、不统计、不封禁。
- 如果请求无法识别 IPv4，统计为 `unknown` 不进入封禁策略。
- 当前 `client_ip` 和 `aggregate_ip_key` 均为规范化 IPv4；`aggregate_ip_key` 保留为后续扩展字段。

当前 hash：

```text
ip_hash = sha256("client-ip:" + aggregate_ip_key)
bucket_no = parseInt(ip_hash[0..8], 16) % 4096
```

`ip_hash` 作为 IP 专用表主键，避免统计表索引和日志里到处出现明文 IP。

## 存储设计

### client_ip_registry

保存 IP 注册事实，位于统计结果库。该表可从仍保留的 `usage_records` 离线重建。

```text
client_ip_registry
- ip_hash TEXT PRIMARY KEY
- bucket_no INTEGER NOT NULL
- aggregate_ip_key TEXT NOT NULL
- client_ip TEXT NOT NULL
- ip_version INTEGER NOT NULL
- first_seen_at TEXT NOT NULL
- last_seen_at TEXT NOT NULL
- created_at TEXT NOT NULL
- updated_at TEXT NOT NULL
```

索引建议：

```text
idx_client_ip_registry_bucket ON client_ip_registry(bucket_no, ip_hash)
idx_client_ip_registry_last_seen ON client_ip_registry(last_seen_at DESC, ip_hash)
idx_client_ip_registry_ip ON client_ip_registry(aggregate_ip_key)
idx_client_ip_registry_client_ip ON client_ip_registry(client_ip)
```

### client_ip_stats_daily

保存 IP 每日统计。首期专用表比把 IP 接入全套通用统计桶更可控。

```text
client_ip_stats_daily
- ip_hash TEXT NOT NULL
- stat_date TEXT NOT NULL
- request_count INTEGER NOT NULL DEFAULT 0
- success_count INTEGER NOT NULL DEFAULT 0
- error_count INTEGER NOT NULL DEFAULT 0
- input_tokens INTEGER NOT NULL DEFAULT 0
- output_tokens INTEGER NOT NULL DEFAULT 0
- cache_read_tokens INTEGER NOT NULL DEFAULT 0
- cache_read_cost_usd REAL NOT NULL DEFAULT 0
- total_cost_usd REAL NOT NULL DEFAULT 0
- duration_ms_sum INTEGER NOT NULL DEFAULT 0
- duration_ms_count INTEGER NOT NULL DEFAULT 0
- duration_ms_max INTEGER NOT NULL DEFAULT 0
- first_token_ms_sum INTEGER NOT NULL DEFAULT 0
- first_token_ms_count INTEGER NOT NULL DEFAULT 0
- last_used_at TEXT
- last_error_at TEXT
- updated_at TEXT NOT NULL
- PRIMARY KEY (ip_hash, stat_date)
```

### client_ip_usage_range_windows

保存常用日期范围窗口，管理页面和后续外部接口按完整范围 key 直读。

```text
client_ip_usage_range_windows
- ip_hash TEXT NOT NULL
- start_date TEXT NOT NULL
- end_date TEXT NOT NULL
- request_count INTEGER NOT NULL DEFAULT 0
- success_count INTEGER NOT NULL DEFAULT 0
- error_count INTEGER NOT NULL DEFAULT 0
- input_tokens INTEGER NOT NULL DEFAULT 0
- output_tokens INTEGER NOT NULL DEFAULT 0
- cache_read_tokens INTEGER NOT NULL DEFAULT 0
- cache_read_cost_usd REAL NOT NULL DEFAULT 0
- total_cost_usd REAL NOT NULL DEFAULT 0
- duration_ms_sum INTEGER NOT NULL DEFAULT 0
- duration_ms_count INTEGER NOT NULL DEFAULT 0
- duration_ms_max INTEGER NOT NULL DEFAULT 0
- average_duration_ms REAL
- first_token_ms_sum INTEGER NOT NULL DEFAULT 0
- first_token_ms_count INTEGER NOT NULL DEFAULT 0
- average_first_token_ms REAL
- active_days INTEGER NOT NULL DEFAULT 0
- last_used_at TEXT
- last_error_at TEXT
- updated_at TEXT NOT NULL
- PRIMARY KEY (ip_hash, start_date, end_date)
```

`active_days` 不能在请求路径 `COUNT(DISTINCT stat_date)`；应由 worker 在刷新范围窗口时基于 `client_ip_stats_daily` 维护。平均首 token 和平均总耗时由 worker 写入 `average_first_token_ms` / `average_duration_ms`，请求路径只读当前页窗口行，不为了平均值扫描明细或大范围汇总窗口。

Go migration `000040_w6_management_client_ip_stats_list.sql` 只在 Go fresh schema 中补齐这张列表 range output、`client_ip_range_window_dirty_ips`、`client_ip_account_range_window_dirty_ips` 和所需索引；它没有创建 `client_ip_stats_daily`、`client_ip_account_stats_daily` 或 `client_ip_account_usage_range_windows`，不能据此宣称 Go 已接管 daily、账号详情或窗口刷新。

排序索引按页面热点建立。当前白名单只优化默认请求量排序、窗口过期清理和 IP 明细定位；成本、Token、错误率、活跃天数、最后使用等低频排序不再各自维护大索引，避免窗口表索引体积随指标数量线性放大。

```text
idx_client_ip_range_requests ON client_ip_usage_range_windows(start_date, end_date, request_count DESC, ip_hash)
idx_client_ip_range_end ON client_ip_usage_range_windows(end_date)
idx_client_ip_account_range_requests ON client_ip_account_usage_range_windows(ip_hash, start_date, end_date, request_count DESC, account_id)
```

### client_ip_account_stats_daily

保存 IP + AI 账户每日统计。该表只从新用量记录开始写入，不在运行时代码中补历史，也不为旧数据做双读兼容。

```text
client_ip_account_stats_daily
- ip_hash TEXT NOT NULL
- account_id TEXT NOT NULL
- stat_date TEXT NOT NULL
- request_count INTEGER NOT NULL DEFAULT 0
- success_count INTEGER NOT NULL DEFAULT 0
- error_count INTEGER NOT NULL DEFAULT 0
- input_tokens INTEGER NOT NULL DEFAULT 0
- output_tokens INTEGER NOT NULL DEFAULT 0
- cache_read_tokens INTEGER NOT NULL DEFAULT 0
- cache_read_cost_usd REAL NOT NULL DEFAULT 0
- total_cost_usd REAL NOT NULL DEFAULT 0
- duration_ms_sum INTEGER NOT NULL DEFAULT 0
- duration_ms_count INTEGER NOT NULL DEFAULT 0
- duration_ms_max INTEGER NOT NULL DEFAULT 0
- first_token_ms_sum INTEGER NOT NULL DEFAULT 0
- first_token_ms_count INTEGER NOT NULL DEFAULT 0
- last_used_at TEXT
- last_error_at TEXT
- updated_at TEXT NOT NULL
- PRIMARY KEY (ip_hash, account_id, stat_date)
```

### client_ip_account_usage_range_windows

保存 IP 详情页读取的账号范围窗口。详情接口只能按 `ip_hash + start_date + end_date` 直读该表并批量补齐当前页账号名称，不能回扫 `usage_records` 或把 `client_ip_account_stats_daily` 在请求路径临时 `GROUP BY`。

```text
client_ip_account_usage_range_windows
- ip_hash TEXT NOT NULL
- account_id TEXT NOT NULL
- start_date TEXT NOT NULL
- end_date TEXT NOT NULL
- request_count INTEGER NOT NULL DEFAULT 0
- success_count INTEGER NOT NULL DEFAULT 0
- error_count INTEGER NOT NULL DEFAULT 0
- input_tokens INTEGER NOT NULL DEFAULT 0
- output_tokens INTEGER NOT NULL DEFAULT 0
- cache_read_tokens INTEGER NOT NULL DEFAULT 0
- cache_read_cost_usd REAL NOT NULL DEFAULT 0
- total_cost_usd REAL NOT NULL DEFAULT 0
- duration_ms_sum INTEGER NOT NULL DEFAULT 0
- duration_ms_count INTEGER NOT NULL DEFAULT 0
- duration_ms_max INTEGER NOT NULL DEFAULT 0
- average_duration_ms REAL
- first_token_ms_sum INTEGER NOT NULL DEFAULT 0
- first_token_ms_count INTEGER NOT NULL DEFAULT 0
- average_first_token_ms REAL
- active_days INTEGER NOT NULL DEFAULT 0
- last_used_at TEXT
- last_error_at TEXT
- updated_at TEXT NOT NULL
- PRIMARY KEY (ip_hash, account_id, start_date, end_date)
```

排序索引按详情页热点建立，前缀固定为 `ip_hash, start_date, end_date`，再接请求数、成功数、失败数、失败率、Token、成本、活跃天数或最后使用时间。

### 不设置范围总聚合表

IP 管理当前只需要 IP 维度行，不需要范围整体总统计。后端不创建、不维护、也不读取范围总聚合表；页面顶部不展示任何范围整体统计卡片。`duration_ms_sum/count` 和 `first_token_ms_sum/count` 只作为后台刷新单个 IP 窗口行平均值的输入；接口读取当前页 IP 行上的 `average_duration_ms`、`average_first_token_ms` 和 `duration_ms_max`，不在请求路径对窗口表重新 `SUM/COUNT/MAX`。

### client_ip_policies

保存 IP 运维策略。

```text
client_ip_policies
- id TEXT PRIMARY KEY
- ip_hash TEXT NOT NULL
- policy_type TEXT NOT NULL      -- blacklist | allowlist
- status TEXT NOT NULL           -- active | disabled
- reason TEXT
- expires_at TEXT
- created_by_system_account_id TEXT NOT NULL
- created_at TEXT NOT NULL
- updated_at TEXT NOT NULL
- disabled_at TEXT
- disabled_by_system_account_id TEXT
- disabled_reason TEXT
```

规则：

- `policy_type = blacklist` 表示封禁策略，命中后网关返回 `403 client_ip_blacklisted` 并记录封禁命中次数。
- `policy_type = allowlist` 表示白名单策略，只放行后台管理 / 内部任务接口的 IP 和登录用户限流；不绕过认证、权限、网关 API Key 校验或封禁策略。
- 同一 IP 只能有一条 active 策略；加入白名单会停用旧封禁策略，重新封禁会停用旧白名单策略，保证“白名单”和“已封禁”互斥。
- `expires_at` 为空表示长期生效；非空表示临时封禁。白名单当前不暴露期限配置。
- 解封或移出白名单不删除记录，改为 `disabled` 并保留原因。

### client_ip_policy_hits

封禁命中不进入完整使用统计，但需要给管理员判断封禁效果。

```text
client_ip_policy_hits
- ip_hash TEXT NOT NULL
- stat_date TEXT NOT NULL
- policy_id TEXT NOT NULL
- hit_count INTEGER NOT NULL DEFAULT 0
- last_hit_at TEXT
- updated_at TEXT NOT NULL
- PRIMARY KEY (ip_hash, stat_date, policy_id)
```

命中计数异步落库，网关请求不能等待数据库写入、也不直接写 PG（D-142）：gateway 命中经 Lua 原子登记进 Redis hash `juhe-ai:{<ns>}:stats:ip-policy-hits`（distinct field 上限 5000，每次写入 EXPIRE 48 小时活跃续期，单次失败丢弃计数）；jobs `ip-policy-hits-consumer` 每 10s Lua 原子读删（HGETALL+DEL 同脚本，field ≤5000）并复用 `recordHitsPostgres` 按 500 行 chunk 批量 upsert，读删之间到达的命中重新累计到下一轮（不丢不重）。允许丢失口径见 [网关统计链路 Redis 流化设计](网关统计链路Redis流化设计.md) §6。

## 内存分桶 Set

后台 worker 维护：

```text
Map<bucket_no, Set<ip_hash>>
```

启动策略：

- worker 启动后不全量预热 Set，避免高基数 IP 注册表把 worker 事件循环长时间占住。
- Set 只记录本进程运行期间已经见过的 IP hash；未命中 Set 时执行 `INSERT OR IGNORE`，保证正确性。
- Set 只保存 hash，不保存明文 IP。
- Set 容量过高时可以启用 LRU 或只保留近期活跃 bucket，但唯一约束仍必须兜底。

注册策略：

```text
if bucketSet.has(ip_hash):
  只更新统计
else:
  INSERT OR IGNORE client_ip_registry
  bucketSet.add(ip_hash)
  更新统计
```

## 后台 job

### IP 注册与统计增量 job

该 job 可以挂在现有 usage stats 聚合流程之后，也可以独立维护 per-shard cursor。首期建议独立 cursor，便于失败重跑和性能隔离。

生产写入与窗口刷新由 Go jobs 的 `statsverify` 负责。

任务职责：

- 按 usage shard 的 `(created_at, id)` 游标读取新增记录。
- 跳过无法识别 IP 的记录。
- 跳过 `traffic_source = cooldown_retest` 等不进入业务用量统计的记录。
- 注册 IP 到 `client_ip_registry`。
- 写入 `client_ip_stats_daily`。
- 有 `account_id` 的记录同步写入 `client_ip_account_stats_daily`，用于 IP 详情账号列表。
- 推进 `stats_job_state` 或 IP 专用 job state。

禁止：

- 启动时全量扫描 `usage_records` 自动补历史。
- 页面请求时临时 `SUM/GROUP BY usage_records`。
- 前端拿明细自行 reduce。

### IP 范围窗口刷新 job

职责：

- 基于 `client_ip_stats_daily` 刷新最近 31 天内常用自然日范围。
- 按统计时区生成今天、近 7 天和近 31 天三个闭区间。任一窗口缺少初始化标记时（包括跨日、无新请求、旧版已标 ready），jobs 在同一事务从现存 IP 和 IP+账号 daily 重建三个窗口。超出区间的记录自然退出，已清理的 daily 不回补。初始化后常规刷新只重算变动 IP。
- 聚合事务将待刷新 IP 同时写入 `client_ip_range_window_dirty_ips` 和 `client_ip_account_range_window_dirty_ips`。刷新任务只根据这两张持久表判断是否还有待处理项。
- 重建与增量刷新均按认领的 generation 清理记录。任一表仍有待处理项（含锁定跳过）时保持 stale，两表清空且刷新成功后列表和详情一起标记 ready。事务回滚后，即使过期清理已移除对应记录，同一进程也能从现存 daily 重建未就绪窗口。
- 全量重建仅用于初始化、无待处理项的 stale 恢复或显式维护，不挂在系统 API 请求路径。
- 写入 `client_ip_usage_range_windows`。
- 同步写入 `client_ip_account_usage_range_windows`；刷新使用同一组 dirty IP，详情窗口和列表窗口必须一起进入 ready。
- 不维护范围整体汇总；平均值和最大耗时只落在每个 IP 的窗口行上。
- `stats_job_state` 的 `client_ip_range_window` 作用域按起止日期记录状态。`cursor_id=full-v1` 表示已从 daily 完整建窗，`last_success_at` 表示就绪。新增 daily 只清空就绪时间，保留初始化标记。

首期可支持：

- 今天
- 最近 7 天
- 最近 31 天
- 列表使用已经预生成的固定窗口；窗口若未预生成，接口返回 `rangeReady=false`，前端提示稍后刷新。

### IP 策略运行态缓存

职责：

- standalone 模式以 `ip_hash` 为键保存 server 进程内 active 策略快照和来源级短 TTL 决策；高性能 Redis cache driver 下以 `ip_hash` 为键保存单 IP shared cache，缓存上限固定，cache miss 只能按 `ip_hash` 索引回源，不随 API Key runtime IPC 放大。
- 封禁命中写入采用 Redis hash 原子登记（D-142）：key 为 `juhe-ai:{<ns>}:stats:ip-policy-hits`，最多保留 `5000` 个 distinct `<ip_hash>|<stat_date>|<policy_id>` field；满载时丢弃新的 distinct 命中并计数而不是继续扩大内存；每次写入 EXPIRE 48 小时续期；jobs `ip-policy-hits-consumer` 每 10 秒原子读删全量（≤5000 field）并按 500 行 chunk upsert PG；gateway 命中请求路径零 PG 写。
- 网关认证前和认证后都不能加载全量 active 策略；standalone 未加载快照时不在请求上等待 DB，高性能 Redis cache driver 下只允许当前 `ip_hash` 精确回源。
- 管理员创建、解封或更新策略后主动清理 server 进程策略缓存；过期策略由 TTL、运行态 active 判断和后台清理共同收敛。
- 过期策略可由定时 job 标记为 disabled，也可以运行态读取时自然忽略，再由清理 job 归档。

## 管理端页面

菜单位置：

```text
系统管理
  -> 系统运维
    -> IP管理
```

页面只允许管理员访问。

### 列表字段

| 字段 | 说明 |
| --- | --- |
| IP | 规范化 IPv4 |
| 状态 | 正常 / 白名单 / 已封禁 |
| 请求次数 | 范围内请求数 |
| 成功次数 | 范围内成功请求数 |
| 失败次数 | 范围内失败请求数 |
| 失败率 | `error_count / request_count` |
| 输入 Token | 范围内输入 token |
| 输出 Token | 范围内输出 token |
| 缓存读取 Token | 范围内缓存读取 token |
| Token | `input_tokens + output_tokens` |
| 估算成本 | 范围内 `total_cost_usd` |
| 活跃天数 | 范围内有请求的自然日数量 |
| 速度 | 平均首 token、平均总耗时和最大总耗时，来自 IP 预聚合字段 |
| 首次出现 | 注册表 `first_seen_at` |
| 最近使用 | 注册表全局 `last_seen_at`；范围窗口内最近使用仍保留在 `rangeUsage.lastUsedAt` |
| 最近错误 | `last_error_at` |
| 操作 | 查看账号详情、封禁、临时封禁、解封 |

### 筛选与排序

筛选：

- 统计范围：今天、最近 7 天、最近 31 天；页面默认最近 7 天。请求数、Token、成本、失败率、活跃天数和速度指标都跟随统计范围读取对应的 `client_ip_usage_range_windows` 预聚合窗口。
- IP 关键词，精确或右侧前缀匹配。
- 状态：全部、正常、白名单、已封禁。
- 高消耗：成本或 token 大于阈值。
- 高失败率：失败率大于阈值且请求数达到最小样本。
- 最近活跃：最近 N 小时 / N 天有请求。

排序：

- 成本降序
- Token 降序
- 请求次数降序
- 失败率降序
- 最近使用时间降序；管理页按注册表全局 `last_seen_at` 排序。

先按所选范围和状态确定成员，再排序、限制候选数和分页。关键词搜索沿用当前状态的成员规则。切换范围或刷新后，窗口内新增请求的 IP 出现，已无请求的 IP 退出统计列表。默认按请求次数降序，再按 IP hash 稳定排序。

## 管理 API

管理接口只允许管理员 Cookie 调用。

```http
GET /__aisys__/api/ip-stats
GET /__aisys__/api/ip-stats/:ipHash/detail
POST /__aisys__/api/ip-stats/:ipHash/blacklist
POST /__aisys__/api/ip-stats/:ipHash/unblock
POST /__aisys__/api/ip-stats/:ipHash/allowlist
POST /__aisys__/api/ip-stats/:ipHash/unallowlist
```

Go 列表使用只读鉴权，策略操作独立于统计范围。四条 Go 写路由使用 `256 KiB` strict JSON、写 session touch、两层 write limiter、进程内 mutation guard、PostgreSQL 注册表行锁和提交后 `gateway:client-ip-policy-by-ip` shared cache version 失效。blacklist 支持永久、分钟或按固定 24 小时天数封禁，unallowlist / unblock 在无活动策略时返回 `disabledCount=0` 成功。策略 created / updated / disabled / expires 时间统一写成 Node `Date.toISOString()` 等价的 UTC 三位毫秒文本。详细门禁见 W6 管理端客户端 IP 统计与策略迁移记录。

列表查询参数：

```text
startDate=YYYY-MM-DD
endDate=YYYY-MM-DD
page=1
pageSize=20
keyword=1.2.3
status=all | normal | blacklisted | allowlisted
lastUsedStartDate=YYYY-MM-DD
lastUsedEndDate=YYYY-MM-DD
sortField=requestCount | successCount | errorCount | errorRate | totalTokens | totalCost | activeDays | lastUsedAt
sortOrder=desc | asc
```

列表 query 契约：

- 已识别参数只能出现一次；重复参数、非法分页、非法 `status/sortField/sortOrder` 返回 `400`，未知参数继续忽略。
- `page` 默认 `1`；`pageSize` 默认 `20`、范围 `1..100`；两者保持 Node `Number` 兼容的有限正整数语义。服务端把分页限制在最多 1000 行的窗口内，并使用 `pageSize + 1` 判断 `hasMore`；`status/sortField/sortOrder` 按原值精确匹配，不 trim。
- `startDate/endDate` 按 `usageStatsTimezone` 的自然日归一化；缺失或非法值回退当前日，范围限制在最近 31 天内，未来日期夹到当前日，开始晚于结束时收敛为结束日。
- `lastUsedStartDate/lastUsedEndDate` 任一存在时，按同一日期规则转换为配置时区的 `[start day, end day + 1)`，筛选注册表全局 `last_seen_at`；两者都缺失时不应用最近使用筛选。
- `keyword` 只对 `aggregate_ip_key` / 明文 `client_ip` 做大小写敏感右侧前缀匹配，不搜索 hash。
- 默认排序是 `requestCount desc`；只传 `sortOrder=asc` 不改变默认。显式字段缺少 `sortOrder` 时也默认 `desc`。
- 默认和显式 `requestCount desc` 使用固定 `ORDER BY request_count DESC, ip_hash ASC`，避免 pgx `cache_statement` / PostgreSQL generic plan 对参数化排序生成不稳定计划；其他排序继续使用字段白名单的静态 `CASE` 查询和稳定 hash 兜底。

列表响应：

```ts
interface ClientIpStatsListResponse {
  range: {
    startDate: string
    endDate: string
    days: number
    maxDays: number
  }
  items: ClientIpStatsListItem[]
  page: number
  pageSize: number
  pageUpperBound: number
  hasMore: boolean
  rangeReady: boolean
}

interface ClientIpStatsListItem {
  ipHash: string
  aggregateIpKey: string
  lastSeenAt?: string
  status: 'normal' | 'blacklisted' | 'allowlisted'
  rangeUsage: ClientIpUsageSummary
}

interface ClientIpUsageSummary {
  requestCount: number
  successCount: number
  errorCount: number
  errorRate: number
  inputTokens: number
  outputTokens: number
  cacheReadTokens: number
  totalTokens: number
  totalCost: number
  activeDays: number
  averageFirstTokenMs?: number
  averageDurationMs?: number
  maxDurationMs?: number
  lastUsedAt?: string | null
  lastErrorAt?: string | null
}
```

详情查询参数：

```text
startDate=YYYY-MM-DD
endDate=YYYY-MM-DD
page=1
pageSize=20
sortField=requestCount | totalTokens | totalCost | errorRate | lastUsedAt
sortOrder=desc | asc
```

详情响应：

```ts
interface ClientIpStatsDetailResponse {
  ipHash: string
  aggregateIpKey: string
  lastSeenAt?: string
  range: {
    startDate: string
    endDate: string
    maxDays: number
  }
  items: Array<{
    accountId: string
    accountName?: string
    systemAccountId?: string
    systemAccountName?: string
    rangeUsage: ClientIpUsageSummary
  }>
  page: number
  pageSize: number
  pageUpperBound: number
  hasMore: boolean
  rangeReady: boolean
}
```

封禁请求：

```ts
interface ClientIpBlacklistRequest {
  reason: string
  durationMinutes?: number
  durationDays?: number
}
```

`pageUpperBound` 是当前 offset、已返回行数和 `hasMore` probe 形成的渐进分页上界，不是精确总数。窗口未就绪时返回 `rangeReady=false`，全部状态和正常返回空列表，单选已封禁或白名单仍显示对应策略，用量置零。页面提示稍后刷新，接口不触发同步刷新。

加入 / 移出白名单请求只允许可选原因：

```ts
interface ClientIpAllowlistRequest {
  reason?: string
}
```

`reason` trim 后最多 500 个 JavaScript UTF-16 code unit；白名单不接受期限字段。移出白名单没有 active policy 时返回 `{ disabledCount: 0 }`，仍视为成功并记录操作日志。

封禁时长规则：

- `durationMinutes` 和 `durationDays` 用于表达“封禁多少分钟 / 多少天”，由后端按服务器时间换算为 `expiresAt`。
- 不传时表示永久封禁。
- `durationMinutes` 和 `durationDays` 只能传一种。
- 到期策略不再被列表和网关视为 active 封禁；网关缓存不会跨过最近的策略过期时间。
- 网关返回 `403 client_ip_blacklisted` 时，错误消息和 `error.client_ip` 包含当前来源 IPv4，便于调用方反馈给管理员。

## 外部来源接口边界

IP 维度公开接口已移除。以下路径不再作为现行契约提供：

```http
GET /__aipublic__/ip/usage
GET /__aipublic__/consumption/ranking
GET /__aipublic__/access/info
```

来源系统公开接口当前只保留 API Key、路由策略、分组和 AI 账户维护能力，见 [公开资源维护接口设计](公开资源维护接口设计.md)。IP 统计窗口表仍由后台 worker 维护，但只供系统运维 / IP管理页面和管理员接口读取。

## 性能影响与约束

### 写入影响

- 每条有 IP 的业务使用记录会额外写入 IP 注册表和 IP daily；范围窗口由后台 job 按 dirty IP 增量刷新。
- 每条同时具备 IP 和 `account_id` 的业务使用记录会额外写入 IP+账号 daily；详情范围窗口由同一个 dirty IP 刷新流程增量生成。
- 使用 `daily + range window` 控制写放大，首期不写全套六层通用统计桶，也不维护 IP 累计总表。
- 批处理必须复用 prepared statement，避免每行反复 prepare。
- IP 注册表写入使用 Set 命中减少重复 `INSERT OR IGNORE`。

### 查询影响

- 统计列表在 SQL 排序和截断前过滤缺失窗口和零请求行。策略筛选保留左连接无匹配的行。全局最近使用排序仍读取 `client_ip_registry.last_seen_at`。
- IP 详情按 `client_ip_account_usage_range_windows(ip_hash, start_date, end_date, 排序字段, account_id)` 读取当前页账号用量，再按当前页账号 ID 批量查业务库名称；详情请求不能读取 `usage_records`、不能实时聚合 daily，也不能为了精确总数执行大范围 `COUNT(*)`。
- IP 管理不展示范围总统计卡片，也不在后端维护范围总聚合。
- IP 速度指标只读窗口表中已经落表的 `average_first_token_ms`、`average_duration_ms` 和 `duration_ms_max`；`sum/count` 只作为后台刷新单个 IP 窗口行派生字段的输入，不回扫 `usage_records`。
- 列表请求不触发窗口重建。窗口未就绪时返回 `rangeReady=false`，只在单选已封禁或白名单时展示对应策略。
- `pageUpperBound` 只作为分页器上界，不能作为数量或范围总统计展示，不能为了精确总数额外执行大范围 `COUNT(*)` 或维护范围总聚合。
- 服务端限制 IP 列表最大页码，避免恶意或误操作的超大 `OFFSET` 在高基数窗口上长时间跳行。
- IP keyword 只按明文 IP / 聚合 IP 做精确或右侧前缀匹配，不支持 hash 搜索，也不支持任意前导通配符全表扫描。
- 高失败率筛选需要有最小请求样本，例如 `request_count >= 10`，避免小样本误导。

### 启动影响

- 不做启动全量 Set 预热，避免 IP 注册量过大时拖慢 worker 启动和后台心跳。
- 统计 job 正常运行，冷 IP 通过 `INSERT OR IGNORE` 和主键唯一约束兜底。
- 如后续确实需要预热，只允许独立低优先级分页任务并在批次之间让出事件循环。

## 数据保留与清理

- `client_ip_stats_daily` 与 `client_ip_policy_hits` 由 jobs `data-retention-cleanup` 按业务时区 `stat_date` 滚动保留 35 天（31 天页面读面 + 4 天余量），最旧优先分批删除。两表都是纯统计 / 审计派生数据，超窗行没有读取路径。
- `client_ip_registry` **不按时间清理**：它保存策略管理所需的 IP 身份，且网关封禁执行独立读取 `client_ip_policies`。按时间删除 registry 行会让仍生效的策略从管理页消失但网关继续拦截，运维无法定位和解封。
- 如未来确需控制 registry 体积，只允许清理「`last_seen_at` 超过 180 天且不存在任何 `client_ip_policies` 行（含 disabled）」的孤儿，并保留可审计的清理计数；不得用单一时长无条件清空注册表。
- 清理按 `data-retention-cleanup` 的节拍执行。

## 安全与隐私

- IP 属于敏感运维数据，后台页面只允许管理员访问。
- 普通日志不输出完整 IP，可以输出 hash 前缀、策略状态和 traceId。
- 操作日志记录封禁和解封变更，但不记录不必要的请求明细。
- IP 统计不通过外部来源接口返回；封禁原因、管理员 ID、内部策略历史或操作日志只在管理员授权页面内按权限展示。
- 不做区域性封禁和外部标签自动定罪，避免误伤共享出口和移动网络用户。

## 与既有 IP 机制的关系

| 机制 | 存储形态 | 作用 | 本设计关系 |
| --- | --- | --- | --- |
| IP 级账号回避 | 进程内短 TTL | 同一 IP 短期避开刚失败账号 | 保持易失，不变成统计或封禁事实 |
| IP 级错误熔断 | 进程内短 TTL | 认证前 / 本地高置信错误短期止损 | 保持易失，不写永久黑名单 |
| IP 统计 | PostgreSQL 预聚合 | 管理员查看和外部 IP 聚合事实 | 本文新增 |
| IP 封禁 | PostgreSQL 策略 + 网关缓存 | 管理员明确操作后的拦截 | 本文新增 |

## 实施阶段

### 阶段 1：设计和计划

- 新增本文档。
- 新增 `PLAN-0031` 专项计划。
- 等待用户提交和部署当前项目后再开始实现。

### 阶段 2：后端事实层

- 新增 IP 注册表、IP daily、IP range window、IP policy 表。
- 新增 IP 规范化、hash 和 bucket 工具。
- 新增后台 IP 注册与统计 job。
- 新增 IP 范围窗口刷新 job。

### 阶段 3：管理接口与页面

- 新增管理员 IP 统计列表、封禁、解封接口。
- 在系统运维菜单新增 IP管理页面。
- 支持筛选、排序、分页和策略操作。

### 阶段 4：网关封禁运行态

- 网关加载 active IP 策略缓存。
- 请求进入时读内存缓存判断封禁。
- 异步记录封禁命中。
- 管理操作后触发策略缓存刷新。

### 阶段 5：外部来源接口

- 新增受保护来源系统鉴权。
- 新增 IP 聚合只读接口，服务 `juhe-ai-public-welfare` 后端。
- 保持公益站业务快照和用户映射在公益站项目内完成。

## 验证清单

- 后台 IP 统计 job 只按 shard cursor 增量读取，不出现请求路径 `GROUP BY usage_records`。
- 新 IP 首次出现会写入注册表，重复 IP 不会重复注册。
- Set 为空或冷 IP 未命中时，数据库唯一约束仍能保证注册正确。
- 非 IPv4 来源不会进入 IP 注册、统计或封禁策略。
- IP 列表可以按成本、Token、请求数、失败率和最近使用排序。
- 全部状态和正常仅显示所选窗口请求数为正的 IP，零请求不占分页名额。单选已封禁或白名单时，无请求的有效策略仍可管理。
- 刷新或恢复缓存页码后，若非首页为空且无下一页，保留筛选、排序和每页条数，重取一次首页。统计窗口未就绪时，全部状态和正常保留原页码。单选已封禁或白名单仍按有效策略判断是否回首页。
- 列表只读注册表、策略和预聚合窗口，不写 daily、range、dirty 或 stats state。
- 封禁后网关请求被本地拒绝，解封后恢复。
- IP 管理策略只表达封禁、解封、加入白名单和移出白名单，不承载 API Key、账户或分组路由配置。
- 普通用户无法访问 IP 统计接口和页面。
- 外部来源接口不返回封禁策略和内部业务关系。
- IP 管理列表不返回范围总统计或统计滞后卡片，只验证 IP 行维度数据和分页状态。
- IP 管理详情只读 IP+账号窗口表，窗口未 ready 时返回空列表和 `rangeReady=false`。
