package gatewayaccounteffects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/redis/go-redis/v9"
)

// KeyModelRedisGroup mirrors the redis group name shared with Node
// (redisNamespacedKey('gateway-account-circuit-key-model')) and with
// jobs/internal/keymodelrecovery (redisGroup).
const KeyModelRedisGroup = "gateway-account-circuit-key-model"

// KeyModelRedisKeys mirrors KeyModelRedisKeys. The layout overlaps the
// jobs/keymodelrecovery RedisKeys for the state/due/closed family (same
// canonical hash, same state JSON); receipt/admission/wake/fence keys are
// gateway-runtime-only extensions.
type KeyModelRedisKeys struct {
	Prefix string
}

var keyModelNamespacePartPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

// NewKeyModelRedisKeys builds the key family; the namespace follows the
// `juhe-ai:<namespace>:<group>` convention shared with the jobs runner.
func NewKeyModelRedisKeys(namespace string) (KeyModelRedisKeys, error) {
	if !keyModelNamespacePartPattern.MatchString(strings.TrimSpace(namespace)) {
		return KeyModelRedisKeys{}, errors.New("Redis namespace 无效")
	}
	return KeyModelRedisKeys{Prefix: rediscfg.NamespacedKey("juhe-ai:"+KeyModelRedisGroup, strings.TrimSpace(namespace))}, nil
}

// State mirrors keys.state(hash).
func (k KeyModelRedisKeys) State(hash string) string { return k.Prefix + ":state:" + hash }

// RecoveryLease matches jobs/keymodelrecovery.RedisKeys.Lease, including
// first-use probes that have no model health row yet.
func (k KeyModelRedisKeys) RecoveryLease(hash string) string { return k.Prefix + ":lease:" + hash }

// Due mirrors keys.due.
func (k KeyModelRedisKeys) Due() string { return k.Prefix + ":due" }

// Closed mirrors keys.closed.
func (k KeyModelRedisKeys) Closed() string { return k.Prefix + ":closed" }

// Receipt mirrors keys.receipt(intentId).
func (k KeyModelRedisKeys) Receipt(intentID string) string { return k.Prefix + ":receipt:" + intentID }

// Admission mirrors keys.admission(hash).
func (k KeyModelRedisKeys) Admission(hash string) string { return k.Prefix + ":admission:" + hash }

// AdmissionLease mirrors keys.admissionLease(hash, attemptId).
func (k KeyModelRedisKeys) AdmissionLease(hash, attemptID string) string {
	return k.Prefix + ":admissionLease:" + hash + ":" + attemptID
}

// AdmissionWake mirrors keys.admissionWake(hash).
func (k KeyModelRedisKeys) AdmissionWake(hash string) string {
	return k.Prefix + ":admissionWake:" + hash
}

// SourceReady mirrors the physical-source first-use success marker.
func (k KeyModelRedisKeys) SourceReady(sourceHash string) string {
	return k.Prefix + ":sourceReady:" + sourceHash
}

// MainProbeFence mirrors keys.mainProbeFence(hash).
func (k KeyModelRedisKeys) MainProbeFence(hash string) string {
	return k.Prefix + ":mainProbeFence:" + hash
}

// J1Confirmation mirrors keys.j1Confirmation(sourceHash, revision).
func (k KeyModelRedisKeys) J1Confirmation(sourceHash string, revision int64) string {
	return k.Prefix + ":j1Confirmation:" + sourceHash + ":" + strconv.FormatInt(revision, 10)
}

// AdmissionEvents mirrors keys.admissionEvents.
func (k KeyModelRedisKeys) AdmissionEvents() string { return k.Prefix + ":admission-events" }

// Capacity mirrors keys.capacity.
func (k KeyModelRedisKeys) Capacity() string { return k.Prefix + ":capacity" }

// KeyModelRedisStoreOptions carries the constructor arguments.
type KeyModelRedisStoreOptions struct {
	RedisURL  string
	Namespace string
	// EvalRunner replaces EVAL in tests (mirrors the Node evalRunner hook).
	EvalRunner func(script string, keys []string, args []string) (any, error)
}

// RedisKeyModelRuntimeStore mirrors RedisKeyModelRuntimeStore.
type RedisKeyModelRuntimeStore struct {
	redisURL   string
	keys       KeyModelRedisKeys
	evalRunner func(script string, keys []string, args []string) (any, error)

	once   sync.Once
	client redis.UniversalClient
	err    error
}

// NewRedisKeyModelRuntimeStore mirrors the constructor.
func NewRedisKeyModelRuntimeStore(options KeyModelRedisStoreOptions) (*RedisKeyModelRuntimeStore, error) {
	redisURL, err := requireKeyModelText(options.RedisURL, "redisUrl")
	if err != nil {
		return nil, errors.New("启用 Key-model Redis state 必须配置 JUHE_AI_REDIS_URL")
	}
	keys, err := NewKeyModelRedisKeys(options.Namespace)
	if err != nil {
		return nil, err
	}
	return &RedisKeyModelRuntimeStore{
		redisURL:   redisURL,
		keys:       keys,
		evalRunner: options.EvalRunner,
	}, nil
}

// Keys exposes the key family.
func (s *RedisKeyModelRuntimeStore) Keys() KeyModelRedisKeys { return s.keys }

// Close releases the underlying client.
func (s *RedisKeyModelRuntimeStore) Close() error {
	s.once.Do(func() {})
	if s.client != nil {
		return s.client.Close()
	}
	return nil
}

func (s *RedisKeyModelRuntimeStore) clientForUse(ctx context.Context) (redis.UniversalClient, error) {
	s.once.Do(func() {
		client, err := rediscfg.NewUniversalClient(rediscfg.Config{URL: s.redisURL})
		if err != nil {
			s.err = err
			return
		}
		s.client = client
	})
	if s.err != nil {
		return nil, s.err
	}
	return s.client, nil
}

// Get implements KeyModelRuntimeStore.
func (s *RedisKeyModelRuntimeStore) Get(ctx context.Context, capability CapabilityKey) (*KeyModelState, error) {
	hash, err := CapabilityHash(capability)
	if err != nil {
		return nil, err
	}
	value, err := s.readWithSingleRetry(ctx, s.keys.State(hash))
	if err != nil {
		return nil, err
	}
	if value == nil {
		return nil, nil
	}
	state, err := parseKeyModelState(*value, hash, capability.DispatchRevision)
	if err != nil {
		return nil, err
	}
	return &state, nil
}

// RecordFailure implements KeyModelRuntimeStore.
func (s *RedisKeyModelRuntimeStore) RecordFailure(ctx context.Context, intent KeyModelFailureIntent) (KeyModelFailureResult, error) {
	if err := validateFailureIntent(intent); err != nil {
		return KeyModelFailureResult{}, err
	}
	state, err := CreateKeyModelOpenState(intent.Capability, intent.ObservedAtMs)
	if err != nil {
		return KeyModelFailureResult{}, err
	}
	state.SourceConfigRevision = intent.SourceConfigRevision
	hash := state.CapabilityHash
	admissionHash := hash
	if intent.Permit != nil && intent.Permit.CapabilityHash != hash {
		return KeyModelFailureResult{}, errors.New("Key-model 失败意图 permit 与 CapabilityKey 不匹配")
	}
	if intent.Permit != nil && intent.Permit.AdmissionHash != "" {
		admissionHash = intent.Permit.AdmissionHash
	}
	attemptID := intent.AttemptID
	if intent.Permit != nil {
		attemptID = intent.Permit.AttemptID
	}
	result, err := s.evalWithSingleRetry(ctx, "Key-model 失败意图写入", recordKeyModelFailureScript, []string{
		s.keys.State(state.CapabilityHash),
		s.keys.Due(),
		s.keys.Receipt(intent.IntentID),
		s.keys.Capacity(),
		s.keys.Admission(admissionHash),
		s.keys.AdmissionLease(admissionHash, attemptID),
		s.keys.AdmissionWake(admissionHash),
		s.keys.Closed(),
	}, []string{
		string(mustJSON(state)),
		strconv.FormatInt(intent.Capability.DispatchRevision, 10),
		"50000",
		strconv.FormatInt(5*60_000, 10),
		attemptID,
		admissionHash,
		s.keys.AdmissionEvents(), strconv.FormatInt(intent.RetiredConfigRevision, 10),
	})
	if err != nil {
		return KeyModelFailureResult{}, err
	}
	array, err := redisArray(result)
	if err != nil {
		return KeyModelFailureResult{}, err
	}
	status, err := redisString(array[0])
	if err != nil {
		return KeyModelFailureResult{}, err
	}
	switch status {
	case "capacity_exhausted", "stale":
		return KeyModelFailureResult{Status: KeyModelMutationStatus(status)}, nil
	case "applied", "idempotent":
	default:
		return KeyModelFailureResult{}, fmt.Errorf("Key-model 失败意图返回未知状态：%s", status)
	}
	parsed, err := parseKeyModelState(redisValueString(array[1]), state.CapabilityHash, intent.Capability.DispatchRevision)
	if err != nil {
		return KeyModelFailureResult{}, err
	}
	return KeyModelFailureResult{Status: KeyModelMutationStatus(status), State: &parsed, Applied: status == "applied"}, nil
}

// AdmitForeground implements KeyModelRuntimeStore.
func (s *RedisKeyModelRuntimeStore) AdmitForeground(ctx context.Context, route GatewayKeyModelCapability, attemptID string) (KeyModelAdmissionResult, error) {
	capability := route.Capability
	hash, err := CapabilityHash(capability)
	if err != nil {
		return KeyModelAdmissionResult{}, err
	}
	sourceHash, err := SourceAdmissionHash(capability)
	if err != nil {
		return KeyModelAdmissionResult{}, err
	}
	normalizedAttemptID, err := requireKeyModelText(attemptID, "attemptId")
	if err != nil {
		return KeyModelAdmissionResult{}, err
	}
	admissionHash := pathAdmissionHash(hash, route.VerifiedAtMs)
	result, err := s.evalWithSingleRetry(ctx, "Key-model foreground admission", admitKeyModelForegroundScript, []string{
		s.keys.State(hash),
		s.keys.Admission(admissionHash),
		s.keys.AdmissionLease(admissionHash, normalizedAttemptID),
		s.keys.AdmissionWake(admissionHash),
		s.keys.MainProbeFence(hash),
		s.keys.SourceReady(sourceHash),
		s.keys.Admission(sourceHash),
		s.keys.AdmissionLease(sourceHash, normalizedAttemptID),
		s.keys.AdmissionWake(sourceHash), s.keys.Due(), s.keys.Closed(),
	}, []string{
		normalizedAttemptID,
		strconv.FormatInt(KeyModelForegroundPrecommitLeaseMs, 10),
		strconv.Itoa(KeyModelForegroundLimit),
		strconv.FormatInt(capability.DispatchRevision, 10),
		strconv.FormatBool(route.BackgroundProbeDisabled), strconv.FormatInt(route.VerifiedAtMs, 10),
		strconv.FormatInt(route.RetiredConfigRevision, 10),
	})
	if err != nil {
		return KeyModelAdmissionResult{}, err
	}
	array, err := redisArray(result)
	if err != nil {
		return KeyModelAdmissionResult{}, err
	}
	status, err := redisString(array[0])
	if err != nil {
		return KeyModelAdmissionResult{}, err
	}
	wakeSequence, err := finiteRedisInteger(array[1])
	if err != nil {
		return KeyModelAdmissionResult{}, err
	}
	if status == "busy" || status == "blocked" {
		return KeyModelAdmissionResult{Status: KeyModelForegroundDecision(status), WakeSequence: wakeSequence}, nil
	}
	if status != "admitted" && status != "idempotent" {
		return KeyModelAdmissionResult{}, fmt.Errorf("Key-model admission 返回未知状态：%s", status)
	}
	leaseUntilMs, err := finiteRedisInteger(array[2])
	if err != nil {
		return KeyModelAdmissionResult{}, err
	}
	if len(array) > 3 {
		if scope, scopeErr := redisString(array[3]); scopeErr == nil && scope == "source" {
			admissionHash = sourceHash
		}
	}
	return KeyModelAdmissionResult{
		Status: ForegroundAdmitted,
		Permit: &KeyModelForegroundPermit{CapabilityHash: hash, AdmissionHash: admissionHash, AttemptID: normalizedAttemptID, LeaseUntilMs: leaseUntilMs},
	}, nil
}

// ReleaseForeground implements KeyModelRuntimeStore.
func (s *RedisKeyModelRuntimeStore) ReleaseForeground(ctx context.Context, permit KeyModelForegroundPermit) (bool, error) {
	hash := permit.AdmissionHash
	if hash == "" {
		hash = permit.CapabilityHash
	}
	hash, err := requiredCapabilityHash(hash)
	if err != nil {
		return false, err
	}
	attemptID, err := requireKeyModelText(permit.AttemptID, "attemptId")
	if err != nil {
		return false, err
	}
	result, err := s.evalWithSingleRetry(ctx, "Key-model foreground permit 释放", releaseKeyModelForegroundScript, []string{
		s.keys.Admission(hash),
		s.keys.AdmissionLease(hash, attemptID),
		s.keys.AdmissionWake(hash),
	}, []string{hash, attemptID, s.keys.AdmissionEvents()})
	if err != nil {
		return false, err
	}
	array, err := redisArray(result)
	if err != nil {
		return false, err
	}
	value, err := finiteRedisInteger(array[0])
	if err != nil {
		return false, err
	}
	return value == 1, nil
}

// RenewForeground implements KeyModelRuntimeStore.
func (s *RedisKeyModelRuntimeStore) RenewForeground(ctx context.Context, permit KeyModelForegroundPermit) (*KeyModelForegroundPermit, error) {
	hash := permit.AdmissionHash
	if hash == "" {
		hash = permit.CapabilityHash
	}
	hash, err := requiredCapabilityHash(hash)
	if err != nil {
		return nil, err
	}
	attemptID, err := requireKeyModelText(permit.AttemptID, "attemptId")
	if err != nil {
		return nil, err
	}
	result, err := s.evalWithSingleRetry(ctx, "Key-model foreground permit 续租", renewKeyModelForegroundScript, []string{
		s.keys.Admission(hash),
		s.keys.AdmissionLease(hash, attemptID),
	}, []string{attemptID, strconv.FormatInt(KeyModelForegroundPrecommitLeaseMs, 10)})
	if err != nil {
		return nil, err
	}
	array, err := redisArray(result)
	if err != nil {
		return nil, err
	}
	status, err := redisString(array[0])
	if err != nil {
		return nil, err
	}
	if status == "lost" {
		return nil, nil
	}
	if status != "renewed" {
		return nil, fmt.Errorf("Key-model foreground 续租返回未知状态：%s", status)
	}
	leaseUntilMs, err := finiteRedisInteger(array[1])
	if err != nil {
		return nil, err
	}
	return &KeyModelForegroundPermit{CapabilityHash: permit.CapabilityHash, AdmissionHash: hash, AttemptID: attemptID, LeaseUntilMs: leaseUntilMs}, nil
}

// RecordCompleteSuccess establishes source-level first-use evidence. The
// attempt settlement path releases the actual foreground scope separately.
func (s *RedisKeyModelRuntimeStore) RecordCompleteSuccess(ctx context.Context, route GatewayKeyModelCapability) error {
	sourceHash, err := SourceAdmissionHash(route.Capability)
	if err != nil {
		return err
	}
	client, err := s.clientForUse(ctx)
	if err != nil {
		return err
	}
	return client.Set(ctx, s.keys.SourceReady(sourceHash), "1", 0).Err()
}

// RecordMainProbeFailure implements KeyModelRuntimeStore.
func (s *RedisKeyModelRuntimeStore) RecordMainProbeFailure(ctx context.Context, capability CapabilityKey, permit KeyModelForegroundPermit) error {
	hash, err := CapabilityHash(capability)
	if err != nil {
		return err
	}
	if permit.CapabilityHash != hash {
		return errors.New("MainProbe fence permit 与 CapabilityKey 不匹配")
	}
	admissionHash := permit.AdmissionHash
	if admissionHash == "" {
		admissionHash = hash
	}
	_, err = s.evalWithSingleRetry(ctx, "MainProbe foreground fence 写入", recordMainProbeFenceScript, []string{
		s.keys.MainProbeFence(hash),
		s.keys.Admission(admissionHash),
		s.keys.AdmissionLease(admissionHash, permit.AttemptID),
		s.keys.AdmissionWake(admissionHash),
	}, []string{permit.AttemptID, hash, "90000", s.keys.AdmissionEvents()})
	return err
}

// ClearMainProbeFence implements KeyModelRuntimeStore. 多 key 退役后无获胜者
// 指纹比对：fence 归属只按 capabilityHash + ownerID 判定（原 winnerKeyFingerprint
// 参数与 fence.KeyFingerprint 比对随 key 维度删除），Lua 脚本与键结构不变。
func (s *RedisKeyModelRuntimeStore) ClearMainProbeFence(ctx context.Context, fence KeyModelFenceReference) (bool, error) {
	hash, err := requiredCapabilityHash(fence.CapabilityHash)
	if err != nil {
		return false, err
	}
	if !isSafeInteger(fence.DispatchRevision) || fence.DispatchRevision < 1 {
		return false, nil
	}
	ownerID, err := requireKeyModelText(fence.OwnerID, "ownerId")
	if err != nil {
		return false, err
	}
	result, err := s.evalWithSingleRetry(ctx, "MainProbe fence 清理", clearMainProbeFenceScript, []string{
		s.keys.MainProbeFence(hash),
	}, []string{ownerID})
	if err != nil {
		return false, err
	}
	array, err := redisArray(result)
	if err != nil {
		return false, err
	}
	value, err := finiteRedisInteger(array[0])
	if err != nil {
		return false, err
	}
	return value == 1, nil
}

// DeferMainProbeFence implements KeyModelRuntimeStore.
func (s *RedisKeyModelRuntimeStore) DeferMainProbeFence(ctx context.Context, fence KeyModelFenceReference) (bool, error) {
	hash, err := requiredCapabilityHash(fence.CapabilityHash)
	if err != nil {
		return false, err
	}
	ownerID, err := requireKeyModelText(fence.OwnerID, "ownerId")
	if err != nil {
		return false, err
	}
	result, err := s.evalWithSingleRetry(ctx, "MainProbe fence unknown 延后", deferMainProbeFenceScript, []string{
		s.keys.MainProbeFence(hash),
	}, []string{ownerID, strconv.FormatInt(KeyModelMainProbeUnknownRetryMs, 10)})
	if err != nil {
		return false, err
	}
	array, err := redisArray(result)
	if err != nil {
		return false, err
	}
	value, err := finiteRedisInteger(array[0])
	if err != nil {
		return false, err
	}
	return value == 1, nil
}

// ClaimJ1Confirmation implements KeyModelRuntimeStore. 多 key 退役后无 key
// 维度：原 `j1-confirmation` 哨兵 KeyFingerprint 字段随 CapabilityKey 收口
// 删除，哨兵改为账户维度占位——其余必填字段沿用同一 `j1-confirmation` 占位
// 文本，Redis 键结构（prefix:j1Confirmation:sourceHash:revision）与 Lua 脚本
// 参数不变；sourceHash 值随 capability hash 算法变更整体失配（迁移窗按前缀
// 清理，限频状态可重建）。
func (s *RedisKeyModelRuntimeStore) ClaimJ1Confirmation(ctx context.Context, sourceAccountID string, dispatchRevision int64) (bool, error) {
	if _, err := requireKeyModelText(sourceAccountID, "credentialSourceAccountId"); err != nil {
		return false, err
	}
	sourceHash, err := CapabilityHash(CapabilityKey{
		CredentialSourceAccountID: sourceAccountID,
		ClientModel:               "j1-confirmation",
		ClientEndpointFamily:      "j1-confirmation",
		FinalUpstreamModel:        "j1-confirmation",
		UpstreamEndpointMode:      "j1-confirmation",
		DispatchRevision:          dispatchRevision,
	})
	if err != nil {
		return false, err
	}
	result, err := s.evalWithSingleRetry(ctx, "Key-model J1 confirmation 限频", claimJ1ConfirmationScript, []string{
		s.keys.J1Confirmation(sourceHash, dispatchRevision),
	}, []string{strconv.FormatInt(2*60_000, 10)})
	if err != nil {
		return false, err
	}
	array, err := redisArray(result)
	if err != nil {
		return false, err
	}
	status, err := redisString(array[0])
	if err != nil {
		return false, err
	}
	return status == "claimed", nil
}

func (s *RedisKeyModelRuntimeStore) readWithSingleRetry(ctx context.Context, key string) (*string, error) {
	client, err := s.clientForUse(ctx)
	if err != nil {
		return nil, err
	}
	value, firstErr := client.Get(ctx, key).Result()
	if firstErr == nil {
		return &value, nil
	}
	if errors.Is(firstErr, redis.Nil) {
		return nil, nil
	}
	time.Sleep(50 * time.Millisecond)
	value, secondErr := client.Get(ctx, key).Result()
	if secondErr == nil {
		return &value, nil
	}
	if errors.Is(secondErr, redis.Nil) {
		return nil, nil
	}
	return nil, fmt.Errorf("Key-model Redis state 连续两次读取失败: %v; %v", firstErr, secondErr)
}

func (s *RedisKeyModelRuntimeStore) evalWithSingleRetry(ctx context.Context, operationName, script string, keys, args []string) (any, error) {
	result, firstErr := s.eval(ctx, script, keys, args)
	if firstErr == nil {
		return result, nil
	}
	time.Sleep(50 * time.Millisecond)
	result, secondErr := s.eval(ctx, script, keys, args)
	if secondErr == nil {
		return result, nil
	}
	return nil, fmt.Errorf("%s连续两次失败: %v; %v", operationName, firstErr, secondErr)
}

func (s *RedisKeyModelRuntimeStore) eval(ctx context.Context, script string, keys, args []string) (any, error) {
	if s.evalRunner != nil {
		return s.evalRunner(script, keys, args)
	}
	client, err := s.clientForUse(ctx)
	if err != nil {
		return nil, err
	}
	deadline := time.Duration(KeyModelForegroundRedisOperationTimeoutMs) * time.Millisecond
	evalCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	return client.Eval(evalCtx, script, keys, toAnySlice(args)).Result()
}

func toAnySlice(values []string) []any {
	out := make([]any, 0, len(values))
	for _, value := range values {
		out = append(out, value)
	}
	return out
}

// mustJSON 序列化 Lua cjson 线形态载荷（原 apikeytransient.go 共享 helper，
// key 池退役后由 key-model 失败意图写入唯一消费；marshal 失败即 panic——
// 输入是受控结构体，不存在运行时失败路径）。
func mustJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

// recordKeyModelFailureScript mirrors recordKeyModelFailureScript byte for
// byte; it is the executable contract shared with in-flight Node processes.
const recordKeyModelFailureScript = `
local redisTime = redis.call('TIME')
local now = tonumber(redisTime[1]) * 1000 + math.floor(tonumber(redisTime[2]) / 1000)
local incoming = cjson.decode(ARGV[1])
incoming.lastObservedAtMs = now
incoming.retryAtMs = now + 5000
local function releasePermit()
  if redis.call('DEL', KEYS[6]) == 0 then return end
  redis.call('ZREM', KEYS[5], ARGV[5])
  local wake = redis.call('INCR', KEYS[7])
  redis.call('PUBLISH', ARGV[7], ARGV[6] .. ':' .. tostring(wake))
end
local receipt = redis.call('GET', KEYS[3])
if receipt then
  releasePermit()
  local current = redis.call('GET', KEYS[1])
  return {'idempotent', current or receipt}
end
local currentRaw = redis.call('GET', KEYS[1])
if currentRaw then
  local current = cjson.decode(currentRaw)
  if tonumber(current.dispatchRevision) > tonumber(ARGV[2]) or
     (incoming.sourceConfigRevision and tonumber(current.sourceConfigRevision or 0) > tonumber(incoming.sourceConfigRevision)) then
    releasePermit()
    return {'stale', ''}
  end
  -- A manual first failure can arrive before business admission retires the old path.
  local retired = tonumber(ARGV[8])
  local obsolete = retired > 0 and retired < tonumber(incoming.sourceConfigRevision or 0)
    and tonumber(current.sourceConfigRevision or 0) <= retired
  if tonumber(current.dispatchRevision) == tonumber(ARGV[2]) and current.phase ~= 'CLOSED' and not obsolete then
    current.sourceConfigRevision = incoming.sourceConfigRevision or current.sourceConfigRevision
    current.lastObservedAtMs = now
    current.lastOutcome = 'upstream_not_complete'
    local encoded = cjson.encode(current)
    redis.call('SET', KEYS[1], encoded)
    redis.call('SET', KEYS[3], encoded, 'PX', ARGV[4])
    releasePermit()
    return {'idempotent', encoded}
  end
  incoming.generation = tonumber(current.generation or 0) + 1
  redis.call('ZREM', KEYS[8], incoming.capabilityHash)
elseif tonumber(redis.call('GET', KEYS[4]) or '0') >= tonumber(ARGV[3]) then
  local closed = redis.call('ZRANGE', KEYS[8], 0, 999)
  local prefix = string.gsub(KEYS[1], ':state:[^:]+$', '')
  for _, hash in ipairs(closed) do
    local stateKey = prefix .. ':state:' .. hash
    local closedState = redis.call('GET', stateKey)
    local phase = closedState and cjson.decode(closedState).phase
    -- 正在被按需验证的休眠路径仍持有原始快照，暂不回收。
    if redis.call('EXISTS', prefix .. ':lease:' .. hash) == 0 then
      redis.call('ZREM', KEYS[8], hash)
      if phase == 'CLOSED' or phase == 'DORMANT' or not closedState then
        redis.call('DEL', stateKey)
        redis.call('ZREM', KEYS[2], hash)
        if redis.call('DECR', KEYS[4]) < tonumber(ARGV[3]) then break end
      end
    end
  end
  if tonumber(redis.call('GET', KEYS[4]) or '0') >= tonumber(ARGV[3]) then
    releasePermit()
    return {'capacity_exhausted', ''}
  end
  redis.call('INCR', KEYS[4])
else
  redis.call('INCR', KEYS[4])
end
local encoded = cjson.encode(incoming)
redis.call('SET', KEYS[1], encoded)
redis.call('ZADD', KEYS[2], incoming.retryAtMs, incoming.capabilityHash)
redis.call('SET', KEYS[3], encoded, 'PX', ARGV[4])
releasePermit()
return {'applied', encoded}
`

// clearMainProbeFenceScript mirrors clearMainProbeFenceScript.
const clearMainProbeFenceScript = `
local current = redis.call('GET', KEYS[1])
if not current then return {0} end
if current ~= ARGV[1] then return {0} end
redis.call('DEL', KEYS[1])
return {1}
`

// deferMainProbeFenceScript mirrors deferMainProbeFenceScript.
const deferMainProbeFenceScript = `
local current = redis.call('GET', KEYS[1])
if not current or current ~= ARGV[1] then return {0} end
redis.call('PEXPIRE', KEYS[1], ARGV[2])
return {1}
`

// admitKeyModelForegroundScript mirrors admitKeyModelForegroundScript.
const admitKeyModelForegroundScript = `
local redisTime = redis.call('TIME')
local now = tonumber(redisTime[1]) * 1000 + math.floor(tonumber(redisTime[2]) / 1000)
local capabilityExisting = redis.call('GET', KEYS[3])
if capabilityExisting then return {'idempotent', redis.call('GET', KEYS[4]) or '0', capabilityExisting, 'capability'} end
local sourceExisting = redis.call('GET', KEYS[8])
if sourceExisting then return {'idempotent', redis.call('GET', KEYS[9]) or '0', sourceExisting, 'source'} end
local verified = tonumber(ARGV[6])
local retired = tonumber(ARGV[7])
if ARGV[5] ~= 'true' or verified > 0 or retired > 0 then
  local stateRaw = redis.call('GET', KEYS[1])
  if stateRaw then
    local state = cjson.decode(stateRaw)
    if tonumber(state.dispatchRevision) == tonumber(ARGV[4]) and state.phase ~= 'CLOSED' then
      local obsolete = retired > 0 and tonumber(state.sourceConfigRevision or 0) <= retired
      if obsolete or (verified > 0 and verified >= tonumber(state.lastObservedAtMs)) then
        state.phase = 'CLOSED'
        state.retryAtMs, state.probeLease = nil, nil
        if obsolete then
          -- Fence delayed writes from the retired generation without granting verified admission.
          state.sourceConfigRevision = retired + 1
          state.lastObservedAtMs, state.lastOutcome = now, 'unknown'
        else
          state.lastObservedAtMs, state.lastOutcome = verified, 'complete_success'
        end
        state.recoverySuccessCount, state.lastRecoverySuccessAtMs = 0, nil
        redis.call('SET', KEYS[1], cjson.encode(state))
        redis.call('ZREM', KEYS[10], state.capabilityHash)
        redis.call('ZADD', KEYS[11], now, state.capabilityHash)
      elseif ARGV[5] ~= 'true' then
        return {'blocked', redis.call('GET', KEYS[4]) or '0', '0', 'capability'}
      end
    end
  end
	if ARGV[5] ~= 'true' and redis.call('EXISTS', KEYS[5]) == 1 then return {'blocked', redis.call('GET', KEYS[4]) or '0', '0', 'capability'} end
end
local sourceReady = redis.call('EXISTS', KEYS[6]) == 1
local admissionKey = KEYS[2]
local leaseKey = KEYS[3]
local wakeKey = KEYS[4]
local scope = 'capability'
if not sourceReady and verified == 0 then
  admissionKey = KEYS[7]
  leaseKey = KEYS[8]
  wakeKey = KEYS[9]
  scope = 'source'
end
redis.call('ZREMRANGEBYSCORE', admissionKey, '-inf', now)
local count = tonumber(redis.call('ZCARD', admissionKey) or '0')
if verified == 0 and count >= tonumber(ARGV[3]) then return {'busy', redis.call('GET', wakeKey) or '0', '0', scope} end
local leaseUntil = now + tonumber(ARGV[2])
redis.call('SET', leaseKey, leaseUntil, 'PX', ARGV[2])
redis.call('ZADD', admissionKey, leaseUntil, ARGV[1])
redis.call('PEXPIRE', admissionKey, ARGV[2])
return {'admitted', redis.call('GET', wakeKey) or '0', tostring(leaseUntil), scope}
`

// releaseKeyModelForegroundScript mirrors releaseKeyModelForegroundScript.
const releaseKeyModelForegroundScript = `
if redis.call('DEL', KEYS[2]) == 0 then return {0, redis.call('GET', KEYS[3]) or '0'} end
redis.call('ZREM', KEYS[1], ARGV[2])
local wake = redis.call('INCR', KEYS[3])
redis.call('PUBLISH', ARGV[3], ARGV[1] .. ':' .. tostring(wake))
return {1, wake}
`

// renewKeyModelForegroundScript mirrors renewKeyModelForegroundScript.
const renewKeyModelForegroundScript = `
local existing = redis.call('GET', KEYS[2])
if not existing then return {'lost', '0'} end
local redisTime = redis.call('TIME')
local now = tonumber(redisTime[1]) * 1000 + math.floor(tonumber(redisTime[2]) / 1000)
local leaseUntil = now + tonumber(ARGV[2])
redis.call('SET', KEYS[2], leaseUntil, 'PX', ARGV[2])
redis.call('ZADD', KEYS[1], leaseUntil, ARGV[1])
redis.call('PEXPIRE', KEYS[1], ARGV[2])
return {'renewed', tostring(leaseUntil)}
`

// recordMainProbeFenceScript mirrors recordMainProbeFenceScript.
const recordMainProbeFenceScript = `
redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[3])
if redis.call('DEL', KEYS[3]) == 1 then redis.call('ZREM', KEYS[2], ARGV[1]) end
local wake = redis.call('INCR', KEYS[4])
redis.call('PUBLISH', ARGV[4], ARGV[2] .. ':' .. tostring(wake))
return {'applied', wake}
`

// claimJ1ConfirmationScript mirrors claimJ1ConfirmationScript.
const claimJ1ConfirmationScript = `
if redis.call('SET', KEYS[1], '1', 'NX', 'PX', ARGV[1]) then return {'claimed'} end
return {'limited'}
`

// keyModelStateWire mirrors the Lua cjson payload: cjson omits nil fields and
// writes numbers as numbers, matching the omitempty JSON tags of KeyModelState.
func parseKeyModelState(value string, expectedHash string, expectedRevision int64) (KeyModelState, error) {
	var parsed KeyModelState
	if err := json.Unmarshal([]byte(value), &parsed); err != nil {
		return KeyModelState{}, err
	}
	if parsed.CapabilityHash != expectedHash || parsed.DispatchRevision != expectedRevision {
		return KeyModelState{}, errors.New("Key-model Redis state 完整性校验失败")
	}
	return parsed, nil
}

func redisArray(value any) ([]any, error) {
	array, ok := value.([]any)
	if !ok {
		return nil, errors.New("Key-model Redis 返回值必须为数组")
	}
	return array, nil
}

func redisString(value any) (string, error) {
	switch typed := value.(type) {
	case string:
		return typed, nil
	case int64:
		return strconv.FormatInt(typed, 10), nil
	default:
		return "", fmt.Errorf("Key-model Redis 返回值必须为字符串：%v", value)
	}
}

func redisValueString(value any) string {
	if text, err := redisString(value); err == nil {
		return text
	}
	return ""
}

func finiteRedisInteger(value any) (int64, error) {
	var normalized float64
	switch typed := value.(type) {
	case int64:
		normalized = float64(typed)
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil {
			return 0, fmt.Errorf("Key-model Redis 数字结果无效：%v", value)
		}
		normalized = parsed
	default:
		return 0, fmt.Errorf("Key-model Redis 数字结果无效：%v", value)
	}
	if normalized < 0 || normalized != float64(int64(normalized)) || normalized > float64(safeIntegerMax) {
		return 0, fmt.Errorf("Key-model Redis 数字结果无效：%v", value)
	}
	return int64(normalized), nil
}
