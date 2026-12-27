package gatewayaccounteffects

import (
	"context"
	"fmt"
	"strconv"
)

// RecordManualVerification 只接收已提交的隔离状态变化。首次隔离复用
// 普通失败意图，验证恢复主动关闭旧代，避免下一次首次隔离继承休眠。
func (s *RedisKeyModelRuntimeStore) RecordManualVerification(ctx context.Context, capability CapabilityKey, taskID string, configRevision, retiredRevision, observedAtMs int64, success bool) error {
	if !success {
		id := "health_verification:" + taskID
		result, err := s.RecordFailure(ctx, KeyModelFailureIntent{
			SourceConfigRevision: configRevision, RetiredConfigRevision: retiredRevision,
			IntentID: id, RequestID: id, AttemptID: id, Capability: capability, ObservedAtMs: observedAtMs,
			Outcome: KeyModelOutcomeUpstreamNotComplete, SourceFence: sourceFence(GatewayKeyModelCapability{Capability: capability}),
		})
		if err != nil {
			return err
		}
		if result.Status != KeyModelMutationApplied && result.Status != KeyModelMutationIdempotent {
			return fmt.Errorf("手动验证首次隔离未进入复测: %s", result.Status)
		}
		return nil
	}
	hash, err := CapabilityHash(capability)
	if err != nil {
		return err
	}
	_, err = s.evalWithSingleRetry(ctx, "手动验证恢复", closeVerifiedPathScript,
		[]string{s.keys.State(hash), s.keys.Due(), s.keys.Closed(), s.keys.Receipt("health_verified:" + taskID)},
		[]string{hash, strconv.FormatInt(capability.DispatchRevision, 10), strconv.FormatInt(observedAtMs, 10), strconv.FormatInt(keyModelClosedRetentionMs, 10), strconv.FormatInt(configRevision, 10)})
	return err
}

// 与前台 verifiedAt 判断一致。独立租约、真实并发和 RPM 仍由持有者结算，
// 此处只作废旧路径的恢复写回资格，不代替在途请求释放资源。
const closeVerifiedPathScript = `
if redis.call('EXISTS', KEYS[4]) == 1 then return 0 end
local raw = redis.call('GET', KEYS[1])
if not raw then return 0 end
local state = cjson.decode(raw)
local verified = tonumber(ARGV[3])
if state.capabilityHash ~= ARGV[1] or tonumber(state.dispatchRevision) ~= tonumber(ARGV[2]) or
   tonumber(state.sourceConfigRevision or 0) > tonumber(ARGV[5]) or
   state.phase == 'CLOSED' or tonumber(state.lastObservedAtMs) > verified then return 0 end
state.phase, state.retryAtMs, state.probeLease = 'CLOSED', nil, nil
state.lastObservedAtMs, state.lastOutcome = verified, 'complete_success'
state.recoverySuccessCount, state.lastRecoverySuccessAtMs = 0, nil
redis.call('SET', KEYS[1], cjson.encode(state))
redis.call('ZREM', KEYS[2], ARGV[1])
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
redis.call('ZADD', KEYS[3], now + tonumber(ARGV[4]), ARGV[1])
redis.call('SET', KEYS[4], '1', 'PX', ARGV[4])
return 1
`
