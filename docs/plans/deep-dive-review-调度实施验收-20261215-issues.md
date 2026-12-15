# 调度实施验收问题记录（2026-12-15）

路径以当前本地工作区为准，cmd 指 backend-go/projects/gateway/cmd/juhe-ai-gateway，包名指 gateway/internal 下对应目录。

## 修复前的验收结论

> 以下反例和结论对应修复前工作区，留作复验依据。现状见[三阶段修复记录](deep-dive-review-调度实施验收-20261215.md#repair)。

**暂缓合入。** R2 发现两个可分别重现的升级兼容性问题。新写入的对照组符合预期。两个缺陷都依赖旧键仍存活，未查询生产数据，不能据此认定线上已发生误调度。原交接 I1–I3、F1 的新数据路径有改进，本次新增发现聚焦 Redis 跨版本状态。两个关键反例均由未参与构造的独立复核者沿源码反查。

依据为 [IP 级账号回避规则](../functions/IP级账号回避与自动切号设计.md#失败记录规则)、[错误链路](../functions/网关错误处理完整链路.md)第 343–356 行和[交接计划](deep-dive-review-调度新旧基线-20261215.md)第 36、57 行。旧版指 `ed7c38bd7` 的 Git 对象，新版指本次验收开始时的本地改动。单机部署沿用 Redis AOF 和数据卷，见 [compose.yml](../../docker/single-server/compose.yml) 第 69–70、90–91 行。在公开部署文档与本次改动中未找到相应的旧键隔离或过期等待步骤。

<a id="ip-upgrade"></a>
## 1. 高优先级 · 旧 HTTP 记录会触发 IP 后置（T375，confirmed，A，建议即修）

- **触发**　同一系统账户、API Key、来源 IP 及账号 A 在升级前已有完整 HTTP 失败的有效记录，新版开始读取该键。旧版 `cmd/compose.go:996` 与 `gatewaypreauth/preflight.go:785,1188` 已有写入侧 tracker，`gatewaydispatch/attemptoutcomes.go:425` 会登记 `upstream_response`，旧版 `cmd/chain_v1_loop.go:732,2514,3023` 包含确认路径。新版已收紧正常写入条件。
- **根因**　`cmd/chain_runtime.go:507–516` 沿用状态域，`gatewayclientip/avoidance.go:638–667` 沿用键。新版 `cmd/chain_compose.go:624–630` 接通读取，`gatewaydispatch/preparation.go:628,677` 调用排序。`OrderAccountsByClientIPAccountAvoidanceAsync` 在 `avoidance.go:223–230` 只比较累计数和阈值 2。`confirmTrackerPendingFailuresAsync` 在第 484–490、521–525 行累加旧计数并更新时间，最后一次失败类型会覆盖前一次。
- **复现**　Go overlay 在包内创建 miniredis，使用实际 Redis 适配器，A、B 同层且原序 A 在前。每次用独立 tracker 经 `RememberPendingFailure` 和 `ConfirmAfterFinalFailureAsync` 写入，按旧版形态构造 502 样本，再调用排序。旧数据由测试构造，未启动旧版进程。生产真实命中数未知。

| 先后两次已确认样本 | 应有首选 | 实测 |
| --- | --- | --- |
| 两次旧版完整 502 | A | count=2，applied=true，B |
| 一次旧版完整 502，再一次新版真实传输失败 | A | count=2，applied=true，B |
| 两次有效传输失败 | B | count=2，applied=true，B |

- **建议与复验**　为新资格规则使用独立的 IP 回避状态版本，或提供可验证的无旧样本过渡。旧键自然过期，禁止清空共享 Redis。只检查最后一次错误类型无法分辨混合样本。补齐表中三条回归，验证新键内首次失败不后置、第二次才后置，换 IP/Key 和全员命中仍隔离或旁路。旧状态默认 5 分钟、上限 10 分钟，见 `avoidance.go:18–20,703–716`。混入后续新失败会续期，不能保证升级后固定 10 分钟就自行恢复。

<a id="bucket-upgrade"></a>
## 2. 高优先级 · 旧显式避让期限可能被普通成功提前解除（T376，confirmed，A，建议即修）

- **触发**　旧版用户策略 `avoid_upstream_bucket_ttl` 仍在生效。旧版 `cmd/chain_dispatch.go:700–707` 以默认 scope 调用 `SuppressGatewayUpstreamBucketForSecondsAsync`，`gatewayproxyhealth/proxyhealthrecord.go:368–395` 写入 `avoidUntilMs`。旧结构 `proxyhealth.go:75–87` 无 `explicitUntilMs`。同 owner 的 baseUrl 和 provider 两类桶都受影响，配置时长不应假设为数秒。
- **根因**　`cmd/chain_runtime.go:661–668` 与 `redisBucketStateKey` 保持原域和键。新版 `gatewayproxyhealth/proxyhealth.go:539–564,734–749` 允许全命中时旁路继续请求。完整 2xx 交付经 `cmd/chain_v1_loop.go:2563–2579,3276–3286`、`cmd/chain_wiring_w2c.go:672–675` 调用成功清理。新 `proxyhealthrecord.go:526–534,606–607` 只凭新增字段保护显式期限。旧记录解码为 nil，观察点和 CAS 只能防止误删更晚的变化，无法识别此前的显式策略。
- **复现**　用 miniredis 与实际 Redis store 写 300 秒显式避让。旧格式组仅移除两个 JSON 中新增的 `explicitUntilMs`，保留原 `avoidUntilMs`，键本身 TTL 覆盖整个测试。时钟推进 1 秒后调用 `RecordGatewayUpstreamBucketSuccessAsync`，scope 取 upstream。新组返回 `cleared=false`，保留 2/2。旧组返回 `cleared=true`，剩余 299 秒时保留 0/2。30 秒短样本亦复现。服务层为实测，旁路至清理链为源码复核。
- **建议与复验**　先识别旧字段缺失与新版自动观测两种状态，保留旧显式截止时间。可在升级过渡中显式标识新自动记录，并对仍生效的旧记录保守保护至原期限。直接切到空桶命名空间同样会丢弃显式策略。覆盖旧、新显式写入、叠加普通失败、全命中旁路成功、期限到期、自动桶正常清理及并发新失败保护。

<a id="ip-reads"></a>
## 3. 中优先级 · IP 排序仍逐个读 Redis（T377，逐项读取已确认，性能影响待补证）

`gatewaypreauth/preflight.go:1108–1120` → `gatewaydispatch/preparation.go:628` → `cmd/chain_dispatch.go:161–167` → `gatewayclientip/avoidance.go:223–228,642–651` → `statestore.go:174–179`。有有效来源、130 个同层冷候选的探针实测 130 次独立 GetJSON。这里发生在派发前，64 次真实出站上限不约束候选读取。已有批读只覆盖热质量和故障桶。建议量化 Redis 往返和完整 preflight P95，再评估有界批读，比较命中、缺键、坏数据、首错、分层及全命中旁路。未测线上候选分布或延迟。

<a id="usage-row"></a>
## 4. 邻接缺陷 · 用量分析账户行与调度的缓存率仍可能不同（T378，confirmed，A，另行处理）

[缓存率设计](../functions/缓存率感知调度与用量缓存率展示设计.md) §9.4 记录了全局摘要卡的启发式偏差。原交接第 59–63 行修复范围为调度和 AI 账户列表今日值。此处是单独的用量分析账户明细，相关源码没有本次改动，不计入两个阻塞项。

- `gatewayanthropic/usage.go:146–157`、`cmd/chain_usage.go:587–590` 和 `backend-go/shared/platform/statsprefix/statsprefix.go:262–268` 保留输入、读、写。协议组合见 `accounts/protocol_face_test.go:174–195`。
- `statreads/accountusage.go:223–235,407–419` 两条范围查询漏取写缓存，`1128–1138,1192,1249–1270` 用供应商码且缺列读零。桌面和移动端 `frontend/src/views/usage-stats/AccountUsageStatsTable.vue:70,108` 调 `usageStatsHelpers.ts:178–189`。
- 静态反例为 DeepSeek Messages 的普通输入 20 万、读 10 万、写 70 万。现有账户行按供应商得 50.0%，只补协议仍为 33.3%，完整协议口径为 10.0%。未运行前端或查询生产。修复时同时补两条 SQL 和行级口径，按相同时间窗对比，并保留无协议上下文的聚合约定。

## 已核实的其他判断

- **并发覆盖已复现，契约允许。** 两个请求在同一键 GET 后同时继续，最终 1 次，串行对照 2 次。现象可复现，但[PostgreSQL 与 Redis 高性能模式设计](../functions/PostgreSQL与Redis高性能模式设计.md)第 170、175、251 行允许短 TTL 调度状态短暂覆盖。没有据此额外要求分布式锁或阻塞交付。
- **跨槽报错假设已证伪。** `backend-go/shared/platform/rediscfg/sanitize.go:60–64` 保持同域 hash tag。没有把 miniredis 当作 Redis Cluster 实测。
- **观察点边界。** `proxyhealthrecord.go:455,495,526–555` 的观察点在成功清理调用时。现行契约保护观察点之后的新失败。未把请求启动到成功清理之间的所有失败都当作需保护对象。无法独立归因的 CONNECT 超时按[错误链路](../functions/网关错误处理完整链路.md)第 176 行既有例外理解。
- **交付证据。** 两份重试 JSON 和扩展日志在验收时本地存在。它们受 `.gitignore` 第 11、14 行忽略，普通提交不会携带。当时的交接开头与末尾保留不同阶段的完成结论，且 T362–T366 与当前待办同号异义。见 T379。原始数据与日志不得未经脱敏强行入库。
