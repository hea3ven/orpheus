package review

import (
	"context"
	"errors"
	"log/slog"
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

// This owns the pipeline's ordinary command receipts. Existing CLI journeys own
// check findings, decisions, manual drafts, output, and cross-phase progression.
func TestPipelineCommandReceiptsPrecedeEffectsAndControlContinuation(t *testing.T) {
	for _, failAt := range []int{0, 1, 2} {
		name := map[int]string{0: "committed results continue", 1: "reservation failure", 2: "result failure"}[failAt]
		t.Run(name, func(t *testing.T) {
			pipeline := Pipeline{Name: "quality", Steps: []Step{{Kind: KindCheck, Name: "first"}, {Kind: KindCheck, Name: "later"}}}
			paths, initial, attempt := pipelineReceiptFixture(t, pipeline)
			injected := errors.New("command receipt unavailable")
			store := &commandReceiptStore{Store: workstate.NewStore(paths), failAt: failAt, failure: injected}
			calls := 0
			opts := PipelineRunOptions{
				Runner:  phaseexec.Runner{Paths: paths, Store: store, RepositoryID: "repo", TaskID: "task"},
				Context: context.Background(), RepoID: "repo", TaskID: "task", Attempt: attempt,
				Pipeline: pipeline, Execution: FreshExecution(),
				Effects: Effects{
					CaptureCandidate: func(context.Context, string, CommittedCandidate, *slog.Logger, ...slog.Attr) (CandidateCheck, error) {
						return func() error { return nil }, nil
					},
					RunCommand: func(command CommandOptions) (*int, error) {
						calls++
						observed, err := store.Store.Load("repo", "task")
						require.NoError(t, err)
						p := observed.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
						require.Len(t, p.Steps, calls, "reservation must precede the command")
						assert.Nil(t, p.Steps[calls-1].(*work.CheckStep).Result)
						assert.Equal(t, pipeline.Steps[calls-1].Name, command.Step.Name)
						assert.Equal(t, initial.Version+work.StateVersion(2*calls-1), observed.Version)
						if calls == 2 {
							assert.Equal(t, 0, *p.Steps[0].(*work.CheckStep).Result.ExitCode)
						}
						zero := 0
						return &zero, nil
					},
				},
			}

			phase := NewPipelineExecution(opts)
			current, err := store.Store.Load("repo", "task")
			require.NoError(t, err)
			var outcome PipelineOutcome
			for {
				beforeCalls, beforeSaves := calls, store.saves
				selected, selectErr := phase.Next(current)
				require.NoError(t, selectErr)
				assert.Equal(t, beforeCalls, calls, "selection must not execute commands")
				assert.Equal(t, beforeSaves, store.saves, "selection must not save state")
				if op, ok := selected.Operation(); ok {
					current, err = opts.Runner.Execute(opts.Context, current, op)
					if err != nil {
						assert.Equal(t, work.State{}, current, "failed saves must not supply state for the next selection")
						break
					}
					reloaded, loadErr := store.Store.Load("repo", "task")
					require.NoError(t, loadErr)
					assert.Equal(t, reloaded, current, "only committed state may feed the next selection")
					continue
				}
				var completed bool
				outcome, completed = selected.Outcome()
				require.True(t, completed, "successful checks do not require operator input")
				break
			}

			saved, loadErr := store.Store.Load("repo", "task")
			require.NoError(t, loadErr)
			assert.Equal(t, initial.ActiveWorkflow().Phases[:2], saved.ActiveWorkflow().Phases[:2])
			assert.Equal(t, initial.ActiveWorkflow().ReviewContracts, saved.ActiveWorkflow().ReviewContracts)
			assert.Equal(t, initial.ActiveWorkflow().LastPhase().(*work.ReviewPhase).Scope, saved.ActiveWorkflow().LastPhase().(*work.ReviewPhase).Scope)
			p := saved.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
			if failAt != 0 {
				require.ErrorIs(t, err, injected)
				assert.Empty(t, outcome.Status)
				assert.Equal(t, failAt-1, calls, "no external retry or next command after a failed save")
				assert.Equal(t, initial.Version+work.StateVersion(failAt-1), saved.Version)
				if failAt == 1 {
					assert.Equal(t, initial, saved)
				} else {
					require.Len(t, p.Steps, 1)
					assert.Nil(t, p.Steps[0].(*work.CheckStep).Result)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, taskstate.ReviewStatusPassed, outcome.Status)
			assert.Equal(t, 2, calls)
			assert.Equal(t, initial.Version+4, saved.Version)
			assert.Equal(t, 2, store.loads, "one independent-write adoption per released effect; no post-save reload")
			require.Len(t, p.Steps, 2)
			assert.Equal(t, 0, *p.Steps[1].(*work.CheckStep).Result.ExitCode)
		})
	}
}

func TestManualInterruptionReportsUnavailableFinalVerification(t *testing.T) {
	manual := Step{Kind: KindManual, Name: "inspect"}
	pipeline := Pipeline{Name: "quality", Steps: []Step{manual}}
	paths, _, attempt := pipelineReceiptFixture(t, pipeline)
	runner := phaseexec.Runner{Paths: paths, Store: workstate.NewStore(paths), RepositoryID: "repo", TaskID: "task"}
	current, err := runner.Commit(t.Context(), manualEntryChange(attempt.Address, manual.Name))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	phase := NewPipelineExecution(PipelineRunOptions{Context: ctx, Runner: runner, Attempt: attempt})
	phase.active = &pipelineStep{step: manual, check: func() error {
		t.Fatal("checkout must not be inspected without the mutation lock")
		return nil
	}}

	var outcome PipelineOutcome
	var finishErr error
	require.NoError(t, state.WithGlobalMutationLock(paths, "independent mutation", func() error {
		outcome, finishErr = phase.FinishError(current, context.Canceled)
		return nil
	}))

	require.ErrorIs(t, finishErr, context.Canceled)
	var lockErr *state.LockAcquisitionError
	require.ErrorAs(t, finishErr, &lockErr)
	assert.Empty(t, outcome.Status, "a failed safety check is not a normal manual pause")
	saved, err := runner.Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, current, saved, "failed verification cannot answer or alter the pending assessment")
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
				return phaseexec.Prepared{Changed: changed, Scope: phaseexec.ReleaseForEffect, Run: func(context.Context) phaseexec.Result {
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
	failAt     int
	failLoadAt int
	failure    error
	saves      int
	loads      int
}

func (s *commandReceiptStore) Load(repoID, taskID string) (work.State, error) {
	s.loads++
	if s.loads == s.failLoadAt {
		return work.State{}, s.failure
	}
	return s.Store.Load(repoID, taskID)
}
func (s *commandReceiptStore) Save(current work.State, version work.StateVersion) (work.StateVersion, error) {
	s.saves++
	if s.saves == s.failAt {
		return 0, s.failure
	}
	return s.Store.Save(current, version)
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
