// Package modeldemand coordinates demand-driven model probes between gateway
// instances and jobs. It accepts only the eligible part of a real route, not
// credentials, prompts or a synthetic list of every model in the catalog.
package modeldemand

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/redis/go-redis/v9"
)

type Candidate struct {
	AccountID, SourceID, UpstreamModel, Mode               string
	ConfigRevision, DispatchRevision, SourceConfigRevision int64
	PathIdentity                                           string    `json:",omitzero"`
	LastSuccessAt                                          time.Time `json:",omitzero"`
	LastFailureAt                                          time.Time `json:",omitzero"`
}

type Request struct {
	GroupID, Model, Family, RequestID, CrossSourceModel string
	RouteGroupID, APIKeyID, SystemAccountID             string
	Emergency, Auxiliary, FirstSource, CrossCheck       bool
	WaitUntil, FailureAt                                time.Time
	Candidates, Healthy                                 []Candidate
	// WatchOnly paths can stop a pending lookup but never receive probes.
	WatchOnly []Candidate `json:",omitempty"`
}

type Target struct {
	Model  string `json:"model"`
	Family string `json:"family"`
}

type TargetStatus struct {
	Mode          string `json:"mode"`
	Model         string `json:"model"`
	Family        string `json:"family"`
	Reason        string `json:"reason"`
	Checked       int    `json:"checked"`
	Remaining     int    `json:"remaining"`
	Running       int    `json:"running"`
	Dispatched    int    `json:"dispatched"`
	LastRecovery  string `json:"lastRecovery,omitempty"`
	RecoveredAtMs int64  `json:"recoveredAtMs,omitempty"`
	Reisolated    *bool  `json:"reisolated,omitempty"`
}

type GroupSnapshot struct {
	StandbyRemaining    int            `json:"standbyRemaining"`
	EmergencyRemaining  int            `json:"emergencyRemaining"`
	EmergencyRunning    int            `json:"emergencyRunning"`
	EmergencyRefillAtMs int64          `json:"emergencyRefillAtMs"`
	Priority            []Target       `json:"priority"`
	Targets             []TargetStatus `json:"targets"`
	Version             int64          `json:"version"`
	groupID             string
	receipts            map[string]string
}

type Store struct {
	redis         redis.UniversalClient
	prefix        string
	baseNamespace string
}

func New(client redis.UniversalClient, baseNamespace string) *Store {
	ns := rediscfg.DomainNamespace(baseNamespace, rediscfg.DomainKeyModel)
	return &Store{redis: client, prefix: rediscfg.TaggedPrefix(ns) + "model-demand:", baseNamespace: baseNamespace}
}

func digest(parts ...string) string {
	raw, _ := json.Marshal(parts)
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func (s *Store) run(ctx context.Context, script *redis.Script, args ...any) (string, error) {
	if s == nil || s.redis == nil {
		return "", errors.New("model demand: redis unavailable")
	}
	return script.Run(ctx, s.redis, []string{s.prefix}, args...).Text()
}

func (s *Store) SetPriority(ctx context.Context, groupID, model, family string, priority bool) error {
	if strings.TrimSpace(groupID) == "" || strings.TrimSpace(model) == "" || strings.TrimSpace(family) == "" {
		return errors.New("model demand: group, model and family required")
	}
	enc, err := json.Marshal(Target{model, family})
	if err != nil {
		return err
	}
	_, err = s.run(ctx, priorityScript, digest(groupID), digest(model, family), enc, priority)
	return err
}

func (s *Store) Snapshot(ctx context.Context, groupID string) (GroupSnapshot, error) {
	var result GroupSnapshot
	if strings.TrimSpace(groupID) == "" {
		return result, errors.New("model demand: group required")
	}
	raw, err := s.run(ctx, snapshotScript, digest(groupID))
	if err != nil {
		return result, err
	}
	// Internal receipt identifiers never enter TargetStatus or the API.
	var decoded struct {
		GroupSnapshot
		Receipts map[string]string `json:"receipts"`
	}
	if err = json.Unmarshal([]byte(raw), &decoded); err != nil {
		return result, err
	}
	result = decoded.GroupSnapshot
	result.receipts = decoded.Receipts
	result.groupID = groupID
	if result.Priority == nil {
		result.Priority = []Target{}
	}
	if result.Targets == nil {
		result.Targets = []TargetStatus{}
	}
	sort.Slice(result.Priority, func(i, j int) bool {
		a, b := result.Priority[i], result.Priority[j]
		return a.Model < b.Model || a.Model == b.Model && a.Family < b.Family
	})
	return result, nil
}

type Ticket struct {
	group, target, round, waiter string
	until                        time.Time
}

// Nominate coalesces demand. A ticket is only waitable for an emergency
// request with an existing caller deadline. It does not authorize dispatch.
func (s *Store) Nominate(ctx context.Context, req Request) (Ticket, error) {
	if req.GroupID == "" || req.Model == "" || req.Family == "" {
		return Ticket{}, errors.New("model demand: incomplete target")
	}
	group, target := digest(req.GroupID), digest(req.Model, req.Family)
	mode := "standby"
	if req.Emergency {
		mode = "emergency"
	}
	if req.Auxiliary {
		mode = "assist"
		if len(req.Candidates) != 1 || req.Emergency {
			return Ticket{}, errors.New("model demand: invalid assistance")
		}
		c := req.Candidates[0]
		target = digest("assist", c.SourceID, c.UpstreamModel, c.Mode, req.Model, req.Family)
		if req.FirstSource {
			target = digest("first", c.SourceID)
		}
		if req.CrossCheck {
			target = digest("cross", c.SourceID)
		}
	}
	candidates := uniqueSources(req.Candidates)
	req.Healthy = uniqueSources(req.Healthy)
	if !req.Auxiliary && (len(candidates) == 0 || len(req.Healthy) > 1 || req.Emergency && len(req.Healthy) > 0 || !req.Emergency && len(req.Healthy) != 1) {
		_, err := s.run(ctx, cancelPendingScript, group, target, len(req.Healthy))
		return Ticket{}, err
	}
	if len(candidates) == 0 {
		return Ticket{}, errors.New("model demand: invalid source")
	}
	req.Candidates = candidates
	waitMs := int64(0)
	if !req.WaitUntil.IsZero() && (req.Emergency || req.Auxiliary) {
		waitMs = time.Until(req.WaitUntil).Milliseconds()
		if waitMs <= 0 {
			return Ticket{}, nil
		}
	}
	if req.CrossCheck && (req.CrossSourceModel == "" || req.FailureAt.IsZero()) {
		return Ticket{}, errors.New("model demand: incomplete cross-check")
	}
	// No request contents or trace IDs are retained by jobs.
	reqID := ""
	if req.RequestID != "" {
		reqID = digest(req.RequestID)
	}
	req.RequestID = ""
	raw, err := json.Marshal(req)
	if err != nil {
		return Ticket{}, err
	}
	id := uuid.NewString()
	round, err := s.run(ctx, nominateScript, group, target, mode, id, waitMs, raw, len(candidates), req.Model, req.Family, reqID)
	if err != nil || round == "" || mode != "emergency" || waitMs == 0 {
		return Ticket{}, err
	}
	return Ticket{group, target, round, id, req.WaitUntil}, nil
}

// Stable order keeps the rotation cursor meaningful across candidate
// permutations. A previously successful path is preferred on the first turn.
func uniqueSources(candidates []Candidate) []Candidate {
	out := make([]Candidate, 0, len(candidates))
	seen := make(map[string]bool, len(candidates))
	for _, c := range candidates {
		if c.SourceID == "" || c.AccountID == "" || c.UpstreamModel == "" || c.Mode == "" || c.ConfigRevision < 1 || c.DispatchRevision < 1 || seen[c.SourceID] {
			continue
		}
		seen[c.SourceID] = true
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.LastSuccessAt.Equal(b.LastSuccessAt) {
			return a.LastSuccessAt.After(b.LastSuccessAt)
		}
		return a.SourceID < b.SourceID
	})
	return out
}

func (s *Store) Assist(ctx context.Context, req Request) error {
	req.Auxiliary = true
	_, err := s.Nominate(ctx, req)
	return err
}

func (s *Store) Cancel(ctx context.Context, t Ticket) error {
	if t.round == "" {
		return nil
	}
	_, err := s.run(ctx, ticketScript, t.group, t.target, t.round, t.waiter, "cancel")
	return err
}

func (s *Store) Wait(ctx context.Context, t Ticket) (bool, error) {
	if t.round == "" {
		return false, nil
	}
	end, cancel := context.WithDeadline(ctx, t.until)
	defer cancel()
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer stop()
		_ = s.Cancel(cleanup, t)
	}()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		state, err := s.run(end, ticketScript, t.group, t.target, t.round, t.waiter, "read")
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				return false, nil
			}
			return false, err
		}
		switch state {
		case "healthy":
			return true, nil
		case "stopped":
			return false, nil
		case "waiting":
		default:
			return false, fmt.Errorf("model demand: invalid ticket state %q", state)
		}
		select {
		case <-end.Done():
			return false, ctx.Err()
		case <-ticker.C:
		}
	}
}
