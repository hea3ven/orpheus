package agent

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/work"
)

// Keep timing decode failures local: even an unusable duration must not
// prevent capture of the message's tokens, cost or session identity.
type piTimingFields struct {
	Timestamp   json.RawMessage `json:"timestamp"`
	Duration    json.RawMessage `json:"durationMs"`
	ToolName    json.RawMessage `json:"toolName"`
	NestedCalls json.RawMessage `json:"nestedCalls"`
	StopReason  json.RawMessage `json:"stopReason"`
	Content     json.RawMessage `json:"content"`
}

type piTiming struct {
	line         executionTimeline
	start, end   int64
	pendingTools int
	batch        []piToolTiming
	afterTools   bool
	incomplete   bool
}

type piToolTiming struct {
	emitted, duration int64
	operatorWait      bool
	nestedMillis      int64
	nestedKnown       bool
}

func (t *piTiming) add(m piMessageRecord, recordedAt time.Time, window executionWindow) {
	if t.incomplete || (m.Role != "user" && m.Role != "assistant" && m.Role != "toolResult") {
		return
	}
	if !recordedAt.IsZero() && recordedAt.Before(window.start) {
		return
	}
	// The outer entry timestamp determines execution ownership, just as for
	// usage. The inner timestamp locates the work, not the later log write.
	at, err := strconv.ParseInt(string(m.Timestamp), 10, 64)
	if err != nil || recordedAt.IsZero() || window.start.IsZero() || at < window.start.UnixMilli() || at > recordedAt.UnixMilli() {
		t.incomplete = true
		return
	}
	if m.Role != "toolResult" && len(t.batch) > 0 {
		t.finishBatch()
	}
	if m.Role == "user" {
		t.user(at)
		return
	}
	duration, err := strconv.ParseInt(string(m.Duration), 10, 64)
	// An assistant request must finish by its log write; a tool must
	// finish by result emission. Allow 1 ms for Pi's separate rounding.
	limit := at - window.start.UnixMilli()
	if m.Role == "assistant" {
		limit = recordedAt.UnixMilli() - at
	}
	if err != nil || duration < 0 || duration > limit+1 {
		t.incomplete = true
		return
	}
	if m.Role == "assistant" {
		t.assistant(m, at, min(at+duration, recordedAt.UnixMilli()))
		return
	}
	t.tool(m, at, duration)
}

func (t *piTiming) user(at int64) {
	if t.pendingTools > 0 {
		t.incomplete = true
		return
	}
	if t.afterTools {
		// Pi does not persist the terminate flag. Input queued during the
		// batch is steering; a later prompt leaves a gap after the last result.
		if at <= t.end {
			return
		}
		t.afterTools = false
	}
	if t.start != 0 && t.end == 0 {
		// Several queued follow-ups can precede one assistant request.
		t.start = min(t.start, at)
		return
	}
	t.finishTurn()
	t.start = at
}

func (t *piTiming) tool(m piMessageRecord, at, duration int64) {
	var name string
	if t.start == 0 || at < t.start || json.Unmarshal(m.ToolName, &name) != nil || strings.TrimSpace(name) == "" {
		t.incomplete = true
		return
	}
	waitMillis, waitKnown := piNestedWait(m.NestedCalls)
	t.batch = append(t.batch, piToolTiming{
		emitted: at, duration: duration, operatorWait: piOperatorWait(name),
		nestedMillis: waitMillis, nestedKnown: waitKnown,
	})
	t.afterTools = true
	if t.pendingTools > 0 {
		t.pendingTools--
	}
}

// Pi chooses one execution mode for the whole assistant message. In parallel
// mode all calls finish before Pi timestamps the first result, then handlers
// can delay each subsequent message. A duration spanning a previous result
// rules out sequential execution (allowing 1 ms for rounding).
func parallelPiBatch(batch []piToolTiming, assistantEnd int64) bool {
	budget := batch[0].emitted - assistantEnd
	overlap := false
	for i, tool := range batch {
		if tool.duration > budget+1 {
			return false
		}
		if i > 0 {
			gap := tool.emitted - batch[i-1].emitted
			if gap < 0 {
				return false // Not emission order; preserve individual timestamps.
			}
			overlap = overlap || tool.duration > gap+1
		}
	}
	return overlap
}

func (t *piTiming) finishBatch() {
	parallel := parallelPiBatch(t.batch, t.end)
	for _, tool := range t.batch {
		// Keep the last emission for turn boundaries, not for tool time.
		t.end = max(t.end, tool.emitted)
		end := tool.emitted
		if parallel {
			end = t.batch[0].emitted
		}
		start := max(end-tool.duration, t.start)
		if tool.operatorWait || tool.nestedMillis == end-start {
			t.line.wait(start, end)
		} else {
			// Defer uncertainty until the sweep can check independent coverage.
			t.line.tool(start, end, tool.nestedMillis, tool.nestedKnown && tool.nestedMillis <= end-start)
		}
	}
	t.batch = t.batch[:0]
}

// Pi omits additional calls once its nestedCalls record reaches this limit.
const piNestedCallLimit = 256

// Nested calls have durations but no timestamps. A question with siblings
// has no reliable idle duration because the children may have overlapped.
func piNestedWait(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 {
		return 0, true
	}
	var nested struct {
		Complete bool
		Calls    []struct {
			Name           string
			ArgumentsBytes int
			Status         string
			Duration       *int64 `json:"durationMs"`
		}
	}
	if json.Unmarshal(raw, &nested) != nil || (!nested.Complete && len(nested.Calls) >= piNestedCallLimit) {
		return 0, false
	}
	// Below the cap, Pi also flags argument omissions and unfinished
	// calls as incomplete, even though their names are still present.
	namesKnown := nested.Complete
	for _, call := range nested.Calls {
		if strings.TrimSpace(call.Name) == "" {
			return 0, false
		}
		namesKnown = namesKnown || call.ArgumentsBytes > 0 || call.Status == "unfinished"
		if !piOperatorWait(call.Name) {
			continue
		}
		if !namesKnown || len(nested.Calls) != 1 || call.Duration == nil || *call.Duration < 0 {
			return 0, false
		}
		return *call.Duration, true
	}
	return 0, namesKnown
}

func (t *piTiming) assistant(m piMessageRecord, at, end int64) {
	var reason string
	if t.pendingTools > 0 || (len(m.StopReason) != 0 && json.Unmarshal(m.StopReason, &reason) != nil) || reason == "pending" {
		t.incomplete = true
		return
	}
	if t.start == 0 {
		t.start = at // A continuation can begin without a user message.
	}
	t.afterTools = false
	t.end = end
	// Pi dispatches toolCall blocks, including parallel batches. A single
	// result does not complete a batch if the other results are missing.
	var blocks []struct{ Type string }
	if len(m.Content) > 0 && m.Content[0] == '[' && json.Unmarshal(m.Content, &blocks) != nil {
		t.incomplete = true
		return
	}
	for _, block := range blocks {
		if block.Type == "toolCall" {
			t.pendingTools++
		}
	}
	if reason == "toolUse" {
		t.pendingTools = max(1, t.pendingTools)
	}
	if reason != "" && t.pendingTools == 0 {
		t.finishTurn()
	}
}

func (t *piTiming) finishTurn() {
	if t.start == 0 {
		return
	}
	if t.pendingTools > 0 || t.afterTools || t.end < t.start {
		t.incomplete = true
		return
	}
	t.line.turn(t.start, t.end)
	t.start, t.end = 0, 0
}

func (t *piTiming) measure() *work.ExecutionTiming {
	t.finishTurn()
	if t.incomplete {
		return nil
	}
	return t.line.measure()
}

func piOperatorWait(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "question", "questionnaire", "ask_question", "ask_user", "ask_user_question", "askuserquestion", "request_user_input":
		return true
	default:
		return false
	}
}
