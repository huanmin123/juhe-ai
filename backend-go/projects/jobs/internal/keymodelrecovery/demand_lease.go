package keymodelrecovery

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrStandbyExhausted = errors.New("model recovery: standby already checked for this path")

// DemandOptions uses the physical path identity and last real success,
// independently of the group or authorized account invoking the probe.
type DemandOptions struct {
	Emergency, Auxiliary bool
	ConfigRevision       int64
	PathIdentity         string
	LastSuccessAt        time.Time
}

// Matches gatewayaccounteffects.SourceAdmissionHash. Readiness belongs to the
// physical credential and changes with its dispatch revision.
func (k RedisKeys) sourceReady(key CapabilityKey) string {
	hash := sha256.Sum256([]byte(fmt.Sprintf("source-first-use:%s:%d", strings.TrimSpace(key.CredentialSourceAccountID), key.DispatchRevision)))
	return fmt.Sprintf("%s:sourceReady:%x", k.Prefix, hash)
}

// Remember one standby attempt per path and success epoch, even after short
// circuit state is collected. Routing-only changes must not reset it.
func (o DemandOptions) standby(key CapabilityKey) (path, epoch string) {
	raw, _ := json.Marshal([]string{key.CredentialSourceAccountID, key.ClientModel, key.ClientEndpointFamily, key.FinalUpstreamModel, key.UpstreamEndpointMode})
	path = fmt.Sprintf("%x", sha256.Sum256(raw))
	if !o.Auxiliary && !o.Emergency {
		identity := o.PathIdentity
		if identity == "" { // Queued before physical path identity was supplied.
			identity = fmt.Sprint(o.ConfigRevision)
		}
		epoch = fmt.Sprintf("%s:%d", identity, o.LastSuccessAt.UnixMicro())
	}
	return
}

func (k RedisKeys) demand(state State, path string) []string {
	return []string{k.State(state.CapabilityHash), k.Lease(state.CapabilityHash),
		k.GlobalProbes(), k.SourceProbes(state.CredentialSourceAccountID),
		k.Prefix + ":standby:" + path, k.Prefix + ":demandBackoff:" + path}
}

// AcquireDemand shares the ordinary recovery lease, global cap and source cap.
// A probe may outlive the ordinary Redis state, so do not manufacture a new
// OPEN generation. The caller also checks the PG isolation before projection.
func (s *RedisStore) AcquireDemand(ctx context.Context, state State, leaseID string, now time.Time, options DemandOptions) (State, bool, error) {
	hash, err := Hash(state.CapabilityKey)
	if err != nil {
		return state, false, err
	}
	if !IsChatRecovery(state.UpstreamEndpointMode) || strings.TrimSpace(leaseID) == "" || (state.CapabilityHash != "" && state.CapabilityHash != hash) {
		return state, false, errors.New("model recovery: invalid demand capability or lease")
	}
	state.CapabilityHash = hash
	path, epoch := options.standby(state.CapabilityKey)
	keys := s.keys.demand(state, path)
	result, err := s.client.Eval(ctx, acquireDemandScript, keys,
		leaseID, ProbeLease.Milliseconds(), state.DispatchRevision, epoch,
		boolArg(options.Auxiliary), RecoveryGlobalLimit, hash,
	).StringSlice()
	if err != nil {
		return state, false, err
	}
	if len(result) != 2 {
		return state, false, errors.New("model recovery: invalid demand acquire response")
	}
	switch result[0] {
	case "exhausted":
		return state, false, ErrStandbyExhausted
	case "busy":
		return state, false, nil
	case "applied":
		state.rawSnapshot = result[1]
		state.demand = &options
		state.Lease = &Lease{ID: leaseID, Until: now.Add(ProbeLease)}
		return state, true, nil
	default:
		return state, false, fmt.Errorf("model recovery: unexpected demand status %q", result[0])
	}
}

const acquireDemandScript = `
local raw = redis.call('GET',KEYS[1]) or ''
local t = redis.call('TIME')
local now = tonumber(t[1])*1000 + math.floor(tonumber(t[2])/1000)
if ARGV[4] ~= '' and redis.call('GET',KEYS[5]) == ARGV[4] then return {'exhausted',''} end
if redis.call('EXISTS',KEYS[6]) == 1 then return {'busy',''} end
if raw ~= '' then
  local st = cjson.decode(raw)
  if st.capabilityHash ~= ARGV[7] or tonumber(st.dispatchRevision) ~= tonumber(ARGV[3]) then return {'busy',''} end
  if st.phase ~= 'CLOSED' then
    if ARGV[5] == 'true' then return {'busy',''} end
    if st.phase ~= 'DORMANT' then
      if st.phase ~= 'OPEN' and st.phase ~= 'RECOVERING' then return {'busy',''} end
      if tonumber(st.retryAtMs or 0) > now then return {'busy',''} end
    end
  end
end
redis.call('ZREMRANGEBYSCORE',KEYS[3],'-inf',now)
redis.call('ZREMRANGEBYSCORE',KEYS[4],'-inf',now)
if redis.call('ZCARD',KEYS[3]) >= tonumber(ARGV[6]) or redis.call('ZCARD',KEYS[4]) >= 1 then return {'busy',''} end
if not redis.call('SET',KEYS[2],ARGV[1],'NX','PX',ARGV[2]) then return {'busy',''} end
redis.call('ZADD',KEYS[3],now+tonumber(ARGV[2]),ARGV[1])
redis.call('ZADD',KEYS[4],now+tonumber(ARGV[2]),ARGV[1])
return {'applied',raw}
`

const demandCurrentScript = `
if redis.call('GET',KEYS[2]) ~= ARGV[1] or (redis.call('GET',KEYS[1]) or '') ~= ARGV[2] then return 0 end
return 1
`

// CommitDemand records only dispatched attempts. The exact snapshot prevents
// late probes from clearing new failures or resurrecting a manual recovery.
func (s *RedisStore) CommitDemand(ctx context.Context, state State, leaseID string, outcome Outcome, now time.Time) error {
	if state.demand == nil || state.Lease == nil || state.Lease.ID != leaseID {
		return errors.New("model recovery: missing demand lease")
	}
	mark, err := demandSettlement(state, outcome, now)
	if err != nil {
		return err
	}
	path, epoch := state.demand.standby(state.CapabilityKey)
	hash := state.CapabilityHash
	keys := append(s.keys.demand(state, path), s.keys.sourceReady(state.CapabilityKey),
		s.keys.Due(), s.keys.Closed(), s.keys.Prefix+":capacity")
	ok, err := s.client.Eval(ctx, commitDemandScript, keys,
		leaseID, state.rawSnapshot, string(outcome), epoch, string(mark), hash,
		Backoff(4).Milliseconds(), RecoveryProbeInterval.Milliseconds(),
	).Int()
	if err != nil {
		return err
	}
	if ok != 1 {
		return errors.New("model recovery: stale demand lease")
	}
	return nil
}

func demandSettlement(state State, outcome Outcome, now time.Time) ([]byte, error) {
	switch outcome {
	case Obsolete, Deferred:
		return nil, nil
	case CompleteSuccess, Unknown, UpstreamNotComplete:
	default:
		return nil, errors.New("model recovery: unknown demand outcome")
	}
	var current State
	if state.rawSnapshot != "" {
		if err := json.Unmarshal([]byte(state.rawSnapshot), &current); err != nil {
			return nil, err
		}
	}
	if state.demand.Auxiliary && outcome == UpstreamNotComplete {
		opened, err := NewOpen(state.CapabilityKey, now)
		if err != nil {
			return nil, err
		}
		opened.Generation = current.Generation + 1
		return json.Marshal(opened)
	}
	if state.rawSnapshot == "" || (outcome != CompleteSuccess && (current.Phase == Dormant || current.Phase == Closed)) {
		return nil, nil
	}
	// A due OPEN/RECOVERING probe shares the ordinary sequence. Terminal
	// paths never reopen on failure and do not reset the four-step budget.
	current.Lease, current.Phase = state.Lease, HalfOpen
	next, status := Settle(current, RecoveryResult{Generation: current.Generation, DispatchRevision: current.DispatchRevision, LeaseID: state.Lease.ID, ObservedAt: now, Outcome: outcome})
	if status != Applied {
		return nil, fmt.Errorf("model recovery: demand settlement %s", status)
	}
	return json.Marshal(next)
}

const commitDemandScript = `
if redis.call('GET',KEYS[2]) ~= ARGV[1] then return 0 end
redis.call('DEL',KEYS[2])
redis.call('ZREM',KEYS[3],ARGV[1])
redis.call('ZREM',KEYS[4],ARGV[1])
if (redis.call('GET',KEYS[1]) or '') ~= ARGV[2] then return 0 end
local outcome = ARGV[3]
if outcome == 'deferred' or outcome == 'obsolete' then return 1 end
local terminal = true
if ARGV[5] ~= '' then
  local next = cjson.decode(ARGV[5])
  if ARGV[2] == '' then
    if tonumber(redis.call('GET',KEYS[10]) or '0') >= 50000 then return redis.error_reply('model recovery capacity exhausted') end
    redis.call('INCR',KEYS[10])
  end
  redis.call('SET',KEYS[1],ARGV[5])
  if next.phase == 'CLOSED' or next.phase == 'DORMANT' then
    local t = redis.call('TIME')
    redis.call('ZREM',KEYS[8],ARGV[6])
    redis.call('ZADD',KEYS[9],tonumber(t[1])*1000+math.floor(tonumber(t[2])/1000)+300000,ARGV[6])
  else
    terminal = false
    redis.call('ZADD',KEYS[8],next.retryAtMs,ARGV[6])
    redis.call('ZREM',KEYS[9],ARGV[6])
  end
end
if outcome == 'complete_success' then
  redis.call('SET',KEYS[7],'1')
  redis.call('DEL',KEYS[5],KEYS[6])
else
  if ARGV[4] ~= '' then redis.call('SET',KEYS[5],ARGV[4]) end
  if terminal then
    local delay = outcome == 'unknown' and ARGV[8] or ARGV[7]
    redis.call('SET',KEYS[6],'1','PX',delay)
  end
end
return 1
`
