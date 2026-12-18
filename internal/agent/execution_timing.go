package agent

import (
	"cmp"
	"slices"

	"github.com/hea3ven/orpheus/internal/work"
)

// A boundary changes the number of open intervals at a Unix millisecond.
// Sweeping all three kinds together avoids charging parallel tools twice or
// subtracting an operator wait while another tool is still doing work.
type timingBoundary struct {
	at                  int64
	turns, tools, waits int
	nested              *nestedWait
}

// The two boundaries of a parent share a snapshot of the tool time
// independently accounted for by tools with no unplaced wait.
type nestedWait struct {
	parentMillis, waitMillis int64
	waitKnown                bool
	coveredAtStart           int64
}

type executionTimeline []timingBoundary

type timingInterval struct{ from, to int64 }

func (line *executionTimeline) turnExcept(start, end int64, waits []timingInterval) {
	// Remove idle time from this turn only. A wait on the combined
	// timeline would also suppress agent work in other threads.
	slices.SortFunc(waits, func(a, b timingInterval) int { return cmp.Compare(a.from, b.from) })
	for _, wait := range waits {
		if start < wait.from {
			line.turn(start, wait.from)
		}
		start = max(start, wait.to)
	}
	line.turn(start, end)
}

func (l *executionTimeline) turn(start, end int64) {
	*l = append(*l, timingBoundary{at: start, turns: 1}, timingBoundary{at: end, turns: -1})
}

func (l *executionTimeline) wait(start, end int64) {
	*l = append(*l, timingBoundary{at: start, waits: 1}, timingBoundary{at: end, waits: -1})
}

func (l *executionTimeline) tool(start, end, waitMillis int64, waitKnown bool) {
	var nested *nestedWait
	if !waitKnown || waitMillis > 0 {
		nested = &nestedWait{parentMillis: end - start, waitMillis: waitMillis, waitKnown: waitKnown}
	}
	*l = append(*l,
		timingBoundary{at: start, tools: 1, nested: nested},
		timingBoundary{at: end, tools: -1, nested: nested})
}

func (l executionTimeline) measure() *work.ExecutionTiming {
	if len(l) == 0 {
		return nil
	}
	slices.SortFunc(l, func(a, b timingBoundary) int { return cmp.Compare(a.at, b.at) })
	var timing work.ExecutionTiming
	var open timingBoundary
	var openParents int
	var coveredMillis int64
	for _, change := range l {
		span := change.at - open.at
		if span > 0 && openParents > 0 && open.turns == 0 {
			return nil
		}
		if open.tools > openParents {
			coveredMillis += span
		} else if span > 0 && openParents > 1 {
			// Two unplaced waits might coincide without independent work.
			return nil
		}
		if open.turns > 0 && (open.waits == 0 || open.tools > 0) {
			timing.WorkingMillis += span
			if open.tools > 0 {
				timing.ToolMillis += span
			}
		}
		if wait := change.nested; wait != nil {
			openParents += change.tools
			if change.tools > 0 {
				wait.coveredAtStart = coveredMillis
			} else if !wait.deduct(&timing, coveredMillis) {
				return nil
			}
		}
		open.at = change.at
		open.turns += change.turns
		open.tools += change.tools
		open.waits += change.waits
	}
	return &timing
}

// Full independent coverage makes even an unknown wait irrelevant. Without
// coverage we need its duration; with partial coverage we need its placement.
func (w nestedWait) deduct(t *work.ExecutionTiming, coveredMillis int64) bool {
	switch coveredMillis - w.coveredAtStart {
	case 0:
		if !w.waitKnown {
			return false
		}
		t.WorkingMillis -= w.waitMillis
		t.ToolMillis -= w.waitMillis
	case w.parentMillis:
		// Other tools worked throughout the parent, so nothing was idle.
	default:
		return false
	}
	return true
}
