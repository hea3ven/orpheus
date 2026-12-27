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

// ManualReceipt reports a confirmed repair-limit route choice.
type ManualReceipt struct {
	Identity, Step, Route, Next string
	Skipped                     []string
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
