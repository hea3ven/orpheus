package review

import (
	"time"

	"github.com/hea3ven/orpheus/internal/work"
)

// ThreadEdits contains only unsubmitted content. Authority and timestamps are
// assigned by the assessment save, never by the terminal frontend.
type ThreadEdits struct {
	Openings [][]string
	Updates  []ThreadUpdate
}

type ThreadUpdate struct {
	ID       string
	Replies  []string
	Resolved *bool
}

// ManualReceipt reports edits on the persisted workflow, never draft content.
type ManualReceipt struct {
	Identity, Next, Route  string
	Open                   int
	Skipped                []string
	Step                   string
	Decision               ManualDecision
	Openings, Updated      []string
	Replies, StatusChanges int
}

func manualReceipt(w *work.Workflow, step string, submission ManualSubmission) ManualReceipt {
	receipt := ManualReceipt{Step: step, Decision: submission.Decision}
	edits := submission.Threads
	for index, bodies := range edits.Openings {
		receipt.Openings = append(receipt.Openings, work.ThreadID(len(w.Threads)-len(edits.Openings)+index))
		receipt.Replies += len(bodies) - 1
	}
	for _, update := range edits.Updates {
		receipt.Updated = append(receipt.Updated, update.ID)
		receipt.Replies += len(update.Replies)
		if update.Resolved != nil {
			receipt.StatusChanges++
		}
	}
	return receipt
}

func applyThreadEdits(w *work.Workflow, actor work.ThreadActor, edits ThreadEdits, at time.Time) error {
	for _, update := range edits.Updates {
		i, err := w.ThreadIndex(update.ID)
		if err != nil {
			return err
		}
		thread := &w.Threads[i]
		for _, body := range update.Replies {
			if err := appendThreadComment(thread, actor, body, at); err != nil {
				return err
			}
		}
		if update.Resolved != nil {
			setThreadStatus(thread, actor, *update.Resolved, at)
		}
	}
	for _, bodies := range edits.Openings {
		if err := appendThread(w, actor, bodies, at); err != nil {
			return err
		}
	}
	return nil
}
