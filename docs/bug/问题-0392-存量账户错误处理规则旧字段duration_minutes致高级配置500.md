# BUG-0392 存量账户错误处理规则旧字段 duration_minutes 致高级配置 500（生产 4 账户数据修复，原 T406）

## 基本信息

- 编号：BUG-0392
- 状态：已修复（2026-12-18 生产存量数据修复；无代码/契约/配置/部署变更）
- 严重程度：P2（管理面高级配置读取 500，阻断 4 个存量账户的编辑弹窗加载；未影响网关正常请求链路）
- 发现时间：2026-12-18
- 发现方式：用户反馈「服务器内部错误」+ 生产日志/全量凭据扫描取证
- 模块：gateway `accounts`（advanced 读面 / 错误处理策略规则严格校验）↔ 生产存量数据（4 行）
- 关联 bug：原 T406（已随修复完成删除）；初始旧字段来源 `cd6aca49d`、规则级时长删除 `0a135e9e5`；类似纯数据修复先例 [BUG-0366](问题-0366-编辑BaseURL只写凭据不写连接行致域名迁移半生效与存量9账户修复.md)；后续观察待办 [T408](../待办与阻塞事项.md#t408)。
- 责任人：胡安民

## 问题概述

- 现象：生产管理面打开账户 `acc_1779418248388_74d73951`（asxs）的编辑弹窗「加载高级配置」时，`GET /__aisys__/api/accounts/{id}/advanced` 返回 HTTP 500 `{"message":"服务器内部错误"}`；gateway 日志 ERROR `accounts m11 slice internal error`，原始错误 `第 1 条错误处理策略规则包含不支持字段：duration_minutes`。
- 期望：4 个历史账户的高级配置读取返回 200，规则按现行契约被正确解析。
- 实际：账户凭据 `error_handling_rules` 仍为 2026-05 初版默认预置旧字段形态（含 `duration_minutes`）；当前读面与运行时读取均严格按白名单校验，不兼容旧字段，读面错误经 `writeM11ReadError` 统一渲染为 HTTP 500。
- 影响范围：生产全量 1341 个账户（active 1257 / deleted 84）解密扫描，仅 4 个账户异常（均 `connection_driver_code=gpt`、`protocol_face=responses`、`status=error`、`schedulable=0`、`config_revision=1`、`created_at` 2026-05-22..25）：
  - `acc_1779418248388_74d73951`（asxs）
  - `acc_1779418642301_3883e8db`（codex2api）
  - `acc_1779552865278_4192ed98`（dmx）
  - `acc_1779729023819_f982fd5d`（Tttt）
  每个账户 5 条规则均 `action=temp_unschedulable`，各含旧字段 `duration_minutes`（10/10/10/10/5），与初始提交 `cd6aca49d` 前端默认预置一致；`account_families` 无家庭副本，无授权实例引用。

## 复现步骤

1. 生产 `docker logs --since 168h juhe-ai-go-gateway` 仅 `/__aisys__/api/accounts/acc_1779418248388_74d73951/advanced` 出现 3 次 500（2026-12-18 22:13:51/22:13:57/22:14:22 CST），ERROR `accounts m11 slice internal error` 原始错误 `第 1 条错误处理策略规则包含不支持字段：duration_minutes`。
2. 解密账户 `credentials_encrypted`，`error_handling_rules` 每条形如 `{"duration_minutes":10,...}`，无 `duration_hours`/`reset_strategy`。
3. 调用 `effectiveAccountErrorHandlingRules` 严格校验（白名单不含 `duration_minutes`）即返回上述错误；`writeM11ReadError` 将其映射为 HTTP 500「服务器内部错误」。

## 环境信息

- 分支 / 版本：master；生产 v2026.12.18-4（commit `4359f5a7d`，schemaRevision 49）。
- 数据状态：1341 账户中 4 个受影响；4 行均未软删、无授权实例、检查模型非空、`config_revision=1`、`updated_at=2026-10-24T07:42:49.714Z`、各有 1 条 `group_accounts` 绑定。
- 是否稳定复现：是（4/4 读面与运行时规则读取均失败；修复前生产只读库调用真实 handler 4/4 返回 500）。

## 根因分析

- 表象：高级配置接口统一 500「服务器内部错误」。
- 真实根因：**存量数据字段形态落后于现行严格契约，且历史数据无回填迁移**。4 个账户凭据中的 `error_handling_rules` 保留了 2026-05 初版前端默认预置的 `temp_unschedulable` 规则字段 `duration_minutes`；初版中 `duration_minutes` 属 `temp_unschedulable`、`duration_hours` 属 `rate_limited` 两字段并存，后续版本 `0a135e9e5` 删除了 `temp_unschedulable` 的规则级 `duration_minutes`（`rate_limited` 的 `duration_hours` 仍在现行白名单），maintenance 迁移包内无旧字段回填迁移（`rg` 无命中）；4 账户 `config_revision=1` 说明迁入 Go 后从未成功编辑写回。
- 为什么读面报错：`normalizeAccountErrorHandlingRules` / `normalizeAccountErrorHandlingRule`（`backend-go/projects/gateway/internal/accounts/error_policy.go:16-147`）字段白名单仅含 `enabled/name/priority/status_codes/error_codes/error_types/keywords/action/reset_strategy/duration_hours/daily_reset_hour/weekly_reset_day/weekly_reset_hour/description`，不含 `duration_minutes`；`effectiveAccountErrorHandlingRules` 复用该严格校验；任意规则错误经 `writeM11ReadError` 统一映射 500。
- 为什么运行时会受影响：`cmd/juhe-ai-gateway/chain_error_policy.go:496-623` 的 `accountErrorHandlingRulesRead` 与 `accountErrorHandlingRuleRead` 镜像同一严格白名单；`Decide` 读取错误经 `chain_ports.go:449-452` 上抛，若这些账户恢复可调度后命中上游非 2xx 将产生同源错误。

## 修复方案

- 修改点：**纯生产存量数据修复，无代码/契约/配置/部署/前端变更，无容器重启**。用户经选择确认采用「删除旧字段，保留动作」：4 行各 5 条规则逐一删除 `duration_minutes` 键（每行删 5 键），其余凭据字段（`api_key`/`base_url`/`supported_endpoint_modes` 等）完全不变；重新用 `JUHE_AI_SECRET` 加密后单事务 CAS 写回 `credentials_encrypted`、`config_revision = config_revision + 1`（1→2）、`updated_at` 当前 UTC 毫秒。
- 执行方式：本地临时工具 `cmd/tmppolicyfix` 生成修复 SQL（`BEGIN; SET LOCAL lock_timeout='2s'; DO $$ ... UPDATE ... WHERE id=? AND credentials_encrypted=旧密文 AND config_revision=1 AND deleted_at IS NULL; GET DIAGNOSTICS affected=ROW_COUNT; IF affected<>1 THEN RAISE EXCEPTION...; END IF; ... END $$; COMMIT;`）与预加密比对校验；经 SSH stdin 管道送入 `docker exec -i juhe-ai-postgres psql -U juhe_ai -d juhe_ai -v ON_ERROR_STOP=1` 执行，SQL 不在生产落盘。4 行均 CAS 命中（`BEGIN/SET/DO/COMMIT`，退出码 0）。
- 备份与回滚：
  - 4 行完整原始行 JSON：`/opt/juhe-ai/backup/accounts-error-policy-repair-4rows-20261218T1532Z.json`（17071 字节，0600 root:root，sha256 `38fbec7f799f9e8b450d6ddbbd4f02a04ae1e35761f865ea14984cc6a2c9e362`）。
  - `juhe_business.accounts` 全表 data-only 自定义格式 dump：`/opt/juhe-ai/backup/accounts-error-policy-repair-accounts-table-20261218T1532Z.dump`（709391 字节，0600 root:root，sha256 `b4a3e83b12ef16ae553c24b1e05b9a0f734ea71ba4b050fc12b7e79f6727cc04`）；`pg_restore -l` 校验可读；因 accounts 存在循环外键，pg_dump 提示 data-only 恢复可能需 `--disable-triggers`/完整 dump，故第二恢复层使用前需按 runbook 评估，主回滚走 4 行 JSON。
  - 备份时序与时标说明（服务器只读复核）：文件名 `20261218T1532Z` 为执行时主代理按本地时间人工取的近似标签（偏晚约 2 分钟，文件名保留不改以保持 sha256/路径引用稳定）。两份文件 mtime 均为 `2026-12-18 23:30:18 +0800`（epoch `1797607818` = `2026-12-18T15:30:18Z`），早于 UPDATE 提交时刻 `2026-12-18T15:31:00.468Z`（epoch `1797607860`，早 42 秒）；服务器审计侧独立复核：`23:30:18` 公钥会话对应备份、`23:30:59–23:31:00` 对应 UPDATE，PG 连接日志 `15:30:18.326` psql（JSON 导出）→ `15:30:18.475` pg_dump → `15:31:00.426` psql（UPDATE），备份文件 ctime/mtime 未被回拨（全在同一纳秒级窗口）。主代理本机时钟比服务器快约 65 秒，文档比较两端均为服务器时钟，结论不受影响。JSON 内 4 行均为 `config_revision=1`、`updated_at=2026-10-24T07:42:49.714Z`、`deleted_at=null`（修复前快照），当前 DB 为 `config_revision=2`/新 `updated_at`（15:31:00.468/.543/.548/.553Z）。
  - 至少保留 30 天至 2027-01-17 结束（2027-01-18 起可人工清理），确认无需回滚后由后续人工清理（由待办 T408 跟踪）。
  - 回滚 SQL 已在修复前由同一工具预生成并核对 4 条（含原密文、原 `config_revision=1`、原 `updated_at`，CAS 条件 `id + 新密文 + config_revision=2 + deleted_at IS NULL`），随临时文件清理已不留在本机；需要回滚时从服务器 4 行 JSON 备份重建同样 CAS UPDATE（备份已含原密文/revision/updated_at，无需 `JUHE_AI_SECRET`）；工具校验原/新凭据解密后除删除的 `duration_minutes` 外 deep-equal 一致。回滚触发：修复后自动验证任一失败立即回滚；修复后 24 小时内用户复测仍 500 或出现与本修复相关异常立即回滚；回滚 CAS 任一行 affected≠1 即停止、不部分恢复并上报。
- 行为影响（用户裁决已确认）：
  - 5 条 `temp_unschedulable` 规则由此前读取失败变为合法并生效（上游命中配置状态码时进入冷却）。
  - 旧 `duration_minutes`（10/10/10/10/5 分钟）TTL 不保留。现行实现：决策层 `accountRuleDecision` 按系统设置 `DefaultTemporaryUnschedulableMinutes` 计算冷却（生产实测值 2 分钟）；落库层 `markCooldown` 对 `temporary_unavailable` 按 Node 语义覆盖写 `cooldown_until = now + 3s` 并 stamp `cooldown_retest_generation`（`chain_error_policy_effects.go:403-434`，测试 `chain_failure_dispatch_test.go:1566-1579` 钉住 3 秒）；随后由 accounthealth 冷却复测/健康恢复；手动探测模式关闭自动探测时需人工恢复。
  - `config_revision` 1→2、`updated_at` 前移至执行时刻（影响按更新时间排序/缓存可见性）；`credential_fingerprint`/`credential_mask`/`api_key`/`base_url` 均不变；直改库不生成管理面操作日志/审计记录；既有 `account_list_availability_accounts_update` 触发器标记 dirty 由 jobs 正常消费；共享缓存模式下静态账户直读库，无需重启或清缓存。
  - 4 账户 `status=error`、`schedulable=0`、分组绑定等运行态均未改动。
- 发布异常处理：无发布/部署；若后续回滚，使用上述 4 行 JSON 备份执行 CAS 恢复，恢复后复扫应回到 4 个 `error_rules_fail`。

## 验证记录

| 验证类型 | 验证内容 | 命令 / 步骤 | 预期结果 | 实际结果 | 状态 |
| --- | --- | --- | --- | --- | --- |
| 基线取证 | 修复前全量账户凭据扫描 | `internal/accounts` 同源 `effectiveAccountErrorHandlingRules` + `normalizeQuotaRecoveryPolicy` | 仅目标 4 户失败 | `total=1341 active=1257 deleted=84 decrypt_fail=0 quota_policy_fail=0 error_rules_fail=4 bad=4`，失败 ID 全在目标 4 户 | 通过 |
| 基线取证 | 修复前生产只读库真实 handler | 只读 DSN（`default_transaction_read_only=on` 断言）调用 `Deps.advanced(false)` + `FindAdvancedDetail` | 4/4 返回 500 且原始错误为 `duration_minutes` | `PROD_DB_READ_ONLY default_transaction_read_only=on`；4/4 `ADVANCED_RAW_ERR ... 第 1 条错误处理策略规则包含不支持字段：duration_minutes`；4/4 `status=500` | 通过 |
| 约束核对 | 4 行 UPDATE guard 前提 | 只读查询 `authorization_instance_*`/`health_check_supported_model_id`/`deleted_at` | 满足延迟约束触发器 | 4 行授权实例列为 NULL、`health_check_supported_model_id` 非空（asm_377f.. / asm_8f1d.. / asm_6dc3.. / asm_54a4..）、未软删、`config_revision=1` | 通过 |
| 备份 | 4 行 JSON + accounts 表 dump | 生产侧 `umask 077` 落盘并 sha256/`pg_restore -l` 校验 | 可读、0600 root | 两文件均 0600 root:root；size/hash 见上；`pg_restore -l` TOC 5 项可读（循环 FK 提示已记录） | 通过 |
| 备份时序 | 确认备份早于 UPDATE | 服务器只读核对 mtime/epoch、备份 JSON 版本字段、SSH/PG 会话日志 | 备份早于提交且为修复前快照 | 文件 mtime `23:30:18 +0800`（epoch 1797607818 = 15:30:18Z）早于 UPDATE 15:31:00.468Z（epoch 1797607860）42 秒；SSH 会话日志 `23:30:18` 备份 → `23:30:59–23:31:00` UPDATE；PG 连接日志 `15:30:18.326` psql/JSON → `15:30:18.475` pg_dump → `15:31:00.426` psql/UPDATE；JSON 4 行 `config_revision=1`/`updated_at=2026-10-24T07:42:49.714Z`；当前 DB 为 rev2/15:31Z | 通过 |
| 变换前校验 | 变更后密文读面/运行时/形状 | `internal/accounts` 读面扫描 + `cmd/juhe-ai-gateway` `accountErrorHandlingRulesRead`/`accountErrorPolicyOverridesRead` + `effectiveAccountErrorHandlingRules` 形状 | 4 行全通过，形状 6 条（1 系统 + 5 账户） | 读面 `total=4 bad=0`；运行时 `total=4 bad=0`；4 行均 `raw_overrides_present=false len=6 first_id=system.upstream_insufficient_quota first_source=system account_rules=5 duration_minutes_any=false` | 通过 |
| 事务执行 | 4 行单事务 CAS UPDATE | SSH stdin → `psql -v ON_ERROR_STOP=1` | 4/4 命中并提交 | `BEGIN/SET/DO/COMMIT`，退出码 0；4 行 `config_revision=2`；`updated_at` 分别为 `2026-12-18T15:31:00.468Z`/`.543Z`/`.548Z`/`.553Z` | 通过 |
| 差异核对 | 修复前后凭据 diff | 解密对比 4 行旧/新密文并核对 DB 密文等于预验变换密文 | 仅删 5 个 `duration_minutes` 键，其他一致 | 4/4 `VERIFY_OK removed_keys=5 other_creds_equal=true`；`api_key/base_url/supported_endpoint_modes` 未变；`deleted_at` 为空 | 通过 |
| 修复后扫描 | 全量 1341 账户读面 | `internal/accounts` 扫描修复后导出密文 | `error_rules_fail=0 && bad=0` | `total=1341 active=1257 deleted=84 decrypt_fail=0 quota_policy_fail=0 error_rules_fail=0 bad=0` | 通过 |
| 修复后运行时 | 4 行运行时规则读取 | `cmd/juhe-ai-gateway` `TestTmpPolicyReadValidation` | 4/4 通过 | `RUNTIME_POLICY_SUMMARY total=4 bad=0` | 通过 |
| 修复后 handler | 生产只读库实调真实处理器 | 只读 DSN 调 `Deps.advanced(false)`（仅会话中间件替换为 admin AuthContext，不绕过验证码） | 4/4 返回 200，规则 6 条无 `duration_minutes`，`configRevision=2` | `PROD_DB_READ_ONLY default_transaction_read_only=on`；4/4 `ADVANCED_RAW_OK ... rev=2`、`ADVANCED_STATUS ... status=200 body_bytes=3963`；断言全通过 | 通过 |
| 日志/容器 | 修复后日志与健康 | `docker logs --since 2026-12-18T15:31:00Z` 网关/PG；`docker compose ps`；PG 日志设置 | 无新错误/无密文入日志、五容器 healthy | 网关 906 行/ PG 78 行，`rg` 均无命中；PG `log_statement=none`、`log_min_duration_statement=500ms`、`logging_collector=off`；五容器均 healthy | 通过 |
| 管理面复测 | 用户浏览器刷新 4 账户高级配置 | 用户管理面页面（验证码开启，未由代理绕过） | 页面正常加载 | 待用户复测（非阻塞，见 [T408](../待办与阻塞事项.md#t408)） | 待观察 |

## 复发记录

- 时间：无
- 环境：无
- 现象：无
- 关联处理：无

## 下次遇到

- 先查什么：管理面 500 先看 gateway 日志 `accounts m11 slice internal error` 原始错误；对凭据类错误按全量账户解密扫描分类统计（解密失败/额度策略失败/错误规则失败，区分 active/deleted）。
- 重点看什么：历史账户 `credentials_encrypted` 是否仍含已退役字段；严格白名单读面/运行时共用同一份校验规则时，旧字段会导致同源失败；确认无 `error_handling_rule_overrides` 的 delete/replace，否则有效规则条数会变化。
- 如何避免误判：纯存量数据问题优先做受控数据修复，不做读面兼容放宽；修复后须用同源读面函数、运行时读取函数、真实 handler 与全量扫描验证，并披露行为语义变化。

## 完成总结

- 完成时间：2026-12-18
- 结论：4 个历史账户凭据规则已定点清理，生产修复后全量 1341 户扫描 0 异常、运行时规则读取 4/4 通过、生产只读库真实 handler 4/4 返回 200（响应 6 条有效规则、无 `duration_minutes`、`configRevision=2`），gateway/PG 日志无新增异常或密文泄漏；无代码/契约/文档契约变更。
- 后续建议：
  - 后续观察/24h 回滚窗/备份清理已登记待办 [T408](../待办与阻塞事项.md#t408)。
  - 管理面人工浏览器复测 4 个账户高级配置页面由用户补充确认（管理面登录验证码开启，代理未绕过；鉴权中间件与前端本次均未改动）。
  - 本次无仓库代码/契约变更，不新增测试用例；现有测试已钉住严格契约：`internal/accounts/w13g_credentials_pure_test.go:161`（`TestW13GErrorPolicyRuleArms` 不支持字段拒绝）与 `cmd/juhe-ai-gateway/w1_error_policy_arms_test.go:206`（`TestW1EHandlingRulesReadArms` 不支持字段拒绝）。
  - 如出现疑似相关异常，24 小时内可按 4 行 JSON 备份 CAS 回滚恢复原 `credentials_encrypted`/`config_revision=1`/原 `updated_at`。