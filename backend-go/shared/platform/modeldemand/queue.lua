-- All keys share the key-model hash tag. Ownership, queue positions, budget
-- holds and receipts change together even when gateway/jobs run on many nodes.
local root=KEYS[1]
local groups=root..'groups'
local clock=redis.call('TIME')
local now=tonumber(clock[1])*1000+math.floor(tonumber(clock[2])/1000)
local hour=3600000
local liveFor=48*hour
local refill=300000
local leaseFor=45000
local g,id=ARGV[1],ARGV[2]

if op=='take' then
    local due=redis.call('ZRANGEBYSCORE',groups,'-inf',now,'LIMIT',0,1)
    if #due==0 then return '' end
    g=due[1]
    redis.call('ZREM',groups,g)
end

local p=root..g..':'
local budget=p..'budget'
local priority=p..'priority'
local live=p..'live'
local active=p..'running'
local standby=p..'standby'
local special=p..'priorityQ'
local delayed=p..'delayed'
local leases=p..'leases'
local function num(key,field,default)
    return tonumber(redis.call('HGET',key,field)) or default
end
local function wake(at)
    local queued=tonumber(redis.call('ZSCORE',groups,g))
    if not queued or queued>at then redis.call('ZADD',groups,at,g) end
end
local function head(key)
    return redis.call('ZRANGE',key,0,0)[1]
end
local function nextAt(key)
    return tonumber(redis.call('ZRANGE',key,0,0,'WITHSCORES')[2])
end
local function sequence()
    return redis.call('HINCRBY',budget,'seq',1)
end
local function rank(field,key)
    local score=redis.call('HGET',p..'ranks',field..key)
    if score then return score end
    score=sequence()
    redis.call('HSET',p..'ranks',field..key,score)
    return score
end
local function enqueue(key,mode)
    if mode=='standby' then
        redis.call('ZADD',standby,rank('all',key),key)
        if redis.call('HEXISTS',priority,key)==1 then
            redis.call('ZADD',special,rank('priority',key),key)
        end
    else
        redis.call('ZADD',p..mode,sequence(),key)
    end
    wake(now)
end
local function remove(key)
    for _,q in ipairs({standby,special,delayed,p..'emergency',p..'assist'}) do
        redis.call('ZREM',q,key)
    end
end
local function stop(key,reason)
    remove(key)
    local t=p..key
    local round=redis.call('HGET',t,'round')
    if not round then return end
    if reason=='healthy' then redis.call('SET',p..'ok:'..round,1,'PX',60000) end
    redis.call('HSET',t,'reason',reason)
    redis.call('HDEL',t,'round','req','again','started')
    -- The audience belongs to a search, the checked paths span searches.
    redis.call('DEL',t..':waiters')
end

-- Refills are lazy. A full bucket has no accumulated fractional credit and
-- the next clock starts with its first debit. Refills never schedule tasks.
local function balance()
    local left=num(budget,'credits',12)
    local at=num(budget,'next',0)
    if left<12 and now>=at then
        local gained=math.floor((now-at)/refill)+1
        left=math.min(12,left+gained)
        if left==12 then at=0 else at=at+gained*refill end
        redis.call('HSET',budget,'credits',left,'next',at)
    end
    return left,at
end
local function valid(t)
    if not redis.call('HGET',t,'round') or now>=num(t,'until',0) then return false end
    if redis.call('HGET',t,'waiting')=='1' then
        redis.call('ZREMRANGEBYSCORE',t..':waiters','-inf',now)
        return redis.call('ZCARD',t..':waiters')>0
    end
    return true
end
if op=='priority' then
    local changed
    if ARGV[4]=='1' then
        changed=redis.call('HSET',priority,id,ARGV[3])
        if redis.call('ZSCORE',standby,id) then
            redis.call('ZADD',special,rank('priority',id),id)
        end
    else
        changed=redis.call('HDEL',priority,id)
        redis.call('ZREM',special,id)
    end
    if changed==1 then redis.call('HINCRBY',budget,'version',1) end
    return ''
end

if op=='snapshot' then
    local left,at=balance()
    local result={standbyRemaining=now>=num(budget,'standbyAt',0) and 1 or 0,
        emergencyRemaining=left,emergencyRefillAtMs=at,
        emergencyRunning=redis.call('ZCOUNT',active,'('..now,'+inf'),
        version=num(budget,'version',0)}
    local marked=redis.call('HVALS',priority)
    if #marked>0 then
        result.priority={}
        for _,raw in ipairs(marked) do table.insert(result.priority,cjson.decode(raw)) end
    end
    local rows={}
    redis.call('ZREMRANGEBYSCORE',live,'-inf',now-2*liveFor)
    for _,key in ipairs(redis.call('ZREVRANGE',live,0,-1)) do
        local t=p..key
        local mode=redis.call('HGET',t,'mode')
        if mode then
            local running=(tonumber(redis.call('ZSCORE',leases,key)) or 0)>now
            local reason=redis.call('HGET',t,'reason')
            if running then reason='probing'
            elseif redis.call('HGET',t,'round') and not valid(t) then reason='expired' end
            local sent=num(t,'checked',0)
            local checked=math.min(num(t,'total',0),sent+num(t,'prior',0))
            local receipt=redis.call('HGET',t,'receipt')
            if receipt then
                result.receipts=result.receipts or {}
                result.receipts[key]=receipt
            end
            table.insert(rows,{mode=mode,model=redis.call('HGET',t,'model'),family=redis.call('HGET',t,'family'),
                reason=reason,checked=checked,remaining=math.max(0,num(t,'total',0)-checked),
                lastRecovery=redis.call('HGET',t,'lastRecovery') or '',recoveredAtMs=num(t,'recoveredAt',0),
                running=running and 1 or 0,dispatched=sent})
        end
    end
    if #rows>0 then result.targets=rows end
    return cjson.encode(result)
end


if op=='stop' then
    if tonumber(ARGV[3])>0 then stop(id,'healthy')
    elseif redis.call('HGET',p..id,'mode')=='standby' then stop(id,'stopped') end
    return ''
end

if op=='ticket' then
    local t=p..id
    if ARGV[5]=='read' and redis.call('EXISTS',p..'ok:'..ARGV[3])==1 then return 'healthy' end
    if redis.call('HGET',t,'round')~=ARGV[3] then return 'stopped' end
    if ARGV[5]=='cancel' then
        redis.call('ZREM',t..':waiters',ARGV[4])
        if not valid(t) then stop(id,'stopped') end
        return ''
    end
    if valid(t) then return 'waiting' end
    return 'stopped'
end

if op=='nominate' then
    local t=p..id
    local mode,round,wait=ARGV[3],ARGV[4],tonumber(ARGV[5])
    local req,total,model,family,trace=ARGV[6],tonumber(ARGV[7]),ARGV[8],ARGV[9],ARGV[10]
    local deadline=now+liveFor
    if mode~='standby' then
        if wait>0 then deadline=now+wait else deadline=now+10000 end
    end
    local function join()
        if wait>0 and redis.call('HGET',t,'waiting')=='1' then
            redis.call('ZADD',t..':waiters',deadline,round)
            redis.call('PEXPIREAT',t..':waiters',num(t,'until',deadline))
        end
    end
    local prior=redis.call('HGET',t,'round')
    local previous=redis.call('HGET',t,'mode')
    if prior and valid(t) and mode==previous then
        if mode=='standby' then
            if trace~='' and redis.call('HGET',t,'trace')==trace then return '' end
            redis.call('HSET',t,'until',deadline,'trace',trace,'req',req,'total',total)
            redis.call('PEXPIRE',t,2*liveFor)
            redis.call('ZADD',live,now,id)
            if redis.call('HGET',t,'started')=='1' then redis.call('HSET',t,'again',1) end
        elseif mode=='emergency' then
            join()
        end
        return prior
    end
    if prior then stop(id,'stopped') end
    if trace~='' and redis.call('HGET',t,'trace')==trace and previous==mode then return '' end
    local limit=1
    if mode=='emergency' then
        local credits=balance()
        if credits==0 then
            if previous~='emergency' then redis.call('HSET',t,'checked',0,'prior',0,'total',total) end
            redis.call('HSET',t,'model',model,'family',family,'mode',mode,'reason','budget')
            redis.call('PEXPIRE',t,2*liveFor)
            redis.call('ZADD',live,now,id)
            return ''
        end
        if wait>0 then limit=math.min(total,credits) end
    elseif mode=='assist' then
        if not redis.call('SET',root..'assist:'..id,round,'PX',math.min(10000,deadline-now),'NX') then return '' end
    end
    redis.call('HSET',t,'req',req,'model',model,'family',family,'trace',trace,'mode',mode,
        'round',round,'until',deadline,'reason','pending','limit',limit,'total',total,
        'checked',0,'prior',0,'waiting',mode=='emergency' and wait>0 and 1 or 0)
    redis.call('PEXPIRE',t,mode=='assist' and math.max(leaseFor*2,deadline-now) or 2*liveFor)
    if mode~='assist' then
        redis.call('ZADD',live,now,id)
        redis.call('ZREMRANGEBYSCORE',live,'-inf',now-2*liveFor)
    end
    join()
    -- A change of mode supersedes a not-yet-started lease. Running probes
    -- finish under the original mode/budget and then wake the new demand.
    if not redis.call('ZSCORE',leases,id) then enqueue(id,mode) end
    return round
end


if op=='take' then
    -- Bounded maintenance makes crashes conservative without letting stale
    -- waiters, expired claims or deferred work block the head of the queue.
    for _,key in ipairs(redis.call('ZRANGEBYSCORE',leases,'-inf',now,'LIMIT',0,16)) do
        local t=p..key
        redis.call('ZREM',leases,key)
        redis.call('ZREM',active,key)
        if redis.call('HGET',t,'leaseRound')==redis.call('HGET',t,'round') then
            stop(key,'unknown')
        elseif valid(t) then enqueue(key,redis.call('HGET',t,'mode')) end
        redis.call('HDEL',t,'leaseRound','token')
    end
    for _,key in ipairs(redis.call('ZRANGEBYSCORE',delayed,'-inf',now,'LIMIT',0,16)) do
        redis.call('ZREM',delayed,key)
        if valid(p..key) then enqueue(key,redis.call('HGET',p..key,'mode'))
        else stop(key,'expired') end
    end
    local function pick()
        if redis.call('ZCARD',active)<2 then
            local emergency=head(p..'emergency')
            if emergency then return emergency,'emergency' end
        end
        local assist=head(p..'assist')
        if assist then return assist,'assist' end
        if now>=num(budget,'standbyAt',0) then
            local preferred=num(budget,'special',0)==1 and redis.call('ZCARD',special)<redis.call('ZCARD',standby)
            if preferred and head(special) then return head(special),'priority' end
            return head(standby),'all'
        end
    end
    local function schedule()
        if redis.call('ZCARD',standby)>0 then wake(math.max(now,num(budget,'standbyAt',0))) end
        if head(p..'assist') or (head(p..'emergency') and redis.call('ZCARD',active)<2) then wake(now) end
        local leaseAt=nextAt(leases)
        local delayAt=nextAt(delayed)
        if leaseAt then wake(leaseAt) end
        if delayAt then wake(delayAt) end
    end
    for n=1,16 do
        local key,lane=pick()
        if not key then break end
        local t=p..key
        local mode=redis.call('HGET',t,'mode')
        local left,at=balance()
        if not valid(t) then stop(key,'expired')
        elseif mode=='emergency' and left==0 then stop(key,'budget')
        else
            if mode=='standby' then
                redis.call('HSET',budget,'standbyAt',now+hour)
            elseif mode=='emergency' then
                if left==12 then at=now+refill end
                redis.call('HSET',budget,'credits',left-1,'next',at)
                redis.call('ZADD',active,now+leaseFor,key)
            end
            remove(key)
            redis.call('ZADD',leases,now+leaseFor,key)
            redis.call('HSET',t,'token',ARGV[1],'lane',lane,'leaseMode',mode,
                'leaseRound',redis.call('HGET',t,'round'))
            local seen=redis.call('HGETALL',mode=='standby' and t..':used' or t..':seen')
            local result={Group=g,Target=key,Request=redis.call('HGET',t,'req'),Dispatched=num(t,'checked',0),
                Cursor=redis.call('HGET',p..'cursor',key) or ''}
            if #seen>0 then
                result.Checked={}
                for i=1,#seen,2 do result.Checked[seen[i]]=seen[i+1] end
            end
            schedule()
            return cjson.encode(result)
        end
    end
    schedule()
    return ''
end

local t=p..id
if redis.call('HGET',t,'token')~=ARGV[3] or (tonumber(redis.call('ZSCORE',leases,id)) or 0)<=now then
    return ''
end
local mode=redis.call('HGET',t,'leaseMode')
local same=redis.call('HGET',t,'leaseRound')==redis.call('HGET',t,'round')
if op=='current' then
    if not same or not valid(t) then return '' end
    if ARGV[4]=='eligible' then return 'yes' end
    if ARGV[4]=='start' then
        if mode=='standby' and num(t,'prior',0)<tonumber(ARGV[5]) then redis.call('HSET',t,'prior',ARGV[5]) end
        redis.call('HSET',t,'started',1)
        redis.call('HDEL',t,'again')
    elseif ARGV[4]=='exhausted' and mode=='standby' then
        if redis.call('HGET',t..':used',ARGV[5])~=ARGV[6] then
            redis.call('HSET',t..':used',ARGV[5],ARGV[6])
            redis.call('HSET',t,'prior',math.max(num(t,'prior',0),tonumber(ARGV[7]))+1)
        end
    elseif redis.call('HGET',t,'waiting')~='1' then return '' end
    return 'yes'
end


if op=='complete' then
    local source,stamp,sent,reason=ARGV[4],ARGV[5],ARGV[6]=='1',ARGV[7]
    redis.call('ZREM',leases,id)
    redis.call('ZREM',active,id)
    redis.call('HDEL',t,'token','leaseRound','started')
    if sent then
        if reason=='healthy' and mode~='assist' and ARGV[9]~='' then
            redis.call('HSET',t,'receipt',ARGV[9],'lastRecovery',mode,'recoveredAt',now)
        end
        if mode~='assist' then redis.call('HSET',p..'cursor',id,source) end
        if mode=='standby' then
            local lane=redis.call('HGET',t,'lane')
            redis.call('HSET',p..'ranks',lane..id,sequence())
            redis.call('HSET',budget,'special',1-num(budget,'special',0))
            redis.call('HSET',t..':used',source,stamp)
        elseif mode=='emergency' then
            if ARGV[10]=='1' then redis.call('DEL',t..':seen') end
            redis.call('HSET',t..':seen',source,stamp)
        end
    elseif mode=='standby' then
        redis.call('HSET',budget,'standbyAt',0)
    elseif mode=='emergency' then
        local left,at=balance()
        left=math.min(12,left+1)
        redis.call('HSET',budget,'credits',left,'next',left==12 and 0 or at)
    end
    wake(now)
    if not same then
        -- Cancellation detaches the last waiter but should not erase the
        -- cost or success of a real attempt that was already on the wire.
        if sent and not redis.call('HGET',t,'round') and redis.call('HGET',t,'mode')==mode then
            redis.call('HINCRBY',t,'checked',1)
            if reason=='healthy' then redis.call('HSET',t,'reason','healthy') end
        end
        if valid(t) then enqueue(id,redis.call('HGET',t,'mode')) end
        return ''
    end
    if mode=='standby' and num(t,'prior',0)<tonumber(ARGV[8]) then redis.call('HSET',t,'prior',ARGV[8]) end
    local checked=num(t,'checked',0)
    -- Ordered excludes both prior searches and this search's attempts.
    if mode=='emergency' then redis.call('HSET',t,'prior',math.max(0,tonumber(ARGV[8])-checked)) end
    if sent then checked=redis.call('HINCRBY',t,'checked',1) end
    if reason=='healthy' then stop(id,reason)
    elseif not valid(t) then stop(id,'expired')
    elseif mode=='standby' and sent and redis.call('HGET',t,'again')=='1' then
        redis.call('HDEL',t,'again')
        redis.call('HSET',t,'reason','pending','checked',0)
        enqueue(id,mode)
    elseif mode=='emergency' and sent and reason~='unknown' and checked+num(t,'prior',0)>=num(t,'total',0) then
        stop(id,'exhausted')
    elseif mode=='emergency' and sent and reason~='unknown' and checked<num(t,'limit',0) and balance()>0 then
        redis.call('HSET',t,'reason','pending')
        enqueue(id,mode)
    elseif not sent and (reason=='blocked' or reason=='cooldown' or reason=='backoff') and (mode=='standby' or redis.call('HGET',t,'waiting')=='1') then
        redis.call('HSET',t,'reason',reason)
        redis.call('ZADD',delayed,now+1000,id)
    elseif mode=='standby' and checked+num(t,'prior',0)>=num(t,'total',0) and reason~='unknown' then stop(id,'limit')
    elseif mode=='emergency' and sent and reason~='unknown' then
        if balance()==0 or redis.call('HGET',t,'waiting')=='1' then stop(id,'budget')
        else stop(id,'stopped') end
    else stop(id,reason) end
    return ''
end
return redis.error_reply('model demand: unknown command')
