package agent

import (
	"cmp"
	"encoding/json"
	"slices"
	"time"
)

// Keep only timing evidence on the record signature. In particular, do not
// retain tool output or infer durations from command output text.
type codexTimingEvent struct {
	TurnID        string         `json:"turn_id"`
	CallID        string         `json:"call_id"`
	StartedAt     *int64         `json:"started_at"` // Unix seconds for turns
	CompletedAt   *int64         `json:"completed_at"`
	StartMillis   *int64         `json:"started_at_ms"` // Unix milliseconds for items
	EndMillis     *int64         `json:"completed_at_ms"`
	DurationMS    *int64         `json:"duration_ms"`
	Duration      *codexDuration `json:"duration"`
	invalid, wait bool
	evidenceOnly  bool
	children      []string
}

// Codex serializes Rust tool durations separately from the lifecycle of the
// item, which can include time spent waiting for approval before execution.
type codexDuration struct {
	Secs  *int64
	Nanos *int64
}

// Contexts, non-tool items and response usage can identify a turn but
// cannot establish its duration or a tool interval.
func codexTurnEvidence(id string) *codexTimingEvent {
	if id == "" {
		return nil
	}
	return &codexTimingEvent{TurnID: id, evidenceOnly: true}
}

func decodeCodexTiming(kind string, raw json.RawMessage) *codexTimingEvent {
	var e codexTimingEvent
	switch kind {
	case "event_msg:sub_agent_activity":
		// Legacy rollouts persist activity directly, without a display item.
		var activity struct {
			ThreadID   string `json:"agent_thread_id"`
			OccurredAt *int64 `json:"occurred_at_ms"`
		}
		if json.Unmarshal(raw, &activity) != nil || activity.ThreadID == "" {
			return nil
		}
		return &codexTimingEvent{children: []string{activity.ThreadID}, EndMillis: activity.OccurredAt, evidenceOnly: true}
	case "token_usage_record":
		if json.Unmarshal(raw, &e) != nil {
			return nil
		}
		return codexTurnEvidence(e.TurnID)
	case "event_msg:task_started", "event_msg:turn_started", "event_msg:task_complete", "event_msg:turn_complete", "event_msg:turn_aborted",
		"event_msg:exec_command_end", "event_msg:mcp_tool_call_end", "event_msg:dynamic_tool_call_response",
		"event_msg:web_search_end", "event_msg:image_generation_end", "event_msg:patch_apply_end":
		e.invalid = json.Unmarshal(raw, &e) != nil
	case "event_msg:item_completed":
		return codexItemTiming(raw)
	case "response_item":
		return codexResponseTiming(raw)
	default:
		return nil
	}
	return &e
}

func codexItemTiming(raw json.RawMessage) *codexTimingEvent {
	var payload struct {
		codexTimingEvent
		Item struct {
			Type, ID, Kind, Name, Tool, Status string
			AgentThreadID                      string         `json:"agent_thread_id"`
			ReceiverThreadIDs                  []string       `json:"receiver_thread_ids"`
			AgentStates                        map[string]any `json:"agents_states"`
			Duration                           *codexDuration
			DurationMS                         *int64 `json:"duration_ms"`
		}
	}
	err := json.Unmarshal(raw, &payload)
	item := payload.Item
	e := payload.codexTimingEvent
	switch item.Type {
	case "SubAgentActivity":
		e.evidenceOnly = true
		if item.AgentThreadID != "" {
			e.children = []string{item.AgentThreadID}
		}
		return &e
	case "CollabAgentToolCall":
		if item.Tool == "spawn_agent" && item.Status == "completed" {
			e.children = item.ReceiverThreadIDs
		} else {
			// An existing agent can receive new work without a spawn.
			// Terminal states may be objects describing earlier turns.
			for id, state := range item.AgentStates {
				if state == "running" {
					e.children = append(e.children, id)
				}
			}
		}
	case "CommandExecution", "McpToolCall", "DynamicToolCall", "FileChange", "WebSearch", "ImageView", "ImageGeneration", "Extension":
	case "FunctionCallOutput":
		if item.Kind == "delegation" || item.Kind == "automation" {
			return codexTurnEvidence(e.TurnID) // Incoming prompts, not tools.
		}
	default:
		return codexTurnEvidence(e.TurnID)
	}
	e.invalid = err != nil
	e.CallID = item.ID
	e.Duration = cmp.Or(item.Duration, e.Duration)
	e.DurationMS = cmp.Or(item.DurationMS, e.DurationMS)
	e.wait = item.Name == "request_user_input" || item.Tool == "request_user_input"
	return &e
}

func codexResponseTiming(raw json.RawMessage) *codexTimingEvent {
	var item struct {
		Type, Name, ID, Execution string
		CallID                    *string `json:"call_id"`
	}
	if json.Unmarshal(raw, &item) != nil {
		return nil
	}
	var e codexTimingEvent
	switch item.Type {
	case "function_call_output":
		// Standalone outputs start or steer turns. Their item ID is not a
		// call ID; delegation and automation display items are prompts too.
		if item.CallID == nil && item.ID != "" {
			return nil
		}
	case "tool_search_call", "tool_search_output":
		if item.Execution != "client" {
			return nil
		}
	case "function_call", "custom_tool_call", "custom_tool_call_output", "local_shell_call":
	case "web_search_call", "image_generation_call":
		return &codexTimingEvent{CallID: item.ID}
	default:
		return nil
	}
	if item.CallID != nil {
		e.CallID = *item.CallID
	}
	e.wait = item.Name == "request_user_input"
	return &e
}

// Each thread has its own lifecycle and call IDs. Only the resulting intervals
// are shared, so the final sweep counts overlapping descendant activity once.
func (p *parsedCodexSession) collectTiming(replayEnd int, window executionWindow) {
	var inherited string
	var turn codexTimedTurn
	var thread codexThreadTiming
	// A delayed activity item can name a child after its parent turn
	// closed. Only turns closed in this execution own that activity.
	closedInWindow := make(map[string]bool)
	for i := range p.records {
		sig := &p.records[i]
		e := sig.timing
		if e == nil {
			continue
		}
		if i < replayEnd || (!sig.recordedAt.IsZero() && sig.recordedAt.Before(window.start)) {
			switch sig.kind {
			case "event_msg:task_started", "event_msg:turn_started", "turn_context":
				inherited = e.TurnID
			case "event_msg:task_complete", "event_msg:turn_complete", "event_msg:turn_aborted":
				closedInWindow[cmp.Or(e.TurnID, inherited)] = false
				inherited = ""
			}
			continue
		}
		if sig.recordedAt.IsZero() || window.start.IsZero() {
			return
		}
		if !window.beforeCutoff(sig.recordedAt) {
			continue
		}
		owned, closed := closedInWindow[e.TurnID]
		if e.TurnID != "" && closed && !owned {
			continue
		}
		if e.closesHistory(sig.kind, inherited, window.start) {
			closedInWindow[e.TurnID] = false
			continue
		}
		p.activeChildren = append(p.activeChildren, e.childrenSince(window.start)...)
		// A delayed item or usage record must not reopen a completed turn.
		if e.evidenceOnly && (closed || e.TurnID == "") {
			continue
		}
		inherited = ""
		if e.invalid || !turn.add(&thread, sig, window.start, closedInWindow) {
			return
		}
	}
	var ok bool
	p.timeline, ok = thread.timeline()
	p.timingComplete = ok && turn.id == "" && turn.start.IsZero() && len(turn.calls) == 0 &&
		(len(p.turns) == 0 || len(p.timeline) > 0)
}

func (e *codexTimingEvent) childrenSince(launch time.Time) []string {
	// Legacy activity events use zero for an absent occurrence clock.
	if e.EndMillis != nil && *e.EndMillis != 0 && *e.EndMillis < launch.UnixMilli() {
		return nil
	}
	return e.children
}

// Forks and resumes can append a synthetic abort after the copied history.
// Without a completion clock, only the matching open historical ID identifies it.
func (e *codexTimingEvent) closesHistory(kind, inherited string, launch time.Time) bool {
	if e.CompletedAt != nil {
		return *e.CompletedAt < launch.Unix()
	}
	return kind == "event_msg:turn_aborted" && e.DurationMS == nil && inherited != "" && inherited == e.TurnID
}

type codexTimedTurn struct {
	hasWait   bool
	id        string
	start     time.Time
	startedAt *int64
	calls     map[string]codexTimedCall
}

func (t *codexTimedTurn) add(thread *codexThreadTiming, sig *codexRecordSig, launch time.Time, closedInWindow map[string]bool) bool {
	e := sig.timing
	if e.TurnID != "" {
		if t.id != "" && t.id != e.TurnID {
			return false
		}
		t.id = e.TurnID
	}
	if e.evidenceOnly {
		return true
	}
	switch sig.kind {
	case "event_msg:task_started", "event_msg:turn_started":
		if !t.start.IsZero() || len(t.calls) > 0 {
			return false
		}
		t.start = sig.recordedAt
		t.startedAt = e.StartedAt
	case "event_msg:task_complete", "event_msg:turn_complete", "event_msg:turn_aborted":
		if !t.finish(thread, e, sig.recordedAt, launch) {
			return false
		}
		closedInWindow[t.id] = true
		*t = codexTimedTurn{}
	default:
		if e.CallID == "" {
			return false
		}
		if t.calls == nil {
			t.calls = make(map[string]codexTimedCall)
		}
		call := t.calls[e.CallID]
		call.wait = call.wait || e.wait
		t.hasWait = t.hasWait || e.wait
		switch sig.kind {
		case "response_item":
			// A request or output identifies work but is not a boundary.
		case "event_msg:item_completed":
			call.item = sig
		default:
			call.legacy = sig
		}
		t.calls[e.CallID] = call
	}
	return true
}

type codexTimedCall struct {
	item, legacy *codexRecordSig
	wait         bool
}

// Prefer the item's completion clock to a later legacy write. A duration
// recorded in either representation measures the same execution.
func (c codexTimedCall) interval() (int64, int64, bool) {
	sig := cmp.Or(c.item, c.legacy)
	if sig == nil {
		return 0, 0, false
	}
	e := sig.timing
	end := sig.recordedAt.UnixMilli()
	if e.EndMillis != nil {
		if *e.EndMillis > end {
			return 0, 0, false
		}
		end = *e.EndMillis
	} else if c.item != nil {
		return 0, 0, false
	}
	if e.Duration == nil && e.DurationMS == nil && c.legacy != nil {
		legacy := c.legacy.timing
		if legacy.Duration != nil || legacy.DurationMS != nil {
			e = legacy
		}
	}
	start, ok := e.toolStart(end)
	return start, end, ok
}

func (e codexTimingEvent) toolStart(end int64) (int64, bool) {
	var duration int64
	switch {
	case e.Duration != nil:
		d := e.Duration
		if d.Secs == nil || d.Nanos == nil || *d.Secs < 0 || *d.Secs > end/1000 || *d.Nanos < 0 || *d.Nanos >= 1e9 {
			return 0, false
		}
		duration = *d.Secs*1000 + *d.Nanos/1e6
	case e.DurationMS != nil:
		duration = *e.DurationMS
	case e.StartMillis != nil:
		return *e.StartMillis, *e.StartMillis > 0 && *e.StartMillis <= end
	default:
		return 0, false
	}
	return end - duration, duration >= 0 && duration <= end
}

type codexInterval struct{ from, to int64 }

type codexThreadTiming struct {
	tools executionTimeline
	turns []codexMeasuredTurn
}

type codexMeasuredTurn struct {
	earliest, latest    int64 // Feasible start times, inclusive.
	preferred, duration int64
	waits               []codexInterval
}

// Tighten the latest starts backwards so a later turn (or a tool in it)
// can constrain an earlier buffered write. Then place turns in order,
// preserving each duration. Different threads have independent bounds.
func (thread *codexThreadTiming) timeline() (executionTimeline, bool) {
	turns := thread.turns
	for i := len(turns) - 2; i >= 0; i-- {
		turns[i].latest = min(turns[i].latest, turns[i+1].latest-turns[i].duration)
	}
	line := thread.tools
	var previousEnd int64
	for _, turn := range turns {
		earliest := max(previousEnd, turn.earliest)
		if earliest > turn.latest {
			return nil, false
		}
		start := max(earliest, min(turn.preferred, turn.latest))
		previousEnd = start + turn.duration
		turn.addWorkingTime(&line, start, previousEnd)
	}
	return line, true
}

// Codex truncates its native clocks to seconds. For a known duration,
// each clock limits the start to a one-second range. JSONL timestamps
// are upper bounds only: both writes can have been buffered.
func (t *codexTimedTurn) bounds(e *codexTimingEvent, recordedAt, launch time.Time, calls codexInterval) (codexMeasuredTurn, bool) {
	end := recordedAt.UnixMilli()
	start := t.start.UnixMilli()
	startedAt := cmp.Or(e.StartedAt, t.startedAt)
	if t.start.After(recordedAt) || !validCodexClock(startedAt, launch, cmp.Or(t.start, recordedAt)) ||
		!validCodexClock(e.CompletedAt, launch, recordedAt) {
		return codexMeasuredTurn{}, false
	}
	if e.DurationMS != nil {
		return t.placeDuration(*e.DurationMS, startedAt, e.CompletedAt, end, launch.UnixMilli(), calls)
	}

	// Without a duration, prefer each native clock when the corresponding
	// write was delayed beyond its second.
	if t.start.IsZero() && (startedAt == nil || e.CompletedAt == nil || *startedAt >= *e.CompletedAt) {
		return codexMeasuredTurn{}, false
	}
	if startedAt != nil && (t.start.IsZero() || t.start.Unix() > *startedAt) {
		start = *startedAt * 1000
	}
	if e.CompletedAt != nil && (t.start.IsZero() || recordedAt.Unix() > *e.CompletedAt) {
		end = *e.CompletedAt * 1000
	}
	return codexMeasuredTurn{earliest: start, latest: start, preferred: start, duration: end - start},
		start >= launch.UnixMilli() && start <= end && start <= calls.from && end >= calls.to
}

func (t *codexTimedTurn) placeDuration(duration int64, startedAt, completedAt *int64, end, launch int64, calls codexInterval) (codexMeasuredTurn, bool) {
	if duration < 0 || duration > end-launch {
		return codexMeasuredTurn{}, false
	}
	written := end - duration
	if !t.start.IsZero() {
		written = min(written, t.start.UnixMilli())
	}
	earliest := max(launch, calls.to-duration)
	latest := min(written, calls.from)
	if startedAt != nil {
		earliest = max(earliest, *startedAt*1000)
		latest = min(latest, *startedAt*1000+999)
	}
	if completedAt != nil {
		earliest = max(earliest, *completedAt*1000-duration)
		latest = min(latest, *completedAt*1000+999-duration)
	}
	// Use write precision only if consistent with the native clocks
	// and all measured calls. Otherwise anchor at the native lower bound.
	start := written
	if start > latest && (startedAt != nil || completedAt != nil) {
		start = earliest
	}
	return codexMeasuredTurn{earliest: earliest, latest: latest, preferred: start, duration: duration},
		earliest <= start && start <= latest
}

func validCodexClock(seconds *int64, launch, recordedAt time.Time) bool {
	return seconds == nil || (*seconds >= launch.Unix() && *seconds <= recordedAt.Unix())
}

func (t *codexTimedTurn) finish(thread *codexThreadTiming, e *codexTimingEvent, recordedAt, launch time.Time) bool {
	var waits []codexInterval
	calls := codexInterval{from: recordedAt.UnixMilli(), to: launch.UnixMilli()}
	for _, call := range t.calls {
		from, to, measured := call.interval()
		if !measured {
			return false
		}
		calls.from = min(calls.from, from)
		calls.to = max(calls.to, to)
		if call.wait {
			waits = append(waits, codexInterval{from, to})
			continue
		}
		thread.tools.tool(from, to, 0, true)
		if t.hasWait {
			thread.tools.turn(from, to) // A concurrent tool still works through a wait.
		}
	}
	measured, ok := t.bounds(e, recordedAt, launch, calls)
	if !ok {
		return false
	}
	measured.waits = waits
	thread.turns = append(thread.turns, measured)
	return true
}

func (turn codexMeasuredTurn) addWorkingTime(line *executionTimeline, start, end int64) {
	// Remove idle time from this turn only. A wait on the combined
	// timeline would also suppress agent work in other threads.
	slices.SortFunc(turn.waits, func(a, b codexInterval) int { return cmp.Compare(a.from, b.from) })
	for _, wait := range turn.waits {
		if start < wait.from {
			line.turn(start, wait.from)
		}
		start = max(start, wait.to)
	}
	line.turn(start, end)
}
