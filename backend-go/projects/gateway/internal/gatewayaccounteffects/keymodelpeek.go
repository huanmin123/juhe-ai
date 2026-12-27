package gatewayaccounteffects

import (
	"context"
	"fmt"
	"strconv"
)

// PeekForeground 只提示是否值得重新尝试；真正发送仍须通过 AdmitForeground。
// 保留过期项交给原子准入清理，复查本身不分配租约、不推进唤醒序号。
func (s *InMemoryKeyModelRuntimeStore) PeekForeground(ctx context.Context, route GatewayKeyModelCapability) (KeyModelForegroundDecision, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	hash, err := CapabilityHash(route.Capability)
	if err != nil {
		return "", err
	}
	sourceHash, err := SourceAdmissionHash(route.Capability)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := NowMs(s.clock)
	if !route.BackgroundProbeDisabled {
		if state, ok := s.states[hash]; ok && state.DispatchRevision == route.Capability.DispatchRevision && state.Phase != KeyModelPhaseClosed &&
			(route.RetiredConfigRevision == 0 || state.SourceConfigRevision > route.RetiredConfigRevision) &&
			(route.VerifiedAtMs == 0 || route.VerifiedAtMs < state.LastObservedAtMs) {
			return ForegroundBlocked, nil
		}
		if fence := s.mainFences[hash]; fence != nil && fence.expiresAtMs > now {
			return ForegroundBlocked, nil
		}
	}
	if route.VerifiedAtMs > 0 {
		return ForegroundAdmitted, nil
	}
	admissionHash := hash
	if !s.sourceReady[sourceHash] {
		admissionHash = sourceHash
	}
	active := 0
	for _, until := range s.permits[admissionHash] {
		if until > now {
			active++
		}
	}
	return DecideKeyModelForegroundAdmission(KeyModelPhaseClosed, active)
}

// PeekForeground 在一个只读脚本里检查状态、主探测栅栏和可用名额。
// 与 admitKeyModelForegroundScript 一致，手动模式仍受并发数约束。
func (s *RedisKeyModelRuntimeStore) PeekForeground(ctx context.Context, route GatewayKeyModelCapability) (KeyModelForegroundDecision, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	hash, err := CapabilityHash(route.Capability)
	if err != nil {
		return "", err
	}
	sourceHash, err := SourceAdmissionHash(route.Capability)
	if err != nil {
		return "", err
	}
	result, err := s.evalWithSingleRetry(ctx, "Key-model foreground 余量复查", peekKeyModelForegroundScript, []string{
		s.keys.State(hash), s.keys.Admission(hash), s.keys.MainProbeFence(hash),
		s.keys.SourceReady(sourceHash), s.keys.Admission(sourceHash),
	}, []string{
		strconv.FormatInt(route.Capability.DispatchRevision, 10),
		strconv.FormatBool(route.BackgroundProbeDisabled),
		strconv.Itoa(KeyModelForegroundLimit), strconv.FormatInt(route.VerifiedAtMs, 10),
		strconv.FormatInt(route.RetiredConfigRevision, 10),
	})
	if err != nil {
		return "", err
	}
	status, err := redisString(result)
	if err != nil {
		return "", err
	}
	switch decision := KeyModelForegroundDecision(status); decision {
	case ForegroundAdmitted, ForegroundBusy, ForegroundBlocked:
		return decision, nil
	default:
		return "", fmt.Errorf("Key-model foreground 余量复查返回未知状态：%s", status)
	}
}

const peekKeyModelForegroundScript = `
if ARGV[2] ~= 'true' then
  local raw = redis.call('GET', KEYS[1])
  if raw then
    local state = cjson.decode(raw)
    if tonumber(state.dispatchRevision) == tonumber(ARGV[1]) and state.phase ~= 'CLOSED' and
       (tonumber(ARGV[5]) == 0 or tonumber(state.sourceConfigRevision or 0) > tonumber(ARGV[5])) and
       (tonumber(ARGV[4]) == 0 or tonumber(ARGV[4]) < tonumber(state.lastObservedAtMs)) then return 'blocked' end
  end
  if redis.call('EXISTS', KEYS[3]) == 1 then return 'blocked' end
end
if tonumber(ARGV[4]) > 0 then return 'admitted' end
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local admissionKey = KEYS[2]
if redis.call('EXISTS', KEYS[4]) == 0 then admissionKey = KEYS[5] end
if redis.call('ZCOUNT', admissionKey, now + 1, '+inf') >= tonumber(ARGV[3]) then return 'busy' end
return 'admitted'
`
