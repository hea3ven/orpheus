//go:build workflow

package cli_test

import (
	"encoding/json"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskOwnershipBeforeWorkflowCreation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCommandWorkflow(t)
		first := anOpenTask("op-first")
		other := ownershipAuthoringTask("op-other", "Other", taskmodel.StatusOpen, taskmodel.IssueTypeTask)
		backend := newOwnershipAuthoringBackend(first, other)
		setupOwnershipAuthoringWorkflow(t, f, ownershipAuthoringRepo(), backend)
		session, err := workstate.NewStore(f.paths).Acquire(t.Context(), "alpha", first.ID, "competing task edit")
		require.NoError(t, err)

		for _, args := range [][]string{
			{"edit", first.ID, "--title", "conflicting edit"}, {"cancel", first.ID},
			{"start", first.ID}, {"close", first.ID}, {"run", first.ID}, {"config", first.ID, "--agent", "a"},
			{"reset", first.ID}, {"block", first.ID}, {"unblock", first.ID},
		} {
			_, _, err := f.execute(append([]string{"task"}, args...)...)
			var busy *state.LockAcquisitionError
			require.ErrorAs(t, err, &busy, "%v", args)
			assert.Contains(t, busy.Operation, "task "+args[0])
			assert.Equal(t, f.dataRoot+"/locks/tasks/alpha/op-first.lock", busy.Path)
		}
		assert.Empty(t, backend.getCalls, "contenders must not inspect mutable task state")
		assert.Equal(t, first, backend.tasks[first.ID])
		f.mustExecute("task", "edit", other.ID, "--title", "independent")
		assert.Equal(t, "independent", backend.tasks[other.ID].Title)
		shown, _ := f.mustExecute("task", "show", first.ID)
		assert.Contains(t, shown, first.Title)
		closed := make(chan error, 1)
		time.AfterFunc(2*time.Second, func() { closed <- session.Close() })
		f.mustExecute("task", "cancel", first.ID)
		require.NoError(t, <-closed)
		assert.Equal(t, taskmodel.StatusCancelled, backend.tasks[first.ID].Status)
	})
}

func TestIntegrationWorkflowTaskCancelUpdatesQueuesWithoutSatisfyingDependency(t *testing.T) {
	fixture := newCommandWorkflow(t)
	retired := anOpenTask("op-retired")
	dependent := ownershipAuthoringTask("op-dependent", "Dependent work", taskmodel.StatusOpen, taskmodel.IssueTypeTask)
	dependent.Relations.DependencyIDs = []string{retired.ID}
	backend := newOwnershipAuthoringBackend(retired, dependent)
	setupOwnershipAuthoringWorkflow(t, fixture, ownershipAuthoringRepo(), backend)
	fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
	const reason = "Superseded by another plan"

	output, stderr := fixture.mustExecute("task", "cancel", retired.ID, "--reason", reason)
	assert.Contains(t, output, "Task op-retired cancelled")
	assert.Empty(t, stderr, "no dedicated worktree means no confirmation prompt")

	queue, _ := fixture.mustExecute("status", "--json")
	assert.JSONEq(t, "[]", queue, "neither the cancelled task nor its waiting dependent belongs in the queue")
	listed, _ := fixture.mustExecute("task", "list", "--json")
	var rows []taskViewJSONTaskEntry
	require.NoError(t, json.Unmarshal([]byte(listed), &rows))
	require.Len(t, rows, 1)
	assert.Equal(t, dependent.ID, rows[0].ID)
	assert.Equal(t, "blocked", rows[0].Status)
	filtered, _ := fixture.mustExecute("task", "list", "--status", "cancelled", "--json")
	require.NoError(t, json.Unmarshal([]byte(filtered), &rows))
	require.Len(t, rows, 1)
	assert.Equal(t, retired.ID, rows[0].ID)
	assert.Equal(t, "cancelled", rows[0].Status)
	text, _ := fixture.mustExecute("task", "show", retired.ID)
	assert.Contains(t, text, "cancelled")
	assert.Contains(t, text, reason)
	jsonOut, _ := fixture.mustExecute("task", "show", retired.ID, "--json")
	var shown map[string]any
	require.NoError(t, json.Unmarshal([]byte(jsonOut), &shown))
	assert.Equal(t, "cancelled", shown["status"])
	assert.Equal(t, reason, shown["cancel_reason"])

	assertCompletionChoices(t, fixture, []string{"task", "edit", dependent.ID, "--remove-block", "op-"}, []string{retired.ID})
	fixture.mustExecute("task", "edit", dependent.ID, "--remove-block", retired.ID)
	ready, _ := fixture.mustExecute("status", "--json")
	require.NoError(t, json.Unmarshal([]byte(ready), &rows))
	require.Len(t, rows, 1)
	assert.Equal(t, dependent.ID, rows[0].ID)
	assert.Equal(t, "ready", rows[0].Status)
}

func TestIntegrationWorkflowTaskCancelWithoutRecordedGitTargetRequiresManualCleanup(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	branch, worktree := fixture.expectedTarget(taskID)
	fixture.withBackendTarget(taskID, branch, worktree)

	out, warning, err := fixture.executeWithInput("y\n", "task", "cancel", taskID)

	require.NoError(t, err)
	assert.Contains(t, out, "cancelled")
	assert.Contains(t, warning, worktree)
	assert.Contains(t, warning, "remove it manually")
	assert.NotContains(t, warning, "doctor --fix")
	_, retired := fixture.loadFinalTask(taskID)
	assert.Equal(t, taskmodel.StatusCancelled, retired.Status)
}

func TestIntegrationWorkflowTaskCancelPreservesCheckoutWhileOrphanedChildIsLive(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	checkout := f.seedUnresolvedImplementation(id, repo, false, nil)
	checkout.write("draft.txt", "child's unfinished work")
	before, item := f.loadFinalTask(id)
	execution := before.Runs[0].Execution
	f.options.Dependencies.ProcessProbe = func(pid int) (agentexec.ProcessLiveness, error) {
		if pid == execution.ChildPID {
			return agentexec.ProcessLive, nil
		}
		require.Equal(t, execution.SupervisorPID, pid)
		return agentexec.ProcessAbsent, nil
	}

	_, _, err := f.runError("y\n", "task", "cancel", id)

	require.ErrorContains(t, err, "implementation execution is live")
	after, stillActive := f.loadFinalTask(id)
	assert.Equal(t, item, stillActive)
	assert.Equal(t, before, after)
	retained := f.requireTaskWorktree(repo, id)
	assert.Equal(t, "child's unfinished work", retained.files["draft.txt"])
}

func TestIntegrationWorkflowTaskCancelAfterManualPublicationRecovery(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, checkout, pr := f.withCapturedPRInput()
	f.withWorktreeCleanup(pr.repo)
	git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
	interrupted := errors.New("packaging interrupted")
	git.hook = func(*memoryWorktree) error { return interrupted }
	_, _, err := f.runError("a\n", "task", "run", id)
	require.ErrorIs(t, err, interrupted)
	before, item := f.loadFinalTask(id)

	_, _, err = f.runError("y\n", "task", "cancel", id)
	require.ErrorContains(t, err, "unresolved publication")
	busy, stillActive := f.loadFinalTask(id)
	assert.Equal(t, item, stillActive)
	assert.Equal(t, before, busy)

	git.hook = nil
	checkout.write("filters.conf", "operator-repaired contents\n")
	repaired := f.commitOperatorChanges(checkout, "Operator repair")
	f.run("c\n", "task", "run", id)
	assert.Equal(t, checkout.filesAt(repaired), checkout.filesAt(pr.repo.originHeads[checkout.branch]))
	_, published := f.loadFinalTask(id)
	assert.Equal(t, fixturePRURL, published.OrpheusMetadata().PRURL)
	pr.state = pullrequest.StateClosed
	_, _, err = f.runError("", "task", "run", id)
	require.ErrorContains(t, err, "closed without merge")
	observed, _ := f.loadFinalTask(id)

	out, _ := f.run("y\n", "task", "cancel", id)
	assert.Contains(t, out, "cancelled")
	after, cancelled := f.loadFinalTask(id)
	assert.Equal(t, taskmodel.StatusCancelled, cancelled.Status)
	assert.Equal(t, observed, after, "recovery and cancellation must preserve the original operation")
	assert.NotContains(t, pr.repo.worktrees, checkout.dir)
}

func checkCancellationAfterClosedPR(t *testing.T, f *syncWorkflowFixture, observed taskstate.TaskState, item taskmodel.Task) {
	t.Helper()
	worktree := item.OrpheusMetadata().Worktree
	f.forceInteractiveReviewOutput(100)
	output, prompt := f.run("\n", "task", "cancel", item.ID)
	assert.Contains(t, output, "not cancelled")
	assert.Contains(t, prompt, worktree)
	assert.Contains(t, prompt, "[y/N]")
	afterDecline, unchanged := f.loadFinalTask(item.ID)
	assert.Equal(t, observed, afterDecline)
	assert.Equal(t, item, unchanged)
	assert.Contains(t, f.pr.repo.worktrees, worktree)

	f.checkout.write("untracked.txt", "operator content\n")
	output, warning := f.run("y\n", "task", "cancel", item.ID)
	assert.Contains(t, output, "cancelled")
	assert.Contains(t, warning, worktree)
	assert.Contains(t, warning, "worktree contains modified or untracked files")
	assert.Contains(t, warning, "orpheus doctor --fix")
	afterFailure, cancelled := f.loadFinalTask(item.ID)
	assert.Equal(t, taskmodel.StatusCancelled, cancelled.Status)
	assert.Contains(t, f.pr.repo.worktrees, worktree)
	assert.Equal(t, observed, afterFailure, "cancellation must not impersonate delivery finalization")
	inspection := readWorkflowInspection(t, f.workflowFixture, item.ID)
	assert.Equal(t, "external_review", inspection["phase"])
	assert.Equal(t, "completed", workflowJSONObject(t, inspection["next"])["action"])
	assert.Equal(t, float64(1), inspection["branch_sync"], "cancellation preserves the recorded sync occurrence")

	f.checkout.remove("untracked.txt")
	output, _ = f.run("", "doctor", "--fix")
	assert.Contains(t, output, "removed")
	assert.NotContains(t, f.pr.repo.worktrees, worktree)
	_, stillCancelled := f.loadFinalTask(item.ID)
	assert.Equal(t, taskmodel.StatusCancelled, stillCancelled.Status)
}

func TestIntegrationWorkflowTaskCancelChecksExecutionLivenessAndPublicationSettlement(t *testing.T) {
	const url = "https://example.invalid/pr/123"
	at := workflowTime("2026-07-07T10:00:00Z")
	basePrep := func() *work.PreparationPhase {
		return &work.PreparationPhase{
			Context: &work.WorkContext{
				Directory:     taskWorkflowRepoRoot,
				TaskBranch:    "orpheus/op-1",
				CheckpointRef: "refs/orpheus/baselines/op-1/0",
				Baseline:      work.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"},
			},
			EstablishedAt: &at,
		}
	}
	baseImpl := func() *work.ImplementationPhase {
		return &work.ImplementationPhase{
			Execution:  work.AgentExecution{Profile: "implementer", Command: "agent", StartedAt: at, Process: &work.ExitedProcess{At: at, Code: new(0)}},
			Completion: &work.Completion{CommitSubject: "feat: done", CommitBody: "Done.", TechnicalExplanation: "Notes.", CompletedAt: at},
			Output:     &work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: "output-commit", Tree: "output-tree"}, RetainedRef: "refs/orpheus/output"},
		}
	}
	reviewScope := work.ReviewScope{
		Requirements: "Requirements",
		Output:       work.OutputRef{Phase: 1},
		Destination:  &work.Destination{Remote: "origin", Branch: "main", Commit: "initial-commit"},
	}
	passedReview := func() *work.ReviewPhase {
		return &work.ReviewPhase{
			StartedAt: at,
			Scope:     reviewScope,
			Steps:     []work.ReviewStep{&work.ManualReviewStep{Slot: 0, Decision: &work.ApprovedReview{At: at}}},
		}
	}
	basePub := func() *work.PublicationPhase {
		return &work.PublicationPhase{
			Review:      work.ReviewRef{Phase: 2},
			Input:       work.PublicationInput{Code: work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: "output-commit", Tree: "output-tree"}, RetainedRef: "refs/orpheus/output"}, Provenance: work.InputReviewed},
			Comparison:  work.PublicationComparison{Relationship: "reviewed"},
			Destination: work.Destination{Remote: "origin", Branch: "main", Commit: "initial-commit"},
			Target:      &work.PullRequestTarget{},
		}
	}
	pubContent := &work.PublicationContent{CommitSubject: "feat: done", CommitBody: "Done.", PRDescription: "PR body."}

	probe := func(pid int) (agentexec.ProcessLiveness, error) {
		if pid == 10 {
			return agentexec.ProcessAbsent, nil
		}
		return agentexec.ProcessUnknown, nil
	}

	for _, tc := range []struct {
		name      string
		metadata  taskmodel.Metadata
		build     func(*testing.T) work.State
		wantError string
	}{
		{
			name: "review supervisor cannot be verified",
			build: func(*testing.T) work.State {
				return work.State{RepositoryID: "alpha", TaskID: "op-1", Workflows: []work.Workflow{{
					ReviewContracts: []work.ReviewContract{{PipelineKey: "ai", Slots: []work.ReviewSlot{{Kind: work.ReviewAgent, ConfigKey: "reviewer"}}}},
					Phases: []work.Phase{basePrep(), baseImpl(), &work.ReviewPhase{
						StartedAt: at, Scope: reviewScope,
						Steps: []work.ReviewStep{&work.AgentReviewStep{Slot: 0, Execution: work.AgentExecution{
							Profile: "reviewer", Command: "agent", StartedAt: at, SupervisorPID: 30, Process: &work.RunningProcess{},
						}}},
					}},
				}}}
			},
			wantError: "review execution is unverifiable",
		},
		{
			name: "check has no observed result or start failure",
			build: func(*testing.T) work.State {
				return work.State{RepositoryID: "alpha", TaskID: "op-1", Workflows: []work.Workflow{{
					ReviewContracts: []work.ReviewContract{{PipelineKey: "checks", Slots: []work.ReviewSlot{{Kind: work.ReviewCheck, ConfigKey: "test"}}}},
					Phases: []work.Phase{basePrep(), baseImpl(), &work.ReviewPhase{
						StartedAt: at, Scope: reviewScope,
						Steps: []work.ReviewStep{&work.CheckStep{Slot: 0}},
					}},
				}}}
			},
			wantError: "review check execution is unverifiable",
		},
		{
			name: "reopened manual inspection cannot use prior command success",
			build: func(*testing.T) work.State {
				return work.State{RepositoryID: "alpha", TaskID: "op-1", Workflows: []work.Workflow{{
					ReviewContracts: []work.ReviewContract{{PipelineKey: "manual", Slots: []work.ReviewSlot{{Kind: work.ReviewManual, ConfigKey: "inspect"}}}},
					Phases: []work.Phase{basePrep(), baseImpl(), &work.ReviewPhase{
						StartedAt: at, Scope: reviewScope,
						Steps: []work.ReviewStep{&work.ManualReviewStep{
							Slot: 0, InspectionPending: new(true), CommandResult: &work.ExitedProcess{At: at, Code: new(0)},
						}},
					}},
				}}}
			},
			wantError: "manual review command execution is unverifiable",
		},
		{
			name: "stale implementation with absent processes can cancel",
			build: func(*testing.T) work.State {
				return work.State{RepositoryID: "alpha", TaskID: "op-1", Workflows: []work.Workflow{{
					Phases: []work.Phase{basePrep(), &work.ImplementationPhase{
						Execution: work.AgentExecution{
							Profile: "implementer", Command: "agent", StartedAt: at,
							SupervisorPID: 10, ChildPID: 10, Process: &work.RunningProcess{},
						},
					}},
				}}}
			},
		},
		{
			name: "paused publication decision without effect can cancel",
			build: func(*testing.T) work.State {
				return work.State{RepositoryID: "alpha", TaskID: "op-1", Workflows: []work.Workflow{{
					Publication:     pubContent,
					ReviewContracts: []work.ReviewContract{{PipelineKey: "manual", Slots: []work.ReviewSlot{{Kind: work.ReviewManual, ConfigKey: "inspect"}}}},
					Phases:          []work.Phase{basePrep(), baseImpl(), passedReview(), basePub()},
				}, {}}}
			},
		},
		{
			name: "recorded merged PR must finalize even with pending reset",
			build: func(t *testing.T) work.State {
				pub := basePub()
				s := work.State{RepositoryID: "alpha", TaskID: "op-1", Workflows: []work.Workflow{{
					Publication:     pubContent,
					ReviewContracts: []work.ReviewContract{{PipelineKey: "manual", Slots: []work.ReviewSlot{{Kind: work.ReviewManual, ConfigKey: "inspect"}}}},
					Phases:          []work.Phase{basePrep(), baseImpl(), passedReview(), pub},
				}}}
				require.NoError(t, s.AuthorizePublication(0, work.PublicationRef{Phase: 3}, at, "consent"))
				pub.Delivery = &work.PullRequestDelivery{PullRequest: work.PullRequestRef{URL: url}, ObservedAt: at}
				s.Workflows[0].Phases = append(s.Workflows[0].Phases, &work.ExternalReviewPhase{
					Publication: work.PublicationRef{Phase: 3},
					Outcome:     &work.PROutcome{State: work.PRMerged, ObservedAt: at},
				})
				s.Workflows = append(s.Workflows, work.Workflow{})
				return s
			},
			wantError: "normal finalization",
		},
		{
			name: "observed direct delivery must finalize even with pending reset",
			build: func(t *testing.T) work.State {
				pub := basePub()
				pub.Target = &work.DirectMergeTarget{}
				s := work.State{RepositoryID: "alpha", TaskID: "op-1", Workflows: []work.Workflow{{
					Publication:     pubContent,
					ReviewContracts: []work.ReviewContract{{PipelineKey: "manual", Slots: []work.ReviewSlot{{Kind: work.ReviewManual, ConfigKey: "inspect"}}}},
					Phases:          []work.Phase{basePrep(), baseImpl(), passedReview(), pub},
				}}}
				require.NoError(t, s.AuthorizePublication(0, work.PublicationRef{Phase: 3}, at, "consent"))
				testutil.SeedDirectCheckpoints(pub, "output-commit", "merged")
				pub.Delivery = &work.DirectDelivery{ObservedAt: at}
				s.Workflows = append(s.Workflows, work.Workflow{})
				return s
			},
			wantError: "normal finalization",
		},
		{
			name:     "closed PR unrelated to source metadata PR URL refuses cancellation",
			metadata: taskmodel.Metadata{taskmodel.MetadataPRURL: "https://example.invalid/pr/999"},
			build: func(t *testing.T) work.State {
				pub := basePub()
				s := work.State{RepositoryID: "alpha", TaskID: "op-1", Workflows: []work.Workflow{{
					Publication:     pubContent,
					ReviewContracts: []work.ReviewContract{{PipelineKey: "manual", Slots: []work.ReviewSlot{{Kind: work.ReviewManual, ConfigKey: "inspect"}}}},
					Phases:          []work.Phase{basePrep(), baseImpl(), passedReview(), pub},
				}}}
				require.NoError(t, s.AuthorizePublication(0, work.PublicationRef{Phase: 3}, at, "consent"))
				pub.Delivery = &work.PullRequestDelivery{PullRequest: work.PullRequestRef{URL: url}, ObservedAt: at}
				s.Workflows[0].Phases = append(s.Workflows[0].Phases, &work.ExternalReviewPhase{
					Publication: work.PublicationRef{Phase: 3},
					Outcome:     &work.PROutcome{State: work.PRClosedUnmerged, ObservedAt: at},
				})
				s.Workflows = append(s.Workflows, work.Workflow{})
				return s
			},
			wantError: "no verified closed-unmerged outcome",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			item := taskmodel.Task{
				ID:        "op-1",
				Title:     "Task 1",
				IssueType: taskmodel.IssueTypeTask,
				Status:    taskmodel.StatusInProgress,
				Metadata:  tc.metadata,
			}
			f.backend = newMemoryTaskBackend([]taskmodel.Task{item})
			f.withRegisteredRepos(taskWorkflowRepository())
			f.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
				return f.backend, nil
			}
			f.options.Dependencies.ProcessProbe = probe
			_, err := workstate.NewStore(f.paths).Save(tc.build(t), 0)
			require.NoError(t, err)

			if tc.wantError != "" {
				_, _, err := f.runError("", "task", "cancel", "op-1")
				require.ErrorContains(t, err, tc.wantError)
				_, stillActive := f.loadFinalTask("op-1")
				assert.Equal(t, taskmodel.StatusInProgress, stillActive.Status)
				return
			}
			out, _ := f.run("", "task", "cancel", "op-1")
			assert.Contains(t, out, "cancelled")
			_, retired := f.loadFinalTask("op-1")
			assert.Equal(t, taskmodel.StatusCancelled, retired.Status)
		})
	}
}
