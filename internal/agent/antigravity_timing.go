package agent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Transcript timestamps identify steps, but have only second precision and
// no completion clock. Keep enough to reject stale or partial database rows.
type antigravityStep struct {
	index   int
	kind    string
	created time.Time
	calls   []antigravityCall
}

type antigravityCall struct{ Name string }

func (r antigravityTranscriptRecord) timingStep() antigravityStep {
	created, _ := time.Parse(time.RFC3339Nano, strings.TrimSpace(r.CreatedAt))
	step := antigravityStep{index: -1, kind: r.Type, created: created}
	if r.StepIndex != nil && (len(r.ToolCalls) == 0 || json.Unmarshal(r.ToolCalls, &step.calls) == nil) {
		step.index = *r.StepIndex
	}
	return step
}

// The transcript can rule out earlier and later steps, except in boundary
// seconds where we need the database's full precision.
func (p *parsedAntigravityTranscript) timingRange(w executionWindow) (first, end int, ok bool) {
	if w.start.IsZero() || len(p.steps) == 0 {
		return 0, 0, false
	}
	end = len(p.steps)
	for end > 0 && !w.beforeCutoff(p.steps[end-1].created) {
		end--
	}
	for first < end {
		at := p.steps[first].created
		if at.IsZero() || at.Unix() >= w.start.Unix() {
			break
		}
		first++
	}
	// The database scan stops before the first excluded record. A jump
	// in its index can hide a whole turn, even when first == end.
	return first, end, end == len(p.steps) || p.steps[end].index == end
}

func (p *parsedAntigravityTranscript) collectTiming(root, id string, w executionWindow, line *executionTimeline) bool {
	first, end, ok := p.timingRange(w)
	if !ok {
		return false
	}
	path := filepath.Join(root, "conversations", id+".db")
	if first == end {
		if end < len(p.steps) {
			return true // The transcript already continues past the cutoff.
		}
		// Earlier children need not retain their database. If present, its
		// tail can reveal resumed activity missing from the transcript.
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	db, err := openAntigravityDB(path)
	if err != nil {
		return false
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query(`SELECT idx, step_type, status, step_format, metadata FROM steps
		WHERE idx >= ? ORDER BY idx`, first)
	if err != nil {
		return false
	}
	defer func() { _ = rows.Close() }()

	var turn antigravityTurn
	next := first
	for rows.Next() {
		if next == end && end < len(p.steps) {
			break
		}
		var idx, kind, format int
		var status uint64
		var raw []byte
		if rows.Scan(&idx, &kind, &status, &format, &raw) != nil || idx != next {
			return false
		}
		next++
		var m antigravityMetadata
		if format != 0 || !m.decode(raw) {
			return false
		}
		if idx < end && (p.steps[idx].index != idx || p.steps[idx].created.Unix() != m.created.Unix()) {
			return false
		}
		// Database-only steps are harmless outside the execution. Inside,
		// we cannot verify the turn or tool calls without their transcript.
		if m.created.Before(w.start) || !w.beforeCutoff(m.created) {
			continue
		}
		if idx >= end || !w.beforeCutoff(m.completed) || !turn.add(line, p.steps[idx], kind, status, m) {
			return false
		}
	}
	return rows.Err() == nil && next >= end && turn.finish(line)
}

// Each USER_INPUT through the last completed planner response is one active
// turn, including orchestration. A tool request is not a terminal response.
type antigravityTurn struct {
	start, end time.Time
	finished   bool
	pending    []antigravityCall
	waits      []timingInterval
}

func (t *antigravityTurn) finish(line *executionTimeline) bool {
	if t.start.IsZero() {
		return true
	}
	if !t.finished {
		return false
	}
	line.turnExcept(t.start.UnixMilli(), t.end.UnixMilli(), t.waits)
	return true
}

const (
	agyPending  = 1
	agyRunning  = 2
	agyDone     = 3
	agyCanceled = 6
	agyError    = 7
	agyWaiting  = 9
)

func (t *antigravityTurn) add(line *executionTimeline, step antigravityStep, kind int, status uint64, m antigravityMetadata) bool {
	if kind == 14 && step.kind == "USER_INPUT" {
		if status != agyDone || m.tool != "" || !t.finish(line) {
			return false
		}
		*t = antigravityTurn{start: m.created}
		return true
	}
	if t.start.IsZero() || m.created.Before(t.start) || m.completed.Before(m.created) {
		return false
	}
	if m.completed.After(t.end) {
		t.end = m.completed
	}
	t.finished = false
	if kind == 132 && step.kind == "GENERIC" {
		if len(t.pending) == 0 || m.tool == "" || t.pending[0].Name != m.tool {
			return false
		}
		t.pending = t.pending[1:]
		return t.tool(line, status, m)
	}
	if len(t.pending) != 0 || status != agyDone || m.tool != "" {
		return false
	}
	switch {
	case kind == 15 && step.kind == "PLANNER_RESPONSE":
		t.pending = step.calls
		t.finished = m.completed.Equal(t.end) && len(t.pending) == 0
	case kind == 23 && step.kind == "CHECKPOINT":
		// Also model activity, but not a final response.
	case kind == 101 && step.kind == "SYSTEM_MESSAGE", kind == 17 && step.kind == "ERROR_MESSAGE":
		return true
	default:
		return false
	}
	// Planner started_at is stamped at the END of generation. Its
	// created_at through completed_at can overlap a waiting tool.
	line.turn(m.created.UnixMilli(), m.completed.UnixMilli())
	return true
}

func (m antigravityMetadata) validToolHistory(status uint64) bool {
	h := m.transitions
	if len(h) < 3 || h[0].status != agyPending || h[1].status != agyRunning || h[len(h)-1].status != status {
		return false
	}
	// agy records RUNNING and terminal transitions just after setting the
	// corresponding step clocks. Check ordering, not exact equality.
	return !h[0].at.Before(m.created) && !h[0].at.After(m.started) &&
		!h[1].at.Before(m.started) && !h[1].at.After(m.completed) &&
		!h[len(h)-1].at.Before(m.completed)
}

// Tool created_at can precede even the end of planner generation. started_at
// and completed_at bound execution; status history places any approval waits
// *inside* that interval. Running spans remain active during sibling waits.
func (t *antigravityTurn) tool(line *executionTimeline, status uint64, m antigravityMetadata) bool {
	if m.started.Before(m.created) || m.completed.Before(m.started) ||
		(status != agyDone && status != agyError && status != agyCanceled) {
		return false
	}
	if !m.validToolHistory(status) {
		return false
	}
	start, end := m.started.UnixMilli(), m.completed.UnixMilli()
	if m.tool == "ask_question" {
		t.waits = append(t.waits, timingInterval{start, end})
		return true
	}
	add := func(from, to int64) {
		line.turn(from, to)
		line.tool(from, to, 0, true)
	}
	h := m.transitions
	for i := 2; i < len(h)-1; i += 2 {
		if h[i].status != agyWaiting || h[i+1].status != agyRunning {
			return false
		}
		from, to := h[i].at.UnixMilli(), h[i+1].at.UnixMilli()
		if from < start || to < from || to > end {
			return false
		}
		add(start, from)
		t.waits = append(t.waits, timingInterval{from, to})
		start = to
	}
	add(start, end)
	return true
}
