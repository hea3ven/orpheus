//go:build workflow

package cli_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (b *memoryTaskBackend) Block(_ context.Context, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	item := b.tasks[id]
	if item.Status == taskmodel.StatusBlocked {
		return nil
	}
	if item.Metadata == nil {
		item.Metadata = make(taskmodel.Metadata)
	}
	item.Metadata[taskmodel.MetadataPreBlockStatus] = string(item.Status)
	item.Status = taskmodel.StatusBlocked
	b.tasks[id] = item
	return nil
}

func (b *memoryTaskBackend) Unblock(_ context.Context, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	item := b.tasks[id]
	if item.Status != taskmodel.StatusBlocked {
		return nil
	}
	item.Status = taskmodel.StatusOpen
	if item.Metadata[taskmodel.MetadataPreBlockStatus] == "in_progress" {
		item.Status = taskmodel.StatusInProgress
	}
	delete(item.Metadata, taskmodel.MetadataPreBlockStatus)
	b.tasks[id] = item
	return nil
}

func (b *memoryTaskBackend) StartEpic(_ context.Context, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	item, ok := b.tasks[id]
	if !ok {
		return taskmodel.ErrNotFound
	}
	item.Status = taskmodel.StatusInProgress
	b.tasks[id] = item
	return nil
}

func TestIntegrationWorkflowTaskBlockingAcrossSourcesPreservesExecutionsAndWorkflowGates(t *testing.T) {
	parent := anInProgressEpic("be-parent")
	waiting := anOpenChildTask("op-waiting", parent.ID)
	waiting.Relations.DependencyIDs = []string{"be-prerequisite"}
	racing := anOpenChildTask("op-racing", parent.ID)
	nested := anOpenEpic("op-nested")
	nested.Relations.ParentID = parent.ID
	fixture := newCommandWorkflow(t).withTaskRunner()
	fixture.backend = newMemoryTaskBackend([]taskmodel.Task{waiting, racing, nested, anOpenChildTask("op-running", parent.ID)})
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	beta := newMemoryTaskBackend([]taskmodel.Task{parent, anOpenTask("be-prerequisite")})
	betaRepo := crossRepositoryOwner()
	betaRepo.TaskSource, betaRepo.TaskMode, betaRepo.TaskPrefix = "gig", "managed", "be"
	betaRepo.BeadsMode, betaRepo.BeadsPrefix = "", ""
	fixture.withRegisteredRepos(taskWorkflowRepository(), betaRepo)
	fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		if source.Repository.ID == "beta" {
			assert.Equal(t, "gig", source.Kind)
			return beta, nil
		}
		assert.Equal(t, "alpha", source.Repository.ID)
		assert.Equal(t, "beads", source.Kind)
		return fixture.backend, nil
	}
	fixture.withAgentExitingWithoutCompletion(1)
	assertConcurrentEpicBlockRefusesInitialDispatch(t, fixture, beta, racing, repo)
	fixture.mustExecute("task", "unblock", parent.ID)
	assertConcurrentEpicBlockCannotOvertakeActivation(t, fixture, beta, nested, repo)
	fixture.mustExecute("task", "unblock", parent.ID)
	fixture.options.Dependencies.ProcessProbe = func(int) (agentexec.ProcessLiveness, error) { return agentexec.ProcessLive, nil }
	fixture.agent.afterStart = func() error {
		before, beforeTask := fixture.loadFinalTask("op-running")
		_, _, err := fixture.execute("task", "block", "op-running")
		require.ErrorContains(t, err, "active or unverifiable execution")
		fixture.mustExecute("task", "block", parent.ID)
		after, afterTask := fixture.loadFinalTask("op-running")
		assert.Equal(t, before, after, "blocking an epic does not stop or change child executions")
		assert.Equal(t, beforeTask, afterTask)
		stdout, _ := fixture.mustExecute("status", "--full", "--no-truncate")
		assert.Contains(t, tableRowForTask(stdout, "op-waiting"), "Blocked")
		assert.Contains(t, tableRowForTask(stdout, "op-running"), "Working")
		_, _, err = fixture.execute("task", "run", "op-waiting")
		require.ErrorContains(t, err, "parent epic be-parent is blocked")
		return nil
	}

	fixture.mustExecute("task", "run", "op-running")
	fixture.agent.afterStart = nil
	before, beforeTask := fixture.loadFinalTask("op-running")
	fixture.mustExecute("task", "block", "op-running")
	stdout, _ := fixture.mustExecute("task", "block", "op-running")
	assert.Contains(t, stdout, "already blocked")
	_, _, err := fixture.execute("task", "run", "op-running")
	require.ErrorContains(t, err, "status blocked")
	shown, _ := fixture.mustExecute("task", "show", "op-running")
	assert.Contains(t, shown, "Status: blocked")
	assert.NotContains(t, shown, "agent exited without completion")
	assert.NotContains(t, shown, "Workflow next action:")
	shownJSON, _ := fixture.mustExecute("task", "show", "op-running", "--json")
	var detail map[string]any
	require.NoError(t, json.Unmarshal([]byte(shownJSON), &detail))
	assert.Equal(t, "blocked", detail["status"])
	assert.Equal(t, map[string]any{"kind": "parent_not_ready", "id": parent.ID}, detail["detail"])
	assert.Contains(t, detail, "next_action")
	assert.Nil(t, detail["next_action"])
	metadata := beforeTask.OrpheusMetadata()
	assert.Equal(t, map[string]any{"directory": metadata.Worktree, "branch": metadata.Branch, "baseline_commit": before.BaselineCommit}, detail["work"])
	listedJSON, _ := fixture.mustExecute("task", "list", "--repo", "alpha", "--status", "blocked", "--json")
	var listed []map[string]any
	require.NoError(t, json.Unmarshal([]byte(listedJSON), &listed))
	var pausedSummary map[string]any
	for _, summary := range listed {
		if summary["id"] == "op-running" {
			pausedSummary = summary
			break
		}
	}
	require.NotNil(t, pausedSummary, "the blocked inventory includes the paused task")
	assert.Equal(t, detail["status"], pausedSummary["status"])
	assert.Equal(t, detail["detail"], pausedSummary["detail"])
	fixture.mustExecute("task", "unblock", "op-running")
	after, afterTask := fixture.loadFinalTask("op-running")
	assert.Equal(t, before, after, "block/unblock retains run, review and usage history")
	assert.Equal(t, beforeTask, afterTask, "explicit unblock restores in-progress lifecycle and Git facts")
	fixture.withAgentExitingWithoutCompletion(1)
	fixture.mustExecute("task", "run", "op-running")
	assert.Len(t, fixture.agent.launches, 2, "existing retries remain allowed with a blocked parent")

	fixture.mustExecute("task", "unblock", parent.ID)
	assert.Equal(t, taskmodel.StatusInProgress, beta.tasks[parent.ID].Status)
	fixture.mustExecute("task", "block", waiting.ID)
	fixture.mustExecute("task", "unblock", waiting.ID)
	_, _, err = fixture.execute("task", "run", waiting.ID)
	require.ErrorContains(t, err, "blocked by be-prerequisite")
	assert.Equal(t, []string{"be-prerequisite"}, fixture.backend.tasks[waiting.ID].Relations.DependencyIDs)
	fixture.mustExecute("task", "block", "be-prerequisite")
	fixture.mustExecute("task", "unblock", "be-prerequisite")
	assert.Equal(t, taskmodel.StatusOpen, beta.tasks["be-prerequisite"].Status)
	stdout, _ = fixture.mustExecute("task", "unblock", "be-prerequisite")
	assert.Contains(t, stdout, "already unblocked")
	require.Len(t, repo.worktrees, 2, "retries reuse the same dedicated checkout")

	holdMutationLock(t, fixture.paths)
	_, _, err = fixture.executeContended("task", "block", "be-prerequisite")
	require.Error(t, err)
	assert.Equal(t, taskmodel.StatusOpen, beta.tasks["be-prerequisite"].Status, "lock contention prevents source mutation")
}

// pauseParentSnapshot retains an already-read lifecycle while a separate command
// attempts to block the epic. Subsequent parent reads remain authoritative.
type pauseParentSnapshot struct {
	*memoryTaskBackend
	parentID string
	read     chan taskmodel.Task
	resume   chan struct{}
	paused   atomic.Bool
}

func (b *pauseParentSnapshot) Get(ctx context.Context, id string) (taskmodel.Task, error) {
	item, err := b.memoryTaskBackend.Get(ctx, id)
	if err != nil || id != b.parentID || !b.paused.CompareAndSwap(false, true) {
		return item, err
	}
	b.read <- item.Clone()
	select {
	case <-b.resume:
		return item, nil
	case <-ctx.Done():
		return taskmodel.Task{}, ctx.Err()
	}
}

func assertConcurrentEpicBlockRefusesInitialDispatch(t *testing.T, fixture *taskWorkflowFixture, beta *memoryTaskBackend, child taskmodel.Task, repo *memoryWorktreeRepo) {
	t.Helper()
	before, beforeTask := fixture.loadFinalTask(child.ID)
	resume := pauseCommandAtParentRead(t, fixture, beta, child.Relations.ParentID, "task", "run", child.ID)

	fixture.mustExecute("task", "block", child.Relations.ParentID)
	blocked, err := beta.Get(t.Context(), child.Relations.ParentID)
	require.NoError(t, err)
	require.Equal(t, taskmodel.StatusBlocked, blocked.Status)
	assert.Empty(t, fixture.agent.launches)
	assert.Len(t, repo.worktrees, 1)
	require.ErrorContains(t, resume(), "parent epic be-parent is blocked")
	after, afterTask := fixture.loadFinalTask(child.ID)
	assert.Equal(t, before, after, "refused initial dispatch writes no execution history")
	assert.Equal(t, beforeTask, afterTask, "refused initial dispatch changes no lifecycle or Git facts")
	assert.Empty(t, fixture.backend.markCalls)
	assert.Empty(t, fixture.agent.launches)
	assert.Len(t, repo.worktrees, 1, "stale eligibility must be refused before Git setup")
}

func assertConcurrentEpicBlockCannotOvertakeActivation(t *testing.T, fixture *taskWorkflowFixture, beta *memoryTaskBackend, child taskmodel.Task, repo *memoryWorktreeRepo) {
	t.Helper()
	before, beforeTask := fixture.loadFinalTask(child.ID)
	parentBefore, err := beta.Get(t.Context(), child.Relations.ParentID)
	require.NoError(t, err)
	resume := pauseCommandAtParentRead(t, fixture, beta, child.Relations.ParentID, "task", "start", child.ID)

	_, _, err = fixture.executeContended("task", "block", child.Relations.ParentID)
	var locked *state.LockAcquisitionError
	require.ErrorAs(t, err, &locked, "epic activation must hold the shared lock while inspecting its parent")
	parentAfter, err := beta.Get(t.Context(), child.Relations.ParentID)
	require.NoError(t, err)
	assert.Equal(t, parentBefore, parentAfter, "failed concurrent blocking leaves the parent active")
	pausedState, pausedTask := fixture.loadFinalTask(child.ID)
	assert.Equal(t, before, pausedState)
	assert.Equal(t, beforeTask, pausedTask, "child activation has not happened during parent inspection")

	require.NoError(t, resume())
	after, afterTask := fixture.loadFinalTask(child.ID)
	assert.Equal(t, before, after, "epic activation writes no execution history")
	assert.Equal(t, taskmodel.StatusInProgress, afterTask.Status)
	fixture.mustExecute("task", "block", child.Relations.ParentID)
	stillActive, err := fixture.backend.Get(t.Context(), child.ID)
	require.NoError(t, err)
	assert.Equal(t, afterTask, stillActive, "blocking after activation preserves the already-active child")
	assert.Empty(t, fixture.agent.launches)
	assert.Len(t, repo.worktrees, 1)
}

func pauseCommandAtParentRead(t *testing.T, fixture *taskWorkflowFixture, beta *memoryTaskBackend, parentID string, args ...string) func() error {
	t.Helper()
	paused := &pauseParentSnapshot{memoryTaskBackend: beta, parentID: parentID, read: make(chan taskmodel.Task, 1), resume: make(chan struct{})}
	options := fixture.options
	factory := options.Dependencies.TaskBackendFactory
	options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		if source.Repository.ID == "beta" {
			return paused, nil
		}
		return factory(source)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	command := cli.NewRootCommandWithOptions(options)
	command.SetContext(ctx)
	finished := make(chan error, 1)
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Error("paused command did not stop after cancellation")
		}
	})
	go func() {
		defer close(finished)
		_, _, err := executeRootCommand(command, args...)
		finished <- err
	}()
	select {
	case snapshot := <-paused.read:
		require.Equal(t, taskmodel.StatusInProgress, snapshot.Status, "activation inspected an active epic")
	case <-ctx.Done():
		t.Fatal("command did not reach its parent eligibility read")
	}
	return func() error {
		close(paused.resume)
		select {
		case err := <-finished:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

type failingBlockBackend struct {
	*memoryTaskBackend
	err error
}

func (b failingBlockBackend) Block(context.Context, string) error   { return b.err }
func (b failingBlockBackend) Unblock(context.Context, string) error { return b.err }

func TestIntegrationWorkflowTaskBlockingEnforcesExecutionReviewAndPublicationBoundaries(t *testing.T) {
	at := workflowTime("2026-07-07T10:00:00Z")
	basePrep := func() *work.PreparationPhase {
		return &work.PreparationPhase{
			Context: &work.WorkContext{
				Directory:     taskWorkflowRepoRoot,
				TaskBranch:    "orpheus/op-item",
				CheckpointRef: "refs/orpheus/baselines/op-item/0",
				Baseline:      work.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"},
			},
			EstablishedAt: &at,
		}
	}
	completedImpl := func() *work.ImplementationPhase {
		return &work.ImplementationPhase{
			Execution:  work.AgentExecution{Profile: "implementer", Command: "agent", StartedAt: at, Process: &work.ExitedProcess{At: at, Code: new(0)}},
			Completion: &work.Completion{CommitSubject: "feat: completed", CommitBody: "Done.", TechnicalExplanation: "Notes.", CompletedAt: at},
			Output:     &work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: "output-commit", Tree: "output-tree"}, RetainedRef: "refs/orpheus/output"},
		}
	}
	reviewScope := work.ReviewScope{
		Requirements: "Requirements",
		Output:       work.OutputRef{Phase: 1},
		Destination:  &work.Destination{Remote: "origin", Branch: "main", Commit: "initial-commit"},
	}
	writeErr := errors.New("source unavailable")
	storageErr := errors.New("unreadable history")
	absentProbe := func(int) (agentexec.ProcessLiveness, error) { return agentexec.ProcessAbsent, nil }
	pubContent := &work.PublicationContent{CommitSubject: "feat: completed", CommitBody: "Done.", PRDescription: "PR body."}

	for _, tc := range []struct {
		name        string
		status      taskmodel.Status
		metadata    taskmodel.Metadata
		build       func(*testing.T) *work.State
		probe       phaseexec.ProcessProbe
		readErr     error
		mutationErr error
		wantErr     string
		wantCause   error
	}{
		{
			name: "failed targeted repair retains prior blocked review",
			build: func(*testing.T) *work.State {
				return &work.State{RepositoryID: "alpha", TaskID: "op-item", Workflows: []work.Workflow{{
					ReviewContracts: []work.ReviewContract{{PipelineKey: "manual", Slots: []work.ReviewSlot{{Kind: work.ReviewManual, ConfigKey: "inspect"}}}},
					Phases: []work.Phase{
						basePrep(),
						completedImpl(),
						&work.ReviewPhase{
							StartedAt: at, Scope: reviewScope,
							Steps: []work.ReviewStep{&work.ManualReviewStep{
								Slot: 0,
								Findings: []work.Finding{{
									Classification: work.FindingBlocking, Title: "Fix", Description: "Fix it",
									Dispositions: []work.FindingDisposition{&work.RepairRequired{At: at}},
								}},
								Decision: &work.RequestedChanges{At: at},
							}},
						},
						&work.ImplementationPhase{
							Input:          &work.OutputRef{Phase: 1},
							TargetFindings: []work.FindingRef{{Phase: 2, Step: 0, Finding: 0}},
							Execution:      work.AgentExecution{Profile: "implementer", Command: "agent", StartedAt: at, Process: &work.ExitedProcess{At: at, Code: new(1)}},
						},
					},
				}}}
			},
		},
		{
			name: "live child refuses blocking",
			build: func(*testing.T) *work.State {
				return &work.State{RepositoryID: "alpha", TaskID: "op-item", Workflows: []work.Workflow{{
					Phases: []work.Phase{basePrep(), &work.ImplementationPhase{
						Execution: work.AgentExecution{Profile: "implementer", Command: "agent", StartedAt: at, SupervisorPID: 10, ChildPID: 11, Process: &work.RunningProcess{}},
					}},
				}}}
			},
			probe: func(pid int) (agentexec.ProcessLiveness, error) {
				if pid == 11 {
					return agentexec.ProcessLive, nil
				}
				return agentexec.ProcessAbsent, nil
			},
			wantErr: "child_pid_live",
		},
		{
			name: "probe failure refuses blocking",
			build: func(*testing.T) *work.State {
				return &work.State{RepositoryID: "alpha", TaskID: "op-item", Workflows: []work.Workflow{{
					Phases: []work.Phase{basePrep(), &work.ImplementationPhase{
						Execution: work.AgentExecution{Profile: "implementer", Command: "agent", StartedAt: at, SupervisorPID: 10, ChildPID: 11, Process: &work.RunningProcess{}},
					}},
				}}}
			},
			probe: func(int) (agentexec.ProcessLiveness, error) {
				return agentexec.ProcessUnknown, errors.New("permission denied")
			},
			wantErr: "probe_failed",
		},
		{
			name: "live reviewer refuses blocking",
			build: func(*testing.T) *work.State {
				return &work.State{RepositoryID: "alpha", TaskID: "op-item", Workflows: []work.Workflow{{
					ReviewContracts: []work.ReviewContract{{PipelineKey: "ai", Slots: []work.ReviewSlot{{Kind: work.ReviewAgent, ConfigKey: "reviewer"}}}},
					Phases: []work.Phase{basePrep(), completedImpl(), &work.ReviewPhase{
						StartedAt: at, Scope: reviewScope,
						Steps: []work.ReviewStep{&work.AgentReviewStep{
							Slot:      0,
							Execution: work.AgentExecution{Profile: "reviewer", Command: "agent", StartedAt: at, SupervisorPID: 10, ChildPID: 11, Process: &work.RunningProcess{}},
						}},
					}},
				}}}
			},
			probe:   func(int) (agentexec.ProcessLiveness, error) { return agentexec.ProcessLive, nil },
			wantErr: "active or unverifiable execution",
		},
		{
			name: "handoff awaiting capture refuses blocking",
			build: func(*testing.T) *work.State {
				impl := completedImpl()
				impl.Output = nil
				return &work.State{RepositoryID: "alpha", TaskID: "op-item", Workflows: []work.Workflow{{
					Phases: []work.Phase{basePrep(), impl},
				}}}
			},
			wantErr: "review boundary",
		},
		{
			name: "waiting manual review refuses blocking",
			build: func(*testing.T) *work.State {
				return &work.State{RepositoryID: "alpha", TaskID: "op-item", Workflows: []work.Workflow{{
					ReviewContracts: []work.ReviewContract{{PipelineKey: "manual", Slots: []work.ReviewSlot{{Kind: work.ReviewManual, ConfigKey: "inspect"}}}},
					Phases: []work.Phase{basePrep(), completedImpl(), &work.ReviewPhase{
						StartedAt: at, Scope: reviewScope,
						Steps: []work.ReviewStep{&work.ManualReviewStep{Slot: 0}},
					}},
				}}}
			},
			wantErr: "review boundary",
		},
		{
			name: "waiting automated decision refuses blocking",
			build: func(*testing.T) *work.State {
				return &work.State{RepositoryID: "alpha", TaskID: "op-item", Workflows: []work.Workflow{{
					ReviewContracts: []work.ReviewContract{{PipelineKey: "checks", Slots: []work.ReviewSlot{{Kind: work.ReviewCheck, ConfigKey: "test"}}}},
					Phases: []work.Phase{basePrep(), completedImpl(), &work.ReviewPhase{
						StartedAt: at, Scope: reviewScope,
						Steps: []work.ReviewStep{&work.CheckStep{
							Slot:   0,
							Result: &work.CheckResult{ExitCode: new(1), FinishedAt: at},
							Findings: []work.Finding{{
								Classification: work.FindingBlocking, Title: "Check failed", Description: "Failure",
								Dispositions: []work.FindingDisposition{&work.RepairRequired{}},
							}},
						}},
					}},
				}}}
			},
			wantErr: "review boundary",
		},
		{
			name: "passed review refuses blocking",
			build: func(*testing.T) *work.State {
				return &work.State{RepositoryID: "alpha", TaskID: "op-item", Workflows: []work.Workflow{{
					ReviewContracts: []work.ReviewContract{{PipelineKey: "manual", Slots: []work.ReviewSlot{{Kind: work.ReviewManual, ConfigKey: "inspect"}}}},
					Phases: []work.Phase{basePrep(), completedImpl(), &work.ReviewPhase{
						StartedAt: at, Scope: reviewScope,
						Steps: []work.ReviewStep{&work.ManualReviewStep{Slot: 0, Decision: &work.ApprovedReview{At: at}}},
					}},
				}}}
			},
			wantErr: "review boundary",
		},
		{
			name:     "published PR refuses blocking",
			metadata: taskmodel.Metadata{taskmodel.MetadataPRURL: "https://example.invalid/pr/1"},
			wantErr:  "publication boundary",
		},
		{
			name: "publication in progress refuses blocking",
			build: func(t *testing.T) *work.State {
				pub := &work.PublicationPhase{
					Review:      work.ReviewRef{Phase: 2},
					Input:       work.PublicationInput{Code: work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: "output-commit", Tree: "output-tree"}, RetainedRef: "refs/orpheus/output"}, Provenance: work.InputReviewed},
					Comparison:  work.PublicationComparison{Relationship: "reviewed"},
					Destination: work.Destination{Remote: "origin", Branch: "main", Commit: "initial-commit"},
					Target:      &work.PullRequestTarget{},
				}
				s := &work.State{RepositoryID: "alpha", TaskID: "op-item", Workflows: []work.Workflow{{
					Publication:     pubContent,
					ReviewContracts: []work.ReviewContract{{PipelineKey: "manual", Slots: []work.ReviewSlot{{Kind: work.ReviewManual, ConfigKey: "inspect"}}}},
					Phases: []work.Phase{
						basePrep(), completedImpl(),
						&work.ReviewPhase{StartedAt: at, Scope: reviewScope, Steps: []work.ReviewStep{&work.ManualReviewStep{Slot: 0, Decision: &work.ApprovedReview{At: at}}}},
						pub,
					},
				}}}
				require.NoError(t, s.AuthorizePublication(0, work.PublicationRef{Phase: 3}, at, "consent"))
				pub.Operation = &work.PublicationOperation{StartedAt: at, Ref: "refs/orpheus/revisions/alpha/op-item/0/3", Public: &work.CodeIdentity{Commit: "public-commit", Tree: "public-tree"}}
				return s
			},
			wantErr: "publication boundary",
		},
		{
			name: "active sync conflict refuses blocking",
			build: func(t *testing.T) *work.State {
				pub := &work.PublicationPhase{
					Review:      work.ReviewRef{Phase: 2},
					Input:       work.PublicationInput{Code: work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: "output-commit", Tree: "output-tree"}, RetainedRef: "refs/orpheus/output"}, Provenance: work.InputReviewed},
					Comparison:  work.PublicationComparison{Relationship: "reviewed"},
					Destination: work.Destination{Remote: "origin", Branch: "main", Commit: "initial-commit"},
					Target:      &work.PullRequestTarget{},
				}
				s := &work.State{RepositoryID: "alpha", TaskID: "op-item", Workflows: []work.Workflow{{
					Publication:     pubContent,
					ReviewContracts: []work.ReviewContract{{PipelineKey: "manual", Slots: []work.ReviewSlot{{Kind: work.ReviewManual, ConfigKey: "inspect"}}}},
					Phases: []work.Phase{
						basePrep(), completedImpl(),
						&work.ReviewPhase{StartedAt: at, Scope: reviewScope, Steps: []work.ReviewStep{&work.ManualReviewStep{Slot: 0, Decision: &work.ApprovedReview{At: at}}}},
						pub,
					},
				}}}
				require.NoError(t, s.AuthorizePublication(0, work.PublicationRef{Phase: 3}, at, "consent"))
				pub.Delivery = &work.PullRequestDelivery{PullRequest: work.PullRequestRef{URL: "https://example.invalid/pr/1"}, ObservedAt: at}
				s.Workflows[0].Phases = append(s.Workflows[0].Phases, &work.ExternalReviewPhase{
					Publication: work.PublicationRef{Phase: 3},
					BranchSyncs: []work.BranchSync{{
						StartedAt:  at,
						Checkpoint: work.BranchSyncCheckpoint{LocalHead: "output-commit", RemoteHead: "output-commit", MergeSource: "dest"},
					}},
				})
				return s
			},
			wantErr: "publication boundary",
		},
		{
			name:     "lost execution history refuses blocking",
			metadata: taskmodel.Metadata{taskmodel.MetadataBranch: "orpheus/op-item", taskmodel.MetadataWorktree: "/fixture/worktree"},
			wantErr:  "no run history",
		},
		{
			name:    "closed work refuses blocking",
			status:  taskmodel.StatusClosed,
			wantErr: "only open or inactive in-progress",
		},
		{
			name:    "cancelled work refuses blocking",
			status:  taskmodel.StatusCancelled,
			wantErr: "only open or inactive in-progress",
		},
		{
			name:      "unreadable history refuses blocking",
			readErr:   storageErr,
			wantErr:   "cannot verify execution history",
			wantCause: storageErr,
		},
		{
			name:        "failed source write advises inspection",
			mutationErr: writeErr,
			wantErr:     "inspect `orpheus task show op-item`",
			wantCause:   writeErr,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, blocked := range []bool{true, false} {
				if !blocked && tc.status.Terminal() {
					continue
				}
				f := newCommandWorkflow(t).withTaskRunner()
				status := tc.status
				if status == "" {
					status = taskmodel.StatusInProgress
				}
				if !blocked {
					status = taskmodel.StatusBlocked
				}
				item := taskmodel.Task{
					ID:        "op-item",
					Title:     "Item",
					IssueType: taskmodel.IssueTypeTask,
					Status:    status,
					Metadata:  tc.metadata,
				}
				f.backend = newMemoryTaskBackend([]taskmodel.Task{item})
				f.withRegisteredRepos(taskWorkflowRepository())
				f.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
					if tc.mutationErr != nil {
						return failingBlockBackend{memoryTaskBackend: f.backend, err: tc.mutationErr}, nil
					}
					return f.backend, nil
				}
				probe := tc.probe
				if probe == nil {
					probe = absentProbe
				}
				f.options.Dependencies.ProcessProbe = probe

				var beforeWork work.State
				if tc.build != nil {
					ws := tc.build(t)
					v, err := workstate.NewStore(f.paths).Save(*ws, 0)
					require.NoError(t, err)
					ws.Version = v
					beforeWork = *ws
				}
				if tc.readErr != nil {
					require.NoError(t, state.SetMemoryDataReadError(f.paths, func(path string) error {
						if strings.Contains(path, "op-item") {
							return tc.readErr
						}
						return nil
					}))
				}

				cmd := "block"
				if !blocked {
					cmd = "unblock"
				}
				_, _, err := f.execute("task", cmd, "op-item")
				if tc.wantErr != "" {
					require.ErrorContains(t, err, tc.wantErr)
					if tc.wantCause != nil {
						assert.ErrorIs(t, err, tc.wantCause)
					}
					assert.Equal(t, status, f.backend.tasks["op-item"].Status)
				} else {
					require.NoError(t, err)
					if blocked {
						assert.Equal(t, taskmodel.StatusBlocked, f.backend.tasks["op-item"].Status)
					} else {
						assert.Equal(t, taskmodel.StatusOpen, f.backend.tasks["op-item"].Status)
					}
				}
				if tc.build != nil {
					afterWork, loadErr := workstate.NewStore(f.paths).Load("alpha", "op-item")
					require.NoError(t, loadErr)
					assert.Equal(t, beforeWork, afterWork, "blocking never rewrites execution or review history")
				}
			}
		})
	}
}
