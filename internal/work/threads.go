package work

import (
	"fmt"
	"strings"
	"time"
)

type Verdict string

const (
	VerdictApprove  Verdict = "approve"
	VerdictSendBack Verdict = "send-back"
)

func (v Verdict) Valid() bool { return v == VerdictApprove || v == VerdictSendBack }

type ReviewVerdict struct {
	Decision Verdict   `json:"decision"`
	At       time.Time `json:"at"`
}

// A thread's position in the append-only workflow collection is its identity.
// Opening and replies share a transcript; status transitions are separate.
type ReviewThread struct {
	Comments    []ThreadComment
	Transitions []ThreadTransition
}

type ThreadComment struct {
	Body string
	By   ThreadActor
	At   time.Time
}

type ThreadTransition struct {
	Resolved bool
	By       ThreadActor
	At       time.Time
}

// A nil step identifies an implementation effort; a review step identifies
// either a reviewer or the operator. Pipeline, name and revision are derived.
type ThreadActor struct {
	Phase int
	Step  *int
}

func ThreadID(index int) string { return fmt.Sprintf("T-%02d", index+1) }

func (t ReviewThread) Resolved() bool {
	return len(t.Transitions) > 0 && t.Transitions[len(t.Transitions)-1].Resolved
}

func (w *Workflow) ThreadIndex(id string) (int, error) {
	for i := range w.Threads {
		if ThreadID(i) == id {
			return i, nil
		}
	}
	return 0, fmt.Errorf("unknown review thread %q", id)
}

// ThreadOrigin identifies a review actor's configured pipeline and step.
func (w *Workflow) ThreadOrigin(actor ThreadActor) (pipeline, name string, kind ReviewStepKind) {
	if actor.Step == nil || actor.Phase < 0 || actor.Phase >= len(w.Phases) {
		return
	}
	phase, ok := w.Phases[actor.Phase].(*ReviewPhase)
	if !ok || *actor.Step < 0 || *actor.Step >= len(phase.Steps) {
		return
	}
	slot, kind := reviewSlot(phase.Steps[*actor.Step])
	contract := w.ReviewContracts[phase.Contract]
	return contract.PipelineKey, contract.Slots[slot].ConfigKey, kind
}

func (v *validator) threads() {
	if len(v.errors) != 0 {
		return
	}
	for _, thread := range v.w.Threads {
		v.check(len(thread.Comments) > 0, "thread requires an opening comment")
		for i, comment := range thread.Comments {
			v.check(strings.TrimSpace(comment.Body) != "" && !comment.At.IsZero(), "thread comment requires body and time")
			v.threadActor(comment.By, i > 0)
		}
		resolved := false
		for _, transition := range thread.Transitions {
			v.check(transition.Resolved != resolved && !transition.At.IsZero(), "thread transition must change status and record time")
			v.threadActor(transition.By, false)
			resolved = transition.Resolved
		}
	}
}

func (v *validator) threadActor(actor ThreadActor, allowImplementer bool) {
	if actor.Step != nil {
		_, _, kind := v.w.ThreadOrigin(actor)
		v.check(kind == ReviewAgent || kind == ReviewManual, "thread actor must identify a review step")
		return
	}
	_, err := phaseAs[*ImplementationPhase](v.w, actor.Phase)
	v.check(allowImplementer && err == nil, "only a reply may identify an implementation effort")
}

func (g *changeGuard) threads(before, after []ReviewThread, active bool) {
	if !active {
		g.same(before, after, "historical threads")
		return
	}
	if len(after) < len(before) {
		g.same(len(before), len(after), "thread count")
		return
	}
	for i, thread := range before {
		g.prefix(thread.Comments, after[i].Comments, "thread transcript")
		g.prefix(thread.Transitions, after[i].Transitions, "thread status history")
	}
}
