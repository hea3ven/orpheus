package review

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

func VerdictChange(owner work.AttemptRef, verdict work.Verdict) phaseexec.Change {
	return func(current *work.State) (bool, error) {
		if !verdict.Valid() {
			return false, errors.New("verdict must be approve or send-back")
		}
		if err := current.CheckActiveAttempt(owner); err != nil {
			return false, err
		}
		_, phase, err := currentReview(current, owner)
		if err != nil {
			return false, err
		}
		if owner.Step == nil {
			return false, errors.New("only an active reviewer can submit a verdict")
		}
		step, ok := phase.Steps[*owner.Step].(*work.AgentReviewStep)
		if !ok {
			return false, errors.New("only an active reviewer can submit a verdict")
		}
		if step.Verdict != nil {
			if step.Verdict.Decision != verdict {
				return false, fmt.Errorf("review verdict is already %s and cannot change", step.Verdict.Decision)
			}
			return false, nil
		}
		step.Verdict = &work.ReviewVerdict{Decision: verdict, At: time.Now().UTC()}
		return true, nil
	}
}

type ThreadAction string

const (
	ThreadOpen    ThreadAction = "open"
	ThreadReply   ThreadAction = "reply"
	ThreadResolve ThreadAction = "resolve"
	ThreadReopen  ThreadAction = "reopen"
)

func AgentThreadChange(owner work.AttemptRef, action ThreadAction, id, body string, recordedID *string) phaseexec.Change {
	return func(current *work.State) (bool, error) {
		if err := current.CheckActiveAttempt(owner); err != nil {
			return false, err
		}
		w := current.ActiveWorkflow()
		actor := work.ThreadActor{Phase: owner.Phase, Step: owner.Step}
		pipeline, step, kind := w.ThreadOrigin(actor)
		if kind != work.ReviewAgent && (owner.Step != nil || owner.BranchSync != nil || action != ThreadReply) {
			return false, errors.New("only an active reviewer can open or change the status of a thread")
		}
		at := time.Now().UTC()
		if action == ThreadOpen {
			if err := appendThread(w, actor, []string{body}, at); err != nil {
				return false, err
			}
			*recordedID = work.ThreadID(len(w.Threads) - 1)
			return true, nil
		}
		index, err := w.ThreadIndex(id)
		if err != nil {
			return false, err
		}
		*recordedID = id
		thread := &w.Threads[index]
		switch action {
		case ThreadReply:
			return true, appendThreadComment(thread, actor, body, at)
		case ThreadResolve, ThreadReopen:
			originPipeline, originStep, originKind := w.ThreadOrigin(thread.Comments[0].By)
			if originKind != work.ReviewAgent || originPipeline != pipeline || originStep != step {
				return false, errors.New("only the originating review step or the operator can change thread status")
			}
			return setThreadStatus(thread, actor, action == ThreadResolve, at), nil
		default:
			return false, fmt.Errorf("unknown thread action %q", action)
		}
	}
}

func appendThread(w *work.Workflow, actor work.ThreadActor, bodies []string, at time.Time) error {
	if len(bodies) == 0 {
		return errors.New("thread requires an opening comment")
	}
	var thread work.ReviewThread
	for _, body := range bodies {
		if err := appendThreadComment(&thread, actor, body, at); err != nil {
			return err
		}
	}
	w.Threads = append(w.Threads, thread)
	return nil
}

func appendThreadComment(thread *work.ReviewThread, actor work.ThreadActor, body string, at time.Time) error {
	if strings.TrimSpace(body) == "" {
		return errors.New("thread comment must not be blank")
	}
	thread.Comments = append(thread.Comments, work.ThreadComment{Body: body, By: actor, At: at})
	return nil
}

func setThreadStatus(thread *work.ReviewThread, actor work.ThreadActor, resolved bool, at time.Time) bool {
	if thread.Resolved() == resolved {
		return false
	}
	thread.Transitions = append(thread.Transitions, work.ThreadTransition{Resolved: resolved, By: actor, At: at})
	return true
}
