package accountcapacity

// 以脚本实际执行时间判定过期，避免客户端排队中的旧心跳复活死槽。
const ClockScript = `
local function slot_now(override)
  if override ~= '' then return tonumber(override) end
  local t = redis.call('TIME')
  return tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
end
`

// 同一账户的总键和车道键可能仍包含旧版长租约，短租约只能延长键寿命。
const TTLScript = `
local function extend_ttl(key, ttl)
  if redis.call('PTTL', key) < ttl then
    redis.call('PEXPIRE', key, ttl)
  end
end
`

const acquireScript = ClockScript + TTLScript + `
local slots_key = KEYS[1]
local lane_key = KEYS[2]
local rpm_key = KEYS[3]
local lane = ARGV[1]
local token = ARGV[2]
local ttl_ms = tonumber(ARGV[3])
local total_limit = tonumber(ARGV[4])
local lane_limit = tonumber(ARGV[5])
local rpm_limit = tonumber(ARGV[6])
local now_ms = tonumber(ARGV[7])
-- ARGV[8]=投影通知开关（'1' 启用）；ARGV[9]=account_id。启用时
-- KEYS[4]=generation HASH、KEYS[5]=dirty ZSET（DomainCircuit 域，jobs 投影读面）。
local projection = ARGV[8]
local account_id = ARGV[9]
local automatic = ARGV[11] == '1'
-- 第六键按物理账户互斥自动探测及冷却。第七键只标识前台竞争。
if automatic and redis.call('EXISTS', KEYS[6], KEYS[7]) > 0 then
  return {0, 0, 0, 0, 0}
end

-- 槽集合：先清理过期租约，再以 ZCARD 作为当前并发（计数即槽集合大小）。
local slot_ms = slot_now(ARGV[10])
redis.call('ZREMRANGEBYSCORE', slots_key, '-inf', slot_ms)
redis.call('ZREMRANGEBYSCORE', lane_key, '-inf', slot_ms)
local total = redis.call('ZCARD', slots_key)
local lane_current = redis.call('ZCARD', lane_key)

-- 迁移清理：旧实现的并发计数字段不再是事实源（只保留 RPM 字段）。
redis.call('HDEL', rpm_key, 'total', 'text', 'image', 'realtime')

-- RPM 窗口观测（bucket 过期即就地重置：窗口计数先落存储归零，成功路径的
-- HINCRBY 才会从 0 起算）。rpm_limit <= 0 与内存驱动一致：不读不写 RPM
-- 字段，观测值保持 0（未配置账户零开销）。
local bucket = 0
local rpm_count = 0
local rpm_reset_at_ms = 0
if rpm_limit > 0 then
  bucket = math.floor(now_ms / 60000)
  local rpm_bucket = tonumber(redis.call('HGET', rpm_key, 'rpm_bucket') or '0')
  rpm_count = tonumber(redis.call('HGET', rpm_key, 'rpm_count') or '0')
  if rpm_bucket ~= bucket then
    rpm_count = 0
    redis.call('HSET', rpm_key, 'rpm_count', 0)
  end
  rpm_reset_at_ms = (bucket + 1) * 60000
  -- 拒绝路径也保证键有 TTL：窗口重置的 HSET 可能刚创建 key。
  redis.call('PEXPIRE', rpm_key, 120000)
end
-- 与内存驱动 TryAcquire 同一契约：任一计数达到上限即拒绝且不自增；上限 <=0
-- 视为不设限。并发检查在前、RPM 窗口在后（AI 账户每分钟请求上限设计 §4.3）。
if (total_limit > 0 and total >= total_limit) or (lane_limit > 0 and lane_current >= lane_limit) then
  -- D-102 没有分布式等待队列。给前台两个 500ms 轮询间隔重试；
  -- 如请求已切走也只短暂推迟自动探测。自动探测自身不续该让行窗口。
  if not automatic then redis.call('SET', KEYS[7], '1', 'PX', 1000) end
  return {0, total, lane_current, rpm_count, rpm_reset_at_ms}
end
if rpm_limit > 0 and rpm_count >= rpm_limit then
  return {0, total, lane_current, rpm_count, rpm_reset_at_ms}
end

local member = lane .. ':' .. token
local expiry = slot_ms + ttl_ms
if automatic then
  -- 进程失联或远端是否结束未知时，不提前释放；按整段租期 + 9T 兜底。
  redis.call('SET', KEYS[6], member, 'PX', 10 * ttl_ms)
end
redis.call('ZADD', slots_key, expiry, member)
redis.call('ZADD', lane_key, expiry, member)
-- 键级 TTL 只作空闲账户整体回收：槽租约 + 5m 宽限。
local key_ttl = ttl_ms + 300000
extend_ttl(slots_key, key_ttl)
extend_ttl(lane_key, key_ttl)
if rpm_limit > 0 then
  rpm_count = redis.call('HINCRBY', rpm_key, 'rpm_count', 1)
  redis.call('HSET', rpm_key, 'rpm_bucket', bucket)
  local remaining = redis.call('PTTL', rpm_key)
  if remaining < 120000 then
    redis.call('PEXPIRE', rpm_key, 120000)
  end
end
if projection == '1' then
  redis.call('HINCRBY', KEYS[4], account_id, 1)
  redis.call('ZADD', KEYS[5], now_ms, account_id)
end
return {1, total + 1, lane_current + 1, rpm_count, rpm_reset_at_ms}
`

// release 脚本 KEYS：[1]=总槽集合、[2]=lane 槽集合、[3]/[4]=投影 generation/
// dirty（未启用时以总槽集合占位）、[5]=RPM HASH（T303② 退还路径写入）。
// ARGV：[1]=member、[2]=投影开关、[3]=account_id、[4]=now_ms（客户端时钟域，
// 与 acquire 同源）、[5]=refund_reset_at_ms（0 = 不退还，普通 Release 语义）。
const releaseScript = `
local slots_key = KEYS[1]
local lane_key = KEYS[2]
local member = ARGV[1]
local projection = ARGV[2]
local account_id = ARGV[3]
local now_ms = tonumber(ARGV[4])
local refund_reset_at_ms = tonumber(ARGV[5])
local auto_ttl_ms = tonumber(ARGV[6])
if auto_ttl_ms > 0 then
  -- 只有这次领取者可以缩短保守窗口。重复结算或旧任务不得改写新锁。
  if redis.call('GET', KEYS[6]) ~= member then return 0 end
  local held = 10 * auto_ttl_ms - redis.call('PTTL', KEYS[6])
  if ARGV[7] == 'unused' or held <= 0 then
    redis.call('DEL', KEYS[6])
  elseif held < auto_ttl_ms then
    redis.call('SET', KEYS[6], 'cooldown', 'PX', 9 * held)
  end
end
-- ZREM 幂等：重复释放、release RPC 超时后重试都不会造成负计数；removed=0
-- （槽已被移除，如超时后重试）时不重复退还。
local removed = redis.call('ZREM', slots_key, member)
redis.call('ZREM', lane_key, member)
-- T303②（AI 账户每分钟请求上限设计 §4.1/§4.2）：「未真实出站即释放」的槽位
-- 在同一 EVAL 内退还占槽预记的 1 次 RPM。仅当本次 ZREM 真正移除了槽位（首退）、
-- 退款窗口仍是当前窗口（(bucket+1)*60000 == refund_reset_at_ms；窗口已滚动则
-- 旧计数已失效，绝不在新区间减 1）且 rpm_count > 0（下限 0）时减 1。
if removed > 0 and refund_reset_at_ms > 0 then
  local bucket = math.floor(now_ms / 60000)
  if (bucket + 1) * 60000 == refund_reset_at_ms then
    local rpm_count = tonumber(redis.call('HGET', KEYS[5], 'rpm_count') or '0')
    if rpm_count > 0 then
      redis.call('HINCRBY', KEYS[5], 'rpm_count', -1)
    end
  end
end
if projection == '1' then
  redis.call('HINCRBY', KEYS[3], account_id, 1)
  redis.call('ZADD', KEYS[4], now_ms, account_id)
end
return 1
`
