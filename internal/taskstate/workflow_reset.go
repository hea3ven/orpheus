package taskstate

import (
	"errors"
	"github.com/hea3ven/orpheus/internal/work"
)

// ScheduleReset appends the new workflow and its selections after confirmation.
func (s Store) ScheduleReset(repoID, taskID string, selections map[string]string) error {
	_, err := s.updateWorkflow(repoID, taskID, func(snapshot *work.State) (bool, error) {
		if len(snapshot.Workflows) == 0 || snapshot.Workflows[len(snapshot.Workflows)-1].Context() == nil && snapshot.ResetContext() == nil {
			return false, errors.New("workflow reset requires an established task checkout")
		}
		at := s.nowUTC()
		prev := snapshot.Workflows[len(snapshot.Workflows)-1]
		snapshot.Workflows = append(snapshot.Workflows, work.Workflow{ResetRequestedAt: &at, Config: prev.Config, Experiments: selections})
		return true, nil
	})
	return err
}
