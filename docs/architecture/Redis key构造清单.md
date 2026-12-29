# Redis key 构造清单

本清单是 P0-01 [运行事实与所有权矩阵](运行事实与所有权矩阵.md) 的逐文件补充。它登记当前非测试 Go 源码中直接调用 `rediscfg.NamespacedKey` / `rediscfg.TaggedNamespacedKey` 的 26 个文件，并把 key family、owner、TTL / 容量证据和仍需展开的动态部分写清楚。

清单只覆盖直接 namespace constructor。包内 helper、Lua `KEYS[n]`、运行时拼接 suffix 和 caller 传入的 TTL 必须沿证据文件继续展开，不能把本清单当作完整 Redis key 运行快照。

| 构造文件 | key family / 前缀 | owner | TTL / 容量口径 | 动态或开放边界 |
| --- | --- | --- | --- | --- |
| `backend-go/projects/gateway/cmd/juhe-ai-gateway/chain_compose.go` | `caller-tiers:` | gateway | caller-tier 状态滑动 TTL 48h | API Key suffix 由调用方传入 |
| `backend-go/projects/gateway/cmd/juhe-ai-gateway/chain_realtime_redis.go` | `realtime-connections:` | gateway | 连接租约 10m，key 额外 5m padding，操作超时 3s | API Key suffix、ZSET member 由请求生成 |
| `backend-go/projects/gateway/cmd/juhe-ai-gateway/chain_turn_retry_redis.go` | `state:gateway-codex-turn-retry:` | gateway | caller 传入 TTL，脚本修复缺失 TTL 并保持已有窗口 | 需要按调用点补 caller TTL 统计 |
| `backend-go/projects/gateway/internal/authsys/shared_runtime_state.go` | `state:<name>:` | gateway auth | caller 传入 TTL，Redis state 操作超时 3s | `name` / key 由验证码和登录保护调用点提供 |
| `backend-go/projects/gateway/internal/business/circuit_runtime/revision.go` | `account-circuit:<name>` | gateway circuit control | 由 circuit state store 常量和 closed retention 约束 | `name` 清洗后进入 prefix |
| `backend-go/projects/gateway/internal/business/key_model_runtime/redis.go` | `gateway-account-circuit-key-model` | gateway key-model | state capacity 50000，CLOSED / receipt 5m，probe lease 45s，admission 90s | Lua 派生 state / lease / due / receipt 子键 |
| `backend-go/projects/gateway/internal/gatewayaccounteffects/keymodelredis.go` | `gateway-account-circuit-key-model` | gateway account effects | 与 key-model recovery 共用 key model 设计常量 | `KeyModelRedisGroup` 和 runtime suffix |
| `backend-go/projects/gateway/internal/gatewaycircuit/store_redis.go` | `account-circuit:<name>` | gateway circuit | CLOSED 默认 5m，capacity 由构造参数控制 | states / due / closed / escalation 子键由 store 生成 |
| `backend-go/projects/gateway/internal/gatewayclientip/statestore.go` | `state:<name>:` | gateway client-ip | caller 传入 TTL，state store 操作超时 3s | avoidance、policy hits 等调用点分别登记 |
| `backend-go/projects/gateway/internal/gatewayhotquality/namespace.go` | 统一 `juhe-ai:` namespace helper | gateway hot-quality | 由 hot-quality / exploration store 传入 40m / 60m | helper 本身不定义业务 TTL |
| `backend-go/projects/gateway/internal/gatewayobs/redisnamespace.go` | 统一 observability namespace helper | gateway observability | 由 observability store 传入记录 TTL | `:v1` key suffix 由记录类型生成 |
| `backend-go/projects/gateway/internal/gatewayproxyhealth/runtimestate.go` | `state:<name>:` | gateway proxy health | caller 传入 PX TTL，Redis state 操作超时 3s | Lua CAS / lock 子键需要按调用点展开 |
| `backend-go/projects/gateway/internal/gatewayproxyhealth/userrequestlimitcoordinator.go` | `gateway:user-request-limit:<window>:<bucket>:<system-account>` | gateway proxy health | minute/day/week/month 为 2m/2d/9d/35d，本地上限 500000 | account ID 与 timezone bucket 动态生成 |
| `backend-go/projects/gateway/internal/gatewayquota/rediscache.go` | `state:<name>:`、`cache:<name>:`、`cache-index:<name>:`、`cache-version:<name>` | gateway quota | API-key quota decision cache 5s，进程 cache max 10000 | safe store name、版本和 base64 cache key 动态生成 |
| `backend-go/projects/gateway/internal/gatewayrouting/routeselector.go` | `route-state:api-key-group:<mode>:<encoded>` | gateway routing | Redis counter TTL 30d，操作超时 3s；本地 route state max 10000 | mode / encoded binding key 动态生成 |
| `backend-go/projects/gateway/internal/gatewaysession/redisdriver.go` | 统一 session namespace helper | gateway session | binding / preference 1h、slot 30m、index 1h+60s | helper 本身不定义业务 TTL |
| `backend-go/projects/gateway/internal/inval/redis.go` | `inval:topic-version:<topic>` | gateway + jobs version bump | 无 TTL，保持单调版本基线 | topic 名称必须来自已注册 invalidation topic |
| `backend-go/projects/gateway/internal/ratelimit/ratelimit.go` | `rate-limit:fixed:<store-hash>:<key-hash>` | gateway rate-limit | minute 60s、burst 10s、内存 max 20000 | store / logical key 经过 hash，Lua PEXPIRE 到窗口边界 |
| `backend-go/projects/gateway/internal/realtimetoken/realtimetoken.go` | `realtime_token:<token>` | gateway realtime auth | token TTL 120s | token 值随机生成，不能写入日志 |
| `backend-go/projects/gateway/internal/securitypolicies/protection.go` | `state:security-policy-protection:v1:<policy-id>` | gateway security policy | caller counter TTL，旁路操作超时 3s | policy ID 清洗，策略删除后残键无业务权威 |
| `backend-go/shared/platform/accountcapacity/capacity.go` | `juhe-ai:<name>:account-concurrency`、`account-concurrency-projection-*` | gateway + jobs account capacity | slots/lane 按请求 TTL + 5m，projection marker 由调用方 namespace 决定 | account ID、lane、token 由 Lua KEYS / ARGV 组合 |
| `backend-go/shared/platform/crossprocessstate/crossprocessstate.go` | `version:state:<id>`、`lock:<entity>:<id>` | gateway + jobs shared state | version 30d，lock 默认 60s，读超时 50ms | entity/id 必须由调用方登记，generic helper 不授予事实权威 |
| `backend-go/shared/platform/usagewriter/stream.go` | `queue:usage-events`、`usage-events-writers`、`usage-events:first-seen`、`stats:ip-policy-hits` | gateway producer + jobs consumer | Stream MAXLEN 50000 / hard cap 500000，first-seen 2h，IP hit hash 48h | payload、consumer group 和 hash field 由 usage contract 生成 |
| `backend-go/projects/jobs/internal/circuitstore/store.go` | `account-circuit:<name>` | jobs circuit recovery | 与 gateway circuit 共用命名空间约束 | jobs 只写登记的 recovery / projection 分支 |
| `backend-go/projects/jobs/internal/keymodelrecovery/redis_store.go` | `gateway-account-circuit-key-model` | jobs key-model recovery | probe lease 45s、renew 10s、admission 90s | recovery namespace 与 runtime suffix 动态生成 |
| `backend-go/projects/jobs/internal/speedfirstrepo/speedfirst.go` | `state:<speed-first-group>:` | jobs speed-first projection | caller 传入状态 TTL | group / account suffix 由投影上下文生成 |

## 机器核对

`scripts/regression/runtime-fact-ownership-regression.mjs` 会扫描 gateway、jobs、maintenance 和 shared 非测试 Go 源码中的直接 namespace constructor，并要求每个相对路径出现在本清单中。当前核对结果为 26 个文件。该检查不解析 Lua 内部 `KEYS` 数组和所有 caller 传入的 TTL，二者仍由 P0-01 开放项跟踪。
