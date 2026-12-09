package taskstate

import (
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/work"
)

type ThreadSummary struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Preview string `json:"preview"`
}

type ThreadView struct {
	ThreadSummary
	OpenedBy    ThreadAuthor       `json:"opened_by"`
	Revision    string             `json:"revision"`
	Comments    []ThreadComment    `json:"comments"`
	Transitions []ThreadTransition `json:"transitions"`
}

type ThreadAuthor struct {
	Role                  string `json:"role"`
	Pipeline              string `json:"pipeline,omitempty"`
	Step                  string `json:"step,omitempty"`
	StepOccurrence        int    `json:"step_occurrence,omitempty"`
	Pass                  int    `json:"pass,omitempty"`
	ImplementationAttempt int    `json:"implementation_attempt,omitempty"`
}

func (a ThreadAuthor) Label() string {
	if a.Role == "reviewer" {
		return "agent / " + a.Step
	}
	return a.Role
}

type ThreadComment struct {
	Author ThreadAuthor `json:"author"`
	Body   string       `json:"body"`
	At     time.Time    `json:"at"`
}

type ThreadTransition struct {
	Author ThreadAuthor `json:"author"`
	Status string       `json:"status"`
	At     time.Time    `json:"at"`
}

func ThreadStatus(resolved bool) string {
	if resolved {
		return "resolved"
	}
	return "open"
}

func ThreadPreview(body string) string {
	for line := range strings.SplitSeq(body, "\n") {
		if preview := strings.Join(strings.Fields(line), " "); preview != "" {
			return preview
		}
	}
	return ""
}

func SummarizeThread(w *work.Workflow, i int) ThreadSummary {
	thread := w.Threads[i]
	preview := []rune(ThreadPreview(thread.Comments[0].Body))
	if len(preview) > 100 {
		preview = append(preview[:99], '…')
	}
	return ThreadSummary{ID: work.ThreadID(i), Status: ThreadStatus(thread.Resolved()), Preview: string(preview)}
}

func ReadThread(w *work.Workflow, i int) ThreadView {
	thread := w.Threads[i]
	opening := thread.Comments[0].By
	phase := w.Phases[opening.Phase].(*work.ReviewPhase)
	output, _ := w.Output(phase.Scope.RevisionRef(opening.Phase))
	view := ThreadView{ThreadSummary: SummarizeThread(w, i), OpenedBy: threadAuthor(w, opening), Revision: output.Commit, Transitions: []ThreadTransition{}}
	for _, c := range thread.Comments {
		view.Comments = append(view.Comments, ThreadComment{Author: threadAuthor(w, c.By), Body: c.Body, At: c.At})
	}
	for _, t := range thread.Transitions {
		view.Transitions = append(view.Transitions, ThreadTransition{Author: threadAuthor(w, t.By), Status: ThreadStatus(t.Resolved), At: t.At})
	}
	return view
}

func threadAuthor(w *work.Workflow, actor work.ThreadActor) ThreadAuthor {
	if actor.Step == nil {
		return ThreadAuthor{Role: "implementer", Pass: phaseNumber(w, actor.Phase, true), ImplementationAttempt: phaseNumber(w, actor.Phase, false)}
	}
	pipeline, step, kind := w.ThreadOrigin(actor)
	role := "reviewer"
	if kind == work.ReviewManual {
		role = "operator"
	}
	return ThreadAuthor{Role: role, Pipeline: pipeline, Step: step, StepOccurrence: *actor.Step + 1, Pass: phaseNumber(w, actor.Phase, true)}
}
