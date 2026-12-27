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

// RPMWindowScript keeps the client's fixed minute window, but a queued command
// cannot rewind a window already advanced by another gateway or jobs worker.
const RPMWindowScript = `
local function rpm_window(key, now_ms)
  local bucket = math.floor(now_ms / 60000)
  local stored = tonumber(redis.call('HGET', key, 'rpm_bucket'))
  if not stored or stored < bucket then
    redis.call('HSET', key, 'rpm_bucket', bucket, 'rpm_count', 0)
    return bucket, 0
  end
  return stored, tonumber(redis.call('HGET', key, 'rpm_count') or '0')
end
`

const acquireScript = ClockScript + TTLScript + RPMWindowScript + `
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
local waiter = ARGV[12]
local emergency_ms = tonumber(ARGV[13])
local waiters, turn, ahead = KEYS[7], KEYS[8], KEYS[9]
local owner = redis.call('GET', turn)
if automatic and (redis.call('EXISTS', KEYS[6]) > 0 or (owner and owner ~= token)) then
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
  bucket, rpm_count = rpm_window(rpm_key, now_ms)
  rpm_reset_at_ms = (bucket + 1) * 60000
  -- 拒绝路径也保证键有 TTL：窗口重置的 HSET 可能刚创建 key。
  redis.call('PEXPIRE', rpm_key, 120000)
end
-- 与内存驱动 TryAcquire 同一契约：任一计数达到上限即拒绝且不自增；上限 <=0
-- 视为不设限。并发检查在前、RPM 窗口在后（AI 账户每分钟请求上限设计 §4.3）。
local busy = (total_limit > 0 and total >= total_limit) or (lane_limit > 0 and lane_current >= lane_limit)
local exhausted = rpm_limit > 0 and rpm_count >= rpm_limit

-- 只登记正在对该来源做有界轮询的业务，不给等待模型验证的请求占位置。
-- 应急只在首次排队时快照前序等待者。后来者仍可取得超出排队需要的空位。
if automatic then
  if exhausted then return {0, total, lane_current, rpm_count, rpm_reset_at_ms} end
  if not owner then
    redis.call('ZREMRANGEBYSCORE', waiters, '-inf', slot_ms)
    if redis.call('ZCARD', waiters) > 0 then
      if emergency_ms <= 0 then return {0, total, lane_current, rpm_count, rpm_reset_at_ms} end
      redis.call('ZUNIONSTORE', ahead, 1, waiters)
    end
  else
    redis.call('ZREMRANGEBYSCORE', ahead, '-inf', slot_ms)
  end
  if emergency_ms > 0 and (busy or redis.call('ZCARD', ahead) > 0) then
    local ttl = math.min(emergency_ms, 1000)
    redis.call('SET', turn, token, 'PX', ttl)
    redis.call('PEXPIRE', ahead, ttl)
    return {-1, total, lane_current, rpm_count, rpm_reset_at_ms}
  end
  if owner then redis.call('DEL', turn, ahead) end
else
  if owner then
    redis.call('ZREMRANGEBYSCORE', ahead, '-inf', slot_ms)
    if not redis.call('ZSCORE', ahead, waiter) then
      local queued = redis.call('ZCARD', ahead) + 1
      busy = busy or (total_limit > 0 and total + queued >= total_limit)
                  or (rpm_limit > 0 and rpm_count + queued >= rpm_limit)
    end
  end
  if waiter ~= '' then
    if busy and not exhausted then
      -- 默认最大退避 480ms。持续轮询才续租，失联后至多让行 1s。
      redis.call('ZREMRANGEBYSCORE', waiters, '-inf', slot_ms)
      redis.call('ZADD', waiters, slot_ms + 1000, waiter)
      redis.call('PEXPIRE', waiters, 1000)
      if owner then redis.call('ZADD', ahead, 'XX', slot_ms + 1000, waiter) end
    else
      redis.call('ZREM', waiters, waiter)
      if owner then redis.call('ZREM', ahead, waiter) end
    end
  end
end
if busy or exhausted then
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

const leaveWaitScript = `
if ARGV[2] == '1' then
  if redis.call('GET', KEYS[2]) == ARGV[1] then redis.call('DEL', KEYS[2], KEYS[3]) end
else
  redis.call('ZREM', KEYS[1], ARGV[1])
  redis.call('ZREM', KEYS[3], ARGV[1])
end
return 1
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
  local stored = tonumber(redis.call('HGET', KEYS[5], 'rpm_bucket'))
  if stored and (stored + 1) * 60000 == refund_reset_at_ms and now_ms < refund_reset_at_ms then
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
