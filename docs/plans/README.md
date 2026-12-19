# 计划目录

- [计划-20261219T060000Z](计划-20261219T060000Z-T352可选DB减负项评估与实施.md)：T352 可选 DB 减负项评估与实施——2026-12-19 用户要求就 T352 的两个数据库侧可选减负项创建计划并先确认清楚。生产只读核对：`wal_buffers` 现网 16MiB（`source=default`、`postmaster` 级，T352 原记 20MB 有误）；停顿期主等待是 commit 的 `WALWrite` 而非 `WALInsert`（现网 `WALInsert` 等待基线接近 0），调大缓冲预期收益有限、不能修根因；`juhe-ai-account-health` 连接标签来自生产 `.env` 残留参数、J1 是 jobs 进程内组件；2026-10-17 批准待执行的 `wal_compression` / `max_wal_size` 为 reload 级、不需要 PG 重启。方案：A 项 `wal_buffers` 16MiB → 64MiB（compose `command` 固化、只重建 postgres 容器、可回退，按变更后 3 个完整自然日的数值判据评估）；B 项 jobs 会话级 `synchronous_commit=off` 经用户裁决不做；不动 checkpoint 参数、存储层与 jobs 失败裁决，不发布应用镜像。**状态：已上线（2026-12-19 11:17 生产生效，只重建 postgres 容器、应用镜像未变）；首轮需求评审不通过，经四轮整改复查通过后实施；效果观察见 `docs/待办与阻塞事项.md` W68（观察至 2026-12-26）。**
- [计划-20261219T020000Z](计划-20261219T020000Z-独立池健康探测退役.md)：独立池健康探测退役与代理检测统一——2026-12-19 用户裁决：代理池不应该有自己的检查、有代理检查就够了，且「检查失败不可分配」；J3a 代理检测是唯一检测。方案：删除 jobs `proxy-pool-health`/`poolhealth` 任务、`proxy_profiles.pool_health_status/pool_health_failure_streak/pool_health_checked_at` 三列与 `idx_proxy_profiles_pool_health_due`（revision 52 `proxy-pool-health-retirement`，`Destructive=true` + `RequiredBeforeStartup=true`，契约 `business-postgres-gateway-v37`；单事务先重装 fresh `proxy-pool-dirty-triggers` 文本再 DROP，Preflight 只读统计 failed 档案/涉及池/全成员不可分配启用池及绑定账户数）；Redis 成员健康键退役（历史键 TTL 自然过期）；池成员可分配统一为 `member.enabled && profile.enabled && test_status != 'failed'`（unknown/warning/passed 仍可分配，任一启用 vendor 目标失败即整体 failed 跨池排除），`test_status` 进入/离开 failed 布尔跃迁按池成员关联账户标脏；池成员详情 API/前端移除池健康字段与列；热路径方案 B——生产 shared 模式账户候选每请求 fresh hydration，可分配候选直接复用、不可用进入完整解析重选（删除 `health_source` 日志与每尝试 Redis MGET）。契约见[代理池设计](../functions/代理池设计.md) §6.2/§7。**状态：实现与验证完成（2026-12-19）：需求评审与实施后独立复审通过、隔离库 PG 门控实跑通过、共享 dev 库已迁移至 rev52；未提交、未发布生产（生产 rev52 发布窗口/Preflight 统计确认见 `docs/待办与阻塞事项.md` T412）。**
- [计划-20261218T162316Z](计划-20261218T162316Z-模型检测题库非流式JSON与不可见输出语义修复.md)：模型检测题库非流式 JSON 与不可见输出语义修复——2026-12-19 用户反馈生产 run `run-ce0f02f709076a67e16c0376` 题库作答跳约 30 秒超时，核实为 SSE 首包仅 U+200B（零宽空格）被 `nonEmptyString` 误判为语义输出、语义后 `stream_idle` 终态不重试；用户确认「是 bug 就修复」并要求题库改走 JSON（SSE 不适合题库测试）。方案：①不可见文本判定 `hasVisibleText`（去 Unicode 空白/控制/Cf 后须有字符）接入 `nonEmptyString`、`quizAnswerHopUsable`、摘录条件；②题库两跳（`custom_quiz` 作答/裁判与 `RunQuizDiagnosis` 两跳）改派生协议非流式 JSON（`stream=false`、Gemini `:generateContent`、`non_stream` 600 秒总预算，每跳最多 3 次共享预算），核心/辅助探针仍固定 SSE；③准入同时要求 preset 允许且凭据同时声明派生 SSE 与派生 JSON；④出站 `Capability.UpstreamEndpointMode` 跟随实际请求形态，run `request_summary_json` 加法写 `quizEndpointMode`；不改计分/处罚/历史数据/schema/前端/部署。**状态：实施完成（2026-12-19，定向测试通过）；需求评审通过，首轮独立复审阻断项整改后经全新实例增量复审通过（无阻断项）；未提交、未发布生产（PG 门控实跑与发布后复测见 T410/T411）。**
- [计划-20261218T082743000Z](计划-20261218T082743000Z-代理池关系反转与账户仅绑池.md)：代理池关系反转与账户仅绑池——2026-12-18 用户裁决：先建代理池、代理创建时绑定所属池（一个代理可多池）、AI 账户只绑代理池不再直接绑单代理；存量直连单代理账户自动迁移为单成员池；代理侧绑定池、池侧调属性（权重/顺序/启停/移除），代理列表展示所属池。方案：复现有 `proxy_pool_members` 多对多（不做新表），代理 create/patch 新增 `poolIds` 差量写成员，池编辑器移除添加成员下拉（member-options 退役），账户/批量/族/克隆/导入导出池-only 并拒绝 `proxyProfileId`，网关运行时与后台清理直连分支，schema revision 50 数据迁移（每被引用代理建共享单成员池+租约+家庭 JSON 改写）+ revision 51 删列/CHECK/FK/索引/触发器直连分支。**状态：已完成（T1–T12 实施完成；实施后独立复审 B1–B3 整改完成，返工复核通过）。**
- [计划-20261217T142009558Z](计划-20261217T142009558Z-模型检测综合计分与单档检测.md)：模型检测综合计分与单档检测——2026-12-17/18 用户裁决：题为主、其他关键探针也要算分；「超时处罚」开关下线；深度检测与正常检测合并并去掉低价值项；模型检测固定以流式（SSE）执行；界面删除「账户类型」「模式」列与定时检查的「检测模式」切换；轻裁执行集（去稳定性族与 usage 形态、行为 8→4，权重合计 20，单轮请求 11 + 2N）；分阶段并发编排（基础∥流式 → 自报∥提取∥锚点∥行为 → 题库）。方案：综合质量分 = 题库分 − 关键辅助项扣分，处罚与恢复按综合分判定；单一检测档 `standard`；模型检测固定以账户协议的流式形态执行，账户未声明流式形态时拒绝且不回退 JSON（仅停用/启用计划豁免）；硬异常分层维持（仅 `undeclared_mismatch` 独立处罚）；超时一律不处罚；schema revision 49 删 8 列，停写窗发布（含 Gemini 验证门与升级前停用 JSON 形态账户计划）。契约见[设计文档](../functions/模型检测综合计分与单档检测设计.md)（r6，已实施）。**状态：实施完成（2026-12-18，dev rev49 升级 + W5 页面核对 + 独立终审不通过（3 P1 + 9 P2）后修复，经四轮定向复审于第五轮通过；复审后 dev 冒烟发现的运行创建 INSERT 失配（P0）与同根因夹具回归 21 处均已修复并补 AST 级守卫测试；PG 门控 265 用例待授权实跑——冒烟发现的运行创建缺陷正属该覆盖面，实跑前不视为发布就绪；未提交、生产发布待授权）。**
- [计划-20261216T170959705Z](计划-20261216T170959705Z-模型检测通用化与题库主评分.md)：模型检测通用化与题库主评分——用户 2026-12-17 裁决：模型检测入口只开放 8 个标准文本协议模式，删除内置模型目录（`modelcheckprofile`），目标模型只来自账户 exact 支持项；题库等权百分比成为唯一质量分，无题库/无判定不产生分数且不按阈值处罚/恢复；其余通用探针（协议基础、身份三族、usage、behavior、stability、sampling、可信对比）全部改为非计分辅助证据，硬异常 `hardAnomaly` 提升 `suspicious`/阻断恢复，硬异常独立自动处罚面保持 HEAD（仅 `undeclared_mismatch` 独立处罚，`configured_mapping`/`context_tampering`/`mixing`/`systematic` 不新增自动处罚）；full/quick 均不再以辅助证据门 `evidenceFormed/trustFormed` 阻挡题库分/硬异常处罚与恢复（full 既有计划升级影响已披露，见计划升级影响）；退役 `token_integrity`（o200k Tokenizer/基线激活）、`long_context`、`structured_output`、`tool_calling` 与 `detectionScope=protocol_consistency`；新运行无分写 `score=0/max_score=0`，逐项写 `0/0` 不再显示分数；生产存量退役表/列已按后续授权完成物理清理（2026-12-17 T398，定向备份校验后 DROP）。**状态：实施完成（2026-12-17；后端 shared/gateway/maintenance、前端、回归脚本与文档同步已落地，定向测试/typecheck/lint 通过）；首轮 Critique 的 B1/B2/B3、第二轮 Blocker 1/2、第三轮 15 个 PG 陈旧/空心断言、第四轮 B1 残留（R1/R2）与 N1/N3/N6 均已修复；第五轮独立增量复审「通过（无 Blocker）」；第六轮 T399 增量代码无 Blocker、文档同步问题修复后，第七轮复查「通过（无 Blocker）」；T399 授权 PG 实跑完成（三包 PASS 808 / SKIP 7 / FAIL 0，发现并修复 `modelCheckEndpointModePredicate` 缺右括号与 5 个夹具/断言），T395/T399 已销账；后续 T400 测试卫生与三包外 PG 覆盖收口（三包 PASS 811 / SKIP 3 / FAIL 0，cmd/mockdata PG 全绿），T397 dev 重建与页面核对、T398 生产物理清理均已完成；2026-12-17 用户授权发布，已提交 `f9b01e00f` 并随 `v2026.12.17` 全量上生产（deploy.sh all 一次通过，dry-run 零迁移，公网健康 200、verify-release PASS，发布记录见计划验证记录与 `.local` 运维手册）。**
- [已删除 AI 账户清敏与历史统计验收（2026-12-15）](deep-dive-review-调度实施验收-20261215.md#deleted-account-retention) 记录 T344 清敏、旧任务、查询权限、升级和发布验证边界。
- [调度后台统计、探针和恢复补验（2026-12-15）](deep-dive-review-调度实施验收-20261215.md#background-recovery) 记录缓存刷新、手动模式、租约、队列轮转、隔离验证和发布顺序。
- [调度中止、重试和结算复验（2026-12-15）](deep-dive-review-调度实施验收-20261215.md#dispatch-attribution) 记录 T388 的告警分类、切号预留、取消归因与并发验证。
- [调度计时、回避与成本对照验收（2026-12-15）](deep-dive-review-调度实施验收-20261215.md#dispatch-boundaries) 记录 T382–T387 的三阶段改动、隔离验证和实验边界。

- [调度实施验收与三阶段修复（2026-12-15）](deep-dive-review-调度实施验收-20261215.md#repair) 覆盖升级旧状态、IP 批读、用量分析、dev 预算验证。首轮功能编号与当前待办的区别见[历史交接](deep-dive-review-调度新旧基线-20261215.md)。
- [计划-20261213T082225672Z](计划-20261213T082225672Z-深色主题与主题集中管理.md)：深色主题与主题集中管理——默认跟随系统（`auto`），用户下拉「主题」二级子菜单提供跟随系统/浅色/深色，设备级 localStorage 记忆，登录页跟随本机偏好；主题令牌/注册表/CSS 变量/AntD `darkAlgorithm`/ECharts 主题/首屏防闪统一收口，新增主题只需新增一个定义文件并注册，同时无条件同步首屏查表。契约见[主题管理设计](../architecture/frontend/主题管理设计.md)。**状态：实施完成，验收反馈修复完成，待用户复验（2026-12-14；深色主色中性化、危险色去橘、登录页深色可读性与 scoped `:global()` 编译缺陷均已修复；全量覆盖率与帮助页生成物 2 项既有基线问题另登记 T349/T350）。**
- [计划-20261210T000000000Z](计划-20261210T000000000Z-账户多key退役与批量多账户创建.md)：账户多 key 退役与批量多账户创建——2026-12-10 用户裁决：账户内多上游 Key 机制全链路彻底退役（凭证三键、轮换调度、key 级故障隔离与两表、key 会话黏性、keyModel key 维度收口、冷却复测 worker、测试池化、余额逐 key），schema rev46 破坏相；多 key 场景改由 `POST /accounts/batch` 批量创建承接（编号命名、预校验重名、整批原子）；存量由 maintenance `migrate-account-apikey-split` 停写窗拆分。契约见[设计文档](../functions/AI账户多key退役与批量多账户创建设计.md)。**状态：代码与文档批次已完成（W0-W6 + 验证，2026-12-10），剩收口（独立复审 + dev 验证）。**
- [计划-20261208T025611Z](计划-20261208T025611Z-账户模型系列筛选与vendor_code退役.md)：账户模型系列筛选与 vendor_code 退役——2026-12-08 用户裁决：账户维度供应商彻底下掉（含筛选），`accounts.vendor_code` 列随 revision 45 删除；AI 账户列表筛选改为「模型系列」支持模型前缀匹配（`modelPrefix` 参数：厂商 code 展开静态前缀全集 + 自由字面前缀，SUBSTR 谓词不用 LIKE），连接身份消费方（测试候选/健康白名单/余额摘要/克隆/编辑回显）零行为变化换轨 `connection_driver_code`，账户 DTO 投影 `providerCode`→`driverCode`，provider-counts 端点与 providerCode 排序键删除，前端 auto-complete 控件 + ProviderSelect 退役，contracts v31→v32。契约见[设计文档](../functions/账户列表模型系列筛选与vendor_code退役设计.md)。**状态：已完成待验收（2026-12-08）。**
- [PLAN-20261206T154609534Z](计划-20261206T154609534Z-模型检测探针许可泄漏与详情可解释性重构.md)：模型检测探针许可泄漏与详情可解释性重构——修复 `Dispatcher.Dispatch` 错误出口不释放 Key 模型前台许可导致两次 20s 超时即填满 `ForegroundLimit=2`、后续重试 12–16ms 被 `key-model admission blocked/busy` 拒绝的问题；错误出口改为函数级 defer 统一结算（诊断中性、非诊断失败意图），诊断 nil-body 不再写 FailureIntent，`busy`/`blocked` 拆分，`Attempt.Unknown` 结算失败回退；`item_completed`/`run_completed` 增加 `terminalFailure`/`attemptCount`/`modelCheckUnverified` 加法字段，未到达题库时另发 `customQuizSkipReason`；详情抽屉按“结论 → 需要关注（终止/异常项与尝试时间线）→ 其余项 → 题库（未到达/已到达无判定/已执行三态）→ 更多信息（可信度/原始 JSON）”重构，保留题目失效聚合项与逐题原因，AI 终端补消息回退、翻译与题库三态提示。**状态：进行中（后端、前端与本地 E2E 已完成并验证；生产发布复测待单独授权）。**
- [计划-20261205T090000000Z](计划-20261205T090000000Z-统计前缀读面与前端保活治理.md)：统计前缀读面与前端保活治理——新增滚动 35 天累计前缀 `usage_scope_daily_prefix`，账户用量列表/选中/摘要与授权范围摘要改为 `P(end)-P(start-1)`，不再按 `scope × 31 天` 聚合日桶；statsagg/反向扣减/删除/重建/保留/maintenance 回填全接入；八条统计路由统一 KeepAlive，`AppLayout` 改为稳定 include 容器，激活超过 60 秒静默刷新，离开统计工作区清临时状态。旧 `usage_scope_range_windows` / `usage_range_window_requests` 随 revision 44（2026-12-05）退役（settings 键同批退场、rev41 ImplVersion=2），生产 DROP 已随 2026-12-07 `v2026.12.07` 发布窗执行。**状态：已完成（2026-12-05 实施；生产端点 p95 样本按 2026-12-14 用户裁决取消采集，原待办 T299 已删除）。**
- [计划-20261204T151120461Z](计划-20261204T151120461Z-迁移流量全部迁入.md)：迁移流量「全部迁入当前账户」——账户「更多」仍只有一个「迁移流量」入口，弹窗内分「全部迁入」与「迁出到指定账户」两个方向；全部迁入不选来源、不改来源状态，由服务端解析目标启用主分组内的其他账户（分组不绑定供应商，不按供应商过滤），复用 `unchanged` 会话改绑语义一次性把当前已绑定客户端会话迁到目标账户；迁移绑定保留 `TrafficMigrationPreferred`，目标满载后按现有候选降级溢出，新客户端仍正常调度。新增管理/用户面同源 `POST /accounts/{id}/traffic-migration/inbound`，无 schema 与部署契约变化。**状态：已完成（2026-12-05；两轮独立复审通过，受影响测试通过）。**
- [PLAN-20261201T173717314Z](计划-20261201T173717314Z-账户去供应商化与多协议支持.md)：账户去供应商化与多协议支持——2026-12-02 用户裁决：账户创建不再选择供应商，供应商只作为模型广场的模型分类；账户列表删除「供应商 / 协议」列（筛选保留供应商下拉）；对话域直接展示 4 个协议（默认 Chat Completions）、支持协议多选且可编辑、检查协议独立默认 Chat；支持模型/映射/上游同步在域内按通用中转全局目录或五域厂商目录过滤；P11 追加非对话五域「协议」单选下拉（registry 登记 17 种上游协议经 `connector-options` `domainProtocol` 下发，唯一候选或编辑态锁定，与对话域支持协议同位独占一行）。实现引入 `generic` 厂商与驱动、三个 generic 连接 preset（openai/anthropic/gemini，Base URL 用户自填），账户支持协议集合由 `account_endpoint_modes` 并集派生，`accounts.protocol_face` 语义收敛为「测试协议」（五域仍为域名），派发按入站请求协议族对通用账户覆写协议身份；无表结构变更，revision 42 仅幂等种下 generic vendor。**状态：P0–P11 已全部发布生产（P0–P10 随 `v2026.12.02-2`、P11 随 `v2026.12.03`）；生产通用账户真实上游 E2E 已以生产既有账户的三段证据关闭（计划 §10.4）。**
- [PLAN-20261201T020000000Z](计划-20261201T020000000Z-账户协议单选与协议全名.md)：账户协议单选与协议全名——2026-12-01 用户裁决：一个账户恰好一个协议（无「全部面」，一个检查模型只能覆盖一个协议）、协议名用完整协议名（Chat Completions / Responses / Messages / Gemini GenerateContent，档案名 `厂商 · 协议名`）、不向后兼容做彻底。contracts `ProtocolFaceModes(preset, face)` 语义改为面的完整能力集（单面档案选面不丢 count_tokens / interactions 等附属能力）；maintenance revision 41 `account-single-protocol`（Destructive + RequiredBeforeStartup，单事务：存量 face 回填——实例继承来源、chat 行按连接 preset 面声明取首面、五域落域名；`account_endpoint_modes` 与凭据影子收窄；检查形态越界改落面 SSE 形态；CHECK 放宽九值 + `SET NOT NULL`）；gateway chat 域创建/克隆/实例/公开 API/导入 v4 全部必填 face、读面去 NULL 分支；前端下拉只列协议全名并默认选中首面、身份文案以账户行 face 为唯一来源。`SchemaRevision=41`、`BusinessSchemaVersion=v31`。**状态：待用户验收（2026-12-01）。**
- [PLAN-20261201T000000000Z](计划-20261201T000000000Z-协议面按官方文档放宽.md)：协议面按官方文档放宽（能支持的都支持）——2026-12-01 用户裁决放弃保守枚举，十家官方文档调研证据落地：deepseek/qwen/火山/GLM 加 Responses 面，新增 `anthropic_openai_v1`（官方 OpenAI SDK 兼容层 chat 面，Bearer）、`qwen_anthropic_v1`、`volcengine_anthropic_v1`、`minimax_openai_v1`、`minimax_anthropic_v1` 五个 preset，minimax 矩阵开通对话域；preset 15→20、连接组合 32→37、chat 域单 mode 组合 35→57；同日后补 xAI 取证批（官方 xai-sdk-ts 覆盖 Responses API）放宽 `xai_openai_v1` 的 Responses 面，单 mode 组合 57→59；指纹重钉。**状态：已交付（2026-12-01）。**
- [PLAN-20261130T145141056129Z](计划-20261130T145141056129Z-账户协议面选择改造.md)：账户协议面选择改造——用户可见「协议」从协议族名改为 API 面（Chat Completions / Responses / Messages / Gemini / 五域中文名），供应商卡片去协议标签，协议下拉移至「检查模型」右侧（媒体 / 连接测试表单回退 Base URL 上方独立行），默认组合面=现状行为、选中具体面=面锁定；创建载荷新增可选 `protocolFace`（仅 chat 域，面→family 映射后仍走 `(vendor, domain, family)` 唯一 preset 解析，面必须 ∈ preset 声明面否则 400「协议面无效」）；新增 `accounts.protocol_face`（revision 40 加法列，NULL=全部面/五域，创建落值、编辑不可变）；`deepseek_openai_v1` 词表收窄为 chat 对、`xai_openai_v1` 全词表仅去 responses 对（非 chat lane 不变；`AllowedEndpointModeCombos` 39→35，xai chat 4→2、deepseek 6→4）；导入导出 v3 不变（导入=全部面），PATCH 不接收 face。2026-12-01 交付并通过独立复审（无 P0），供应商图标上移弹窗标题、阶段二「更换」入口按用户裁决删除；遗留与协议面放宽（十家官方文档调研）见 `docs/待办与阻塞事项.md` #t266-#t271。**状态：已完成（2026-12-01，dev /v1 链路面锁定实证待补）。**

- [PLAN-20261130T030430596Z](计划-20261130T030430596Z-OAuth账户退场与协议单选改造.md)：OAuth 账户退场与协议单选改造——只保留 API Key，删除 `account_type/oauth_type/oauth_*` 列与全部 OAuth 管理面/网关链/jobs 刷新保活/快照/导入源/前端入口；账户创建改为「厂商 + 协议族（OpenAI/Anthropic/Gemini/媒体）+ API Key + Base URL + 支持模型 + 检查模型」，端点形态由 registry 自动派生；`glm_coding_openai_v1` 档案删除；导入导出升 v3（兼容旧 API Key 行，拒绝 OAuth 行）；schema revision 39 破坏性收敛（Destructive + RequiredBeforeStartup，停写窗另行授权）。**状态：全部完成（2026-11-30）——P0-P7 交付，生产 revision 39 停写窗已获用户授权执行（postflight 25/25、v2026.11.30-3 上线）；后续 jobs 投影热修见 [BUG-0373](../bug/问题-0373-列表投影SQL残留source_type引用致批次物化42703.md)。**

- [PLAN-20261125T134956381Z](计划-20261125T134956381Z-账户连接器与自由模型名改造.md) P0-P6 已实施并交付（2026-11-29 rev38 收口）；真实上游与 B 类 fullchain 验收按用户裁决不测试（2026-12-03），P4 运行时目录基线验收待 T244，未闭合 T240/T243/T246/T248。沿用六类账户入口，按内置连接器建号，账户以 identity 支持项直接声明上游模型名并支持末尾通配，每个账户至少保留一个 `exact` 锚点（纯通配拒绝）；映射是唯一改名机制且禁止遮蔽直连，family pair 扩为 10 个（7 个文本/媒体协议等价 + `images`/`embeddings`/`rerank` 本域改名）；不可见账户声明不参与判定，无可见声明 404、可见但硬过滤无候选 503；`/v1/models` 成员来自声明、通配按目录 active 具体名投影（支持项按自身前缀匹配，映射源按目标前缀替换，目标 exact 无有限投影）；平台全目录精确 → 自动系列 → 品牌 → 未定价四级计价；个人模型写面与存量行退役；停写窗口一次性迁移（不设 drain，新二进制按冻结快照续查媒体任务），无兼容构建。

- [PLAN-20261109T053329932Z](计划-20261109T053329932Z-账户亲和同层单向粘性与缓存稳定.md)：账户亲和同层单向粘性与缓存稳定——同层内从 first-binder-wins 改为单向 latch（A 容不下切 B 成功即重绑，A 恢复空闲不主动回切）；P0 收敛同层谓词四层模型（L0 硬门 → L1 四元调度层 → L2 质量带 → L3 运行态/显式覆盖）、共享 1-2s 有界等待（200ms×5-10 次，RPM reset 超预算立即切）、并发 expected-owner CAS 最后成功者赢、D-94 普通分组容量忙 any→every；缓存共享不可知，不建模缓存域，跨账户切换按可能丢缓存处理并计数；30 分钟滑动 lease、P1 每账户会话名额（`clamp(min(C×4,R/2),32,10000)`、规划/等待/回退/LRU、`slot_fallback` 跨层重绑）已落地；P2 粘性队列+跨层驻留。设计契约见 `docs/functions/账户亲和同层单向粘性与会话名额设计.md`。**状态：P0 + P1 已完成并随生产发布（原 T199 已按完成删除）；P2（粘性队列 + 跨层驻留）未实施，后续按需立项。**

- [PLAN-20261106T163123672Z](计划-20261106T163123672Z-多节点发布基建改造.md)：多节点发布基建改造——P0 集群上线/开发评估文档、P1 版本与门禁/账本（`MinRequiredRevision`、`min_readable_binary_revision`、expand/contract）、P2 gateway 无状态（RPM/OAuth/J3b 验证码/管理面限流/额度在途/Realtime 计数）、P3 jobs leader/共享文件/前端/LB/按版本指标、P4 多机演练；单机允许停写，集群首次门禁切换必须停写。**状态：已完成（2026-11-07 dev 双机验收，共享文件/前端/LB/发布脚本全部落地）；生产不落地，能力作为多机打底保留，恢复实施需用户重新确认。**

- [PLAN-20261106T162344524Z](计划-20261106T162344524Z-退役跨协议模型映射与ChatBridge清理.md)：退役唯一跨协议映射 `responses → chat_completions`，强制客户端协议与上游协议一致（7 个协议等价 pair、13 个请求形态）；前端两个协议下拉合并为一个，客户端模型可跨供应商但须支持所选协议，上游模型限账户 `supportedModels`；同批删除 Chat bridge / gateway summary compact、`juhe_codex_context` schema、`JUHE_AI_CODEX_CONTEXT_ROOT`、jobs 清理任务与测试；schema revision 20 删除全部非合规存量映射行并归一历史 family token（revision 19 已由 API Key 安全策略批占用）。**状态：已完成（2026-11-07 代码实施；revision 20 已于 2026-11-08 生产执行并验证：非合规映射 0 行、`juhe_codex_context` 已清退、旧二进制被版本门禁拒绝）。**

- [PLAN-20261106T150648000Z](计划-20261106T150648000Z-上游身份一致性与版本门槛诊断.md)：上游身份一致性与版本门槛诊断——退出追赶型伪装军备竞赛（用户 2026-11-06 拍板）后的三件收尾：W1 Anthropic OAuth 透传 dateline 隐写清洗（新包 shared/platform/anthropicfp，行为规格佐证 sub2api anthropicfp 公开注释、独立实现不复制 LGPL 源码）；W2 upstreamidentity 请求内身份原子快照（手动/自动层各读一次派生五族，accountprobe 头 UA 与 body cc_version、jobs Grok 用量双头改同快照）；W3 网关链 426 诊断归类 reason_class 增 version_gate（纯状态码零文案解析，仅诊断面不写账户状态）+ 跟版部分源失败 Info 升 Warn；TLS 指纹/探针身份跟随/多源跟版裁决不做。落点与并行 #C2 零重叠。**状态：实施中（2026-11-06）。**

- [PLAN-20261106T024618000Z](计划-20261106T024618000Z-网关与jobs跨进程共享状态改造.md)：网关与 jobs 跨进程共享状态改造——把 OAuth 凭据轮换、API Key 运行态/时间计划闸门、账户状态/冷却、settings 双向可见性从 60s TTL、轮询或账户状态副作用，收敛为 Redis 共享投影/版本/锁 + PG 事实源；不引入直接 import/RPC、不把 token 写入 Redis；S6-S13 已检查但不建议本期改。**状态：Tier 1 已实施（2026-11-06）：B0 共享契约包 + B1 OAuth 刷新跨进程锁 + B2 凭据版本投影；Tier 2 已实施 B3a 时间计划闸门 + B3b API Key 运行态 + B4 账户状态/冷却/孤儿删除（共享序号触发 gateway 重载 PG）；S13 gateway 只读 jobs 刷新失败退避；B5 settings 版本已实施（实施记录见 §11）。**

- [PLAN-20261030T062141000Z](PLAN-20261030T062141000Z-AI账户后台自动探测总开关.md)：AI 账户后台自动探测总开关——按 2026-10-30 用户口径：只禁止后台自动探测（周期健康检查、首次激活、配置变更复检、请求失败二次确认、冷却复测、运行态/电路/Key/速度优先恢复、质量预检、J3b 定时模型检测），不禁手动测试/手动刷新/手动检测；余额刷新与 xAI Grok 用量刷新不纳入；错误策略/响应拦截/迁移流量等账户自有策略零影响；新增 `background_probe_enabled` 默认开，父子开关关系收敛「持续恢复探活」，关闭时清理探针派生运行态并把账户健康状态收敛为「正常 / 异常」二态（无待检查/冷却/限流/质量隔离/恢复中过程），显示「手动」模式 tag，特供/锁死等依赖后台恢复的高级功能不开放并自动清理；媒体域不适用；真实请求切号重试不受影响；候选筛选 + 派发前守卫双门禁；已含状态写入路径、媒体域、导入凭据、投影展示、余额/OAuth 例外与发布兼容的边界审查。**状态：已完成（2026-10-30 实施完成、两轮独立复审通过；未发布，生产验证随发布批次）。**
- [PLAN-20261029T151306819Z](PLAN-20261029T151306819Z-向后兼容代码大清洗.md)：向后兼容代码大清洗——全仓盘点 43 项兼容债并逐项代码级复查：A 零消费方 12 项、B 存量数据 12 项、C 对外契约 7 项、D 一次性迁移工具 10 项、E 不可删 8 类、X 已确认缺陷 2 项（`providerProtocolProfileId` 筛选恒空、公开分组更新 providerCode-only 静默 no-op）。按 W0（修缺陷+注释）→ W1（A 类删除）→ W2（B 类预检/迁移）→ W3（C 类契约）→ W4（D 类整包退役）→ W5（兼容登记机制）推进。**状态：进行中（2026-10-29：X01 已改为 profile→health-check preset 真实筛选、X02 已修；A 类完成 11/12，A10 递延取证；四模块构建与相关包测试通过，独立复审两轮 0 Blocker，可交付本批；D01 已整包退役；2026-10-30 W2 完成 B01/B03 数据/B04a/B06/B07/B08/B09 代码侧/B10，B03 gateway 运行时别名已删、maintenance D03 迁移输入见 T80，B04b schema 二值化见 T81，B09 生产 DROP 待发布窗，B02 生产 130 行命中见 T83；2026-11-28 A02 签名文件输入通道整包退役；C01 分组 providerCode 兼容面与 C02 管理面 providerProtocolProfileId 接受忽略逻辑同步收口）。**
- [PLAN-20261024T051925945Z](PLAN-20261024T051925945Z-SQLite与内存模式彻底退役.md)：SQLite+内存本地模式彻底退役——全仓唯一存储形态 PG+Redis（2026-10-24 用户拍板：彻底物理删除、无缓冲期、不留兼容口子，反转 2026-09-19 开源零配置决策）。范围=组合根四开关与 sqlite/memory 装配臂（约 128 处/30 文件）+ 共享层方言双实现（30 selector、maintenance 双 DDL、双分片）+ 323 个 sqlite 建库测试文件全量迁真实 PG（新建 shared/platform/pgtestkit，每测试独立数据库）+ modernc.org/sqlite 依赖移除 + 文档/部署契约/脚本收口；决策 D1-D16（spool 派生改挂 DATA_DIR、mockdata PG 化、trafficMigrationPreference 固化下线等）；批次 B1-B9 每批保持编译与相关测试绿。**状态：已完成（2026-10-24/25 收口；B8 modernc.org/sqlite 移除与 B9 活语义清零按计划正文尾量记录）。**
- [PLAN-20261024T045719079Z](计划-20261024T045719079Z-AI问答免Key直调内部通道.md)：AI 问答去「AI 对话 API Key」整条线——不再自动新建/自愈 purpose='chat' Key（`EnsureChatAPIKey` 链删除），对话派发改走进程内「内部身份通道」钉住会话绑定账户复用网关管道，对话流量零使用日志（usage_records 完全不落，`SuppressUsage` + 持久化闸口丢弃）；跨协议/工具/流式全保留（用户拍板路线 A：免 Key 直调复用网关管道，否决探针式完全直连）。执行拆分 W-A（preauth 内部身份通道+免日志闸口）/W-B（chat 包去 Key）/W-C（media_jobs 归属加列回填 `owner_system_account_id`）；确认点已确认（2026-10-24 用户批准：审计保留、会话 api_key_id 列保留历史、媒体归属加列）。**状态：已实施（2026-10-24 W-A/W-B/W-C 三批完成）**。
- [PLAN-20261022T171949672Z](计划-20261022T171949672Z-调用方维度真实流量质量反馈与慢失败快速换号.md)：2026-10-22 生产「kid1412-ds 一直失败不切号」事件根治计划。**v5（用户裁决定稿方向：问题属于调度核心，与速度/成本优先模式无关）**：修复落在默认调度路径上，三刀为方案本体——①同账户重试加快失败耗时门槛（慢失败直切）；②来源避让补「最终成功但途中有失败尝试」确认时机；③墙钟预算 270s 对普通流式路径裁剪缺口的查修 + 启动门槛（预算内必达确定性终态）；§5.4 钉死时间账（270s 内 2×120s 尝试）与机制协调顺序。speed_first 机制盘点仅作背景参照；v2 自建台账/硬暂停维持暂缓备选。关联 W17/W11。状态：**草稿 v5，待用户裁决 §10.2，未实施**。

- [PLAN-20261017T035500000Z](计划-20261017T035500000Z-J3a代理触发器纯churn扇出根治.md)：BUG-0313 护航队治理批次 1-5——取证证明投影管线构建/写入/读链全链路零 proxy_profiles 消费，proxy dirty 触发器扇出为结构性纯 churn（J3a 每次探测回写无谓标脏 N 账户全量重投影）；根治=从 schema 移除触发器与 `mark_dirty_proxy` 两函数 + 块尾幂等 DROP 清理存量库，方案 B（WHEN 列守卫）否决。

- [PLAN-20261017T030349000Z](计划-20261017T030349000Z-库端dirty触发器有界等待.md)：BUG-0313 护航队治理批次 1-3——库端 23 个 dirty 触发器（18 业务 + 5 quota crossing）唯一汇聚函数 `account_list_availability_mark_dirty_accounts` 的 7001001 advisory 取锁改为「保存 → 限 2s → 取锁 → 恢复」包裹（零外溢、无 EXCEPTION 捕获、与 Go 侧 `ListDirtyLockWaitTimeout` 同口径），消除管理面写与 stats 聚合写宿主事务无界等锁的最后暴露面；随 ensure-schema 序列交付，部署文档无需同步。

- [PLAN-20261016T235628000Z](计划-20261016T235628000Z-供应商卡片选择与图标实施.md)：添加账户「先选供应商再建账户」——新建向导第 1 步重构为供应商卡片墙（图标/接入方式/账户数/搜索，复用 `selectProvider` 流程与懒加载契约），`ProviderIcon` 本地内联 SVG 图标映射（品牌 path 与登录页同源 + minimax/xai 补录，fallback 字母圆标）接入账户列表、供应商表名称列、模型目录弹窗标题与模型下拉。纯前端零后端零 schema；**已实施完成（2026-10-17：W1 图标基座 + W2 卡片墙 + W3 五处接入，typecheck/单测 1099/回归 12 条/build 全绿，独立复审 pass 无 blocker）**。



- [PLAN-20261011T231000000Z](计划-20261011T231000-F2F4信封最终接线.md)：系统探针最终请求由 `upstreamenvelope.Build` 构造；2026-10-12 本地集成验收完成，补齐 F3 profile/credential type/身份传导、强制 SSE 与实际跨面 Mock 回归。A/C 覆盖三面，B 仅 F2/F4；普通协议构造同步迁入后旧顺序编码器退出。当前验证与边界见[验收报告](../reports/信封与成功成本治理验收报告-2026-10-12.md)，生产发布未执行。

- [PLAN-20261011T225418000Z](计划-20261011T225418-成功成本历史回填治理.md)：六表成功成本历史回填移出常规 ensure，由显式 maintenance 子命令分批并记录 marker；迟到补正在 PG/SQLite 扣减同事务完成。2026-10-12 本地集成验收完成，修正缺失 marker、只读 dry-run、CAS 回滚与先停 jobs 再迁移的上线顺序；真实隔离 PG 最长批事务 530ms，最终验证见[验收报告](../reports/信封与成功成本治理验收报告-2026-10-12.md)。生产维护窗口未执行。

- [PLAN-20261012T033000000Z](计划-20261012T033000000Z-调度偏好独立实体与APIKey绑定.md)：调度偏好从策略路由拆为独立实体与菜单，内置行「默认调度偏好」（v2 更名，固定 ID `schpref-builtin-chat-cost-first` 不变，全局只读）不可伪造修改，API Key 与路由策略同级绑定偏好；P1 历史行为等价（历史 NULL Key 沿用策略配置、purpose=chat 列恒 NULL、速度运行态 v1 键字节等价保留），显式绑定用偏好合成、速度状态按 v2 七段键隔离；v2 用户裁决六项（2026-10-13）：偏好选择器必选无空态、内置行更名「默认调度偏好」、四域占位展示、废除启用/停用（创建即启用）、删除自动解绑回默认（`resetBindings`，不再 409）、更新时间不上前端。**P1 代码已交付并通过独立复审（2026-10-12，2 Blocker+2 裁决项修复完毕，隔离实例浏览器验收通过）**；**P2 代码与验证已收口（2026-10-13：迁移命令/读写收敛/策略瘦身/v2 六项/隔离实例迁移演练/独立复审 1 Blocker（studio Key）修复闭环）**；**2026-10-14 媒体工作室退场裁决：purpose 写词表收窄为 `general|chat`，存量 studio 行保留为 legacy（迁移排除臂与 `apiKeysStudioExcluded` 计数维持，读取链只豁免 chat）；普通 `--ensure-schema` 退出 studio 破坏性清理，由显式命令 `--apply-studio-retirement` 承接退场**；剩余：真实库迁移执行待用户单独授权。

- [PLAN-20261011T141004000Z](计划-20261011T141004000Z-AI账户能力域拆分.md)：AI 账户按 对话/视频/音频/图像 四域拆分，显式落库 `capability_domain`，存量 modes 保留，网关派发规则不变；矩阵以实际已实施媒体能力为依据。v6 明确三集合的最终合并值/版本 CAS、克隆权限和导入严格校验；迁移采用显式阶段与 preflight/postflight、停写备份、源账户先行和实例继承、持久完成记录，M2 停写重算后封存，拒绝后续重推；chat/image 有意共享图像 lane。M1=schema/迁移/读通道；M2=四菜单/分域表单/全部写入口/生命周期；M3=统计/提示/显式清理。**M1 代码已交付并通过独立复审（2026-10-12，无 blocker）**；**M2 代码已交付（2026-10-12：启动 m2_finalized 门禁、D6 保存规则+矩阵门、四菜单、媒体三段式表单、策略路由四域 tab），集成验证与浏览器走查通过，独立复审与文档收口进行中**；迁移未在任何库执行，PG 隔离演练待授权环境。

- [PLAN-20261009T164141912Z](计划-20261009T164141912Z-审查残留五问题修复排期.md)：审查残留五问题修复排期——2026-10-09 复审登记、2026-10-10 源码逐项复核确认成立的 5 个问题按风险与依赖分三批：批次 1 = BUG-0301（发布 `*healthy*` 子串误判，P2，改动最小且是后续发布的门禁）+ BUG-0304（用量溢出落盘失败仍删 durable 源文件，P2，唯一不可逆数据丢失面），批次 2 = BUG-0296 代理生图最终目标校验残留（P2，阻塞于安全策略裁决，推荐与 `/v1` 链同源 `URLSecurityConfig` 发送前校验），批次 3 = BUG-0302（OAuth 分组查询 failureReason 丢失，P3）+ BUG-0303（注销时 sessionStorage getter 异常阻断本地注销，P3）；每项修复方案与验收以对应 `docs/bug/` 档案为准，本计划只排期追踪；建议窗口 2026-10-11 ~ 10-15，两次发布均须用户授权（2026-10-10 用户指示暂不发布生产，发布顺延）。进行中（批次 1/2/3 代码修复全部完成并通过独立复审，仅剩发布与观察顺延待授权）。

- [PLAN-20261008T203741000Z](计划-20261008T203741000Z-表监控采样粒度根治.md)：表监控采样粒度根治——生产体检确认 F2 出厂 1 分钟采样 × 30 天保留使监控自采样数据占全库行数 86%（8 天 178 万行，30 天稳态约 670 万行），而唯一消费方（管理页"表监控"）历史查询上限 720 点、分钟级快照从未被读取。裁决只改出厂默认间隔 1 分钟→1 小时（稳态约 15 万行，1h×30 天约 690~750 点恰铺满月视图；增长列基线取"窗口内最近快照"，抖动间隔下列不缺失），历史降采样聚合与采样对象收敛两项评估后不做（与默认间隔同收益曲线/边际收益消失，理由见计划）；同批落地设计/开发/部署三处文档同步与 `LoadConfig` 默认值断言，jobs `tablemonitor` 包与 cmd 配置层测试全绿。**同类扩展批次（第 7 节，2026-10-08 同日实施）**：外部 AI 演练副本分析触发全系统排查，确认 gometrics 15 秒采样为唯一漏网同类问题（明细表 `go_runtime_metrics_samples` 零 SELECT 消费、双进程×30 天约 34.6 万行），出厂默认 15s→1m 并锁定断言，system_metrics（7 天上限分层聚合）与业务决策类高频任务核查后无需处置，判据"观测粒度不得细于消费端显示粒度"沉淀入计划。已实施完成（2026-10-08）；生产 env 立即生效与存量 `VACUUM (FULL)` 回收两项待用户单独授权。


- [PLAN-20261007T164058012Z](计划-20261007T164058012Z-客户端版本自动跟版与请求特征加固.md)：客户端版本自动跟版与请求特征加固总计划——源自 codex-proxy-rs 调研（"不降智"机制=第一档真实价值：自动跟版/正文保真/观测随机化；TLS/WS/滞后档位留观）；v2 已吸收外部复审 10 条（全部取证成立）：两期拆分（第一期=阶段 0 设计→C 消费点收敛含 6 处平行锚点与 guard 测试→A 四源拉取+新增 `upstreamClientVersionAutoOverrides` 兄弟键有效手动>有效自动>内置→B UA 证据核实→D 抖动审计；第二期=Grok 426 反应式跟版与 UA 改造证据闭合后立项），任务契约/parser contract/真实出站验收补齐；4 项裁决已按推荐落定（2026-10-08：auto 兄弟键存储模型/一期不含 Grok 与 UA 改造/引入 guard 测试/管理页只读展示自动值）；第一期已实施（2026-10-08，待独立终审）——消费点收敛+guard、auto 兄弟键三层合并、jobs 任务 `upstream-client-version-refresh`、gateway/jobs 60s 刷新、key-model 抖动修复均落地；实施中发现并修复既有缺陷 BUG-0297（jobs 设置读取 PG 占位符反转）与自动键写面收口。第二期：Codex 身份已按用户裁决切换开源源码锚定的 exec surface（`codex_exec/{v} (…) unknown`，dd11b92a5 连带提交了 7 个源码文件，10 个测试/文档文件待提交）；Grok 426 触发器化 + 主源定位完成（grok-build 仓库 xai-grok-shell Cargo.toml），待实施。

- [PLAN-20261006T093638000Z](计划-20261006T093638000Z-在线帮助多篇文档站与协议使用说明.md)：在线帮助多篇文档站——全部在线帮助从用户/管理员两篇长手册重写为多篇小白向教程，覆盖 chat / 视频 / 音频（含 realtime）三类协议的端点、认证、请求参数表、响应结构与可复制 curl 示例，每篇可下载为 Markdown 原文，内容以 Markdown 单一数据源派生；不改 gateway helpweb 托管、会话门控与角色分流。状态：in-progress。
- [PLAN-20261005T230500000Z](计划-20261005T230500000Z-模型目录JSON单一数据源.md)：模型目录 JSON 单一数据源——当前计价+能力数据散布 `data_*.go` 硬编码、`model_catalog_data.go` 种子、`provider_model_catalog` 表等五层靠手工同步，改为 JSON 单一数据源消除逐层漂移；状态：方案确认中（2026-10-05，待确认 §6 两个细节后实施）。
- [PLAN-20261005T110000000Z](计划-20261005T110000000Z-模型目录全厂商补全与场景化展示.md)：模型目录补全各大厂商官方 2026-10 在售模型与元信息（对话/音频/视频/图像/embedding 场景主流在售模型 ID + 上下文窗口、模态、协议、发布日期、shutdown 标记、官方明文 USD 价），并修正现存行的失实数据；前端目录元信息投影补齐 minimax/volcengine/qwen 并按场景呈现，火山方舟/通义百炼供应商档案补对话承接；状态：执行中（2026-10-05）。

- [PLAN-20261003T164247971Z](计划-20261003T164247971Z-音频视频模型接入与多供应商扩展.md)：音频/视频模型接入与多供应商扩展总计划——设计契约见《音频视频模型接入与统一媒体网关设计》；范围=同步音频（TTS/STT）链路、`media_jobs` 异步任务框架（`/v1/videos`、`/v1/audio/jobs`）、`audio`/`video` 分类与 lane、受理切换边界统一、零资源存储、`provider_options` 扩展通道、已有供应商音视频能力补齐（openai/gemini/glm，xai 核实）+ 新增 `minimax`/`volcengine`/`qwen`；分期 M1 同步音频 → M2 异步任务+视频 → M3 多厂商 → M4 统计 → M5 Realtime（独立立项）。**已实施完成（2026-10-04 M0-M6 交付收口，2026-10-05 M7 问答音视频工具收口）；真实上游联调与 xAI 语音契约回填为遗留项；M7 问答域工具随 PLAN-20261012T121500000Z（已清理，git 历史可溯） 简化退场，/v1 域能力保留（公开面独立能力）。**

- [PLAN-20261003T071031978Z](计划-20261003T071031978Z-mainProbeFence清理侧接线.md)：BUG-0277 残余项立项——mainProbeFence 清理侧接线：写侧已接线（gatewayaccounteffects settleOnce → `RecordMainProbeFence`，Redis `SET mainProbeFence:<capabilityHash> PX 90000`）但 `ClearMainProbeFence`/`DeferMainProbeFence` 零生产调用，现靠 90s TTL（`KeyModelForegroundPrecommitLeaseMs`）自愈；范围=outbox 行承载 `KeyModelFenceReference` 三元组（gateway `chain_request_failure_health.go:54-70` 与 jobs `worker_health_probe_outbox.go` 两侧 DDL 同步 + `w0cross_contract_golden_test.go` golden 更新）+ `compose_accounts_reset.go:268` 透传替代 `_` 丢弃 + J1 outcome 观察器（success+winner→Clear、unknown→Defer，落点推荐 gateway 观察复用现成方法）；非目标=不动 admitScript/90s TTL 兜底；待开始。

- [PLAN-20261003T065946077Z](计划-20261003T065946077Z-CodexOAuth账户模型映射消费.md)：BUG-0269 残余项立项——Codex OAuth 账户的模型映射在请求链未被消费（`chain_driver.go:312-313` OAuth 分支 `ModelOverride` 用 `canonicalAccountModel` 不走映射解析，api_key 分支消费；Node `gpt/driver.ts` 同分支传 `modelMapping?.upstreamModel`），生产零可达（236 条启用映射全 api_key）；范围=OAuth 分支接入同源映射解析 + OAuth mock fixture 全覆盖，控险靠零生产 OAuth 映射现状。**状态：已关闭（OAuth 账户 2026-11-30 全量退场，载体消失；不再实施）。**

- [PLAN-20261003T065859991Z](计划-20261003T065859991Z-模型检测窗口聚合与预聚合管线.md)：BUG-0273 deferred 立项——模型检测窗口聚合/预聚合管线：gateway owner 域按 `(created_at, id)` 游标增量 worker + 7 张只预置 schema 的 stats 表写入器（`model_token_integrity_windows` 等，设计 §15.9 :953/:955）+ TrustReport 证据源从单 run 切窗口 + 阈值口径裁决（0.8 vs 0.5）+ 读侧只 mergeLatest 切换 + retention `inventory.go:152-157` LegacyFactRetain 登记更新；非目标=不改探针执行链；**状态：已取消（2026-12-17 Token 探针/基线/窗口写入器退役，窗口聚合不再实施）。**


- [PLAN-20261002T114140718Z](计划-20261002T114140718Z-架构评估核对与可靠性提升路线.md)：对外部 AI 架构评估逐条取证核对（三处功能目录过时表述坐实并按代码裁决、调度解释链缺口确认为补建而非验证、发布验证确认为接线 fullchain e2e/deploy.sh 已有资产、分布式"草案"定性修正为待实施设计依据），并给出 P0 在途收尾 → P1 契约统一 → P2 发布验证接线 → P3 调度解释链补缺 → P4 支持成本与最小基线的路线；草稿，待用户确认优先级与清理批次授权。



- [PLAN-20260919T000723744Z](计划-20260919T000723744Z-核心系统缺陷修复第二轮-登记项处置.md)：处置第一轮登记项：dial 阶段失败拆分、account_runtime 死包删除、gatewayaccounteffects 死半区整簇删除、outbox drain 并发/告警/settings 缓存、OAuth 保活最小装配、路由状态锁内扫描与 latency_degraded 批量读、图像 lane 瞬态语义文档澄清。独立复审通过（无 blocker）。全部落地（`4d47decaa`/`d372ec2fa`/`412f679a4`/`94f879229` 等）；gatewaydispatch/gatewaycircuit 侧修复已随 R3 线提交 `d64e51c9b` 入库（HEAD 复核健在）。已完成。

- [PLAN-20260918T142845703Z](计划-20260918T142845703Z-调度状态探活核心系统缺陷修复.md)：修复三大核心系统复审确认的生产可达缺陷（调度 reacquire panic/双重释放、锁死 fence 断链、SSE 心跳竞态）与低风险加固项；P0-3 软阻断写面经 Node 归档对照判定为 Node 本就未接线（结论 B），按登记路线处置不接线；代码级修复与验证已完成（提交 `2eb2154e6`）。

- [PLAN-20260918T064119294Z](计划-20260918T064119294Z-后端架构与性能优化改革.md)：后端架构与性能改革五波次（R1 基础设施收敛 / R2 缓存扇入治理 / R3 god 包与超限文件拆分 / R4 时钟注入统一 / R5 热路径性能基准），证据基线为已复审的《后端架构与性能现状评估（2026-09-18）》；执行中：R3 god 包拆分已提交（`d64e51c9b`，含 gatewaycircuit/gatewayupstream/circuitstate 等分解），R4 时钟注入统一在途（kernel/operationlog）。

- [PLAN-20260916T182403345Z](计划-20260916T182403345Z-全链路真实AI业务场景验收.md)：上线前全链路真实 AI 验收。mock 矩阵（Stage1+Stage2 R/F/G）2026-09-17 起 0 skip / 0 fail；真号与真实客户端门（Stage3 S1/S2/M1/M2 + Stage4 C1/C2/C3/C5）2026-09-18 全 PASS，期间修复 F9–F13（anthropic 流终止、审计采样接线、审计 body 桥、失败归因裁决、高并发 tracker 同源与 /v1 槽释放）；已实施完成。

- [PLAN-20260916T152625365Z](计划-20260916T152625365Z-前端测试体系建立与迁移断链修复.md)：恢复 167 个前端回归入口为本地 tsx、修复 18 个失败（无真实回归）、新建 vitest 单测 828 用例（逻辑域语句覆盖 98.81% + 门槛）、新建前端↔Go 路由契约比对（408 端点全命中）并同步前端测试分层规则文档；已实施完成。

- [PLAN-20260908T162203434Z](计划-20260908T162203434Z-GLM三协议适配方案.md)：基于智谱官方三端点证据，规划独立 GLM OpenAI Responses 档案、模型能力白名单、探针/前端同步、桥接与原生 Responses 切号边界；当前为方案阶段，未修改运行代码。

- [PLAN-20260904T071852927Z](计划-20260904T071852927Z-已提交Go迁移功能审计与缺陷修复.md)：逐项审计 af841ce7 至 M08 的已提交 Go 迁移，以 Node 业务结果为参照；M09、M09b 与当前未提交迁移明确排除。K2 会话剩余差异已于 2026-10-23 本地收口（Redis 双驱动 + 登录锁定与 CAPTCHA Verify 存储故障 fail-closed + 跨实例 store 级回归），真实多实例回放已于 2026-10-23 执行通过，BUG-0171 残留清零；A2–A8 其余包继续逐项复核。

- [计划-20260904T010000000Z](计划-20260904T010000000Z-账户运行态清理契约.md)：冻结账户运行态清理的事实源、白名单、保护边界、Redis/内存一致性和分阶段验收标准；当前仅为设计计划，未改变运行逻辑。

- [PLAN-20260821T004304961Z](计划-20260821T004304961Z-J3a代理延迟检测L2实现.md)：实施 J3a 独立 Go jobs 代理延迟检测契约；当前实现已完成 Go 独占执行/投影，Node J3a 执行路径已删除；2026-08-26 生产只读预检确认尚未启用，需先完成 schema/权限、Secret alias、容量和单 owner handoff。

- [PLAN-20260821T182741627Z](计划-20260821T182741627Z-J3a代理延迟检测L3-PG smoke.md)：2026-08-23 dev scratch 经 PgBouncer `6432` required smoke 与 Go business-result projector applied/stale、receipt、cursor、CAS/replay 已通过并清理；Node 子进程→Go handler manual 互操作已通过，独立 jobs 二进制、active-path-zero、生产与 owner handoff 仍未完成。

- [PLAN-20260820T235441488Z](计划-20260820T235441488Z-J3后台任务L1语义冻结.md)：冻结 J3a 代理延迟检测、J3b 模型检测、J3c 质量检查的 L1 语义；账号复制因缺少后台契约排除，未执行代码或真实环境验证。



- [PLAN-20260809T140000000Z](计划-20260809T140000000Z-我的AI账户运行态分页根治.md)：将“我的 AI 账户”的动态状态筛选从候选扩窗水合改为可对账的 PostgreSQL 读模型直接分页；Redis 保持网关热状态，不作为列表唯一事实。

- [PLAN-20260731T184701562Z](计划-20260731T184701562Z-受限WireGuard自动恢复与根权限收口.md)：针对 macOS 网络切换后 WireGuard 假活，收口 root wrapper 权限并增加受限的全 Edge 恢复器；不管理业务服务。

- [PLAN-20260731T124859428Z](计划-20260731T124859428Z-帮助中心可视化与字段级指南.md)：将用户与管理员帮助中心重做为字段级操作指南，补充可交互 SVG 流程图、页面索引与可访问性回归。



- [PLAN-20260729T094521796Z](计划-20260729T094521796Z-使用记录PostgreSQL死锁修复.md)：修复高性能模式下 usage 批量落库先写唯一索引、后按非固定顺序更新账户引发的 PostgreSQL `40P01` 死锁，统一为账户行稳定锁定后再写使用记录；状态：已完成（Go 实现承载，usagewriter 先稳定预锁账户行再写使用记录）。

- [PLAN-20260729T092854040Z](计划-20260729T092854040Z-多APIKey账户健康检查与增量变更.md)：修正多 API Key 账户把单个 Key 失败或新增误判为账户待检查的问题，按 Key 池聚合后台检查并保留未变更正常 Key 的账户可用性。

- [PLAN-20260729T071220373Z](计划-20260729T071220373Z-AI账户余额探测与刷新闭环修复.md)：修复余额自动探测把不支持结果误判为命中，并复查新建、手动开启、周期刷新、快照与页面状态的业务闭环。

- [PLAN-20260728T153944136Z](计划-20260728T153944136Z-本地Git主线收敛与安全清理.md)：备份并审计全部本地 Git 引用和脏 worktree，移植仍有效的分支独有修复，再分级清理失效 worktree 与冗余分支。

- [PLAN-20260728T141028099Z](计划-20260728T141028099Z-ResponsesReasoning判定扩展评估.md)：已关闭，不实施；正文标签、reasoning 不可见和语义完整性无法形成可靠硬证据，现有 Responses 硬协议检查继续保留。

- [PLAN-20260728T132013724Z](计划-20260728T132013724Z-CodexReasoning完整性检测调研.md)：审计 OpenAI Codex reasoning 结构、流式生命周期与不可见边界，形成 Responses-only 检测、拦截和模型探针方案。

- [PLAN-20260728T071315383Z](计划-20260728T071315383Z-CodexResponses双向协议防护修复.md)：基于目标生产会话审计，修复 Codex Responses 请求历史 ID 污染和响应 identity 安全映射失效，并验证严格拦截换号与性能边界；状态：已完成并随 Node 归档收口（Go 实现承载：gatewaycodex historysanitizer/contract/sourceidentity）。

- [PLAN-20260727T213120104Z](计划-20260727T213120104Z-四供应商OAuth模拟上游E2E与协议复核.md)：为 Node 后端建立 OpenAI、Anthropic、Gemini、Grok 严格本地 OAuth 模拟上游 E2E，并按成熟参考实现复核绑定、刷新和首次请求细节。



- [PLAN-20260728T003942514Z](计划-20260728T003942514Z-网关Body解析性能治理.md)：全链路盘点 Body JSON/SSE 解析，删除纯日志解析并收敛同一请求和响应的重复解析。



- [PLAN-20260727T140542094Z](计划-20260727T140542094Z-performance真实客户端IP修复.md)：修复 performance 双层 Nginx 追加回环地址导致 IP 管理只能识别 `127.0.0.1`。

- [PLAN-20260727T131815566Z](计划-20260727T131815566Z-performance进程指标活跃索引修复.md)：使用独立短 TTL 活跃索引修复 performance 多进程指标在大 Redis 键空间中的随机漏采。

- [PLAN-20260727T111830372Z](计划-20260727T111830372Z-统一会话身份与审计串联.md)：统一模型厂商官方 Header 会话身份、客户端隔离的账号亲和和审计会话串联。

- [PLAN-20260727T102554847Z](计划-20260727T102554847Z-Codex流式中断重试与失败账号避让修复.md)：统一 Codex 提交后可重试终态，并用强/弱证据为同一 turn 提供并发安全、有边界的失败账号避让；状态：已完成并随 Node 归档收口（Go 实现承载）。

- [PLAN-20260727T095800360Z](计划-20260727T095800360Z-AI账户失败确认与状态闭环修复.md)：恢复真实失败质量候选、独立探针确认、临时不可调用和调度展示闭环，同时保留不按单次 HTTP 错误猜测账户语义的边界。




- [PLAN-20260725T232043094Z](计划-20260725T232043094Z-高性能模式同机多进程与旁路容灾.md)：仅在 performance 模式启用同机 3 Gateway、2 Usage、2 Log、1 Stats、1 Ops 多进程拓扑，并修复 Redis 入队、旁路阻塞和 DB service 降级；状态：已关闭（Node 归档收口，多进程拓扑随旧 Mac 生产形态下线失效）。

- [PLAN-20260726T000000000Z](计划-20260726T000000000Z-AI问答生图真实链路与统一候选切换.md)：隔离免登录实例完成真实生图、图片编辑和连续生图，并统一文本、图片及其他请求在未交付结果时的候选切换规则。

- [PLAN-20260723T160339731Z](计划-20260723T160339731Z-账户错误作用域与重试选择验证.md)：验证并加固 Node 网关坏会话证据隔离、多 Key/跨级切号、客户端重新选号、状态恢复和全池有界等待。

- [PLAN-20260725T085700550Z](计划-20260725T085700550Z-AI健康监控.md)：提供最近一个月按小时的 AI 账户健康状态列表，支持账户名搜索、分页和灰色缺测状态；状态：已完成并随 Node 归档收口（Go 实现承载）。

- [PLAN-20260725T190000000Z](计划-20260725T190000000Z-AI问答命令与生图操作收敛.md)：精简 AI 对话命令，并将生成图片下载、真实图片复制与附件 Markdown 展示收敛到消息底部工具栏。

- [PLAN-20260725T180000000Z](计划-20260725T180000000Z-AI对话生成参数能力矩阵.md)：AI 对话六项生成参数的模型/协议能力矩阵、按需展示、服务端校验与协议透传。


- [PLAN-0171](计划-20260725T220000000Z-AI对话生图总超时系统设置.md)：AI 对话生图整体执行超时改为系统设置，默认 15 分钟并按新任务即时生效。

- [PLAN-20260724T165019636Z](计划-20260724T165019636Z-MetaAPI余额适配审计.md)：已完成 MetaAPI 与 One API 系源码审计，并纳入可由单 API Key 查询的 OpenAI 兼容账单规则；站点登录态不进入自动探测。
- [PLAN-20260724T220000000Z](计划-20260724T220000000Z-AI对话全链路错误可见性.md)：让模型、内部工具、流式、编排和持久化错误在脱敏后实时并持久展示，同时保留日志与会话/Trace 定位。
- [PLAN-20260723T145206511Z](计划-20260723T145206511Z-列表手动刷新完整响应.md)：统一 AI 账户、分组和策略路由列表为手动触发的单接口完整当前页响应，删除前端动态快照补发和未知占位。
- [PLAN-20260723T100300000Z-20260723](计划-20260723T100300000Z-账户路由全生命周期验证.md)：完成 Node 网关从质量/速度选路、异常切号、账户电路到恢复重入调度的全生命周期 Mock 验证；不包含生产流量。

## 按需加载专项（Node 时期专项，已随 2026-09-30 Node 清零收口）

- [PLAN-20260722T232105005Z（授权用量渐进加载）](计划-20260722T232105005Z-授权用量渐进加载.md)：已关闭——2026-09-30 Node 后端清零，Node 实现与待补 PostgreSQL/浏览器证据随之失效；Go 等价路径由 `backend-go/projects/gateway/internal/authz/usage_routes.go` 承载。
- [PLAN-20260722T232105004Z（首页统计渐进加载）](计划-20260722T232105004Z-首页统计渐进加载.md)：已关闭——2026-09-30 Node 后端清零，Node 实现与待补 PostgreSQL/浏览器证据随之失效；Go 等价路径由 `backend-go/projects/gateway/internal/statreads/statreads.go`（usage-overview 端点族）承载。
- [PLAN-20260722T232105007Z（低风险接口收敛）](计划-20260722T232105007Z-低风险接口收敛.md)：已关闭——2026-09-30 Node 后端清零，Node 实现与待补浏览器证据随之失效；Go 等价路径由 `backend-go/projects/gateway/internal/authsys/routes.go` 与 `backend-go/projects/gateway/internal/chat/routes.go` 承载；阶段 E 的 `frontend/src/api/domains/externalIntegrationSources.ts` `updateToken` 死 wrapper 为独立前端清理候选，不阻塞本计划关闭。
- [PLAN-20260722T232105008Z（AI 性能与统计窗口渐进加载）](计划-20260722T232105008Z-AI性能与统计窗口渐进加载.md)：已关闭——2026-09-30 Node 后端清零，Node 实现与待补 PostgreSQL/浏览器证据随之失效；Go 等价路径由 `backend-go/projects/gateway/internal/statreads/statreads.go` 承载；table-monitor 读面已随 2026-10-14 监控表清退整体退场（`backend-go/projects/maintenance/internal/monitoringretirement/retirement.go`）。
- [PLAN-20260722T232105002Z（供应商管理渐进加载）](计划-20260722T232105002Z-供应商管理渐进加载.md)：已关闭——2026-09-30 Node 后端清零，Node 实现与待补 PostgreSQL/浏览器证据随之失效；Go 等价路径由 `backend-go/projects/gateway/internal/providers/routes.go`（/providers/list、/providers/options）承载。
- [PLAN-20260722T232105003Z（模型检查账户选项渐进加载）](计划-20260722T232105003Z-模型检查账户选项渐进加载.md)：已关闭——2026-09-30 Node 后端清零，Node 实现与待补 PostgreSQL/浏览器证据随之失效；Go 等价路径由 `backend-go/projects/gateway/internal/modelcheckowner/http.go`（/account-options）承载。
- [PLAN-20260722T232105006Z（系统设置分区渐进加载）](计划-20260722T232105006Z-系统设置分区渐进加载.md)：已关闭——2026-09-30 Node 后端清零，Node 实现与待补 PostgreSQL/浏览器证据随之失效；Go 等价路径由 `backend-go/projects/gateway/internal/settings/routes.go` 承载。



- [PLAN-20260722T233132000Z](计划-20260722T233132000Z-CodexResponses协议防火墙与会话自愈任务清单.md)：Codex Responses 协议防火墙与会话自愈的配套任务清单——版本化 Responses item contract registry、历史 sanitizer copy-on-write 与重复 ID/禁止字段边界、`store=false` 与未知 item 测试覆盖等逐项勾选；状态：已关闭（Node 归档收口，P0–P2 实现面由 Go gatewaycodex 承载）。
- [PLAN-20260722T185502000Z](计划-20260722T185502000Z-官方可落地多供应商OAuth账户接入任务清单.md)：官方可落地多供应商 OAuth 账户接入任务清单——对应《官方可落地 OAuth 账户接入设计》与 PLAN-20260722T174032816Z，逐项勾选供应商 profile 凭据归一化、前端按供应商区分 OAuth 账户类型与授权按钮、Anthropic Bearer Token OAuth 账户闭环及合并回 `master` 等验收项；状态：已完成（2026-10-19 收口：多供应商 OAuth 矩阵已由 Go 承接，未勾项逐项核对与证据见文内收口注）。
- [PLAN-20260722T174032816Z](计划-20260722T174032816Z-官方可落地多供应商OAuth账户接入.md)：官方可落地多供应商 OAuth 账户接入计划——在隔离 worktree 分支 `codex/oauth-matrix-safe-20260722` 推进多供应商 OAuth 账户接入（前端/后端/存储/网关/测试），配套任务清单见 PLAN-20260722T185502000Z；状态：已完成（2026-10-19 收口：多供应商 OAuth 矩阵已由 Go 承接——gateway `oauthmgmt` 四供应商 plan 与 `/{provider}-oauth`、`/my-{provider}-oauth` 端点族，jobs `oauthrefresh` 保活刷新，前端 `AccountOAuthSection.vue` / `AccountOAuthAuthorizePanel.vue`；原 worktree/分支 `codex/oauth-matrix-safe-20260722` 已删除，隔离施工与"合并回 master"项失去对象，未勾项逐项核对见文内收口注）。
- [PLAN-20260722T160050118Z](计划-20260722T160050118Z-AI账户热质量与精准切号实施.md)：按定稿设计实施账户短窗口热质量、故障单飞、精准切号、墙钟 handoff、受控半开与后台恢复闭环；不包含生产发布。

- [PLAN-20260722T145435019Z](计划-20260722T145435019Z-供应商订阅认证安全扩展.md)：供应商订阅认证安全扩展——基于 CLIProxyAPI 只读审计建立供应商认证方式的安全准入模型，目标不是直接复制订阅账号代理，而是在每种认证已获官方/条款依据后完成独立账户能力闭环；状态：进行中。

- [PLAN-20260722T124946658Z](计划-20260722T124946658Z-网关流式管道重构.md)：网关流式返回侧单管道重构设计；单写路径、双提交边界、能力保全与 Go 可移植；状态：已关闭（Go 流式单管道实现落地，设计被实现吸收）。

- [PLAN-20260722T044808000Z](计划-20260722T044808000Z-代理选项与日志列表渐进加载.md)：代理选项与日志列表渐进加载——全站页面 API 按需加载审计的剩余 P1/P2 项，从最新 master 独立 worktree 实施（分支 `codex/api-progressive-loading-a1-20260721`）；状态：已关闭（2026-09-30 Node 清零，Node/Go opt-in 双轨拆分失效；现行 Go 读路径由 proxyprofiles `/proxies/options` 与 logreads `/operation-logs`、`/my-operation-logs`、`/public-api-logs` 承载，窄投影收敛如需按 Go 现状重新立项）。





- [计划-20260721T155507000Z-账户状态刷新与测试弹窗生命周期.md](计划-20260721T155507000Z-账户状态刷新与测试弹窗生命周期.md)：移除账户列表运行态快照自动轮询，降低账户测试轮询和会话心跳频率，关闭弹窗时取消后台测试，并将测试默认值随列表摘要返回；状态：已完成并随 Node 归档收口（Go 实现承载）。

- [计划-20260720T150651000Z-全系统日志治理.md](计划-20260720T150651000Z-全系统日志治理.md)：统一 Node、Go、worker/DB service 和日志底座的 trace、阶段、失败现场与非阻塞治理，涵盖网关但不限于网关；状态：已关闭（Node 归档收口，Go 日志底座由 `backend-go/shared/platform/processlog` 承载）。
- [计划-20260720T134150000Z-运行日志热路径无损解耦任务清单.md](计划-20260720T134150000Z-运行日志热路径无损解耦任务清单.md)：运行日志热路径无损解耦的任务清单——对应《运行日志热路径无损解耦设计》，逐项验收业务进程只做 JSON Lines 文件追加、ingest-worker 唯一索引 owner、游标在索引 batch 提交后推进、未消费轮转文件清理保护等（全部勾选完成）；对应实施计划（Node 时期文档）已随 docs/superpowers 目录退场删除，git 历史可溯。
- [计划-20260720T111555000Z-全局请求阻塞等待治理.md](计划-20260720T111555000Z-全局请求阻塞等待治理.md)：全局审计并消除用户响应前的重复 Redis/DB/IPC 等待和可后台化旁路，保持授权、重试和状态机正确性。
- [计划-20260719T184255000Z-AI账户状态提示卡片重设计.md](计划-20260719T184255000Z-AI账户状态提示卡片重设计.md)：统一账户状态用户摘要，修正最近/下次检查时间、原因和 traceId，移除内部探针机制噪声；状态：已合入 master 并随 `2c93c70e5` 发布（Node 归档收口）。
- [计划-20260720T181716002Z-供应商认证协议与计价目录扩展.md](计划-20260720T181716002Z-供应商认证协议与计价目录扩展.md)：扩展 xAI、Gemini OAuth / Interactions、Anthropic WIF 非开放边界、模型目录和计价能力；状态：已合入 master 并随 `2c93c70e5` 发布（Node 归档收口），真实上游付费 E2E 未执行保留为独立遗留事项。
- [计划-20260720T181716001Z-AI账户弹窗恢复探活布局.md](计划-20260720T181716001Z-AI账户弹窗恢复探活布局.md)：恢复探活设置收敛为左文右开关单行布局，并补标准帮助图标与说明；状态：已合入 master 并随 `2c93c70e5` 发布（Node 归档收口）。
- [计划-20260722T142226001Z-页面确认去重与Redis快速路径.md](计划-20260722T142226001Z-页面确认去重与Redis快速路径.md)：历史页面确认去重与 Redis 快速路径方案；已由 `PLAN-20260722T123439000Z`（已清理，git 历史可溯） 彻底退场。
- [计划-20260720T181716000Z-余额失败持续调度与人工刷新.md](计划-20260720T181716000Z-余额失败持续调度与人工刷新.md)：余额查询结果不再取消后续周期，自动查询遵守可调用运行态，自有账户始终保留人工刷新入口；状态：已合入 master 并随 `2c93c70e5` 发布（Node 归档收口）。

- [计划-20260722T142226000Z-双层持久缓存统一第一批.md](计划-20260722T142226000Z-双层持久缓存统一第一批.md)：历史双层缓存方案；其中通用 page-data IndexedDB、confirm/revision 与 publisher 已由 `PLAN-20260722T123439000Z`（已清理，git 历史可溯） 退场，独立业务缓存按各自专题维护。




- [计划-20260718T115154000Z-使用记录首屏名称完整性.md](计划-20260718T115154000Z-使用记录首屏名称完整性.md)：修复首屏热列表遗漏账户/API Key/分组名称导致“已删除或未知”，保持纯缓存读取并隔离加速层失败。



- [计划-20260718T092139001Z-后台探针确认软阻断与受控半开.md](计划-20260718T092139001Z-后台探针确认软阻断与受控半开.md)：后台有效探针失败后共享软阻断，全池软阻断时受控半开与有界等待；状态：已关闭（2026-09 复审结论 B：Node 侧本就未接线，Go 按 W6 处置登记）。

- [计划-20260718T092139000Z-历史问题查漏补缺与发布前复查.md](计划-20260718T092139000Z-历史问题查漏补缺与发布前复查.md)：逐条补齐历史会话遗漏，统一账户探针、缓存、网关、后台任务和运维恢复边界；状态：已关闭（Node 归档收口）。

- [计划-20260717T012321000Z-账户状态后台探针唯一确认.md](计划-20260717T012321000Z-账户状态后台探针唯一确认.md)：用户业务请求不改变账户级状态，后台标准探针是临时不可调度的唯一确认来源；状态：已完成（Go 实现承载，gatewayaccounteffects 权威门与 jobs accounthealth 探针面）。




- [计划-20260718T230201011Z-管理接口渐进加载与事件循环治理.md](计划-20260718T230201011Z-管理接口渐进加载与事件循环治理.md)：在不删字段和功能的前提下，让管理主列表优先返回，状态、余额和用量通过真实快照补齐，并完善轮询退避与分段耗时观测。
- [计划-20260718T230201010Z-Redis队列隔离与后台任务降载.md](计划-20260718T230201010Z-Redis队列隔离与后台任务降载.md)：物理隔离 Redis cache/state/queue，使用有界 best-effort 队列、payload 引用和维护任务单飞降低头阻塞。
- [计划-20260718T230201009Z-PostgreSQL去事务与统计降载.md](计划-20260718T230201009Z-PostgreSQL去事务与统计降载.md)：移除普通 PostgreSQL 查询的隐式事务，将分组、授权和统计窗口改为批量与增量刷新。
- [计划-20260718T230201008Z-生产管理端性能优先治理.md](计划-20260718T230201008Z-生产管理端性能优先治理.md)：生产管理端卡顿总治理计划，统筹 PostgreSQL、Redis/worker 和管理接口三个子计划，要求只提速、不删减功能。
- [计划-20260718T230201007Z-页面数据缓存与增量更新.md](计划-20260718T230201007Z-页面数据缓存与增量更新.md)：历史通用页面缓存与增量确认方案；已由 `PLAN-20260722T123439000Z`（已清理，git 历史可溯） 彻底退场，不再作为当前实现依据。
- [计划-20260718T230201006Z-AI账户临时不可调用有界恢复探活.md](计划-20260718T230201006Z-AI账户临时不可调用有界恢复探活.md)：为 AI 账户增加临时不可调用持续探活开关，关闭后只在固定 10 分钟内有限复测，最终失败则转为异常并停止长期探活。
- [计划-20260718T230201005Z-AI账户失败避让与自动恢复收敛.md](计划-20260718T230201005Z-AI账户失败避让与自动恢复收敛.md)：以行为刻画和问题复现为前置，保护协议兼容、确认重试、速度优先与多 Key 等正常内置能力，最小修复非成功清状态和已证明的默认状态断点。
- [计划-20260718T230201004Z-管理接口渐进加载与事件循环治理.md](计划-20260718T230201004Z-管理接口渐进加载与事件循环治理.md)：管理列表先返回可交互主数据，运行态、余额、用量等动态快照与 Provider/Proxy options 并行异步补齐，失败保留最近成功值，并以 DTO、`Server-Timing` 与 DB service queue 指标建立分段耗时观测；状态：已关闭（Node 归档收口；与 PLAN-20260718T230201011Z 同名近似，两份为各自独立的计划文件，本条仅对应 004Z 文件自身，不与 011Z 互代）。
- [计划-20260718T230201003Z-Redis队列隔离与后台任务降载.md](计划-20260718T230201003Z-Redis队列隔离与后台任务降载.md)：高性能模式固定 cache、state、queue 三个独立 Redis 资源与独立连接，审计、日志、用量索引等非核心副作用有界 best-effort，大 payload 先写持久数据目录中的有界引用文件，后台统计与清理入口错峰、单飞、短批次、压力门控；状态：已关闭（Node 归档收口）。
- [计划-20260718T230201002Z-PostgreSQL去事务与统计降载.md](计划-20260718T230201002Z-PostgreSQL去事务与统计降载.md)：普通 PostgreSQL 查询去隐式事务开销，统计写入改为增量、批量、低频且可从使用记录离线重建的后台工作，统计页面继续读取全部现有窗口和汇总字段；状态：已关闭（Node 归档收口）。
- [计划-20260718T230201001Z-生产管理端性能优先治理.md](计划-20260718T230201001Z-生产管理端性能优先治理.md)：生产管理端性能优先治理实施计划——在不删减任何页面、接口、字段、统计、审计、日志或管理操作的前提下消除生产管理页面与 System API 的秒级长尾，统筹 PostgreSQL 去事务、Redis 队列隔离、管理接口渐进加载三个可独立交付子项目；状态：已关闭（Node 生产治理项随归档收口，Go 性能治理由 PLAN-20260918T064119294Z 承接）。
- [计划-20260715T125850001Z-模型目录完整性与视图一致性.md](计划-20260715T125850001Z-模型目录完整性与视图一致性.md)：补齐模型目录字段、供应商事实、默认思考和管理员/普通用户视图一致性。
- [计划-20260711T131649002Z-AI账户上游余额查询实施方案.md](计划-20260711T131649002Z-AI账户上游余额查询实施方案.md)：AI 账户上游余额查询实施方案——物理单 API Key 账户可配置上游余额自动/手动查询并在账户列表安全展示；账户业务表保存启用/配置/下次到期时间，`account_usage_snapshots(kind='relay_balance')` 保存唯一当前结果，`ops-worker` 每分钟按业务索引领取到期账户，手动与自动刷新复用 `background_job_leases` 去重；多 Key 账户允许保存并自动关闭余额查询（2026-07-13 补充）。
- [计划-20260629T035152000Z-存储适配接口收敛-直接调用点清单.md](计划-20260629T035152000Z-存储适配接口收敛-直接调用点清单.md)：存储适配接口收敛直接调用点清单——归属 [PLAN-20260629T035152001Z 存储适配接口收敛](计划-20260629T035152001Z-存储适配接口收敛.md)，由 `pnpm --filter juhe-ai-backend test:storage-adapter-boundary`（Node 时期命令，已随 Node 清零失效）实时扫描生成的行级调用点清单（SQLite 句柄、`DatabaseClient`、PostgreSQL pool/client、Redis Stream queue、cache/runtime state/driver 分支），不手工维护行号。

> 面向 AI 和维护者。
> 这里集中保存阶段计划，以及每次需求的具体计划、执行进度、完成情况、关联文档、验证结果和注意事项。
> 阶段计划用于记录历史阶段范围和完成标准；`计划-*.md` 用于过程管理和需求追踪，不替代架构文档、功能文档或问题记录。
> 独立压测报告、性能分析报告和容量结论统一放入 `docs/reports/`，计划中只保留报告链接和执行状态。

## 1. 目录目标

- 集中放置阶段计划，避免阶段范围散落在 `docs/` 根目录；已完成阶段作为归档保留，当前功能事实以架构和 functions 文档为准。
- 给每个有持续跟踪价值的需求建立稳定时间戳 ID，方便后续回看“当时为什么这样做”。
- 记录需求从方案、拆解、执行、验证到关闭的完整状态。
- 维护需求与架构文档、阶段计划、运行说明、测试验证说明、报告、bug 记录、调研文档之间的关联。
- 避免把独立测试报告正文写进计划目录，计划只记录执行过程、状态和报告链接。
- 避免需求结论散落在对话里，导致后续实现时丢失上下文。

## 2. 阶段计划与需求计划

- 阶段计划：记录阶段目标、范围、里程碑和完成标准；已完成阶段作为历史范围归档，不替代当前架构和功能文档。
- `计划-*.md`：记录阶段或单个需求的执行计划、进度、验证和完成总结，只使用 UTC 毫秒时间戳作为唯一标识。
- 阶段计划可以被多个需求计划引用；单个需求的过程记录不要直接写进阶段计划。

## 3. 什么时候需要建需求计划

建议新建计划：

- 涉及多个模块、多个文件或多阶段执行的需求。
- 影响数据结构、接口、账号调度、网关中转、权限、安全、部署或统计口径的需求。
- 用户明确要求“给方案 / 排计划 / 继续跟进 / 后面实现”的需求。
- 需要先调研、再设计、再实现、再验证的需求。
- 可能跨多次对话才能完成的需求。

可以不建计划：

- 单个错别字、单行文案、一次性小修。
- 不影响项目状态的纯问答。
- 已经有现成计划且只是补充同一需求进度。

## 4. ID 与命名

- 计划完整 ID 统一为 `PLAN-YYYYMMDDTHHmmssSSSZ`，例如 `PLAN-20260722T131530123Z`；不再分配、扫描或递增四位计划序号。
- 时间戳使用计划创建瞬间的 UTC 时间，格式为 `YYYYMMDDTHHmmssSSSZ`，精确到毫秒；生成一次后永久保持不变，后续更新不得改写。
- 时间戳就是计划唯一键。若完整 ID 或目标文件路径已存在，必须重新获取当前 UTC 时间戳后再创建，不得覆盖、复用或回收。
- 创建前必须用 `rg` 检查完整 ID 和目标文件名；索引与正文引用必须写完整 ID，Markdown 链接必须指向带时间戳的完整文件名。
- 除 `README.md` 和 `计划模板.md` 外，`docs/plans/` 下的阶段计划、需求计划和配套任务清单统一命名为 `计划-YYYYMMDDTHHmmssSSSZ-计划名称.md`。
- 历史文件已统一迁移：已有合法毫秒时间戳的文件保留原时间戳；缺少时间戳的文件使用首次入库 UTC 时间补齐，同一秒内按毫秒位确定唯一值。旧 `PLAN-NNNN` 只允许在无法无歧义迁移的历史叙述中作为旧别名保留，不得用于新文件或新引用。
- 同一需求的后续调整继续写在原计划里，不要新建近似重复计划。
- 如果一个需求拆出独立大阶段，可以保留父计划，并在父计划中链接子计划。

推荐目录结构：

```text
docs/plans/
  README.md
  计划模板.md
  计划-20260501T160541000Z-第一阶段计划.md
  计划-20260722T131530123Z-示例需求.md
  计划-20260722T132015456Z-示例任务清单.md
```

## 5. 状态定义

计划状态建议只使用这些值：

- `草稿`：已记录需求，但范围或方案还未确认。
- `待开始`：范围明确，尚未执行。
- `进行中`：正在实现、调研或验证。
- `阻塞`：依赖用户确认、外部资源、环境或上游问题。
- `待验证`：实现完成，等待测试、构建或人工验收。
- `已完成`：实现和必要验证已完成。
- `已关闭`：需求取消、合并到其他计划或不再执行。

任务清单状态建议：

- `[ ]` 未开始
- `[~]` 进行中
- `[x]` 已完成
- `[-]` 取消或不做，并说明原因
- `[!]` 阻塞，并说明阻塞点

## 6. 单个需求计划必须包含什么

每个需求计划至少包含：

- **基本信息**：计划 ID、状态、创建时间、需求来源、负责人或执行者。
- **需求目标**：要解决什么问题，最终交付什么。
- **范围边界**：本次做什么，不做什么。
- **关联文档**：涉及的架构、阶段、调研、运行、bug 或部署文档。
- **执行拆解**：可勾选的任务清单。
- **测试项**：列出必须覆盖的自动化测试、手动验证、回归场景和不适用说明。
- **进度记录**：按日期记录关键进展、决策和剩余事项。
- **验收标准**：什么情况下算完成。
- **验证记录**：跑过哪些命令、做过哪些手动验证、哪些未验证。
- **风险与注意事项**：安全、数据清洗、发布异常处理和后续扩展边界等。
- **完成总结**：最终落地内容、改动位置、验证结果和运维观察边界。

## 7. 测试项要求

每个需求计划必须包含测试项，不能只在完成时写“已验证”或“验证通过”。测试项用于提前明确本次需求要怎么证明可用，验证记录用于填写实际执行结果。

测试项至少按需覆盖：

- **命令类验证**：类型检查、构建、单元测试、接口测试或脚本运行，例如 `pnpm typecheck`、`pnpm build`。
- **功能主流程**：本次新增或修改能力的成功路径，明确入口、操作步骤和预期结果。
- **异常与边界**：必填校验、权限限制、空数据、错误响应、无可用账号、网络失败等关键失败路径。
- **回归场景**：与本次改动相邻的供应商、账户、分组、API Key、网关调度、统计或部署流程。
- **前端体验**：页面文案、空态、加载态、错误提示、表格分页、表单校验和 Ant Design Vue 中文 locale。
- **未覆盖说明**：无法执行或不适用的测试项必须写明原因、风险和后续补测条件。

测试项建议使用表格记录：测试类型、测试项、验证方式 / 命令、预期结果、状态、实际结果或备注。状态建议使用 `未执行`、`已通过`、`未通过`、`不适用`。

## 8. 关联文档规则

- 影响模块边界、数据关系、权限、安全或网关链路：同步链接并更新 `docs/architecture/架构总览.md`。
- 影响阶段范围或交付优先级：同步链接并更新 `docs/plans/` 下对应阶段计划或需求计划；当前功能事实还要同步到架构和 functions 文档。
- 影响运行、构建、部署或验证流程：同步链接并更新 `docs/develop/运行说明.md`、`docs/develop/测试与验证说明.md` 或 `docs/deploy/*`。
- 影响存储 schema 或本地数据清洗：同步链接并更新存储相关文档；运行路径只维护当前 schema，历史结构差异通过离线清洗或重建处理。
- 来自 bug 或修复问题：关联 `docs/bug/*`，必要时补充 bug 记录。
- 来自调研结论：关联对应调研文档，例如 `docs/functions/中转透传机制调研与定位修正.md`。
- 来自压测、性能分析或容量验证：关联对应 `docs/reports/*` 报告；原始 JSON、log、CPU profile 等产物继续引用仓库根目录 `reports/`。

需求计划文档只记录“本次需求怎么推进”。长期稳定结论应沉淀到架构、阶段计划、运行手册或专项调研文档，不要只留在需求计划里。

## 9. 进度维护规则

- 开始执行前，先把计划状态更新为 `进行中`。
- 每完成一个关键阶段，更新任务清单和进度记录。
- 方案发生变化时，在“决策记录”或“进度记录”里写明原因，不要只改最终结论。
- 被阻塞时写清楚阻塞原因、等待对象和下一步动作。
- 完成后必须补充测试项执行结果、验证记录和完成总结，再标记为 `已完成`。
- 需求取消或合并时标记为 `已关闭`，并说明去向。

## 10. 索引维护

新增阶段计划或需求计划后，在本 README 的“计划索引”中补一行。

索引建议按阶段优先或创建时间倒序维护，字段保持简洁：计划 ID、标题、状态、创建时间、关联模块、文档链接。

## 11. 计划索引

> **2026-09-19 状态审计说明**：本表 2026-05 ~ 2026-07 的多数条目主体为 Node 后端（已于 2026-09-05 全量归档）。此类条目的开发线已随归档收口；其"未上线 / 待发布验证"的生产面结果统一由 **go-only 生产切流里程碑**承载（运行态事实以平台配置仓 `apps/juhe-ai` 为准），状态列不再逐条维护。已核实的条目按下列状态表述；未加注的 Node 时代条目按本说明整体理解。Go 能力承接情况以 `docs/functions/` 对应设计为准。当前真实在途：`PLAN-20260918T064119294Z`（改革计划，R3 已提交、R4 在途）、`PLAN-20260904T071852927Z`（Go 迁移审计复核）、生产面统一里程碑（go-only 切流）、J3a 生产启用验收、GLM Coding Responses 档案（方案阶段）、分布式部署（设计就绪未实施）。原"第三方登录生产门禁"（PLAN-20260810T000000000Z，第三方登录与个人委托授权）对应功能已于 2026-09-27 整体下线移除，计划文档已删除，见表内该行下线标注。

> **2026-10-19 快照口径**：本表为截至 2026-10-12（含）计划的快照索引；此后新增计划只登记于本文件顶部的计划条目列表，本表不再逐行追加。

| 计划 ID | 标题 | 状态 | 创建时间 | 关联模块 | 文档 |
| --- | --- | --- | --- | --- | --- |
| PLAN-20261012T033000000Z | 调度偏好独立实体与 API Key 绑定 | 进行中（P1/P2 代码与验证已收口；2026-10-14 媒体工作室退场裁决同步——purpose 词表收窄、存量 studio 行保留 legacy、显式命令 `--apply-studio-retirement` 承接退场；剩余真实库迁移执行待授权） | 2026-10-12 | 前端 / gateway / maintenance / 存储 / 网关运行态 / 文档 | `docs/plans/计划-20261012T033000000Z-调度偏好独立实体与APIKey绑定.md` |
| PLAN-20261011T141004000Z | AI 账户能力域拆分 | 进行中（M2 代码交付并走查通过；独立复审与文档收口进行中，迁移未执行） | 2026-10-11 | 前端 / 后端 / 存储 / 网关（只读适配）/ 文档 | `docs/plans/计划-20261011T141004000Z-AI账户能力域拆分.md` |
| PLAN-20261009T164141912Z | 审查残留五问题修复排期 | 进行中（三批代码修复全部完成，发布与观察顺延待授权） | 2026-10-09 | 发布脚本 / jobs 用量交接 / gateway 生图代理 / gateway OAuth 日志 / 前端认证 / 文档 | `docs/plans/计划-20261009T164141912Z-审查残留五问题修复排期.md` |
| PLAN-20261003T164247971Z | 音频视频模型接入与多供应商扩展 | 已实施完成（2026-10-04 M0-M6 收口，2026-10-05 M7 问答音视频工具收口；真实上游联调遗留） | 2026-10-03 | Go 网关 / jobs / maintenance / 模型目录 / 计费 / 前端 / 文档 | `docs/plans/计划-20261003T164247971Z-音频视频模型接入与多供应商扩展.md` |
| PLAN-20260921T000325644Z | GPT-6 Astra 专项检测探针 | 待验证（探针已实现并测试绿，待平台内接入真实账户端到端验收） | 2026-09-21 | Go 网关 / 模型检测 / 文档 / 验证 | `docs/plans/计划-20260921T000325644Z-GPT6Astra专项检测探针.md` |
| PLAN-20260920T160000384Z | 模型检测题库自定义测试阶段 | 待验证（代码实施完成，待隔离实例人工验收） | 2026-09-20 | 前端 / Go 网关 / 检测管线 / 定时调度 / 存储 / 文档 / 验证 | `docs/plans/计划-20260920T160000384Z-模型检测题库自定义测试阶段.md` |
| PLAN-20260904T071852927Z | 已提交 Go 迁移功能审计与缺陷修复 | 进行中（M08 及以前历史迁移逐项复核；M09/M09b 与未提交迁移排除） | 2026-09-04 | Go 迁移 / Node 行为对照 / BUG 记录 / 定向测试 / 复审 | `docs/plans/计划-20260904T071852927Z-已提交Go迁移功能审计与缺陷修复.md` |
| PLAN-20260821T004304961Z | J3a 代理延迟检测 L2 实现 | Go 独占执行/投影完成；生产未启用，schema/权限、Secret alias、容量、owner handoff 与回滚待验收 | 2026-08-21 | Go jobs / Go result projector / 代理 / SQLite / PostgreSQL | `docs/plans/计划-20260821T004304961Z-J3a代理延迟检测L2实现.md` |
| PLAN-20260821T182741627Z | J3a 代理延迟检测 L3-PG smoke | required smoke 与 Node 子进程→Go handler manual 互操作已通过；独立 jobs 二进制、生产/active-path-zero 未完成 | 2026-08-21 | Go jobs / PostgreSQL / PgBouncer / 权限 / 事务 / 验证 | `docs/plans/计划-20260821T182741627Z-J3a代理延迟检测L3-PG smoke.md` |
| PLAN-20260820T235441488Z | J3 后台任务 L1 语义冻结 | 已完成（仅文档冻结） | 2026-08-21 | 后台任务 / Node->Go 迁移 / 代理延迟 / 模型检测 / 质量检查 / SQLite / PostgreSQL / 文档 | `docs/plans/计划-20260820T235441488Z-J3后台任务L1语义冻结.md` |
| PLAN-20260810T000000000Z | 第三方登录与个人委托授权 | 已下线（该功能已于 2026-09-27 整体下线移除，计划文档已删除） | 2026-08-10 | Node / Vue / OAuth 2.1 / OIDC / 个人委托 API / 用户请求限制 | 无（原计划文档已删除） |
| PLAN-20260729T094521796Z | 使用记录 PostgreSQL 死锁修复 | 已完成（Go 实现承载：usagewriter 先稳定预锁账户行再写使用记录；Node 侧随归档收口） | 2026-07-29 | Node 后端 / Usage worker / Redis Stream / PostgreSQL / accounts | `docs/plans/计划-20260729T094521796Z-使用记录PostgreSQL死锁修复.md` |
| PLAN-20260729T071220373Z | AI 账户余额探测与刷新闭环修复 | 已完成（本地验证完成） | 2026-07-29 | Node 后端 / AI 账户 / ops-worker / 余额快照 / 前端展示 / PostgreSQL | `docs/plans/计划-20260729T071220373Z-AI账户余额探测与刷新闭环修复.md` |
| PLAN-20260727T102554847Z | Codex 流式中断重试与失败账号避让修复 | 已完成并随 Node 归档收口（Go 实现承载） | 2026-07-27 | Node 网关 / Responses SSE / Codex turn / Redis / 审计 / 验证 | `docs/plans/计划-20260727T102554847Z-Codex流式中断重试与失败账号避让修复.md` |
| PLAN-20260723T160339731Z | 账户错误作用域与重试选择验证 | 已完成 | 2026-07-23 | Node 网关 / AI 账户 / 多 Key / 电路 / 重试 / Redis / PostgreSQL / 文档 / 验证 | `docs/plans/计划-20260723T160339731Z-账户错误作用域与重试选择验证.md` |
| PLAN-20260725T085700550Z | AI 健康监控 | 已完成并随 Node 归档收口（Go 实现承载：statreads/aihealth.go + 前端 ai-health 视图） | 2026-07-25 | 账户健康检查 / stats-worker / 管理 API / 前端列表 | `docs/plans/计划-20260725T085700550Z-AI健康监控.md` |
| PLAN-20260725T190000000Z | AI 问答命令与生图操作收敛 | 已完成（Go 与 Vue 实现承载，以 AI 问答设计为准）| 2026-07-25 | AI 问答 / 命令菜单 / 生图 / 剪贴板 / 前端 | `docs/plans/计划-20260725T190000000Z-AI问答命令与生图操作收敛.md` |
| PLAN-20260725T180000000Z | AI 对话生成参数能力矩阵 | 已完成（Go 与 Vue 实现承载，以 AI 问答设计为准）| 2026-07-25 | AI 问答 / 模型能力 / 协议参数 / Node / Vue | `docs/plans/计划-20260725T180000000Z-AI对话生成参数能力矩阵.md` |
| PLAN-20260724T165019636Z | MetaAPI 余额适配审计 | 已完成 / 待真实上游验证 | 2026-07-24 | AI 账户 / 上游余额查询 / API Key 凭据 / 适配器 / 验证 | `docs/plans/计划-20260724T165019636Z-MetaAPI余额适配审计.md` |
| PLAN-20260723T050000000Z | Codex Responses 协议防火墙与会话自愈 | 已关闭（Node 归档收口；P0–P2 防火墙实现面由 Go gatewaycodex/gatewayresponse 承载，P3 与发布节验收对象随清零失效） | 2026-07-23 | 网关 / Responses / 协议转换 / AI 账户 / 使用记录 / 审计 / SQLite / PostgreSQL / Redis / 前端 / 文档 / 验证 | `docs/plans/计划-20260723T050000000Z-CodexResponses协议防火墙与会话自愈.md` |
| PLAN-20260722T123927000Z | Go 持久化记录异步派发与有界致命输出 | 已完成并推送 master，未上线 | 2026-07-22 | Go HTTP / Asynq / 记录派发 / fatal 诊断 | `docs/plans/计划-20260722T123927000Z-Go持久化记录异步派发与有界致命输出.md` |
| PLAN-20260722T124946658Z | 网关流式管道重构设计 | 已关闭（Go 流式单管道实现落地，设计被实现吸收）| 2026-07-22 | 网关 / 流式管道 / 响应检查 / 重试 / Go 迁移准备 | `docs/plans/计划-20260722T124946658Z-网关流式管道重构.md` |
| PLAN-20260721T155507000Z | 账户状态刷新与测试弹窗生命周期 | 已完成并随 Node 归档收口（Go 实现承载：列表 DTO 返回测试默认两字段，前端测试弹窗直接取用） | 2026-07-21 | 前端 / 账户测试 / Go 管理账户列表 | `docs/plans/计划-20260721T155507000Z-账户状态刷新与测试弹窗生命周期.md` |
| PLAN-20260720T150651000Z | 全系统日志治理 | 已关闭（Node 归档收口；Go 日志底座由 `backend-go/shared/platform/processlog` 承载） | 2026-07-20 | Node / Go / worker / DB service / 网关 / runtime-log file spool / PostgreSQL / 其他 Redis 事实队列 | `docs/plans/计划-20260720T150651000Z-全系统日志治理.md` |
| PLAN-20260720T111555000Z | 全局请求阻塞等待治理 | 已关闭（Node 归档收口）| 2026-07-20 | 网关 / Redis / DB service / 审计 / usage / 管理接口 / 部署 | `docs/plans/计划-20260720T111555000Z-全局请求阻塞等待治理.md` |
| PLAN-20260720T181716002Z | 供应商认证协议与计价目录扩展 | 已合入 master 并随 `2c93c70e5` 发布（Node 归档收口）；真实上游付费 E2E 未执行保留为独立遗留事项 | 2026-07-18 | OAuth / 供应商 / 协议 / 模型目录 / 计价 | `docs/plans/计划-20260720T181716002Z-供应商认证协议与计价目录扩展.md` |
| PLAN-20260720T181716001Z | AI 账户弹窗恢复探活布局 | 已合入 master 并随 `2c93c70e5` 发布（Node 归档收口） | 2026-07-18 | AI 账户 / 高级配置 / 前端 | `docs/plans/计划-20260720T181716001Z-AI账户弹窗恢复探活布局.md` |
| PLAN-20260722T142226001Z | 页面确认去重与 Redis 快速路径 | 已由 PLAN-20260722T123439000Z（已清理，git 历史可溯） 退场 | 2026-07-18 | 页面缓存 / 前端生命周期 / Redis / System API | `docs/plans/计划-20260722T142226001Z-页面确认去重与Redis快速路径.md` |
| PLAN-20260720T181716000Z | 余额失败持续调度与人工刷新 | 已合入 master 并随 `2c93c70e5` 发布（Node 归档收口） | 2026-07-18 | AI 账户 / 余额查询 / worker / 运行态 | `docs/plans/计划-20260720T181716000Z-余额失败持续调度与人工刷新.md` |
| PLAN-20260722T142226000Z | 双层持久缓存统一第一批 | page-data 部分已由 PLAN-20260722T123439000Z（已清理，git 历史可溯） 退场 | 2026-07-18 | 前端 / IndexedDB / System API / Node / Redis / 模型 / 下拉 / 统计 | `docs/plans/计划-20260722T142226000Z-双层持久缓存统一第一批.md` |
| PLAN-20260718T115154000Z | 使用记录首屏名称完整性 | 已验证 | 2026-07-18 | 使用记录 / 热列表 / 名称投影 / 缓存 | `docs/plans/计划-20260718T115154000Z-使用记录首屏名称完整性.md` |
| PLAN-20260718T092139001Z | 后台探针确认软阻断与受控半开 | 已关闭（2026-09 复审结论 B：Node 侧本就未接线；Go 按 W6 处置登记——死代码群已整簇删除，个别 cmd 测试直接引用的写面符号注记保留，见 PLAN-20260919T000723744Z）| 2026-07-17 | 网关 / 后台探针 / 运行态 / Redis | `docs/plans/计划-20260718T092139001Z-后台探针确认软阻断与受控半开.md` |
| PLAN-20260718T092139000Z | 历史问题查漏补缺与发布前复查 | 已关闭（Node 归档收口）| 2026-07-17 | 账户探针 / 缓存 / 网关 / 后台任务 / 运维 | `docs/plans/计划-20260718T092139000Z-历史问题查漏补缺与发布前复查.md` |
| PLAN-20260716T194332000Z | 多阶段运行稳定性与管理端治理总计划 | 已关闭（Node 归档收口）| 2026-07-17 | 后台任务 / 系统指标 / 网关 / 性能 / 页面缓存 / 发布 | `docs/plans/计划-20260716T194332000Z-多阶段运行稳定性与管理端治理总计划.md` |
| PLAN-20260713T150309000Z | AI 问答上下文与多模态降负 | 已完成（含 Prompt Cache 真实命中验证） | 2026-07-13 | AI 问答 / 上下文 / 图片资产 / Responses / Prompt Cache / 账户亲和 / usage / worker / 前端 | `docs/plans/计划-20260713T150309000Z-AI问答上下文与多模态降负.md` |
| PLAN-20260712T150603000Z | AI 问答编辑器与模型工具 | 已完成 | 2026-07-12 | AI 问答 / Tiptap / Responses / 原生工具 / 多模态输入 / 前端 | `docs/plans/计划-20260712T150603000Z-AI问答编辑器与模型工具.md` |
| PLAN-20260715T125850001Z | 模型目录完整性与视图一致性 | 已上线 | 2026-07-16 | 模型目录 / Node / Go / 前端 / 权限 / 计价 | `docs/plans/计划-20260715T125850001Z-模型目录完整性与视图一致性.md` |
| PLAN-20260718T230201011Z | 管理接口渐进加载与事件循环治理 | 已关闭（同上）| 2026-07-16 | 前端 / System API / DB service / 动态快照 / 可观测性 | `docs/plans/计划-20260718T230201011Z-管理接口渐进加载与事件循环治理.md` |
| PLAN-20260718T230201010Z | Redis 队列隔离与后台任务降载 | 已关闭（同上）| 2026-07-16 | Redis / Redis Streams / worker / 维护任务 / 部署 | `docs/plans/计划-20260718T230201010Z-Redis队列隔离与后台任务降载.md` |
| PLAN-20260718T230201009Z | PostgreSQL 去事务与统计降载 | 已关闭（同上）| 2026-07-16 | PostgreSQL / PgBouncer / stats-worker / 统计窗口 / 额度 | `docs/plans/计划-20260718T230201009Z-PostgreSQL去事务与统计降载.md` |
| PLAN-20260718T230201008Z | 生产管理端性能优先治理 | 已关闭（Node 生产治理项随归档收口，Go 性能治理由 PLAN-20260918T064119294Z 承接）| 2026-07-16 | 管理端 / PostgreSQL / Redis / worker / 前端 / 压测 | `docs/plans/计划-20260718T230201008Z-生产管理端性能优先治理.md` |
| PLAN-20260718T230201007Z | 页面数据缓存与增量更新 | 已由 PLAN-20260722T123439000Z（已清理，git 历史可溯） 退场 | 2026-07-16 | 前端 / System API / Node / Go / Redis / SQLite / PostgreSQL / worker / 全部页面 | `docs/plans/计划-20260718T230201007Z-页面数据缓存与增量更新.md` |
| PLAN-20260718T230201006Z | AI 账户临时不可调用有界恢复探活 | 已完成（Go temporaryUnavailableContinuousProbeEnabled 落地）| 2026-07-16 | AI 账户 / 高级配置 / ops-worker / 冷却复测 / 存储 / 前端 | `docs/plans/计划-20260718T230201006Z-AI账户临时不可调用有界恢复探活.md` |
| PLAN-20260718T230201005Z | AI 账户失败避让与默认控制流保护性收敛 | 已关闭（Go 失败避让体系承接，见 PLAN-20260918T142845703Z 复审）| 2026-07-16 | 后端 / 网关 / AI 账户 / 运行态探针 / 请求重试 / 多 Key / OAuth / Redis / 文档 / 验证 | `docs/plans/计划-20260718T230201005Z-AI账户失败避让与自动恢复收敛.md` |
| PLAN-20260718T230201000Z | AI 账户运行状态展示收敛 | 已关闭（Node 归档收口）| 2026-07-16 | AI 账户 / 网关运行态 / DB service 运行态快照 / 前端账户列表 / 文档 / 验证 | `docs/plans/计划-20260718T230201000Z-AI账户运行状态展示收敛.md` |
| PLAN-20260715T101708000Z | 模型目录校准与自定义模型配置复制 | 进行中 | 2026-07-15 | 模型目录 / 自定义模型 / 配置复制 / 上下文 / 计价 / 前端 | `docs/plans/计划-20260715T101708000Z-模型目录校准与自定义模型配置复制.md` |
| PLAN-20260713T185004000Z | 模型指纹与 Token 用量可信度检测 | 已完成（Go 模型检测深度探针落地）| 2026-07-13 | 模型检测 / GPT-5.6 / usage 诚信 / ingest-worker / stats-worker / 前端 | `docs/plans/计划-20260713T185004000Z-模型指纹与Token用量可信度检测.md` |
| PLAN-20260711T204120000Z | 后台探针与快速模式高并发保护 | 已完成（J1 探活、速度优先与高并发分组落地）| 2026-07-12 | AI 账户 / ops-worker / 高并发分组 / 普通路由速度优先 / 额度 / 网关 / 验证 | `docs/plans/计划-20260711T204120000Z-后台探针与快速模式高并发保护.md` |
| PLAN-20260711T131649000Z | 计费可追溯、上游桶所有者隔离与 Codex attestation | 已完成，待提交评审 | 2026-07-11 | 网关 usage / 使用记录 / 模型计费 / 上游桶运行态 / 调度排序 / Codex OAuth / 文档 / 验证 | `docs/plans/计划-20260711T131649000Z-计费可追溯与上游桶所有者隔离.md` |
| PLAN-20260710T235421002Z | AI 账户批量编辑 | 已完成（Go 实现承载，批量编辑落地）| 2026-07-11 | 前端 / 后端 / 存储 / AI 账户 / 权限 / 操作日志 / 缓存 / 后台健康检查 / 文档 / 验证 | `docs/plans/计划-20260710T235421002Z-AI账户批量编辑.md` |
| PLAN-20260710T235421001Z | AI 账户检查模型与人工测试解耦 | 已完成（Go 实现承载，test-options 契约落地）| 2026-07-11 | 前端 / 后端 / 存储 / AI 账户 / 模型目录 / 后台 worker / 网关运行态 / API Key 恢复 / 导入导出 / 文档 / 验证 | `docs/plans/计划-20260710T235421001Z-AI账户检查模型与人工测试解耦.md` |
| PLAN-20260710T235421000Z | GPT 服务等级与思考级别覆盖 | 已完成（Go 实现承载，见 GPT 请求服务等级与思考级别覆盖设计）| 2026-07-10 | 前端 / 后端 / 存储 / 网关 / GPT 供应商 / 模型目录 / Codex 兼容 / 审计 / 文档 / 验证 | `docs/plans/计划-20260710T235421000Z-GPT服务等级与思考级别覆盖.md` |
| PLAN-20260629T035152001Z | 存储适配接口收敛 | 已关闭（Node 过渡期终结）| 2026-06-29 | 后端 / 存储 / DB service / 网关 / 缓存 / Redis / PostgreSQL / SQLite / 队列 / 文档 / 验证 | `docs/plans/计划-20260629T035152001Z-存储适配接口收敛.md` |
| PLAN-20260626T000630000Z | PostgreSQL 与 Redis 高性能模式 | 已关闭（Node 过渡期终结；Go 双模式存储为现行事实）| 2026-06-25 | 后端 / 存储 / DB service / 后台 worker / 网关 / 缓存 / Redis / PostgreSQL / Docker 部署 / 迁移 / 文档 / 验证 | `docs/plans/计划-20260626T000630000Z-PostgreSQL与Redis高性能模式.md` |
| PLAN-20260624T140906001Z | OpenAI 托管工具运行时适配 | 已完成并随 Node 归档收口（原 Go 实现承载：openaicompatbridge hostedtoolregistry/computeradapter + openaicompatstorage codeinterpreter；相关包已于 2026-12-03 退役删除） | 2026-06-24 | 后端 / 网关 / Anthropic bridge / OpenAI hosted tools / code execution / computer use / 文档 / 验证；MCP 固定 guidance，不做服务端 runtime | `docs/plans/计划-20260624T140906001Z-OpenAI托管工具运行时适配.md` |
| PLAN-20260624T140906000Z | 协议互转矩阵与模型映射约束 | 已完成（桥接白名单落地）| 2026-06-24 | 前端 / 后端 / 网关 / 模型映射 / 协议桥接 / Mock AI / 真实联调 / 文档 / 验证 | `docs/plans/计划-20260624T140906000Z-协议互转矩阵与模型映射约束.md` |
| PLAN-20260624T070513003Z | Responses 图像生成本地 Provider 桥接 | 已完成并随 Node 归档收口（外接 provider 方案 2026-07-24 退出运行时；原 Go 实现承载：openaicompatstorage/imagegeneration.go 回调网关自身 /v1/images/generations；相关包已于 2026-12-03 退役删除） | 2026-06-24 | 后端 / 网关 / Anthropic bridge / Responses / 图像生成 / 权限 / 审计 / 文档 / 验证 | `docs/plans/计划-20260624T070513003Z-Responses图像生成本地Provider桥接.md` |
| PLAN-20260624T070513001Z | OpenAI 到 Anthropic 高兼容桥接增强 | 已完成并随 Node 归档收口（原 Go 实现承载：openaicompatbridge openai→anthropic 请求/响应转换矩阵；相关包已于 2026-12-03 退役删除） | 2026-06-24 | 后端 / 网关 / 供应商驱动 / 模型映射 / Responses 状态 / 工具 / 审计 / 文档 / 验证 | `docs/plans/计划-20260624T070513001Z-OpenAI到Anthropic高兼容桥接增强.md` |
| PLAN-20260623T122020000Z | 后台 Worker 三角色收敛 | 已完成 | 2026-06-23 | 后端 / 后台任务 / 统计 / 系统监控 / SQLite / 前端统计页 / 文档 / 验证 | `docs/plans/计划-20260623T122020000Z-后台Worker三角色收敛.md` |
| PLAN-20260623T020406000Z | DeepSeek 与 GLM Claude Code 兼容接入 | 已完成（Go 实现承载，GLM 与 DeepSeek 兼容档案落地）| 2026-06-23 | 前端 / 后端 / 存储 / 网关 / 供应商驱动 / 导入导出 / 使用记录 / 文档 / 验证 | `docs/plans/计划-20260623T020406000Z-DeepSeek与GLM-ClaudeCode兼容接入.md` |
| PHASE-1 | 系统账户权限与 OpenAI 接入 | 已归档 | 2026-05-04 | 全局 / 前端 / 后端 / 存储 / 网关 / 文档 | `docs/plans/计划-20260501T160541000Z-第一阶段计划.md` |
| PLAN-20260621T115616001Z | DeepSeek 供应商接入 | 已完成（Go 实现承载，profile_deepseek 系列落地）| 2026-06-20 | 前端 / 后端 / 存储 / 网关 / 供应商驱动 / 模型目录 / 使用记录 / 统计 / 审计 / 文档 / 验证 | `docs/plans/计划-20260621T115616001Z-DeepSeek供应商接入.md` |
| PLAN-20260619T075432000Z | 供应商驱动化分层重构 | 已完成（ProtocolDriver 与 ProviderDriver 分层落地）| 2026-06-19 | 后端 / 前端 / 存储 / 网关 / 模型目录 / 使用记录 / 文档 / 验证 | `docs/plans/计划-20260619T075432000Z-供应商驱动化分层重构.md` |
| PLAN-20260613T173757001Z | 测试与探测任务并发取消治理 | 已关闭 / 被 PLAN-0084、PLAN-0085 取代 | 2026-06-13 | 历史账号测试 session / 批量测试 / 探测任务治理 | `docs/plans/计划-20260613T173757001Z-测试与探测任务并发取消治理.md` |
| PLAN-20260613T173757000Z | 后台 Worker 轻量拆分与任务租约 | 已关闭（Node 归档收口；Go 由 jobsched 与 jobregistry 承接）| 2026-06-13 | 后端 / 后台任务 / 统计 / 系统监控 / SQLite / 部署 / 文档 / 验证 | `docs/plans/计划-20260613T173757000Z-后台Worker轻量拆分与任务租约.md` |
| PLAN-20260611T144359000Z | 模型路由与跨供应商 API Key | 已关闭（由混合供应商账户与模型映射设计取代）| 2026-06-11 | 前端 / 后端 / 存储 / 网关 / 模型目录 / API Key / 文档 / 验证 | `docs/plans/计划-20260611T144359000Z-模型路由与跨供应商APIKey.md` |
| PLAN-20260604T163617002Z | 分布式部署与用户分片 | 待开始 | 2026-06-04 | 后端 / 存储 / 网关 / 后台任务 / 统计 / 审计 / 安全 / 前端 / 部署 / 文档 / 验证 | `docs/plans/计划-20260604T163617002Z-分布式部署与用户分片.md` |
| PLAN-20260528T165837000Z | IP 统计与封禁 | 已完成 | 2026-05-29 | 前端 / 后端 / 存储 / 网关 / 后台任务 / 统计 / 系统运维 / 文档 / 验证 | `docs/plans/计划-20260528T165837000Z-IP统计与封禁.md` |
| PLAN-20260523T183315000Z | 数据集库分片写入 | 已完成（usage shard 分片写入落地）| 2026-05-24 | 后端 / 存储 / 网关 / 后台任务 / 统计 / 使用记录 / 表监控 / 部署 / 文档 / 验证 | `docs/plans/计划-20260523T183315000Z-数据集库分片写入.md` |
| PLAN-20260521T180306000Z | 高并发分组调度 | 已完成（Go 实现承载：group_type high_concurrency 与 scheduling_policy_json 调度策略落地；后续口径见 PLAN-20260711T204120000Z） | 2026-05-22 | 分组 / AI 账户 / API Key / 网关 / 调度运行态 / 文档 / 验证 | `docs/plans/计划-20260521T180306000Z-高并发分组调度.md` |
| PLAN-20260516T155033000Z | 菜单切换性能治理 | 已完成（前端实现承载：路由 chunk 懒加载、AppLayout 预取与 DeferredRender 延迟渲染在现行前端保留） | 2026-05-16 | 前端 / 统计 / 日志 / 账号 / 文档 / 验证 | `docs/plans/计划-20260516T155033000Z-菜单切换性能治理.md` |
| PLAN-20260511T032101001Z | AI 性能监控 | 已完成（Go 实现承载：statreads /ai-performance 端点族） | 2026-05-11 | 前端 / 后端 / 存储 / 统计 / 权限 / 文档 / 验证 | `docs/plans/计划-20260511T032101001Z-AI性能监控.md` |
| PLAN-20260510T075634000Z | 幂等与唯一约束 | 已完成（Go 实现承载：kernel/dedupe.go MutationGuardMiddleware mirrors mutationGuard） | 2026-05-10 | 前端 / 后端 / 存储 / 权限 / 安全 / 操作日志 / 文档 | `docs/plans/计划-20260510T075634000Z-幂等与唯一约束.md` |

历史旧方案不再作为当前事实入口：迁移前别名 `PLAN-0002` 的账户 / 分组分散授权方案已被 `PLAN-20260504T173500000Z` 系统团队与统一授权新版取代，旧文件已删除，当前实现和后续维护只参考统一授权模型。迁移前别名 `PLAN-0046` 的多账户批量测试、用户级全局测试 session 和人工测试承担状态恢复等正文可以作为历史记录保留，但当前账户检查模型、人工测试和批量编辑事实分别以 `PLAN-20260710T235421001Z`、`PLAN-20260710T235421002Z` 及对应 functions 设计为准。`PLAN-0039` 和 `PLAN-0042` 只表示迁移前未落文件的历史别名；所有 `PLAN-NNNN` 均不得用于新文件或新引用。（已清理，git 历史可溯）

## 12. 写作注意事项

- 写事实和决策，不写模糊口号。
- 每个任务要能判断完成或未完成。
- 不把敏感凭据、真实 token、用户隐私或完整上游错误敏感内容写入计划。
- 不把临时方案伪装成长期架构；长期结论必须同步到对应长期文档。
- 不把计划写成流水账，重点记录影响后续维护的关键变化。
- 文件路径、命令、字段名和接口名使用反引号，方便搜索。
- [计划-20260722T232105000Z-响应检查策略渐进加载.md](计划-20260722T232105000Z-响应检查策略渐进加载.md)：Node/Vue 响应策略列表、详情与 options 分层加载，保留权限和写接口契约。已关闭——2026-09-30 Node 后端清零，Node 实现与待补 PostgreSQL/浏览器证据随之失效；Go 等价路径由 `backend-go/projects/gateway/internal/policyreads/inspection_http.go`（list/provider-options/detail 三端点）承载。
- [计划-20260722T232105001Z-策略路由计数与预览渐进加载.md](计划-20260722T232105001Z-策略路由计数与预览渐进加载.md)：Node/Vue 策略路由列表与计数快照分层加载，保留权限和空值语义。已关闭——2026-09-30 Node 后端清零，Node 实现与待补 PostgreSQL/浏览器证据随之失效；Go 等价路径由 `backend-go/projects/gateway/internal/routestrategies/core.go`（分页列表读路径并入绑定快照，无独立 list-snapshot 端点，传输形态有差异）承载。
- [计划-20260722T232105002Z-供应商管理渐进加载.md](计划-20260722T232105002Z-供应商管理渐进加载.md)：供应商列表保留首屏字段，默认档案摘要按需批量读取。
- [计划-20260722T232105003Z-模型检查账户选项渐进加载.md](计划-20260722T232105003Z-模型检查账户选项渐进加载.md)：模型检查账户 options 按专用投影和权限范围加载。
- [计划-20260722T232105004Z-首页统计渐进加载.md](计划-20260722T232105004Z-首页统计渐进加载.md)：首页统计 summary 与趋势、模型、错误窗口按需加载。
- [计划-20260722T232105005Z-授权用量渐进加载.md](计划-20260722T232105005Z-授权用量渐进加载.md)：授权团队/用户 rows 与 summary 分层加载并隔离分页。
- [计划-20260722T232105006Z-系统设置分区渐进加载.md](计划-20260722T232105006Z-系统设置分区渐进加载.md)：系统设置按 section 延迟读取，保留权限和写入契约。
- [计划-20260722T232105007Z-低风险接口收敛.md](计划-20260722T232105007Z-低风险接口收敛.md)：收敛无调用包装和未注册轻量回归。
- [计划-20260722T232105008Z-AI性能与统计窗口渐进加载.md](计划-20260722T232105008Z-AI性能与统计窗口渐进加载.md)：AI 性能按账户追加序列，统计窗口移除强制刷新。
