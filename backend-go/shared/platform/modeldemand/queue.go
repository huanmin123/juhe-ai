package modeldemand

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

//go:embed queue.lua
var scriptText string

func command(name string) *redis.Script {
	return redis.NewScript("local op = '" + name + "'\n" + scriptText)
}

var (
	priorityScript      = command("priority")
	snapshotScript      = command("snapshot")
	cancelPendingScript = command("stop")
	nominateScript      = command("nominate")
	ticketScript        = command("ticket")
	takeScript          = command("take")
	currentScript       = command("current")
	completeScript      = command("complete")
)

// Lease is a single refundable reservation. It never replaces a source's
// dispatch guard. A lost worker cannot return the token after ownership lapses.
type Lease struct {
	Request              Request
	Ordered              []Candidate
	group, target, token string
	restartCycle         bool
}

type claim struct {
	Group, Target, Request, Cursor string
	Checked                        map[string]string
	Dispatched                     int
}

// An unrelated account edit advances the write fence but does not create a
// new path. Older queued requests have only the previous revision identity.
func fingerprint(c Candidate) string {
	identity := c.PathIdentity
	if identity == "" {
		epoch := c.SourceConfigRevision
		if epoch == 0 {
			epoch = c.ConfigRevision
		}
		identity = strconv.FormatInt(epoch, 10)
	}
	return digest(c.SourceID, c.Mode, c.UpstreamModel, identity, c.LastSuccessAt.UTC().String())
}

func ordered(req Request, cursor string, checked map[string]string) []Candidate {
	start := 0
	for i, c := range req.Candidates {
		if c.SourceID == cursor {
			start = i + 1
			break
		}
	}
	out := make([]Candidate, 0, len(req.Candidates))
	for i := range req.Candidates {
		c := req.Candidates[(i+start)%len(req.Candidates)]
		if checked[c.SourceID] != fingerprint(c) {
			out = append(out, c)
		}
	}
	return out
}

func (s *Store) Take(ctx context.Context) (*Lease, error) {
	token := uuid.NewString()
	payload, err := s.run(ctx, takeScript, token)
	if err != nil || payload == "" {
		return nil, err
	}
	var data claim
	if err = json.Unmarshal([]byte(payload), &data); err != nil {
		return nil, err
	}
	l := &Lease{group: data.Group, target: data.Target, token: token}
	if err = json.Unmarshal([]byte(data.Request), &l.Request); err != nil {
		return nil, err
	}
	l.Ordered = ordered(l.Request, data.Cursor, data.Checked)
	// Only a new search may wrap an exhausted cycle. Do not erase the
	// previous cycle until an actual dispatch survives the lease fence.
	if l.Request.Emergency && data.Dispatched == 0 && len(l.Ordered) == 0 {
		l.Ordered = ordered(l.Request, data.Cursor, nil)
		l.restartCycle = true
	}
	return l, nil
}

// CanStart is a read-only preflight. It must not mark the request as sent:
// setup, name resolution and connection establishment may still be pending.
func (s *Store) CanStart(ctx context.Context, l *Lease) (bool, error) {
	result, err := s.run(ctx, currentScript, l.group, l.target, l.token, "eligible")
	return result == "yes", err
}

// Start records the first request headers written by a standby probe. Only
// business demand arriving after this point can fund another attempt.
func (s *Store) Start(ctx context.Context, l *Lease) (bool, error) {
	result, err := s.run(ctx, currentScript, l.group, l.target, l.token, "start", len(l.Request.Candidates)-len(l.Ordered))
	return result == "yes", err
}

// MarkExhausted remembers a standby candidate already used in a different
// group, without attributing an upstream attempt to the current group.
func (s *Store) MarkExhausted(ctx context.Context, l *Lease, c Candidate) error {
	_, err := s.run(ctx, currentScript, l.group, l.target, l.token, "exhausted", c.SourceID, fingerprint(c), len(l.Request.Candidates)-len(l.Ordered))
	return err
}

type waitKey struct{}
type waitCheck func(context.Context) (bool, error)

func HasWaiters(ctx context.Context) (bool, error) {
	check, ok := ctx.Value(waitKey{}).(waitCheck)
	if !ok {
		return false, nil
	}
	return check(ctx)
}

func (s *Store) WithWaiters(ctx context.Context, l *Lease) context.Context {
	if !l.Request.Emergency || l.Request.WaitUntil.IsZero() {
		return ctx
	}
	return context.WithValue(ctx, waitKey{}, waitCheck(func(check context.Context) (bool, error) {
		result, err := s.run(check, currentScript, l.group, l.target, l.token, "waiters")
		return result == "yes", err
	}))
}

// Complete consumes a reservation only after an actual upstream attempt.
// Repeated or late completions must never mint new credits.
func (s *Store) Complete(ctx context.Context, l *Lease, c Candidate, attempted bool, reason string) error {
	switch reason {
	case "healthy", "blocked", "stopped", "unknown", "exhausted", "backoff", "cooldown", "limit", "forbidden", "no_candidates":
	default:
		return errors.New("model demand: invalid stop reason")
	}
	var receipt []byte
	if attempted && reason == "healthy" && !l.Request.Auxiliary {
		var err error
		receipt, err = json.Marshal(c)
		if err != nil {
			return err
		}
	}
	_, err := s.run(ctx, completeScript, l.group, l.target, l.token, c.SourceID, fingerprint(c), attempted, reason, len(l.Request.Candidates)-len(l.Ordered), string(receipt), l.restartCycle)
	return err
}
