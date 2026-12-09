package review_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManualSubmissionCommitsCommentsStatusAndDecisionTogether(t *testing.T) {
	for _, failure := range []string{"none", "save", "invalid comment"} {
		t.Run(failure, func(t *testing.T) {
			paths, current, owner := manualSubmissionFixture(t)
			savedStore := &manualSaveStore{Store: workstate.NewStore(paths)}
			runner := phaseexec.Runner{Paths: paths, Store: savedStore, RepositoryID: "repo", TaskID: "task"}
			var thread string
			refused, err := runner.Commit(t.Context(), review.AgentThreadChange(owner, review.ThreadOpen, "", "Unsubmitted edit", &thread))
			require.Error(t, err)
			assert.Equal(t, current, refused)
			assert.Zero(t, savedStore.saves, "the agent endpoint cannot save operator edits")
			id := phaseexec.InputID{Owner: owner, Version: current.Version, Kind: review.ManualInputKind}
			answer := review.ManualSubmission{Decision: review.ManualApprove, Threads: review.ThreadEdits{
				Updates:  []review.ThreadUpdate{{ID: "T-01", Replies: []string{"An operator reply"}, Resolved: new(true)}},
				Openings: [][]string{{"Keep this other thread open"}},
			}}
			injected := errors.New("receipt failed")
			switch failure {
			case "save":
				savedStore.failure = injected
			case "invalid comment":
				answer.Threads.Openings[0][0] = " "
			}
			service := review.Assessments{Paths: paths, Repository: task.Repository{ID: "repo"}, Git: manualRevisionVerifier{}}
			op, err := service.Respond(current, id, answer)
			require.NoError(t, err)
			before, err := savedStore.Load("repo", "task")
			require.NoError(t, err)
			saved, err := runner.Execute(t.Context(), current, op)
			after, loadErr := savedStore.Load("repo", "task")
			require.NoError(t, loadErr)
			if failure != "none" {
				require.Error(t, err)
				if failure == "save" {
					require.ErrorIs(t, err, injected)
					assert.Equal(t, 1, savedStore.saves)
				} else {
					assert.Zero(t, savedStore.saves)
				}
				assert.Equal(t, before, after, "failed Finish never commits a partial transcript, status, or decision")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, 1, savedStore.saves)
			assert.Equal(t, saved, after)
			w := after.ActiveWorkflow()
			require.Len(t, w.Threads, 2)
			assert.True(t, w.Threads[0].Resolved())
			assert.Equal(t, "An operator reply", w.Threads[0].Comments[1].Body)
			assert.False(t, w.Threads[1].Resolved())
			phase := w.LastPhase().(*work.ReviewPhase)
			assert.IsType(t, &work.ApprovedReview{}, phase.Steps[1].(*work.ManualReviewStep).Decision)
			_, err = service.Respond(saved, id, answer)
			assert.ErrorIs(t, err, phaseexec.ErrStaleInput)
		})
	}
}

type manualSaveStore struct {
	phaseexec.Store
	failure error
	failAt  int
	saves   int
}

func (s *manualSaveStore) Save(current work.State, version work.StateVersion) (work.StateVersion, error) {
	s.saves++
	if s.failure != nil && (s.failAt == 0 || s.saves == s.failAt) {
		return 0, s.failure
	}
	return s.Store.Save(current, version)
}

type manualRevisionVerifier struct{}

func (manualRevisionVerifier) VerifyRevision(context.Context, string, gitmeta.CheckoutIdentity, gitmeta.Revision) error {
	return nil
}

func manualSubmissionFixture(t *testing.T) (state.Paths, work.State, work.AttemptRef) {
	t.Helper()
	root := testutil.CanonicalTempDir(t)
	config := filepath.Join(root, "config", state.AppName)
	paths, err := state.NewPaths(config, filepath.Join(root, "data"))
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(config, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(config, "config.yaml"), []byte("reviews:\n  pipelines:\n    quality:\n      steps:\n        - {kind: manual, name: prior}\n        - {kind: manual, name: assessment}\n"), 0o600))
	current := testutil.ReviewableWork("repo", "task", "/fixture/work", "task-branch")
	w := current.ActiveWorkflow()
	w.ReviewContracts = []work.ReviewContract{{PipelineKey: "quality", Slots: []work.ReviewSlot{{Kind: work.ReviewManual, ConfigKey: "prior"}, {Kind: work.ReviewManual, ConfigKey: "assessment"}}}}
	at := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)
	w.Phases = append(w.Phases, &work.ReviewPhase{StartedAt: at, Contract: 0, Scope: work.ReviewScope{Requirements: "Task requirements", Output: work.OutputRef{Phase: 1}, Destination: &work.Destination{Remote: "origin", Branch: "main", Commit: "destination"}}, Steps: []work.ReviewStep{
		&work.ManualReviewStep{Slot: 0, Decision: &work.ApprovedReview{At: at}},
		&work.ManualReviewStep{Slot: 1},
	}})
	w.Threads = []work.ReviewThread{{Comments: []work.ThreadComment{{Body: "Earlier thread", At: at, By: work.ThreadActor{Phase: 2, Step: new(0)}}}}}
	current.Version, err = workstate.NewStore(paths).Save(current, 0)
	require.NoError(t, err)
	step := 1
	owner := work.AttemptRef{RepositoryID: "repo", TaskID: "task", Workflow: 0, Phase: 2, Step: &step}
	return paths, current, owner
}
