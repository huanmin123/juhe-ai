package modelcheckprobe

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// TimeoutPhase is the phase that exhausted its shared budget. The values are
// persisted in attempt evidence, so they are part of the diagnostic contract.
type TimeoutPhase string

const (
	TimeoutPhaseFirstResponse TimeoutPhase = "first_response"
	TimeoutPhaseStreamIdle    TimeoutPhase = "stream_idle"
	TimeoutPhaseFirstSemantic TimeoutPhase = "first_semantic"
	TimeoutPhaseNonStream     TimeoutPhase = "non_stream"
)

// TimeoutPolicy is the shared phase-budget contract used by every model-check
// probe and by the question-bank test chain. Production values come from the
// gateway settings projection; the first-semantic budget is a fixed 600s.
type TimeoutPolicy struct {
	FirstResponse time.Duration
	StreamIdle    time.Duration
	FirstSemantic time.Duration
	NonStream     time.Duration
}

// Validate rejects zero or negative budgets. It is called at the three owner
// construction points before any probe runs; a zero policy must fail closed
// instead of falling back to the legacy 30s single-attempt timeout.
func (p TimeoutPolicy) Validate() error {
	switch {
	case p.FirstResponse <= 0:
		return errors.New("J3b timeout policy first response budget must be positive")
	case p.StreamIdle <= 0:
		return errors.New("J3b timeout policy stream idle budget must be positive")
	case p.FirstSemantic <= 0:
		return errors.New("J3b timeout policy first semantic budget must be positive")
	case p.NonStream <= 0:
		return errors.New("J3b timeout policy non-stream budget must be positive")
	default:
		return nil
	}
}

// TimeoutBudget is the absolute, attempt-shared budget for one logical probe
// request. All attempts (including retry waits) are anchored at StartedAt; a
// retry never receives a fresh phase window.
type TimeoutBudget struct {
	policy    TimeoutPolicy
	startedAt time.Time

	mu            sync.Mutex
	firstByteSeen bool
}

func NewTimeoutBudget(policy TimeoutPolicy, startedAt time.Time) (*TimeoutBudget, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	if startedAt.IsZero() {
		startedAt = time.Now()
	}
	return &TimeoutBudget{policy: policy, startedAt: startedAt}, nil
}

func (b *TimeoutBudget) Policy() TimeoutPolicy {
	if b == nil {
		return TimeoutPolicy{}
	}
	return b.policy
}

func (b *TimeoutBudget) StartedAt() time.Time {
	if b == nil {
		return time.Time{}
	}
	return b.startedAt
}

func (b *TimeoutBudget) FirstResponseDeadline() time.Time {
	return b.startedAt.Add(b.policy.FirstResponse)
}

func (b *TimeoutBudget) FirstSemanticDeadline() time.Time {
	return b.startedAt.Add(b.policy.FirstSemantic)
}

func (b *TimeoutBudget) NonStreamDeadline() time.Time {
	return b.startedAt.Add(b.policy.NonStream)
}

func (b *TimeoutBudget) RemainingFirstResponse(now time.Time) time.Duration {
	if b == nil {
		return 0
	}
	return b.FirstResponseDeadline().Sub(now)
}

func (b *TimeoutBudget) RemainingFirstSemantic(now time.Time) time.Duration {
	if b == nil {
		return 0
	}
	return b.FirstSemanticDeadline().Sub(now)
}

func (b *TimeoutBudget) RemainingNonStream(now time.Time) time.Duration {
	if b == nil {
		return 0
	}
	return b.NonStreamDeadline().Sub(now)
}

func (b *TimeoutBudget) FirstByteSeen() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.firstByteSeen
}

func (b *TimeoutBudget) MarkFirstByteSeen() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.firstByteSeen = true
	b.mu.Unlock()
}

// attemptObserver owns the per-attempt phase timers. It is deliberately
// attempt-local: the shared TimeoutBudget carries only the absolute deadlines
// and the cross-attempt first-byte fact.
type attemptObserver struct {
	budget   *TimeoutBudget
	stream   bool
	protocol modelcheckprotocol.Protocol
	cancel   context.CancelFunc

	mu             sync.Mutex
	stopped        bool
	phase          TimeoutPhase
	firstByteSeen  bool
	semanticSeen   bool
	terminalSeen   bool
	firstResponse  *time.Timer
	firstSemantic  *time.Timer
	nonStream      *time.Timer
	idle           *time.Timer
	idleGeneration uint64
	semanticCursor semanticScan
}

func newAttemptObserver(budget *TimeoutBudget, stream bool, protocol modelcheckprotocol.Protocol, cancel context.CancelFunc) *attemptObserver {
	observer := &attemptObserver{budget: budget, stream: stream, protocol: protocol, cancel: cancel}
	if !stream {
		observer.nonStream = observer.addTimer(budget.RemainingNonStream(time.Now()), TimeoutPhaseNonStream)
		return observer
	}
	if !budget.FirstByteSeen() {
		observer.firstResponse = observer.addTimer(budget.RemainingFirstResponse(time.Now()), TimeoutPhaseFirstResponse)
	}
	observer.firstSemantic = observer.addTimer(budget.RemainingFirstSemantic(time.Now()), TimeoutPhaseFirstSemantic)
	return observer
}

func (o *attemptObserver) addTimer(after time.Duration, phase TimeoutPhase) *time.Timer {
	if o == nil {
		return nil
	}
	if after <= 0 {
		o.claim(phase)
		return nil
	}
	return time.AfterFunc(after, func() { o.claim(phase) })
}

func (o *attemptObserver) claim(phase TimeoutPhase) {
	if o == nil {
		return
	}
	o.mu.Lock()
	if o.stopped || o.phase != "" {
		o.mu.Unlock()
		return
	}
	o.phase = phase
	o.mu.Unlock()
	if o.cancel != nil {
		o.cancel()
	}
}

func (o *attemptObserver) stopTimer(timer *time.Timer) {
	if timer != nil {
		timer.Stop()
	}
}

func (o *attemptObserver) startIdle() {
	if o == nil || !o.stream {
		return
	}
	o.mu.Lock()
	if o.stopped || o.phase != "" || o.idle != nil {
		o.mu.Unlock()
		return
	}
	o.idleGeneration++
	generation := o.idleGeneration
	o.idle = time.AfterFunc(o.budget.Policy().StreamIdle, func() { o.claimIdle(generation) })
	o.mu.Unlock()
}

func (o *attemptObserver) resetIdle() {
	if o == nil || !o.stream {
		return
	}
	o.mu.Lock()
	if o.stopped || o.phase != "" || o.idle == nil {
		o.mu.Unlock()
		return
	}
	o.idle.Stop()
	o.idleGeneration++
	generation := o.idleGeneration
	o.idle = time.AfterFunc(o.budget.Policy().StreamIdle, func() { o.claimIdle(generation) })
	o.mu.Unlock()
}

func (o *attemptObserver) claimIdle(generation uint64) {
	if o == nil {
		return
	}
	o.mu.Lock()
	if o.stopped || o.phase != "" || generation != o.idleGeneration {
		o.mu.Unlock()
		return
	}
	o.phase = TimeoutPhaseStreamIdle
	o.mu.Unlock()
	if o.cancel != nil {
		o.cancel()
	}
}

func (o *attemptObserver) stopAllTimers() {
	o.mu.Lock()
	o.stopped = true
	firstResponse, firstSemantic, nonStream, idle := o.firstResponse, o.firstSemantic, o.nonStream, o.idle
	o.mu.Unlock()
	for _, timer := range []*time.Timer{firstResponse, firstSemantic, nonStream, idle} {
		o.stopTimer(timer)
	}
}

func (o *attemptObserver) stop() {
	o.stopAllTimers()
}

func (o *attemptObserver) onChunk(accumulated []byte, status int) bool {
	if o == nil {
		return false
	}
	if status != http.StatusOK {
		// A non-200 body never ends the first-response phase, never starts the
		// idle timer and never counts as semantic model output.
		return false
	}
	if o.timeoutPhase() != "" {
		return true
	}
	if o.stream {
		o.mu.Lock()
		firstByte := !o.firstByteSeen
		stopped := o.stopped || o.phase != ""
		if firstByte && !stopped {
			o.firstByteSeen = true
		}
		o.mu.Unlock()
		if firstByte && !stopped {
			o.budget.MarkFirstByteSeen()
			o.stopTimer(o.firstResponse)
			o.startIdle()
		}
	}
	semantic, terminal := o.semanticCursor.scan(o.protocol, accumulated)
	if semantic {
		o.mu.Lock()
		o.semanticSeen = true
		o.mu.Unlock()
		o.stopTimer(o.firstSemantic)
		if o.stream {
			// A semantic output event is activity even after the first semantic
			// result; a plain keepalive after that point is not.
			o.resetIdle()
		}
	} else if o.stream {
		o.mu.Lock()
		semanticSeen := o.semanticSeen
		o.mu.Unlock()
		if !semanticSeen {
			o.resetIdle()
		}
	}
	if terminal {
		o.mu.Lock()
		o.terminalSeen = true
		o.mu.Unlock()
		o.stopAllTimers()
		return true
	}
	return false
}

func (o *attemptObserver) timeoutPhase() TimeoutPhase {
	if o == nil {
		return ""
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.phase
}

func (o *attemptObserver) semanticResultSeen() bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.semanticSeen
}

func (o *attemptObserver) firstResponseSeen() bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.firstByteSeen
}

func (o *attemptObserver) terminalEventSeen() bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.terminalSeen
}

// semanticScan incrementally inspects only SSE events that have not been
// classified before. The accumulated body is re-parsed because an unclosed
// tail may become a complete event on the next chunk; the processed count
// prevents double counting.
type semanticScan struct {
	processed int
}

func (s *semanticScan) scan(protocol modelcheckprotocol.Protocol, body []byte) (semantic, terminal bool) {
	// Incremental classification only consumes events closed by a blank line.
	// A tail still being written is retried on the next chunk, so a half JSON
	// payload can never be mistaken for a semantic or terminal event.
	closed := closedSSEPrefix(body)
	if len(closed) == 0 {
		return false, false
	}
	events := parseSSEResponseEvents(closed)
	for index := s.processed; index < len(events); index++ {
		eventSemantic, eventTerminal := classifySSEEvent(protocol, events[index])
		semantic = semantic || eventSemantic
		terminal = terminal || eventTerminal
	}
	if len(events) > s.processed {
		s.processed = len(events)
	}
	return semantic, terminal
}

// closedSSEPrefix returns the prefix ending at the last blank-line event
// boundary ("\n\n" or "\r\n\r\n"). An unclosed tail is intentionally excluded.
func closedSSEPrefix(body []byte) []byte {
	lastClosed := 0
	for index := 0; index < len(body); index++ {
		if body[index] != '\n' {
			continue
		}
		next := index + 1
		if next < len(body) && body[next] == '\r' {
			next++
		}
		if next < len(body) && body[next] == '\n' {
			lastClosed = next + 1
		}
	}
	if lastClosed == 0 {
		return nil
	}
	return body[:lastClosed]
}

// classifySSEEvent is the semantic-progress classifier. It is deliberately
// separate from parseSSEEventOutput: the latter is a scoring projection that
// excludes Responses reasoning and returns nothing for Gemini native, while
// this classifier must count all real model-output events named in the design.
func classifySSEEvent(protocol modelcheckprotocol.Protocol, event sseResponseEvent) (semantic, terminal bool) {
	payload := event.payload
	switch protocol {
	case modelcheckprotocol.ProtocolOpenAIChat:
		if event.done {
			return true, true
		}
		for _, choiceValue := range listValue(payload["choices"]) {
			choice := mapValue(choiceValue)
			delta := mapValue(choice["delta"])
			if nonEmptyString(delta["content"]) || nonEmptyString(delta["reasoning_content"]) || nonEmptyString(delta["refusal"]) {
				semantic = true
			}
			for _, toolValue := range listValue(delta["tool_calls"]) {
				if nonEmptyString(mapValue(mapValue(toolValue)["function"])["arguments"]) {
					semantic = true
				}
			}
			if nonEmptyString(choice["finish_reason"]) {
				semantic = true
				terminal = true
			}
		}
	case modelcheckprotocol.ProtocolOpenAIResponses:
		typeName := strings.TrimSpace(asString(payload["type"]))
		if typeName == "" {
			typeName = strings.TrimSpace(event.event)
		}
		switch typeName {
		case "response.output_text.delta":
			semantic = nonEmptyString(payload["delta"])
		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			semantic = nonEmptyString(payload["delta"])
		case "response.function_call_arguments.delta":
			semantic = nonEmptyString(payload["delta"])
		case "response.output_item.added":
			semantic = strings.TrimSpace(asString(mapValue(payload["item"])["type"])) == "function_call"
		}
		if typeName == "response.completed" || typeName == "response.done" {
			semantic = true
			terminal = true
		}
		if strings.TrimSpace(asString(mapValue(payload["response"])["status"])) == "completed" {
			semantic = true
			terminal = true
		}
	case modelcheckprotocol.ProtocolAnthropic:
		eventType := strings.TrimSpace(event.event)
		if eventType == "message_stop" || strings.TrimSpace(asString(payload["type"])) == "message_stop" {
			return true, true
		}
		switch strings.TrimSpace(asString(payload["type"])) {
		case "content_block_delta":
			delta := mapValue(payload["delta"])
			switch strings.TrimSpace(asString(delta["type"])) {
			case "text_delta":
				semantic = nonEmptyString(delta["text"])
			case "thinking_delta":
				semantic = nonEmptyString(delta["thinking"])
			case "input_json_delta":
				semantic = nonEmptyString(delta["partial_json"])
			}
		case "content_block_start":
			semantic = strings.TrimSpace(asString(mapValue(payload["content_block"])["type"])) == "tool_use"
		case "message_delta":
			if nonEmptyString(mapValue(payload["delta"])["stop_reason"]) {
				// Anthropic sends message_delta(stop_reason) before the real
				// terminal message_stop. Treating the delta as terminal would
				// stop the read early and make the completeness check reject a
				// perfectly valid stream; only message_stop ends the stream.
				semantic = true
			}
		}
	case modelcheckprotocol.ProtocolGeminiNative:
		for _, candidateValue := range listValue(payload["candidates"]) {
			candidate := mapValue(candidateValue)
			for _, partValue := range listValue(mapValue(candidate["content"])["parts"]) {
				part := mapValue(partValue)
				text := nonEmptyString(part["text"])
				if text {
					semantic = true
				}
				if _, ok := part["functionCall"]; ok {
					semantic = true
				}
				if thought, _ := part["thought"].(bool); thought && text {
					semantic = true
				}
			}
			if nonEmptyString(candidate["finishReason"]) {
				semantic = true
				terminal = true
			}
		}
	}
	return semantic, terminal
}

// hasVisibleText reports whether value contains at least one character that is
// not Unicode whitespace, a control character, or a format character (Cf).
// strings.TrimSpace only strips Unicode White_Space, so zero-width characters
// such as U+200B (Cf) survive and must not count as model output.
func hasVisibleText(value string) bool {
	for _, r := range value {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		return true
	}
	return false
}

func nonEmptyString(value any) bool {
	return hasVisibleText(asString(value))
}
