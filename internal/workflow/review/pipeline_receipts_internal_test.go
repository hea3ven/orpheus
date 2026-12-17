package review

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManualInterruptionVerifiesCheckoutDespiteSharedContention(t *testing.T) {
	manual := Step{Kind: KindManual, Name: "inspect"}
	pipeline := Pipeline{Name: "quality", Steps: []Step{manual}}
	paths, _, attempt := pipelineReceiptFixture(t, pipeline)
	runner := phaseexec.Runner{Paths: paths, Store: workstate.NewStore(paths), RepositoryID: "repo", TaskID: "task"}
	current, err := runner.Commit(t.Context(), manualEntryChange(attempt.Address, manual.Name))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	phase := NewPipelineExecution(PipelineRunOptions{Context: ctx, Runner: runner, Attempt: attempt})
	violation := errors.New("manual review changed checkout")
	phase.active = &pipelineStep{step: manual, check: func() error { return violation }}

	var outcome PipelineOutcome
	var finishErr error
	require.NoError(t, state.WithGlobalMutationLock(paths, "independent mutation", func() error {
		outcome, finishErr = phase.FinishError(current, context.Canceled)
		return nil
	}))

	require.ErrorIs(t, finishErr, context.Canceled)
	require.ErrorIs(t, finishErr, violation)
	assert.Empty(t, outcome.Status, "a failed safety check is not a normal manual pause")
	saved, err := runner.Load(t.Context())
	require.NoError(t, err)
	review := saved.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
	require.NotNil(t, review.CheckoutRecovery)
	assert.Equal(t, violation.Error(), review.CheckoutRecovery.Reason)
	assert.Nil(t, review.Steps[0].(*work.ManualReviewStep).Decision)
}

// An independent checkpoint losing its snapshot must not prevent checkout
// recovery if the surrounding operation recovered the committed history.
func TestReviewVerifiesCheckoutAfterRejectedProcessCheckpoint(t *testing.T) {
	for _, driver := range []string{"phase", "standalone"} {
		t.Run(driver, func(t *testing.T) {
			step := Step{Name: "audit", Kind: KindAgentReview}
			pipeline := Pipeline{Name: "quality", Steps: []Step{step}}
			paths, _, attempt := pipelineReceiptFixture(t, pipeline)
			ctx := t.Context()
			loadErr := errors.New("checkpoint reload failed")
			store := &commandReceiptStore{Store: workstate.NewStore(paths), failLoadAt: 2, failure: loadErr}
			runner := phaseexec.Runner{Paths: paths, Store: store, RepositoryID: "repo", TaskID: "task"}
			current, err := store.Store.Load("repo", "task")
			require.NoError(t, err)
			execution := taskstate.AgentExecution{Status: taskstate.RunStatusRunning, Profile: "reviewer", Command: "fixture-reviewer", StartedAt: attempt.StartedAt, ChildPID: 42}
			violation := errors.New("reviewer changed the checkout")
			pipelineExecution := NewPipelineExecution(PipelineRunOptions{
				Context: ctx, Runner: runner, Attempt: attempt,
				AgentResults:           phaseexec.AgentResults{Commit: runner.Commit},
				PromptCheckoutRecovery: func(CheckoutViolation) (bool, error) { return false, nil },
			})
			pipelineExecution.active = &pipelineStep{step: step, check: func() error { return violation }}
			op := phaseexec.Operation{Name: "observe reviewer exit", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
				changed, err := StepChange(attempt.Attempt, StepObservation{Address: attempt.Address, Kind: step.Kind, Name: step.Name, Execution: &execution})(current)
				return phaseexec.Prepared{Changed: changed, ReloadAfterEffect: true, Run: func(context.Context) phaseexec.Result {
					owner := attempt.Address
					owner.Step = new(int)
					result := agent.ExecutionResult{Started: true, Exit: &agentexec.ProcessExit{PID: 99, At: attempt.StartedAt.Add(time.Second)},
						Usage: taskstate.RecordRunUsageOptions{Session: &taskstate.AgentSession{ID: "reviewer-session"}}}
					return phaseexec.Result{Err: errors.Join(violation, finishAgentReviewExecution(pipelineExecution.opts, step, owner, result, violation))}
				}}, err
			}}

			if driver == "phase" {
				phase := &Phase{pipeline: pipelineExecution, attempt: AdmittedReview{Review: attempt}, opts: PhaseOptions{
					Runner: runner, PreserveFailure: func(error) bool { return false },
				}}
				current, err = phase.Execute(ctx, current, op)
				require.NoError(t, err, "recovered state must reach the final checkout check")
				selected, selectErr := phase.Next(ctx, current)
				require.NoError(t, selectErr)
				verify, ok := selected.Operation()
				require.True(t, ok)
				current, err = phase.Execute(ctx, current, verify)
				require.NoError(t, err)
				_, err = phase.Next(ctx, current)
			} else {
				current, err = runner.Execute(ctx, current, op)
				var outcome PipelineOutcome
				outcome, err = pipelineExecution.FinishError(current, err)
				assert.Empty(t, outcome.Status)
			}

			require.ErrorIs(t, err, loadErr)
			require.ErrorIs(t, err, violation)
			require.ErrorContains(t, err, "process identity differs")
			saved, err := store.Store.Load("repo", "task")
			require.NoError(t, err)
			review := saved.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
			require.NotNil(t, review.CheckoutRecovery, "the final check must record the violation missed by the process receipt")
			assert.Equal(t, violation.Error(), review.CheckoutRecovery.Reason)
			reviewer := review.Steps[0].(*work.AgentReviewStep)
			assert.IsType(t, &work.RunningProcess{}, reviewer.Execution.Process, "the rejected exit is not recorded")
			require.NotNil(t, reviewer.Execution.Session)
			assert.Equal(t, "reviewer-session", reviewer.Execution.Session.ID)
			if driver == "phase" {
				require.NotNil(t, review.ExecutionFailure)
				assert.Contains(t, review.ExecutionFailure.Reason, loadErr.Error())
			}
		})
	}
}

type commandReceiptStore struct {
	phaseexec.Store
	failLoadAt int
	failure    error
	loads      int
}

func (s *commandReceiptStore) Load(repoID, taskID string) (work.State, error) {
	s.loads++
	if s.loads == s.failLoadAt {
		return work.State{}, s.failure
	}
	return s.Store.Load(repoID, taskID)
}

func pipelineReceiptFixture(t *testing.T, pipeline Pipeline) (state.Paths, work.State, taskstate.ReviewAttempt) {
	t.Helper()
	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(filepath.Join(root, "config"), filepath.Join(root, "data"))
	require.NoError(t, err)
	initial := testutil.ReviewableWork("repo", "task", "/fixture/work", "task-branch")
	w := initial.ActiveWorkflow()
	w.ReviewContracts = []work.ReviewContract{capturedContract(pipeline)}
	w.Phases = append(w.Phases, &work.ReviewPhase{Contract: 0, StartedAt: time.Now().UTC(), Scope: work.ReviewScope{Requirements: "Task requirements", Output: work.OutputRef{Phase: 1}, Destination: &work.Destination{Remote: "origin", Branch: "main", Commit: "destination"}}})
	initial.Version, err = workstate.NewStore(paths).Save(initial, 0)
	require.NoError(t, err)
	view, err := taskstate.Project(initial)
	require.NoError(t, err)
	attempt, ok := taskstate.LatestReview(view)
	require.True(t, ok)
	return paths, initial, attempt
}
