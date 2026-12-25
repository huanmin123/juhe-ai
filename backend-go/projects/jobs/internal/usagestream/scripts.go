package usagestream

// D-142 统计链路 Redis 流化（设计 docs/functions/网关统计链路Redis流化设计.md
// §5.3）消费侧 Lua 脚本。所有终态统一走 XACK + HDEL 原子脚本（field 不存在时
// HDEL 为空操作，防止"已登记消息被跳过后 XACK 不带 HDEL"的 field 泄漏）；
// 回收以 pass（轮扫）为单位由 Go 编排，脚本只处理本页 ≤1000 候选，禁止脚本
// 内循环分页（Redis Lua 原子执行，长脚本阻塞单线程会拖垮 gateway XADD 500ms
// 预算）。脚本内时间一律 redis.call('TIME')（Redis 时钟，与 XPENDING idle 同
// 源，统一换算毫秒）。任何有写操作的页一律 EXPIRE 续键（键 TTL 2h）。
//
// 两键同 hash tag 同 slot（UsageStreamKeys 经 DomainNamespace 合成），多键
// 原子可行。

// scriptFinalize 是消费流水线终态脚本（JSON 解析失败跳过 / plan 非法跳过 /
// 毒条目跳过 / ON CONFLICT 跳过 / 成功落库共用同一形状）：对给定 ID 逐一
// XACK + HDEL；有 HDEL 实际删除 field 时续键。
//
//	KEYS[1] = Stream 键  KEYS[2] = first-seen hash 键
//	ARGV[1] = group      ARGV[2] = TTL 秒   ARGV[3..] = 消息 ID
//	返回 {acked, hdeleted}
const scriptFinalize = `
local acked = 0
local deleted = 0
for i = 3, #ARGV do
	local id = ARGV[i]
	if redis.call('XACK', KEYS[1], ARGV[1], id) > 0 then
		acked = acked + 1
	end
	if redis.call('HDEL', KEYS[2], id) > 0 then
		deleted = deleted + 1
	end
end
if deleted > 0 then
	redis.call('EXPIRE', KEYS[2], ARGV[2])
end
return {acked, deleted}
`

// scriptAbandonRegister 是批重试 60s 弃权的登记脚本（§5.3 状态机第 2 条）：
// 逐候选 HSETNX(field, value = now − 重试预算)（已存在不覆盖，60s 重试时间
// 经 value 直接计入 pending 存留预算）；每写一 field 前查 field 上限，超限
// 候选 XACK + cap_dropped 终态跳过、不留 pending。消息本体留在 pending 交
// 回收 pass。
//
//	KEYS[1] = Stream  KEYS[2] = first-seen
//	ARGV[1] = group   ARGV[2] = TTL 秒   ARGV[3] = field cap
//	ARGV[4] = 重试预算毫秒   ARGV[5..] = 消息 ID
//	返回 {registered, capDropped}
const scriptAbandonRegister = `
local time = redis.call('TIME')
local now = tonumber(time[1]) * 1000 + math.floor(tonumber(time[2]) / 1000)
local value = tostring(now - tonumber(ARGV[4]))
local cap = tonumber(ARGV[3])
local registered = 0
local capDropped = 0
local wrote = false
for i = 5, #ARGV do
	local id = ARGV[i]
	if redis.call('HEXISTS', KEYS[2], id) == 0 and redis.call('HLEN', KEYS[2]) >= cap then
		redis.call('XACK', KEYS[1], ARGV[1], id)
		capDropped = capDropped + 1
		wrote = true
	else
		if redis.call('HSETNX', KEYS[2], id, value) == 1 then
			registered = registered + 1
			wrote = true
		end
	end
end
if wrote then
	redis.call('EXPIRE', KEYS[2], ARGV[2])
end
return {registered, capDropped}
`

// scriptRecoveryPage 是回收 pass 页脚本（§5.3 回收编排 v16/v17；先判定后
// 认领，三层集合 C ⊇ L ⊇ R）：
//
//	⓪ cap 检查：HEXISTS==0 && HLEN ≥ cap → XACK + HDEL(如有) + cap_dropped，
//	  不认领（仅无 field 候选受限，已有 field 候选由预算判定接管终态）；
//	① value 存在且 now − value > 放弃预算 → 直接放弃（XACK + HDEL + 放弃
//	  计数，无需认领、无需 payload）；
//	② field 缺失 → HSETNX(now − idle) 回填（覆盖弃权前崩溃/键 TTL 过期/
//	  上限满前未登记三类残留）后按 ① 复查；
//	③ 预算内且本地 remaining > 0 → 加入本页认领列表 L，本地额度逐条递减；
//	④ 预算内但额度耗尽 → 跳过不认领（留 pending，无 field 者已由 ② 起算
//	  预算时钟）。
//
// 页尾对 L 批量 XCLAIM(min-idle 同 XPENDING IDLE) JUSTID 单次认领；XCLAIM
// 只返回成功认领的消息（Redis 7.4 t_stream.c：未认领 ID 直接省略，不返回
// nil/占位）——L\R = ghost：HDEL field（如有）+ trimmed 计数，PEL 项已被
// XCLAIM 删除、无项可 ACK。
//
//	KEYS[1] = Stream  KEYS[2] = first-seen
//	ARGV[1] = group   ARGV[2] = consumer   ARGV[3] = start（'-' 或 '('..lastId）
//	ARGV[4] = boundary（本 pass 最大 pending ID）   ARGV[5] = idle 阈值毫秒
//	ARGV[6] = 本页剩余认领额度   ARGV[7] = 放弃预算毫秒   ARGV[8] = field cap
//	ARGV[9] = 页大小   ARGV[10] = TTL 秒
//	返回 {claimed(存活 ID 列表 = R), abandoned, capDropped, ghost, backfilled,
//	      lastCandidate(页末候选 ID，页内无候选为空), pageCount}
const scriptRecoveryPage = `
local candidates = redis.call('XPENDING', KEYS[1], ARGV[1], 'IDLE', ARGV[5], ARGV[3], ARGV[4], ARGV[9])
local time = redis.call('TIME')
local now = tonumber(time[1]) * 1000 + math.floor(tonumber(time[2]) / 1000)
local remaining = tonumber(ARGV[6])
local abandonBudget = tonumber(ARGV[7])
local cap = tonumber(ARGV[8])
local abandon = 0
local capDropped = 0
local ghost = 0
local backfilled = 0
local requested = {}
local lastCandidate = ''
local wrote = false
for _, candidate in ipairs(candidates) do
	local id = candidate[1]
	local idle = tonumber(candidate[3])
	lastCandidate = id
	if redis.call('HEXISTS', KEYS[2], id) == 0 and redis.call('HLEN', KEYS[2]) >= cap then
		redis.call('XACK', KEYS[1], ARGV[1], id)
		capDropped = capDropped + 1
		wrote = true
	else
		local value = nil
		if redis.call('HEXISTS', KEYS[2], id) == 1 then
			value = redis.call('HGET', KEYS[2], id)
		else
			local fill = tostring(now - idle)
			if redis.call('HSETNX', KEYS[2], id, fill) == 1 then
				backfilled = backfilled + 1
				wrote = true
				value = fill
			else
				value = redis.call('HGET', KEYS[2], id)
			end
		end
		local abandonDue = false
		if value ~= nil then
			local registeredAt = tonumber(value)
			if registeredAt == nil then
				registeredAt = now
			end
			abandonDue = (now - registeredAt) > abandonBudget
		end
		if abandonDue then
			redis.call('XACK', KEYS[1], ARGV[1], id)
			redis.call('HDEL', KEYS[2], id)
			abandon = abandon + 1
			wrote = true
		elseif remaining > 0 then
			requested[#requested + 1] = id
			remaining = remaining - 1
		end
	end
end
local claimed = {}
if #requested > 0 then
	-- unpack 只在实参列表末位展开（Lua 标准语义，Redis/gopher-lua 同源）：
	-- 命令逐段拼装后以 redis.call(unpack(args)) 调用，保证全部 ID 参与
	-- XCLAIM（实参中间的 unpack 会截断为单值，只认领首条——单测捕获）。
	local claimArgs = {'XCLAIM', KEYS[1], ARGV[1], ARGV[2], ARGV[5]}
	for _, id in ipairs(requested) do
		claimArgs[#claimArgs + 1] = id
	end
	claimArgs[#claimArgs + 1] = 'JUSTID'
	local reply = redis.call(unpack(claimArgs))
	wrote = true
	local claimedSet = {}
	for _, id in ipairs(reply) do
		claimedSet[id] = true
	end
	for _, id in ipairs(requested) do
		if claimedSet[id] then
			claimed[#claimed + 1] = id
		else
			redis.call('HDEL', KEYS[2], id)
			ghost = ghost + 1
		end
	end
end
if wrote then
	redis.call('EXPIRE', KEYS[2], ARGV[10])
end
return {claimed, abandon, capDropped, ghost, backfilled, lastCandidate, #candidates}
`

// scriptStartupScanPage 是启动登记扫页脚本（§5.3 状态机第 3 条启动登记扫；
// IDLE 过滤置 0 的只回填扫）：逐候选——cap 检查（HEXISTS==0 && HLEN ≥ cap →
// XACK + HDEL(如有) + cap_dropped，不进入回填）；否则无 field 候选
// HSETNX(now − idle) 回填。**不认领不放弃**——不执行 XCLAIM 与 10 分钟放弃
// 判定（放弃判定仍由常规回收在 idle ≥60s 后执行），cap 终态除外（崩溃循环
// 下无登记 pending 持续累积的阻断分支）。
//
//	KEYS[1] = Stream  KEYS[2] = first-seen
//	ARGV[1] = group   ARGV[2] = start   ARGV[3] = boundary
//	ARGV[4] = 页大小  ARGV[5] = field cap   ARGV[6] = TTL 秒
//	返回 {backfilled, capDropped, lastCandidate, pageCount}
const scriptStartupScanPage = `
local candidates = redis.call('XPENDING', KEYS[1], ARGV[1], 'IDLE', 0, ARGV[2], ARGV[3], ARGV[4])
local time = redis.call('TIME')
local now = tonumber(time[1]) * 1000 + math.floor(tonumber(time[2]) / 1000)
local cap = tonumber(ARGV[5])
local backfilled = 0
local capDropped = 0
local lastCandidate = ''
local wrote = false
for _, candidate in ipairs(candidates) do
	local id = candidate[1]
	local idle = tonumber(candidate[3])
	lastCandidate = id
	if redis.call('HEXISTS', KEYS[2], id) == 0 then
		if redis.call('HLEN', KEYS[2]) >= cap then
			redis.call('XACK', KEYS[1], ARGV[1], id)
			capDropped = capDropped + 1
			wrote = true
		else
			if redis.call('HSETNX', KEYS[2], id, tostring(now - idle)) == 1 then
				backfilled = backfilled + 1
				wrote = true
			end
		end
	end
end
if wrote then
	redis.call('EXPIRE', KEYS[2], ARGV[6])
end
return {backfilled, capDropped, lastCandidate, #candidates}
`
