//go:build integration

package cli_test

import (
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workfixture"
	implementation "github.com/hea3ven/orpheus/internal/workflow/implementation"
	"io/fs"
	"path/filepath"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/registry"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowDoctorRecoversCodexUsageForImplementationAndReviewAgent(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	paths := fixture.paths
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repoDir: {tasks: []taskmodel.Task{{ID: "op-1", Title: "Doctor", Status: taskmodel.StatusInProgress, IssueType: taskmodel.IssueTypeTask}}}})

	store := workfixture.NewStore(paths)
	snapshot := readerDeliveredHistory(t, "alpha", "op-1", repoDir, "orpheus/op-1", workflowTime("2026-07-07T10:00:00Z"))
	review := &snapshot.Workflows[0].Phases[2].(*workmodel.ReviewPhase).Steps[0].(*workmodel.AgentReviewStep).Execution
	review.Model, review.ObservedModel = "gpt-5.5", "gpt-5.5"
	review.Args = []string{"exec", "--model", "gpt-5.5", "Review"}
	review.Session = &workmodel.Session{ID: "review-session", LogPath: "/fixture/sessions/review-session.jsonl"}
	saveReaderHistory(t, fixture, snapshot)

	fixture.options.Dependencies.DoctorEffects.SameSession = func(left, right *taskstate.AgentSession) (bool, error) {
		return *left == *right, nil
	}
	reviewLogModel, reviewLogSession := "gpt-5", "review-session"
	withDoctorCapture(t, fixture, func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		require.Equal(t, "codex", opts.Harness)
		require.Equal(t, []string{repoDir}, opts.ExecutionDirs)
		switch opts.StartedAt.Format("15:04") {
		case "10:00":
			return doctorCapturedUsage("codex", "run-session", 190)
		case "10:10":
			result := doctorCapturedUsage("codex", reviewLogSession, 2_050)
			result.Model = reviewLogModel
			result.Usage = &taskstate.AgentUsage{InputTokens: 2_000, CachedInputTokens: 1_024, OutputTokens: 50, TotalTokens: 2_050}
			result.UsageCost = nil
			return result
		default:
			t.Fatalf("unexpected capture start %v", opts.StartedAt)
			return taskstate.RecordRunUsageOptions{}
		}
	})

	stdout, stderr := fixture.mustExecute("doctor")
	is.Empty(stderr)
	is.Contains(stdout, "would_recover")
	is.Contains(stdout, "run-session")
	is.Contains(stdout, "codex_session_recovery_conflicts_with_recorded_model")
	is.NotContains(stdout, "wrong-cwd-session")
	is.Contains(stdout, "CHECKED")

	loaded, err := store.Load("alpha", "op-1")
	must.NoError(err)
	is.Nil(loaded.Runs[0].Execution.Usage)
	originalReview := loaded.Reviews[0].Steps[0].Execution
	is.Nil(originalReview.Usage)
	is.Nil(originalReview.UsageCost)

	stdout, stderr = fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "recovered")
	is.Contains(stdout, "codex_session_recovery_conflicts_with_recorded_model")

	loaded, err = store.Load("alpha", "op-1")
	must.NoError(err)
	must.NotNil(loaded.Runs[0].Execution.Session)
	must.NotNil(loaded.Runs[0].Execution.Usage)
	is.Equal("run-session", loaded.Runs[0].Execution.Session.ID)
	is.NotEmpty(loaded.Runs[0].Execution.Session.LogPath)
	is.Equal("gpt-5", loaded.Runs[0].Execution.Model)
	is.Equal(190, loaded.Runs[0].Execution.Usage.TotalTokens)
	is.Equal(taskstate.UsageCaptureCaptured, loaded.Runs[0].Execution.UsageCapture.Status)
	is.Equal(originalReview, loaded.Reviews[0].Steps[0].Execution, "conflicting recovery must not change any review facts")

	reviewLogModel, reviewLogSession = "gpt-5.5", "other-review-session"
	stdout, stderr = fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "codex_session_recovery_conflicts_with_recorded_session")
	loaded, err = store.Load("alpha", "op-1")
	must.NoError(err)
	is.Equal(originalReview, loaded.Reviews[0].Steps[0].Execution, "matching a model is not enough to replace the recorded session")

	reviewLogSession = "review-session"
	stdout, stderr = fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "recovered")
	is.Contains(stdout, "review-session")
	loaded, err = store.Load("alpha", "op-1")
	must.NoError(err)
	reviewExecution := loaded.Reviews[0].Steps[0].Execution
	must.NotNil(reviewExecution)
	must.NotNil(reviewExecution.Session)
	must.NotNil(reviewExecution.Usage)
	is.Equal("review-session", reviewExecution.Session.ID)
	is.NotEmpty(reviewExecution.Session.LogPath)
	is.Equal(2_050, reviewExecution.Usage.TotalTokens)
	is.Equal(taskstate.UsageCaptureCaptured, reviewExecution.UsageCapture.Status)
	is.Equal("gpt-5.5", reviewExecution.ObservedModel)
	must.NotNil(reviewExecution.UsageCost)
	must.NotNil(reviewExecution.UsageCost.Pricing)
	is.Equal("gpt-5.5", reviewExecution.UsageCost.Pricing.Model)
	is.Equal(int64(6_892), reviewExecution.UsageCost.AmountMicroUSD)

	statsOut, statsErr := fixture.mustExecute("task", "stats", "op-1")
	is.Empty(statsErr)
	is.Contains(statsOut, "total=190")
	is.Contains(statsOut, "total=2050")
	is.Contains(statsOut, "UNKNOWN_USAGE")
	is.Contains(statsOut, "combined")
}

func TestIntegrationWorkflowDoctorRecoversCodexUsageWithRecordedLaunchBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		model       string
		baseline    taskstate.AgentUsage
		wantCost    int64
		wantUnknown string
		wantTokens  *taskstate.AgentUsage
		wantCapture taskstate.AgentUsageCapture
	}{
		{
			name: "missing native counters",
			wantCapture: taskstate.AgentUsageCapture{
				Status:         taskstate.UsageCaptureUnknown,
				Reason:         "resumed_session_zero_boundary_unverified",
				CandidateCount: 1,
			},
		},
		{
			name:       "verified native zero at both launches",
			wantTokens: &taskstate.AgentUsage{},
			wantCapture: taskstate.AgentUsageCapture{
				Status:         taskstate.UsageCaptureCaptured,
				Reason:         agent.UsageCaptureReasonVerifiedCodexZeroDelta,
				CandidateCount: 1,
			},
		},
		{
			name: "matching model prices verified delta", model: "gpt-5",
			baseline:   taskstate.AgentUsage{InputTokens: 2000, CachedInputTokens: 1024, OutputTokens: 50, TotalTokens: 2050},
			wantTokens: &taskstate.AgentUsage{InputTokens: 100, CachedInputTokens: 80, OutputTokens: 10, TotalTokens: 110},
			wantCost:   135,
			wantCapture: taskstate.AgentUsageCapture{
				Status: taskstate.UsageCaptureCaptured, Reason: "matched_resumed_codex_session", CandidateCount: 1,
			},
		},
		{
			name: "different model keeps verified delta without pricing", model: "gpt-5.5",
			baseline:    taskstate.AgentUsage{InputTokens: 123, OutputTokens: 67, TotalTokens: 190},
			wantTokens:  &taskstate.AgentUsage{InputTokens: 17, OutputTokens: 13, TotalTokens: 30, CachedInputUnverified: true},
			wantUnknown: agent.UsageCostUnknownModelUnverified,
			wantCapture: taskstate.AgentUsageCapture{
				Status: taskstate.UsageCaptureCaptured, Reason: "matched_resumed_codex_session", CandidateCount: 1,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
			const taskID = "op-codex-resume"
			start := workflowTime("2026-07-07T10:00:00Z")
			resumedAt, laterAt := start.Add(2*time.Minute), start.Add(4*time.Minute)
			store := workfixture.NewStoreWithClock(fixture.paths, clockSequence(start, resumedAt, laterAt))
			opts := doctorCodexStartOptions(repoDir)
			fresh, err := store.SeedImplementation("alpha", taskID, opts)
			require.NoError(t, err)
			session := &taskstate.AgentSession{ID: "codex-zero", LogPath: "/fixture/codex/sessions/codex-zero.jsonl"}
			_, err = store.SupplementUsage(fresh.Address, taskstate.RecordRunUsageOptions{Session: session})
			require.NoError(t, err)
			_, err = store.ObserveProcess(fresh.Address, &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: start.Add(75 * time.Second)}, 0)
			require.NoError(t, err)
			opts.Launch = &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchResumed, SourceExecution: &fresh.Address, UsageBaseline: &tc.baseline}
			if tc.model != "" {
				opts.Model = tc.model
				opts.Args = []string{"exec", "resume", "--model", tc.model, session.ID, "Repair"}
			}
			resumed, err := store.SeedImplementation("alpha", taskID, opts)
			require.NoError(t, err)
			_, err = store.ObserveProcess(resumed.Address, &workmodel.InterruptedProcess{At: start.Add(3 * time.Minute), Reason: "supervisor lost"}, 0)
			require.NoError(t, err)
			wantRuns := 2
			if tc.baseline.TotalTokens == 0 {
				later, err := store.SeedImplementation("alpha", taskID, opts)
				require.NoError(t, err)
				_, err = store.ObserveProcess(later.Address, &workmodel.ExitedProcess{Code: fixtureExitCode(1), At: start.Add(5 * time.Minute)}, 0)
				require.NoError(t, err)
				wantRuns = 3
			}

			fixture.options.Dependencies.DoctorEffects.SameSession = func(left, right *taskstate.AgentSession) (bool, error) {
				return left != nil && right != nil && *left == *right, nil
			}
			checkedInterruptedRun := false
			withDoctorCapture(t, fixture, func(got agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				if !got.StartedAt.Equal(resumedAt) {
					return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown}}
				}
				checkedInterruptedRun = true
				require.Equal(t, "codex", got.Harness)
				require.Equal(t, []string{repoDir}, got.ExecutionDirs)
				require.True(t, got.ObservedExitAt.IsZero(), "interruption is not an observed exit")
				require.NotNil(t, got.Launch)
				assert.Equal(t, taskstate.AgentLaunchResumed, got.Launch.Mode)
				assert.Equal(t, &fresh.Address, got.Launch.SourceExecution)
				assert.Equal(t, session, got.Launch.SourceSession)
				assert.Equal(t, &tc.baseline, got.Launch.UsageBaseline)
				if tc.baseline.TotalTokens == 0 {
					require.NotNil(t, got.ResumeBoundary)
					assert.Equal(t, session, got.ResumeBoundary.Session)
					assert.Equal(t, &taskstate.AgentUsage{}, got.ResumeBoundary.Usage)
					assert.Equal(t, laterAt, got.ResumeBoundary.StartedAt)
				} else {
					assert.Nil(t, got.ResumeBoundary)
				}
				return taskstate.RecordRunUsageOptions{
					Session: session, Model: "gpt-5", Usage: tc.wantTokens, UsageCapture: tc.wantCapture,
				}
			})

			stdout, stderr := fixture.mustExecute("doctor", "--fix")

			assert.Empty(t, stderr)
			assert.True(t, checkedInterruptedRun, "doctor must capture usage for the interrupted launch")
			assert.Contains(t, stdout, tc.wantCapture.Reason)
			loaded, err := store.Load("alpha", taskID)
			require.NoError(t, err)
			require.Len(t, loaded.Runs, wantRuns)
			source := loaded.Runs[0].Execution
			assert.Contains(t, stdout, "fresh_codex_session_reused_by_resume")
			assert.Equal(t, session, source.Session)
			assert.Nil(t, source.Usage, "do not attach cumulative usage to the fresh launch")
			assert.Nil(t, source.UsageCost)
			execution := loaded.Runs[1].Execution
			assert.Equal(t, taskstate.RunStatusInterrupted, execution.Status)
			assert.Equal(t, tc.wantTokens, execution.Usage)
			require.NotNil(t, execution.Launch)
			assert.Equal(t, &tc.baseline, execution.Launch.UsageBaseline, "recovery must not rewrite the saved baseline")
			if tc.wantTokens == nil {
				assert.Empty(t, execution.UsageCapture, "an unresolved observation must not be persisted as recovered usage")
				assert.Nil(t, execution.Session)
			} else {
				assert.Equal(t, session, execution.Session)
				assert.Equal(t, tc.wantCapture.Status, execution.UsageCapture.Status)
				assert.Equal(t, tc.wantCapture.Reason, execution.UsageCapture.Reason)
			}
			if tc.wantCost > 0 {
				require.NotNil(t, execution.UsageCost)
				assert.Equal(t, tc.wantCost, execution.UsageCost.AmountMicroUSD)
			} else {
				assert.Nil(t, execution.UsageCost)
			}
			if tc.wantUnknown != "" {
				assert.Equal(t, "gpt-5", execution.ObservedModel, "retain the source observation for pricing")
				cost := agent.ResolveExecutionUsageCost(execution)
				assert.False(t, cost.Known)
				assert.Equal(t, tc.wantUnknown, cost.UnknownReason)
			}
		})
	}
}

func TestIntegrationWorkflowDoctorDoesNotOverwriteExistingCodexCostWhenRecoveringSession(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	paths := fixture.paths
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")

	startedAt := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
	store := workfixture.NewStoreWithClock(paths, func() time.Time { return startedAt })
	run, err := store.SeedImplementation("alpha", "op-immutable-cost", implementation.Reservation{Context: &workmodel.WorkContext{Directory: repoDir, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
		Harness: "codex", Model: "gpt-5", Command: "codex", Branch: "main", Worktree: repoDir,
	})
	must.NoError(err)
	oldCost := taskstate.AgentUsageCost{
		Kind:           agent.UsageCostKindEstimatedAPIEquivalent,
		Currency:       "USD",
		AmountMicroUSD: 42,
		Pricing: &taskstate.AgentUsagePricing{
			Provider: "openai", Model: "gpt-5", ServiceTier: "standard", Source: "old pricing snapshot",
		},
	}
	_, err = seedFixtureUsage(store, "alpha", "op-immutable-cost", run.Attempt, taskstate.RecordRunUsageOptions{
		Model: "gpt-5", UsageCost: &oldCost,
	})
	must.NoError(err)

	supplyDoctorUsage(t, fixture, "codex", repoDir, doctorCapturedUsage("codex", "replacement-session", 100))

	stdout, stderr := fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "recovered")
	is.Contains(stdout, "$0.000042")
	loaded, err := store.Load("alpha", "op-immutable-cost")
	must.NoError(err)
	must.NotNil(loaded.Runs[0].Execution.Session)
	must.NotNil(loaded.Runs[0].Execution.UsageCost)
	is.Equal(int64(42), loaded.Runs[0].Execution.UsageCost.AmountMicroUSD)
	must.NotNil(loaded.Runs[0].Execution.UsageCost.Pricing)
	is.Equal("old pricing snapshot", loaded.Runs[0].Execution.UsageCost.Pricing.Source)
}

func TestIntegrationWorkflowDoctorDistinguishesTotalOnlyCodexUsageFromCapturedZero(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	paths := fixture.paths
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")

	store := workfixture.NewStoreWithClock(paths, func() time.Time {
		return time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
	})
	run, err := store.SeedImplementation("alpha", "op-total-only-cost", implementation.Reservation{Context: &workmodel.WorkContext{Directory: repoDir, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
		Harness: "codex", Model: "gpt-5", Command: "codex", Branch: "main", Worktree: repoDir,
	})
	must.NoError(err)
	_, err = seedFixtureUsage(store, "alpha", "op-total-only-cost", run.Attempt, taskstate.RecordRunUsageOptions{
		Model: "gpt-5", Usage: &taskstate.AgentUsage{TotalTokens: 100},
	})
	must.NoError(err)

	zeroRuns := []struct {
		taskID, reason string
		usage          taskstate.AgentUsage
	}{
		{taskID: "op-resumed-zero", reason: agent.UsageCaptureReasonVerifiedCodexZeroDelta},
		{taskID: "op-resumed-unverified-zero", reason: "matched_resumed_codex_session"},
		{taskID: "op-fresh-measured-zero", reason: agent.UsageCaptureReasonMeasuredCodexZero},
		{taskID: "op-fresh-unverified-zero", reason: "matched_codex_session", usage: taskstate.AgentUsage{CachedInputTokens: 8}},
	}
	for _, zero := range zeroRuns {
		zeroRun, err := store.SeedImplementation("alpha", zero.taskID, doctorCodexStartOptions(repoDir))
		must.NoError(err)
		_, err = seedFixtureUsage(store, "alpha", zero.taskID, zeroRun.Attempt, taskstate.RecordRunUsageOptions{
			Model: "gpt-5", Session: &taskstate.AgentSession{ID: "codex-zero"}, Usage: &zero.usage,
			UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: zero.reason},
		})
		must.NoError(err)
		_, err = store.ObserveProcess(zeroRun.Address, &workmodel.ExitedProcess{At: zeroRun.Execution.StartedAt.Add(time.Minute), Code: fixtureExitCode(0)}, 0)
		must.NoError(err)
	}

	withWorkflowSources(t, fixture, map[string]taskSourceResult{repoDir: {tasks: []taskmodel.Task{
		taskWFTask("op-fresh-unverified-zero", "Unverified usage", taskmodel.StatusInProgress, taskmodel.IssueTypeTask),
		taskWFTask("op-fresh-measured-zero", "Verified usage", taskmodel.StatusInProgress, taskmodel.IssueTypeTask),
	}}})
	rejectDoctorCapture(t, fixture)

	stdout, stderr := fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, agent.UsageCostUnknownBillableUsageMissing)
	is.NotContains(stdout, "op-resumed-zero")
	is.Contains(stdout, "op-resumed-unverified-zero")
	is.NotContains(stdout, "op-fresh-measured-zero")
	is.Regexp(`(?m)^alpha\s+op-fresh-unverified-zero.*stored_codex_zero_usage_unverified.*\s+-\s+-\s+-\s*$`, stdout)
	loaded, err := store.Load("alpha", "op-total-only-cost")
	must.NoError(err)
	is.Nil(loaded.Runs[0].Execution.UsageCost)
	for _, zero := range zeroRuns {
		loadedZero, err := store.Load("alpha", zero.taskID)
		must.NoError(err)
		execution := loadedZero.Runs[0].Execution
		is.Equal(&zero.usage, execution.Usage)
		is.Equal(zero.reason, execution.UsageCapture.Reason)
		is.Nil(execution.UsageCost, "no cost was reported")
	}
	unknown, _ := fixture.mustExecute("task", "stats", "op-fresh-unverified-zero")
	is.Contains(unknown, "unknown: stored_codex_zero_usage_unverified")
	is.NotContains(unknown, "total=0 input=0")
	is.Regexp(`(?m)^implementation\s+1\s+1m0s\s+0\s+0\s+0\s+0\s+0\s+\$0\.000000\s+1\s+1$`, unknown)
	verified, _ := fixture.mustExecute("task", "stats", "op-fresh-measured-zero")
	is.Contains(verified, "total=0 input=0")
	is.Regexp(`(?m)^implementation\s+1\s+1m0s\s+0\s+0\s+0\s+0\s+0\s+\$0\.000000\s+0\s+1$`, verified)
}

func TestIntegrationWorkflowDoctorStampsStoredCodexCostsWithoutSessionLogRecorrelation(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	paths := fixture.paths
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")

	store := workfixture.NewStore(paths)
	start := workflowTime("2026-11-18T10:00:00Z")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repoDir: {tasks: []taskmodel.Task{
		taskWFTask("op-stored-cost", "Stored costs", taskmodel.StatusInProgress, taskmodel.IssueTypeTask),
	}}})
	snapshot := readerDeliveredHistory(t, "alpha", "op-stored-cost", repoDir, "orpheus/op-stored-cost", start)
	w := &snapshot.Workflows[0]
	usage := &workmodel.Usage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150}
	w.Phases[1].(*workmodel.ImplementationPhase).Execution.Usage = usage
	review := w.Phases[2].(*workmodel.ReviewPhase)
	first := &review.Steps[0].(*workmodel.AgentReviewStep).Execution
	first.Model, first.Args, first.Usage = "gpt-6-astra", []string{"exec", "--model", "gpt-6-astra", "Review"}, usage
	first.Session = &workmodel.Session{ID: "recorded-astra", LogPath: "/fixture/sessions/recorded-astra.jsonl"}
	for _, candidate := range []struct {
		model string
		usage *workmodel.Usage
	}{
		{"gpt-5.5", &workmodel.Usage{InputTokens: 2_000, CachedInputTokens: 1_024, OutputTokens: 50, TotalTokens: 2_050}},
		{"gpt-5.6-sol", &workmodel.Usage{InputTokens: 2_000, CachedInputTokens: 1_024, OutputTokens: 50, TotalTokens: 2_050}},
		{"gpt-6.2-astra", nil},
		{"gpt-5.5", nil},
	} {
		review.Steps = append(review.Steps, &workmodel.AgentReviewStep{Execution: workmodel.AgentExecution{
			Harness: "codex", Command: "codex", Model: candidate.model, Args: []string{"exec", "--model", candidate.model, "Review"},
			StartedAt: start.Add(13 * time.Minute), Process: &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: start.Add(14 * time.Minute)},
			Usage: candidate.usage,
		}})
	}
	review.Steps[4].(*workmodel.AgentReviewStep).Execution.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageCaptured, Reason: "matched_codex_session"}
	w.Phases[4].(*workmodel.ExternalReviewPhase).BranchSyncs = []workmodel.BranchSync{{StartedAt: start.Add(20 * time.Minute), Checkpoint: workmodel.BranchSyncCheckpoint{LocalHead: "fixture-output", RemoteHead: "fixture-output", MergeSource: "destination-head"}, ConflictResolution: &workmodel.ConflictResolution{Files: []string{"conflict.txt"}, Execution: workmodel.AgentExecution{Harness: "codex", Model: "gpt-5", Command: "codex", StartedAt: start.Add(20 * time.Minute), Process: &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: start.Add(21 * time.Minute)}, Usage: usage}}, LocalCommit: &workmodel.BranchSyncCommit{Head: "sync-output", ObservedAt: start.Add(22 * time.Minute)}, Push: &workmodel.BranchSyncPush{ObservedAt: start.Add(23 * time.Minute)}}}
	saveReaderHistory(t, fixture, snapshot)
	before, err := store.Load("alpha", "op-stored-cost")
	must.NoError(err)
	// Use the normal telemetry write path as well as the read projection.
	// The short total could otherwise be priced as entirely uncached.
	unallocatedUsage := &taskstate.AgentUsage{InputTokens: 123, OutputTokens: 67, TotalTokens: 190, CachedInputUnverified: true}
	unallocatedRef := before.Reviews[0].Steps[3].Execution.Address
	err = taskstate.NewStore(paths).RecordExecutionUsage(unallocatedRef, taskstate.RecordRunUsageOptions{Usage: unallocatedUsage})
	must.NoError(err)
	modelConflictRef := before.Reviews[0].Steps[4].Execution.Address
	modelConflictUsage := &taskstate.AgentUsage{InputTokens: 2000, CachedInputTokens: 1024, OutputTokens: 50, TotalTokens: 2050}
	err = taskstate.NewStore(paths).RecordExecutionUsage(modelConflictRef, taskstate.RecordRunUsageOptions{
		Usage: modelConflictUsage, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_codex_session", ModelConflict: true},
	})
	must.NoError(err)
	rejectDoctorCapture(t, fixture)
	stats, _ := fixture.mustExecute("task", "stats", "op-stored-cost")
	is.Contains(stats, "estimated API-equivalent cost=$0.006892 kind=estimated_api_equivalent pricing=openai/gpt-5.5/standard")
	is.Contains(stats, "unknown: stored usage does not establish a billable token breakdown or context rate")

	stdout, stderr := fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "recovered")
	is.Regexp(`(?m)^alpha[ \t]+op-stored-cost.*pricing_context_unverified.*\b2050[ \t]+-[ \t]+-[ \t]*$`, stdout)
	is.Regexp(`(?m)^alpha[ \t]+op-stored-cost.*pricing_context_unverified.*\b190[ \t]+-[ \t]+-[ \t]*$`, stdout)
	is.Regexp(`(?m)^alpha[ \t]+op-stored-cost.*pricing_model_unverified.*\b2050[ \t]+-[ \t]+-[ \t]*$`, stdout)
	loaded, err := store.Load("alpha", "op-stored-cost")
	must.NoError(err)
	assertDoctorCodexCostSnapshot(t, loaded.Runs[0].Execution.UsageCost)
	priced := loaded.Reviews[0].Steps[0].Execution
	must.NotNil(priced.UsageCost)
	must.NotNil(priced.UsageCost.Pricing)
	is.Equal(int64(3_500), priced.UsageCost.AmountMicroUSD)
	is.Equal("gpt-6-astra", priced.UsageCost.Pricing.Model)
	is.Equal("2026-09-03", priced.UsageCost.Pricing.EffectiveDate)
	beforeReview := before.Reviews[0]
	originalAstra := *beforeReview.Steps[0].Execution
	originalAstra.UsageCost = priced.UsageCost
	is.Equal(originalAstra, *priced, "only the Astra cost may change")
	priced55 := loaded.Reviews[0].Steps[1].Execution
	must.NotNil(priced55.UsageCost)
	must.NotNil(priced55.UsageCost.Pricing)
	is.Equal(int64(6_892), priced55.UsageCost.AmountMicroUSD)
	is.Equal("gpt-5.5", priced55.UsageCost.Pricing.Model)
	original55 := *beforeReview.Steps[1].Execution
	original55.UsageCost = priced55.UsageCost
	is.Equal(original55, *priced55, "only the GPT-5.5 cost may change")
	unknown := loaded.Reviews[0].Steps[2].Execution
	is.Nil(unknown.UsageCost)
	is.Equal(beforeReview.Steps[2].Execution, unknown, "ambiguous cost must not change the execution")
	unallocated := loaded.Reviews[0].Steps[3].Execution
	is.Equal(unallocatedUsage, unallocated.Usage)
	is.Nil(unallocated.UsageCost, "do not backfill an uncached rate when cache reads cannot be allocated")
	conflicting := loaded.Reviews[0].Steps[4].Execution
	is.Equal(modelConflictUsage, conflicting.Usage)
	is.True(conflicting.UsageCapture.ModelConflict)
	is.Equal("matched_codex_session", conflicting.UsageCapture.Reason)
	is.Empty(conflicting.ObservedModel, "model conflict is not a replacement model observation")
	is.Nil(conflicting.UsageCost, "do not backfill a rate contradicted by native model evidence")
	statsAfter, _ := fixture.mustExecute("task", "stats", "op-stored-cost")
	is.Contains(statsAfter, "total=190 input=123 cached_input=unknown")
	is.Regexp(`(?m)^review-agent\s+5\s+\S+\s+6490\s+6223\s+unknown\b`, statsAfter)
	is.Regexp(`(?m)^combined\s+7\s+\S+\s+6790\s+6423\s+unknown\b`, statsAfter)
	is.NotContains(statsAfter, "pricing=openai/gpt-6.2-astra/standard")
	is.Contains(statsAfter, "estimated API-equivalent cost=$0.006892 kind=estimated_api_equivalent pricing=openai/gpt-5.5/standard")
	is.Contains(statsAfter, "unknown: stored usage does not establish a billable token breakdown or context rate")

	fixture.mustExecute("doctor", "--fix") // The rejecting reader stays installed on retry.
	afterRetry, err := store.Load("alpha", "op-stored-cost")
	must.NoError(err)
	is.Equal(loaded, afterRetry, "retry must not supplement any recorded Codex usage, session, or model")
	for _, event := range loaded.Events {
		if event.Type == taskstate.EventSyncConflictFinished {
			must.NotNil(event.Execution)
			assertDoctorCodexCostSnapshot(t, event.Execution.UsageCost)
			return
		}
	}
	t.Fatal("missing finished sync-conflict execution")
}

func TestIntegrationWorkflowDoctorBackfillSelectsPricingByExecutionStart(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	paths := fixture.paths
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")

	startedAt := time.Date(2026, 7, 29, 23, 59, 59, 0, time.UTC)
	store := workfixture.NewStoreWithClock(paths, func() time.Time { return startedAt })
	run, err := store.SeedImplementation("alpha", "op-effective-price", implementation.Reservation{Context: &workmodel.WorkContext{Directory: repoDir, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
		Harness: "codex", Model: "gpt-5.6-luna", Command: "codex", Args: []string{"exec", "--model", "gpt-5.6-luna", "Implement"}, Branch: "main", Worktree: repoDir,
	})
	must.NoError(err)
	_, err = seedFixtureUsage(store, "alpha", "op-effective-price", run.Attempt, taskstate.RecordRunUsageOptions{
		Model: "gpt-5.6-luna", Usage: &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150},
	})
	must.NoError(err)

	rejectDoctorCapture(t, fixture)

	stdout, stderr := fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "recovered")
	loaded, err := store.Load("alpha", "op-effective-price")
	must.NoError(err)
	cost := loaded.Runs[0].Execution.UsageCost
	must.NotNil(cost)
	must.NotNil(cost.Pricing)
	is.Equal(int64(400), cost.AmountMicroUSD)
	is.Equal("2026-07-09", cost.Pricing.EffectiveDate)
	is.Equal("1", cost.Pricing.InputUSDPerMillionTokens)
	is.NotEmpty(cost.Pricing.Source)
}

func assertDoctorCodexCostSnapshot(t *testing.T, cost *taskstate.AgentUsageCost) {
	t.Helper()
	must := require.New(t)
	must.NotNil(cost)
	must.NotNil(cost.Pricing)
	must.Equal(agent.UsageCostKindEstimatedAPIEquivalent, cost.Kind)
	must.Equal("gpt-5", cost.Pricing.Model)
	must.NotEmpty(cost.Pricing.Source)
}

func TestIntegrationWorkflowDoctorUsesPreparedDirectoryWhenSourceMetadataIsMissing(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	paths := fixture.paths
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")

	store := workfixture.NewStoreWithClock(paths, clockSequence(
		time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC),
		time.Date(2026, 7, 7, 10, 2, 0, 0, time.UTC),
	))
	run, err := store.SeedImplementation("alpha", "op-legacy", implementation.Reservation{Context: &workmodel.WorkContext{Directory: repoDir, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
		Agent:   "codex-profile",
		Profile: "codex-profile",
		Harness: "codex",
		Command: "codex",
		Args:    []string{"exec"},
	})
	must.NoError(err)
	_, err = seedFixtureExit(store, "alpha", "op-legacy", run.Attempt, 0)
	must.NoError(err)

	supplyDoctorUsage(t, fixture, "codex", repoDir, doctorCapturedUsage("codex", "repo-root-session", 42))

	stdout, stderr := fixture.mustExecute("doctor")
	is.Empty(stderr)
	is.Contains(stdout, "would_recover")
	is.Contains(stdout, "repo-root-session")
	is.NotContains(stdout, "wrong-repo-session")
}

func TestIntegrationWorkflowDoctorRecoversPiUsageAndReportedCost(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	paths := fixture.paths
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")

	store := workfixture.NewStoreWithClock(paths, clockSequence(
		time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC),
		time.Date(2026, 7, 7, 10, 2, 0, 0, time.UTC),
	))
	run, err := store.SeedImplementation("alpha", "op-pi", implementation.Reservation{Context: &workmodel.WorkContext{Directory: repoDir, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
		Agent:       "pi-profile",
		Profile:     "pi-profile",
		Harness:     "pi",
		Command:     "pi",
		Args:        []string{"--model", "openai-codex/gpt-5.5"},
		SessionName: "(op-pi) Pi task",
		Branch:      "main",
		Worktree:    repoDir,
	})
	must.NoError(err)
	_, err = seedFixtureExit(store, "alpha", "op-pi", run.Attempt, 0)
	must.NoError(err)

	captured := doctorCapturedUsage("pi", "pi-session", 0)
	captured.Usage = &taskstate.AgentUsage{}
	captured.UsageCapture.Reason = agent.UsageCaptureReasonMeasuredPiZero
	captured.UsageCost = agentUsageCost(0)
	supplyDoctorUsage(t, fixture, "pi", repoDir, captured)

	dryRunStdout, dryRunStderr := fixture.mustExecute("doctor")
	is.Empty(dryRunStderr)
	is.Contains(dryRunStdout, "Agent usage telemetry")
	is.Contains(dryRunStdout, "would_recover")
	is.Contains(dryRunStdout, "pi-session")
	is.Regexp(`openai-codex/gpt-5\.5\s+0\s+\$0\.000000\s`, dryRunStdout)

	stdout, stderr := fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "Agent usage telemetry")
	is.Contains(stdout, "recovered")
	is.Contains(stdout, "pi-session")
	is.Regexp(`openai-codex/gpt-5\.5\s+0\s+\$0\.000000\s`, stdout)

	loaded, err := store.Load("alpha", "op-pi")
	must.NoError(err)
	execution := loaded.Runs[0].Execution
	must.NotNil(execution.Session)
	must.NotNil(execution.Usage)
	must.NotNil(execution.UsageCost)
	is.Equal("pi-session", execution.Session.ID)
	is.Equal("openai-codex/gpt-5.5", execution.Model)
	is.Equal(&taskstate.AgentUsage{}, execution.Usage)
	is.Zero(execution.UsageCost.AmountMicroUSD)
	is.Equal("pi_reported_estimated", execution.UsageCost.Kind)
	is.Equal(agent.UsageCaptureReasonMeasuredPiZero, execution.UsageCapture.Reason)
	is.Equal(taskstate.UsageCaptureCaptured, execution.UsageCapture.Status)
}

func TestIntegrationWorkflowDoctorFillsSessionWithoutRewritingKnownPiUsageOrCost(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	paths := fixture.paths
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")

	startedAt := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
	store := workfixture.NewStoreWithClock(paths, func() time.Time { return startedAt })
	sessionName := "(op-pi-refresh) Pi task"
	run, err := store.SeedImplementation("alpha", "op-pi-refresh", doctorPiStartOptions(repoDir, sessionName))
	must.NoError(err)
	_, err = seedFixtureExit(store, "alpha", "op-pi-refresh", run.Attempt, 0)
	must.NoError(err)
	oldCost := agent.PiReportedUsageCost(1)
	_, err = seedFixtureUsage(store, "alpha", "op-pi-refresh", run.Attempt, taskstate.RecordRunUsageOptions{
		Model: "openai-codex/gpt-5.5", Usage: &taskstate.AgentUsage{InputTokens: 1, TotalTokens: 1}, UsageCost: &oldCost,
	})
	must.NoError(err)

	supplyDoctorUsage(t, fixture, "pi", repoDir, doctorCapturedUsage("pi", "pi-refresh-session", 180))

	stdout, stderr := fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "recovered")
	is.Contains(stdout, "$0.000001")
	loaded, err := store.Load("alpha", "op-pi-refresh")
	must.NoError(err)
	must.NotNil(loaded.Runs[0].Execution.Session)
	is.Equal(&taskstate.AgentUsage{InputTokens: 1, TotalTokens: 1}, loaded.Runs[0].Execution.Usage)
	must.NotNil(loaded.Runs[0].Execution.UsageCost)
	is.Equal(int64(1), loaded.Runs[0].Execution.UsageCost.AmountMicroUSD)
	is.Equal(agent.UsageCostKindPiReportedEstimated, loaded.Runs[0].Execution.UsageCost.Kind)
}

func TestIntegrationWorkflowDoctorRechecksStoredPiMatchBeforeAddingCost(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		priorReason          string
		priorCandidates      int
		independentSessionID string
		wantOutcome          string
		wantRecovered        bool
		pruneAfterFix        bool
	}{
		{name: "proximity match still ambiguous", priorReason: "matched_closest_pi_session", priorCandidates: 2, wantOutcome: "multiple_matching_pi_sessions"},
		{name: "only proximity match remains", priorReason: "matched_closest_pi_session", priorCandidates: 2, independentSessionID: "old-guess", wantOutcome: "prior_pi_session_ambiguity_unresolved"},
		{name: "bounded single candidate now ambiguous then pruned", priorReason: "matched_pi_session_in_execution_window", priorCandidates: 1, wantOutcome: "multiple_matching_pi_sessions", pruneAfterFix: true},
		{name: "single candidate contradicted", priorReason: "matched_pi_session", priorCandidates: 1, independentSessionID: "actual-launch", wantOutcome: "pi_session_recovery_conflicts_with_recorded_session"},
		{name: "single candidate confirmed", priorReason: "matched_pi_session", priorCandidates: 1, independentSessionID: "old-guess", wantOutcome: "recovered", wantRecovered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
			const taskID = "op-pi-guessed"
			store := workfixture.NewStoreWithClock(fixture.paths, func() time.Time { return workflowTime("2026-07-07T10:00:00Z") })
			run, err := store.SeedImplementation("alpha", taskID, doctorPiStartOptions(repoDir, "Expected launch name"))
			require.NoError(t, err)
			_, err = seedFixtureExit(store, "alpha", taskID, run.Attempt, 0)
			require.NoError(t, err)
			guess := doctorCapturedUsage("pi", "old-guess", 180)
			guess.UsageCost = nil
			guess.UsageCapture.Reason = tc.priorReason
			guess.UsageCapture.CandidateCount = tc.priorCandidates
			_, err = store.SupplementUsage(run.Address, guess)
			require.NoError(t, err)

			fixture.options.Dependencies.DoctorEffects.SameSession = func(left, right *taskstate.AgentSession) (bool, error) {
				return left != nil && right != nil && *left == *right, nil
			}
			logsPruned := false
			withDoctorCapture(t, fixture, func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				require.Equal(t, "Expected launch name", opts.SessionName)
				if logsPruned {
					return doctorCapturedUsage("pi", guess.Session.ID, 180)
				}
				if tc.independentSessionID == "" {
					return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{
						Status: taskstate.UsageCaptureAmbiguous, Reason: "multiple_matching_pi_sessions", CandidateCount: 2,
					}}
				}
				return doctorCapturedUsage("pi", tc.independentSessionID, 180)
			})

			stdout, stderr := fixture.mustExecute("doctor", "--fix")
			assert.Empty(t, stderr)
			assert.Contains(t, stdout, tc.wantOutcome)
			loaded, err := store.Load("alpha", taskID)
			require.NoError(t, err)
			execution := loaded.Runs[0].Execution
			assert.Equal(t, guess.Session, execution.Session)
			assert.Equal(t, guess.Usage, execution.Usage)
			assert.Equal(t, tc.priorReason, execution.UsageCapture.Reason)
			if tc.wantRecovered {
				assert.Regexp(t, `cost_only\s+recovered`, stdout)
				require.NotNil(t, execution.UsageCost)
				assert.Equal(t, int64(1240), execution.UsageCost.AmountMicroUSD)
			} else {
				assert.Nil(t, execution.UsageCost)
			}
			if tc.pruneAfterFix {
				assert.Equal(t, guess.UsageCapture.Status, execution.UsageCapture.Status)
				assert.Equal(t, guess.UsageCapture.CandidateCount, execution.UsageCapture.CandidateCount)
				assert.Equal(t, 2, execution.SessionAmbiguityCount)
				logsPruned = true
				stdout, stderr = fixture.mustExecute("doctor", "--fix")
				assert.Empty(t, stderr)
				assert.Contains(t, stdout, "prior_pi_session_ambiguity_unresolved")
				assert.NotContains(t, stdout, "recovered")
				loaded, err = store.Load("alpha", taskID)
				require.NoError(t, err)
				assert.Equal(t, execution, loaded.Runs[0].Execution)
			}
		})
	}
}

func TestIntegrationWorkflowDoctorUsesObservedPiExitForDelayedRecovery(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	const taskID = "op-pi-retry"
	start := workflowTime("2026-07-07T10:00:00Z")
	failedExit := start.Add(5 * time.Second)
	freshStart, freshExit := start.Add(10*time.Second), start.Add(30*time.Second)
	resumedStart, resumedExit := start.Add(time.Minute), start.Add(2*time.Minute)
	costStart, costExit := start.Add(3*time.Minute), start.Add(4*time.Minute)
	store := workfixture.NewStoreWithClock(fixture.paths, clockSequence(start, freshStart, resumedStart, costStart, start.Add(5*time.Minute)))
	opts := doctorPiStartOptions(repoDir, "(op-pi-retry) Pi task")
	failed, err := store.SeedImplementation("alpha", taskID, opts)
	require.NoError(t, err)
	_, err = store.ObserveProcess(failed.Address, &workmodel.ExitedProcess{Code: fixtureExitCode(1), At: failedExit}, 0)
	require.NoError(t, err)
	fresh, err := store.SeedImplementation("alpha", taskID, opts)
	require.NoError(t, err)
	session := &taskstate.AgentSession{ID: "actual-launch", LogPath: "/fixture/sessions/actual-launch.jsonl"}
	logPruned := false
	fixture.options.Dependencies.DoctorEffects.SameSession = func(left, right *taskstate.AgentSession) (bool, error) {
		if logPruned {
			return false, fs.ErrNotExist
		}
		return left != nil && right != nil && *left == *right, nil
	}
	_, err = store.SupplementUsage(fresh.Address, taskstate.RecordRunUsageOptions{Session: session})
	require.NoError(t, err)
	_, err = store.ObserveProcess(fresh.Address, &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: freshExit}, 0)
	require.NoError(t, err)
	baseline := &taskstate.AgentUsage{InputTokens: 150, OutputTokens: 30, TotalTokens: 180}
	baselineCost := int64(1240)
	opts.Launch = &taskstate.AgentLaunch{
		Mode: taskstate.AgentLaunchResumed, SourceExecution: &fresh.Address,
		UsageBaseline: baseline, CostBaseline: &baselineCost,
	}
	resumed, err := store.SeedImplementation("alpha", taskID, opts)
	require.NoError(t, err)
	_, err = store.ObserveProcess(resumed.Address, &workmodel.ExitedProcess{Code: fixtureExitCode(1), At: resumedExit}, 0)
	require.NoError(t, err)
	costOnly, err := store.SeedImplementation("alpha", taskID, opts)
	require.NoError(t, err)
	_, err = store.ObserveProcess(costOnly.Address, &workmodel.ExitedProcess{Code: fixtureExitCode(1), At: costExit}, 0)
	require.NoError(t, err)
	known := doctorCapturedUsage("pi", session.ID, 10)
	known.UsageCost = nil
	known.UsageCapture.Reason = "matched_resumed_pi_session"
	_, err = store.SupplementUsage(costOnly.Address, known)
	require.NoError(t, err)
	interrupted, err := store.SeedImplementation("alpha", taskID, opts)
	require.NoError(t, err)
	_, err = store.ObserveProcess(interrupted.Address, &workmodel.InterruptedProcess{
		At: start.Add(6 * time.Minute), Reason: "supervisor lost",
	}, 0)
	require.NoError(t, err)

	sessionStart := freshStart.Add(time.Second)
	withDoctorCapture(t, fixture, func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		require.Equal(t, "pi", opts.Harness)
		switch opts.StartedAt {
		case start:
			require.Equal(t, failedExit, opts.ObservedExitAt)
			// The native reader's window excludes the only log from this attempt.
			require.True(t, sessionStart.After(opts.ObservedExitAt))
			return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "no_matching_pi_session"}}
		case freshStart:
			require.Equal(t, freshExit, opts.ObservedExitAt)
			result := doctorCapturedUsage("pi", session.ID, 180)
			result.Usage = baseline
			return result
		case resumedStart:
			require.Equal(t, resumedExit, opts.ObservedExitAt)
			require.Equal(t, session, opts.Launch.SourceSession)
			require.Equal(t, baseline, opts.Launch.UsageBaseline)
			require.Equal(t, &baselineCost, opts.Launch.CostBaseline)
			result := doctorCapturedUsage("pi", session.ID, 18)
			result.Usage = &taskstate.AgentUsage{InputTokens: 11, OutputTokens: 7, TotalTokens: 18}
			result.UsageCost = agentUsageCost(321)
			return result
		case costStart:
			require.Equal(t, costExit, opts.ObservedExitAt)
			require.Equal(t, session, opts.Launch.SourceSession)
			reason := "resumed_pi_session_usage_window_unsafe"
			if logPruned {
				reason = "read_resumed_session_failed: session log is unavailable"
			}
			return taskstate.RecordRunUsageOptions{Session: session, UsageCapture: taskstate.AgentUsageCapture{
				Status: taskstate.UsageCaptureUnknown, Reason: reason, CandidateCount: 1,
			}}
		default:
			require.Equal(t, interrupted.Execution.StartedAt, opts.StartedAt)
			require.True(t, opts.ObservedExitAt.IsZero(), "interruption time is not an observed exit")
			return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "pi_execution_window_unavailable"}}
		}
	})

	stdout, stderr := fixture.mustExecute("doctor", "--fix")
	assert.Empty(t, stderr)
	assert.Contains(t, stdout, "no_matching_pi_session")
	assert.Contains(t, stdout, "pi_execution_window_unavailable")
	assert.Regexp(t, `cost_only\s+unknown\s+resumed_pi_session_usage_window_unsafe`, stdout)
	assert.Contains(t, stdout, "recovered")
	loaded, err := store.Load("alpha", taskID)
	require.NoError(t, err)
	failure := loaded.Runs[0].Execution
	assert.Equal(t, taskstate.RunStatusFailed, failure.Status)
	assert.Nil(t, failure.Session)
	assert.Nil(t, failure.Usage)
	assert.Nil(t, failure.UsageCost)
	for i, want := range []struct {
		tokens int
		cost   int64
	}{{180, 1240}, {18, 321}} {
		execution := loaded.Runs[i+1].Execution
		assert.Equal(t, session, execution.Session)
		require.NotNil(t, execution.Usage)
		assert.Equal(t, want.tokens, execution.Usage.TotalTokens)
		require.NotNil(t, execution.UsageCost)
		assert.Equal(t, want.cost, execution.UsageCost.AmountMicroUSD)
	}
	missingCost := loaded.Runs[3].Execution
	assert.Equal(t, known.Session, missingCost.Session)
	assert.Equal(t, known.Usage, missingCost.Usage)
	assert.Nil(t, missingCost.UsageCost)
	unknown := loaded.Runs[4].Execution
	assert.Equal(t, taskstate.RunStatusInterrupted, unknown.Status)
	assert.Nil(t, unknown.Usage, "interruption time is not an observed exit")
	assert.Nil(t, unknown.UsageCost)

	logPruned = true
	stdout, stderr = fixture.mustExecute("doctor", "--fix")
	assert.Empty(t, stderr)
	assert.Regexp(t, `cost_only\s+unknown\s+read_resumed_session_failed`, stdout)
	loaded, err = store.Load("alpha", taskID)
	require.NoError(t, err)
	assert.Equal(t, missingCost, loaded.Runs[3].Execution)
}

func agentUsageCost(amount int64) *taskstate.AgentUsageCost {
	cost := agent.PiReportedUsageCost(amount)
	return &cost
}

func TestIntegrationWorkflowDoctorRecoversPiUsageWhenMatchedSessionHasNoReportedCost(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	paths := fixture.paths
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")

	store := workfixture.NewStoreWithClock(paths, clockSequence(
		time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC),
		time.Date(2026, 7, 7, 10, 2, 0, 0, time.UTC),
	))
	run, err := store.SeedImplementation("alpha", "op-pi-usage-no-cost", doctorPiStartOptions(
		repoDir,
		"(op-pi-usage-no-cost) Pi task",
	))
	must.NoError(err)
	_, err = seedFixtureExit(store, "alpha", "op-pi-usage-no-cost", run.Attempt, 0)
	must.NoError(err)

	capture := doctorCapturedUsage("pi", "pi-usage-no-cost", 180)
	capture.UsageCost = nil
	supplyDoctorUsage(t, fixture, "pi", repoDir, capture)

	stdout, stderr := fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "recovered")
	is.Contains(stdout, "pi-usage-no-cost")
	is.Contains(stdout, "180")
	is.NotContains(stdout, "matching_pi_session_has_no_reported_cost")

	loaded, err := store.Load("alpha", "op-pi-usage-no-cost")
	must.NoError(err)
	execution := loaded.Runs[0].Execution
	must.NotNil(execution.Session)
	must.NotNil(execution.Usage)
	is.Nil(execution.UsageCost)
	is.Equal("pi-usage-no-cost", execution.Session.ID)
	is.Equal("openai-codex/gpt-5.5", execution.Model)
	is.Equal(180, execution.Usage.TotalTokens)
	is.Equal(taskstate.UsageCaptureCaptured, execution.UsageCapture.Status)
}

func TestIntegrationWorkflowDoctorRecoversPiReviewerCostOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		storedID   string
		legacyZero *workmodel.Usage
		ambiguity  int
		wantReason string
	}{
		{name: "matched cost only"},
		{name: "historical placeholder zero", storedID: "review-cost-only", legacyZero: &workmodel.Usage{}},
		{name: "historical zero with reasoning", storedID: "review-cost-only", legacyZero: &workmodel.Usage{ReasoningOutputTokens: 8}},
		{name: "conflicting stored session", storedID: "different-session", wantReason: "pi_session_recovery_conflicts_with_recorded_session"},
		{name: "prior ambiguity", ambiguity: 2, wantReason: "prior_pi_session_ambiguity_unresolved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
			const taskID = "op-pi-review-cost"
			withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{taskWFTask(taskID, "Review cost", taskmodel.StatusInProgress, taskmodel.IssueTypeTask)}}})
			start := workflowTime("2026-07-07T10:00:00Z")
			snapshot := readerDeliveredHistory(t, "alpha", taskID, repo, "orpheus/"+taskID, start)
			w := &snapshot.Workflows[0]
			w.Phases[1].(*workmodel.ImplementationPhase).Execution.Harness = ""
			w.Phases = w.Phases[:3]
			step := w.Phases[2].(*workmodel.ReviewPhase).Steps[0].(*workmodel.AgentReviewStep)
			step.Execution.Harness, step.Execution.Command, step.Execution.Model = "pi", "pi", "openai-codex/gpt-5.5"
			step.Execution.Args = nil
			step.Execution.Process = &workmodel.ExitedProcess{At: start.Add(12 * time.Minute), Code: fixtureExitCode(1)}
			if tc.storedID != "" {
				step.Execution.Session = &workmodel.Session{ID: tc.storedID}
			}
			if tc.legacyZero != nil {
				step.Execution.Usage = tc.legacyZero
				step.Execution.Session.LogPath = "/fixture/sessions/review-cost-only.jsonl"
				step.Execution.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageCaptured, Reason: "matched_pi_session", CandidateCount: 1}
				fixture.options.Dependencies.DoctorEffects.SameSession = func(left, right *taskstate.AgentSession) (bool, error) {
					return left != nil && right != nil && *left == *right, nil
				}
			}
			step.Execution.SessionAmbiguityCount = tc.ambiguity
			saveReaderHistory(t, fixture, snapshot)

			capture := doctorCapturedUsage("pi", "review-cost-only", 0)
			capture.Usage = nil
			capture.UsageCost = agentUsageCost(0)
			capture.UsageCapture.Status = taskstate.UsageCaptureUnknown
			capture.UsageCapture.Reason = "matching_pi_session_has_no_assistant_usage"
			supplyDoctorUsage(t, fixture, "pi", repo, capture)
			store := workfixture.NewStore(fixture.paths)
			before, err := store.Load("alpha", taskID)
			require.NoError(t, err)
			original := *before.Reviews[0].Steps[0].Execution

			dryRun, _ := fixture.mustExecute("doctor")
			preview, err := store.Load("alpha", taskID)
			require.NoError(t, err)
			assert.Equal(t, original, *preview.Reviews[0].Steps[0].Execution)
			fixed, _ := fixture.mustExecute("doctor", "--fix")
			loaded, err := store.Load("alpha", taskID)
			require.NoError(t, err)
			if tc.wantReason == "" {
				assert.Contains(t, dryRun, "would_recover")
				assert.Contains(t, dryRun, "$0.000000")
				assert.Contains(t, fixed, "recovered")
				assert.Regexp(t, `(?m)^alpha[ \t]+op-pi-review-cost.*[ \t]-[ \t]+\$0\.000000[ \t]+/fixture/sessions/review-cost-only\.jsonl[ \t]*$`, fixed)
				original.UsageCost = capture.UsageCost
				if tc.legacyZero != nil {
					assert.Contains(t, fixed, "stored_pi_zero_usage_unverified")
					again, _ := fixture.mustExecute("doctor")
					assert.Regexp(t, `(?m)stored_pi_zero_usage_unverified.*-[ \t]+\$0\.000000[ \t]+-[ \t]*$`, again)
				}
				stats, _ := fixture.mustExecute("task", "stats", taskID)
				assert.Contains(t, stats, "Pi-reported estimated cost=$0.000000")
				assert.Regexp(t, `(?m)^review-agent\s+1\s+2m0s\s+0\s+0\s+0\s+0\s+0\s+\$0\.000000\s+1\s+0$`, stats)
			} else {
				assert.Contains(t, fixed, tc.wantReason)
				assert.NotContains(t, fixed, "$0.000000")
			}
			assert.Equal(t, original, *loaded.Reviews[0].Steps[0].Execution, "only the verified cost may change")
		})
	}
}

func TestIntegrationWorkflowDoctorShowsStoredZeroWhenOtherPiTelemetryIsMissing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		usage   *taskstate.AgentUsage
		cost    *taskstate.AgentUsageCost
		status  taskstate.UsageCaptureStatus
		reason  string
		wantRow string
	}{
		{
			name: "missing cost", usage: &taskstate.AgentUsage{}, status: taskstate.UsageCaptureCaptured,
			reason: agent.UsageCaptureReasonMeasuredPiZero, wantRow: `(?m)cost_only\s+unknown\s+matching_pi_session_has_no_reported_cost.*\b0[ \t]+-[ \t]+-[ \t]*$`,
		},
		{
			name: "missing tokens", cost: agentUsageCost(0), status: taskstate.UsageCaptureUnknown,
			reason: "matching_pi_session_has_no_assistant_usage", wantRow: `(?m)usage_missing\s+unknown\s+matching_pi_session_has_no_assistant_usage.*-[ \t]+\$0\.000000[ \t]+-[ \t]*$`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
			const taskID = "op-pi-partial"
			store := workfixture.NewStoreWithClock(fixture.paths, clockSequence(workflowTime("2026-07-07T10:00:00Z"), workflowTime("2026-07-07T10:02:00Z"), workflowTime("2026-07-07T10:03:00Z")))
			run, err := store.SeedImplementation("alpha", taskID, doctorPiStartOptions(repoDir, "Partial telemetry"))
			require.NoError(t, err)
			_, err = seedFixtureExit(store, "alpha", taskID, run.Attempt, 0)
			require.NoError(t, err)
			capture := doctorCapturedUsage("pi", "existing-pi-session", 180)
			capture.UsageCost = nil
			fixture.options.Dependencies.DoctorEffects.SameSession = func(left, right *taskstate.AgentSession) (bool, error) {
				return left != nil && right != nil && *left == *right, nil
			}
			_, err = store.SupplementUsage(run.Address, taskstate.RecordRunUsageOptions{
				Session: capture.Session, Usage: tc.usage, UsageCost: tc.cost, Model: capture.Model,
				UsageCapture: taskstate.AgentUsageCapture{Status: tc.status, Reason: tc.reason, CandidateCount: 1},
			})
			require.NoError(t, err)
			if tc.usage == nil {
				// These candidate values cannot be attached to this execution.
				capture.UsageCost = agentUsageCost(1240)
				capture.UsageCapture.Status = taskstate.UsageCaptureUnknown
				capture.UsageCapture.Reason = tc.reason
			}
			supplyDoctorUsage(t, fixture, "pi", repoDir, capture)

			stdout, stderr := fixture.mustExecute("doctor", "--fix")

			assert.Empty(t, stderr)
			assert.Regexp(t, tc.wantRow, stdout)
			assert.NotContains(t, stdout, "recovered")
			loaded, err := store.Load("alpha", taskID)
			require.NoError(t, err)
			execution := loaded.Runs[0].Execution
			assert.Equal(t, capture.Session, execution.Session)
			assert.Equal(t, tc.usage, execution.Usage)
			assert.Equal(t, tc.cost, execution.UsageCost)
		})
	}
}

func TestIntegrationWorkflowDoctorRecoversUsageForUnfinishedExecution(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	paths := fixture.paths
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")

	store := workfixture.NewStoreWithClock(paths, clockSequence(
		time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC),
	))
	_, err := store.SeedImplementation("alpha", "op-running", doctorCodexStartOptions(repoDir))
	must.NoError(err)

	supplyDoctorUsage(t, fixture, "codex", repoDir, doctorCapturedUsage("codex", "running-session", 42))

	stdout, stderr := fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "recovered")
	is.Contains(stdout, "running-session")
	is.NotContains(stdout, "execution_not_finished")

	loaded, err := store.Load("alpha", "op-running")
	must.NoError(err)
	must.NotNil(loaded.Runs[0].Execution.Session)
	must.NotNil(loaded.Runs[0].Execution.Usage)
	is.Equal("running-session", loaded.Runs[0].Execution.Session.ID)
	is.Equal(42, loaded.Runs[0].Execution.Usage.TotalTokens)
	is.Equal(taskstate.UsageCaptureCaptured, loaded.Runs[0].Execution.UsageCapture.Status)
}

func TestIntegrationWorkflowDoctorReportsAmbiguousAndNoMatchWithoutMutating(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	paths := fixture.paths
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")

	store := workfixture.NewStoreWithClock(paths, clockSequence(
		time.Date(2026, 7, 7, 11, 0, 0, 0, time.UTC),
		time.Date(2026, 7, 7, 11, 5, 0, 0, time.UTC),
		time.Date(2026, 7, 7, 12, 0, 0, 0, time.UTC),
		time.Date(2026, 7, 7, 12, 5, 0, 0, time.UTC),
	))
	ambiguousRun, err := store.SeedImplementation("alpha", "op-ambiguous", doctorCodexStartOptions(repoDir))
	must.NoError(err)
	_, err = seedFixtureExit(store, "alpha", "op-ambiguous", ambiguousRun.Attempt, 0)
	must.NoError(err)
	missingRun, err := store.SeedImplementation("alpha", "op-missing", doctorCodexStartOptions(repoDir))
	must.NoError(err)
	_, err = seedFixtureExit(store, "alpha", "op-missing", missingRun.Attempt, 0)
	must.NoError(err)

	withDoctorCapture(t, fixture, func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		require.Equal(t, "codex", opts.Harness)
		require.Equal(t, []string{repoDir}, opts.ExecutionDirs)
		if opts.StartedAt.Equal(ambiguousRun.Execution.StartedAt) {
			return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureAmbiguous, Reason: "multiple_matching_codex_sessions", CandidateCount: 2}}
		}
		require.Equal(t, missingRun.Execution.StartedAt, opts.StartedAt)
		return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "no_matching_codex_session"}}
	})

	stdout, stderr := fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "ambiguous")
	is.Contains(stdout, "multiple_matching_codex_sessions")
	is.Contains(stdout, "unknown")
	is.Contains(stdout, "no_matching_codex_session")

	ambiguousState, err := store.Load("alpha", "op-ambiguous")
	must.NoError(err)
	is.Nil(ambiguousState.Runs[0].Execution.Usage)
	missingState, err := store.Load("alpha", "op-missing")
	must.NoError(err)
	is.Nil(missingState.Runs[0].Execution.Usage)
}

func TestIntegrationWorkflowDoctorFixRetainsNewPiAmbiguityAfterLogPruning(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	piSessionDir := workflowDirectory(t)
	paths := fixture.paths
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")

	store := workfixture.NewStoreWithClock(paths, clockSequence(
		time.Date(2026, 7, 7, 11, 0, 0, 0, time.UTC),
		time.Date(2026, 7, 7, 11, 5, 0, 0, time.UTC),
	))
	run, err := store.SeedImplementation("alpha", "op-pi-ambiguous", implementation.Reservation{Context: &workmodel.WorkContext{Directory: repoDir, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
		Agent:    "pi-profile",
		Profile:  "pi-profile",
		Harness:  "pi",
		Command:  "pi",
		Branch:   "main",
		Worktree: repoDir,
	})
	must.NoError(err)
	_, err = store.ObserveProcess(run.Address, &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: workflowTime("2026-07-07T11:05:00Z")}, 0)
	must.NoError(err)

	ambiguous := taskstate.RecordRunUsageOptions{
		UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureAmbiguous, Reason: "multiple_matching_pi_sessions", CandidateCount: 2},
		Candidates: []taskstate.UsageCaptureCandidate{
			{SessionID: "pi-one", SessionName: "Pi one", StartedAt: workflowTime("2026-07-07T11:01:00Z"), StartOffsetMillis: 60000, CWD: repoDir, Model: "openai-codex/gpt-5.5", LogPath: doctorPiSessionLogPath(piSessionDir, repoDir, "pi-one")},
			{SessionID: "pi-two", SessionName: "Pi two", StartedAt: workflowTime("2026-07-07T11:02:00Z"), StartOffsetMillis: 120000, CWD: repoDir, Model: "openai-codex/gpt-5.5", LogPath: doctorPiSessionLogPath(piSessionDir, repoDir, "pi-two")},
		},
	}
	prior := taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "read_pi_sessions_failed"}
	_, err = store.SupplementUsage(run.Address, taskstate.RecordRunUsageOptions{UsageCapture: prior})
	must.NoError(err)
	logsPruned := false
	withDoctorCapture(t, fixture, func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		must.Equal("pi", opts.Harness)
		must.Equal([]string{repoDir}, opts.ExecutionDirs)
		if logsPruned {
			return doctorCapturedUsage("pi", "pi-two", 180)
		}
		return ambiguous
	})

	stdout, stderr := fixture.mustExecute("doctor")
	is.Empty(stderr)
	is.Contains(stdout, "ambiguous")
	is.Contains(stdout, "multiple_matching_pi_sessions")
	is.Contains(stdout, "CANDIDATE_DETAILS")
	is.Contains(stdout, "id=pi-one")
	is.Contains(stdout, "name=Pi one")
	is.Contains(stdout, "started=2026-07-07T11:01:00Z")
	is.Contains(stdout, "offset=1m0s")
	is.Contains(stdout, "cwd="+repoDir)
	is.Contains(stdout, "model=openai-codex/gpt-5.5")
	is.Contains(stdout, "log="+doctorPiSessionLogPath(piSessionDir, repoDir, "pi-one"))
	is.Contains(stdout, "id=pi-two")
	is.Contains(stdout, "name=Pi two")
	is.Contains(stdout, "started=2026-07-07T11:02:00Z")
	is.Contains(stdout, "offset=2m0s")
	is.Contains(stdout, "log="+doctorPiSessionLogPath(piSessionDir, repoDir, "pi-two"))

	loaded, err := store.Load("alpha", "op-pi-ambiguous")
	must.NoError(err)
	is.Equal(taskstate.UsageCaptureUnknown, loaded.Runs[0].Execution.UsageCapture.Status)
	is.Equal(prior.Reason, loaded.Runs[0].Execution.UsageCapture.Reason)

	stdout, stderr = fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "multiple_matching_pi_sessions")
	is.NotContains(stdout, "recovered")
	loaded, err = store.Load("alpha", "op-pi-ambiguous")
	must.NoError(err)
	firstFix := loaded.Runs[0].Execution
	is.Nil(firstFix.Session)
	is.Nil(firstFix.Usage)
	is.Nil(firstFix.UsageCost)
	is.Empty(firstFix.ObservedModel)
	is.Equal(taskstate.UsageCaptureAmbiguous, firstFix.UsageCapture.Status)
	is.Equal(2, firstFix.UsageCapture.CandidateCount)

	logsPruned = true
	stdout, stderr = fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "ambiguous")
	is.Contains(stdout, "prior_pi_session_ambiguity_unresolved")
	is.NotContains(stdout, "recovered")

	loaded, err = store.Load("alpha", "op-pi-ambiguous")
	must.NoError(err)
	is.Equal(firstFix, loaded.Runs[0].Execution)
}

func TestIntegrationWorkflowDoctorRecoversSyncConflictTerminalUsage(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	paths := fixture.paths
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repoDir: {tasks: []taskmodel.Task{{ID: "op-sync", Title: "Sync conflict", Status: taskmodel.StatusInProgress, IssueType: taskmodel.IssueTypeTask}}}})

	store := workfixture.NewStore(paths)
	snapshot := readerDeliveredHistory(t, "alpha", "op-sync", repoDir, "orpheus/op-sync", workflowTime("2026-07-07T09:00:00Z"))
	w := &snapshot.Workflows[0]
	w.Phases[1].(*workmodel.ImplementationPhase).Execution.Harness = "raw"
	w.Phases[2].(*workmodel.ReviewPhase).Steps[0].(*workmodel.AgentReviewStep).Execution.Harness = "raw"
	codexStart, piStart := workflowTime("2026-07-07T10:00:00Z"), workflowTime("2026-07-07T11:00:00Z")
	w.Phases[4].(*workmodel.ExternalReviewPhase).BranchSyncs = []workmodel.BranchSync{
		{StartedAt: codexStart, Checkpoint: workmodel.BranchSyncCheckpoint{LocalHead: "fixture-output", RemoteHead: "fixture-output", MergeSource: "destination-head"}, ConflictResolution: &workmodel.ConflictResolution{Files: []string{"conflict.txt"}, Execution: workmodel.AgentExecution{Profile: "sync-codex", Harness: "codex", Command: "codex", Args: []string{"exec", "resolve"}, SessionName: "sync-conflict-op-sync", StartedAt: codexStart, Process: &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: codexStart.Add(5 * time.Minute)}}}, LocalCommit: &workmodel.BranchSyncCommit{Head: "codex-merge", ObservedAt: codexStart.Add(5 * time.Minute)}, Push: &workmodel.BranchSyncPush{ObservedAt: codexStart.Add(6 * time.Minute)}},
		{StartedAt: piStart, Checkpoint: workmodel.BranchSyncCheckpoint{LocalHead: "codex-merge", RemoteHead: "codex-merge", MergeSource: "destination-head"}, ConflictResolution: &workmodel.ConflictResolution{Files: []string{"conflict.txt"}, Execution: workmodel.AgentExecution{Profile: "sync-pi", Harness: "pi", Command: "pi", Args: []string{"--model", "openai-codex/gpt-5.5"}, SessionName: "sync-conflict-op-sync-pi", StartedAt: piStart, Process: &workmodel.ExitedProcess{Code: fixtureExitCode(1), At: piStart.Add(5 * time.Minute)}}}, Rollback: &workmodel.BranchSyncRollback{ObservedAt: piStart.Add(6 * time.Minute), Reason: "Synthetic native resolver failed"}},
	}
	saveReaderHistory(t, fixture, snapshot)

	withDoctorCapture(t, fixture, func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		require.Equal(t, []string{repoDir}, opts.ExecutionDirs)
		if opts.Harness == "codex" {
			require.Equal(t, codexStart, opts.StartedAt)
			captured := doctorCapturedUsage("codex", "sync-codex-session", 165)
			captured.Usage = &taskstate.AgentUsage{InputTokens: 120, CachedInputTokens: 20, OutputTokens: 45, ReasoningOutputTokens: 4, TotalTokens: 165}
			return captured
		}
		require.Equal(t, "pi", opts.Harness)
		require.Equal(t, piStart, opts.StartedAt)
		return doctorCapturedUsage("pi", "sync-pi-session", 180)
	})

	dryRunStdout, dryRunStderr := fixture.mustExecute("doctor")
	is.Empty(dryRunStderr)
	is.Contains(dryRunStdout, "sync-conflict-resolution")
	is.Contains(dryRunStdout, "would_recover")
	is.Contains(dryRunStdout, "sync-codex-session")
	is.Contains(dryRunStdout, "sync-pi-session")

	loaded, err := store.Load("alpha", "op-sync")
	must.NoError(err)
	loaded.Events = resolverEvents(loaded.Events)
	must.Len(loaded.Events, 4)
	is.Nil(loaded.Events[1].Execution.Usage)
	is.Nil(loaded.Events[3].Execution.Usage)

	beforeEvents := loaded.Events
	stdout, stderr := fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "recovered")
	is.Contains(stdout, "sync-conflict-resolution")

	loaded, err = store.Load("alpha", "op-sync")
	must.NoError(err)
	loaded.Events = resolverEvents(loaded.Events)
	must.Len(loaded.Events, 4)
	is.Equal(taskstate.EventSyncConflictStarted, loaded.Events[0].Type)
	is.Equal(taskstate.EventSyncConflictFinished, loaded.Events[1].Type)
	is.Equal(taskstate.EventSyncConflictStarted, loaded.Events[2].Type)
	is.Equal(taskstate.EventSyncConflictFailed, loaded.Events[3].Type)
	is.Equal(beforeEvents[1].At, loaded.Events[1].At)
	is.Equal(beforeEvents[3].Error, loaded.Events[3].Error)
	is.Equal(loaded.Events[1].Execution.Usage, loaded.Events[0].Execution.Usage, "derived start and terminal views share the owning execution facts, not journal snapshots")
	is.Equal(loaded.Events[3].Execution.Usage, loaded.Events[2].Execution.Usage)

	codexExecution := loaded.Events[1].Execution
	must.NotNil(codexExecution.Session)
	must.NotNil(codexExecution.Usage)
	is.Equal("sync-codex-session", codexExecution.Session.ID)
	is.Equal("gpt-5", codexExecution.Model)
	is.Equal(165, codexExecution.Usage.TotalTokens)
	is.Equal(taskstate.UsageCaptureCaptured, codexExecution.UsageCapture.Status)

	piExecution := loaded.Events[3].Execution
	must.NotNil(piExecution.Session)
	must.NotNil(piExecution.Usage)
	must.NotNil(piExecution.UsageCost)
	is.Equal("sync-pi-session", piExecution.Session.ID)
	is.Equal("openai-codex/gpt-5.5", piExecution.Model)
	is.Equal(180, piExecution.Usage.TotalTokens)
	is.Equal(int64(1240), piExecution.UsageCost.AmountMicroUSD)
	is.Equal(taskstate.UsageCaptureCaptured, piExecution.UsageCapture.Status)

	secondStdout, secondStderr := fixture.mustExecute("doctor")
	is.Empty(secondStderr)
	is.NotContains(secondStdout, "sync-codex-session")
	is.NotContains(secondStdout, "sync-pi-session")

	statsOut, statsErr := fixture.mustExecute("task", "stats", "op-sync")
	is.Empty(statsErr)
	is.Contains(statsOut, "sync-conflict-resolution")
	is.Contains(statsOut, "total=165")
	is.Contains(statsOut, "total=180")
	is.Regexp(`(?m)^sync-conflict-resolution\s+2\s+10m0s\s+345\s+270\s+40\s+75\s+9\s+\$0\.001818\s+0\s+0$`, statsOut)
}

func TestIntegrationWorkflowDoctorRetainsAmbiguityOnHistoricalDirectSync(t *testing.T) {
	fixture := newCommandWorkflow(t)
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	const taskID = "op-direct-sync-usage"
	start := workflowTime("2026-07-07T09:00:00Z")
	snapshot := readerDeliveredHistory(t, "alpha", taskID, repoDir, "orpheus/"+taskID, start)
	w := &snapshot.Workflows[0]
	w.Phases[1].(*workmodel.ImplementationPhase).Execution.Harness = "raw"
	w.Phases[2].(*workmodel.ReviewPhase).Steps[0].(*workmodel.AgentReviewStep).Execution.Harness = "raw"
	owner := w.Phases[3].(*workmodel.PublicationPhase)
	owner.Target, owner.Delivery = &workmodel.DirectMergeTarget{}, nil
	owner.Consent = nil
	w.Phases = w.Phases[:4]
	require.NoError(t, snapshot.AuthorizePublication(0, workmodel.PublicationRef{Phase: 3}, start.Add(14*time.Minute), "Authorize direct publication"))
	testutil.SeedDirectCheckpoints(owner, "public-commit", "")
	owner.Integration = nil
	owner.DirectSync.Result = &workmodel.CodeIdentity{Commit: "sync-result", Tree: "synced-tree"}
	owner.DirectSync.ConflictFiles = []string{"conflict.txt"}
	owner.DirectSync.Execution = &workmodel.AgentExecution{
		Harness: "pi", Command: "pi", StartedAt: start.Add(20 * time.Minute),
		Process:      &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: start.Add(21 * time.Minute)},
		UsageCapture: workmodel.UsageCapture{Status: workmodel.UsageUnknown, Reason: "read_pi_sessions_failed"},
	}
	w.Phases = append(w.Phases, &workmodel.PublicationPhase{
		Review: owner.Review, Destination: owner.Destination, Target: &workmodel.DirectMergeTarget{},
		PreparedFrom: &workmodel.PublicationRef{Phase: 3}, SyncFrom: &workmodel.PublicationRef{Phase: 3},
		Input:      workmodel.PublicationInput{Code: workmodel.CodeOutput{CodeIdentity: *owner.DirectSync.Result, RetainedRef: "refs/heads/orpheus/" + taskID}, Provenance: workmodel.InputSynchronized},
		Comparison: workmodel.PublicationComparison{Relationship: "public history continuation"},
	})
	saveReaderHistory(t, fixture, snapshot)
	store := workfixture.NewStore(fixture.paths)
	before, err := store.Load("alpha", taskID)
	require.NoError(t, err)
	supplyDoctorUsage(t, fixture, "pi", repoDir, taskstate.RecordRunUsageOptions{
		UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureAmbiguous, Reason: "multiple_matching_pi_sessions", CandidateCount: 2},
	})

	stdout, stderr := fixture.mustExecute("doctor", "--fix")
	assert.Empty(t, stderr)
	assert.Contains(t, stdout, "sync-conflict-resolution")
	assert.Contains(t, stdout, "multiple_matching_pi_sessions")
	assert.NotContains(t, stdout, "recovered")
	loaded, err := store.Load("alpha", taskID)
	require.NoError(t, err)
	want := before.Work.Workflows[0].Phases
	old := want[3].(*workmodel.PublicationPhase).DirectSync.Execution
	newExecution := loaded.Work.Workflows[0].Phases[3].(*workmodel.PublicationPhase).DirectSync.Execution
	assert.Equal(t, workmodel.UsageAmbiguous, newExecution.UsageCapture.Status)
	assert.Equal(t, "multiple_matching_pi_sessions", newExecution.UsageCapture.Reason)
	assert.Equal(t, 2, newExecution.UsageCapture.CandidateCount)
	old.UsageCapture = newExecution.UsageCapture
	assert.Equal(t, want, loaded.Work.Workflows[0].Phases, "only the historical resolver diagnostic changes")
}

func TestIntegrationWorkflowDoctorUsesRecordedSyncExecutionDirectory(t *testing.T) {
	for _, tc := range []struct {
		name          string
		harness       string
		logInWorktree bool
	}{
		{name: "Codex prefers recorded directory over source metadata", harness: "codex", logInWorktree: true},
		{name: "Pi recovers from recorded directory", harness: "pi", logInWorktree: true},
		{name: "Pi rejects repository root log", harness: "pi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testDoctorSyncExecutionDirectory(t, tc.harness, tc.logInWorktree)
		})
	}
}

func testDoctorSyncExecutionDirectory(t *testing.T, harness string, logInWorktree bool) {
	t.Helper()
	fixture := newCommandWorkflow(t)
	is := assert.New(t)
	must := require.New(t)

	paths := fixture.paths
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")

	targetWorktree := filepath.Join(workflowDirectory(t), "target-worktree")
	eventWorktree := filepath.Join(workflowDirectory(t), "event-worktree")

	startedAt := workflowTime("2026-07-07T10:00:00Z")
	store := workfixture.NewStore(paths)
	snapshot := readerDeliveredHistory(t, "alpha", "op-sync-priority", eventWorktree, "orpheus/op-sync-priority", workflowTime("2026-07-07T09:00:00Z"))
	w := &snapshot.Workflows[0]
	w.Phases[1].(*workmodel.ImplementationPhase).Execution.Harness = "raw"
	w.Phases[2].(*workmodel.ReviewPhase).Steps[0].(*workmodel.AgentReviewStep).Execution.Harness = "raw"
	w.Phases[4].(*workmodel.ExternalReviewPhase).BranchSyncs = []workmodel.BranchSync{{StartedAt: startedAt, Checkpoint: workmodel.BranchSyncCheckpoint{LocalHead: "fixture-output", RemoteHead: "fixture-output", MergeSource: "destination-head"}, ConflictResolution: &workmodel.ConflictResolution{Files: []string{"conflict.txt"}, Execution: workmodel.AgentExecution{Profile: "sync-resolver", Harness: harness, Command: harness, SessionName: "sync-conflict-op-sync-priority", StartedAt: startedAt, Process: &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: startedAt.Add(5 * time.Minute)}}}, LocalCommit: &workmodel.BranchSyncCommit{Head: "sync-output", ObservedAt: startedAt.Add(5 * time.Minute)}, Push: &workmodel.BranchSyncPush{ObservedAt: startedAt.Add(6 * time.Minute)}}}
	saveReaderHistory(t, fixture, snapshot)
	withWorkflowSources(t, fixture, map[string]taskSourceResult{ownershipAuthoringRepo().Path: {tasks: []taskmodel.Task{{ID: "op-sync-priority", IssueType: taskmodel.IssueTypeTask, Status: taskmodel.StatusInProgress, Metadata: taskmodel.Metadata{taskmodel.MetadataWorktree: targetWorktree}}}}})

	logDir, sessionID := repoDir, "wrong-root-session"
	if logInWorktree {
		logDir, sessionID = eventWorktree, "recorded-worktree-session"
	}
	withDoctorCapture(t, fixture, func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		must.Equal(harness, opts.Harness)
		for _, dir := range opts.ExecutionDirs {
			if dir == logDir {
				return doctorCapturedUsage(harness, sessionID, 111)
			}
		}
		return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{
			Status: taskstate.UsageCaptureUnknown, Reason: "no_matching_" + harness + "_session",
		}}
	})

	stdout, stderr := fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "sync-conflict-resolution")
	is.NotContains(stdout, "wrong-root-session")

	loaded, err := store.Load("alpha", "op-sync-priority")
	must.NoError(err)
	loaded.Events = resolverEvents(loaded.Events)
	must.Len(loaded.Events, 2)
	syncEvent := loaded.Events[1]
	is.Equal(taskstate.EventSyncConflictFinished, syncEvent.Type)
	execution := syncEvent.Execution
	must.NotNil(execution)
	is.Equal(eventWorktree, syncEvent.Worktree)
	if !logInWorktree {
		is.Contains(stdout, "no_matching_pi_session")
		is.NotContains(stdout, "recovered")
		is.Nil(execution.Session)
		is.Nil(execution.Usage)
		is.Nil(execution.UsageCost)
		return
	}
	is.Contains(stdout, "recorded-worktree-session")
	must.NotNil(execution.Session)
	must.NotNil(execution.Usage)
	is.Equal("recorded-worktree-session", execution.Session.ID)
	is.Equal(111, execution.Usage.TotalTokens)
}

func TestIntegrationWorkflowDoctorTraversesAllRegisteredRepos(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	paths := fixture.paths
	root := workflowDirectory(t)
	alphaDir := filepath.Join(root, "alpha")
	betaDir := filepath.Join(root, "beta")

	must.NoError(registry.NewStore(paths).Save(registry.Registry{Repos: []registry.Repo{
		{ID: "alpha", Name: "Alpha", Path: alphaDir, BeadsMode: registry.BeadsModeLocal, BeadsPrefix: "op"},
		{ID: "beta", Name: "Beta", Path: betaDir, BeadsMode: registry.BeadsModeLocal, BeadsPrefix: "bt"},
	}}))

	store := workfixture.NewStoreWithClock(paths, clockSequence(
		time.Date(2026, 7, 7, 13, 0, 0, 0, time.UTC),
		time.Date(2026, 7, 7, 13, 5, 0, 0, time.UTC),
		time.Date(2026, 7, 7, 14, 0, 0, 0, time.UTC),
		time.Date(2026, 7, 7, 14, 5, 0, 0, time.UTC),
	))
	alphaRun, err := store.SeedImplementation("alpha", "op-1", doctorCodexStartOptions(alphaDir))
	must.NoError(err)
	_, err = seedFixtureExit(store, "alpha", "op-1", alphaRun.Attempt, 0)
	must.NoError(err)
	betaRun, err := store.SeedImplementation("beta", "bt-1", doctorCodexStartOptions(betaDir))
	must.NoError(err)
	_, err = seedFixtureExit(store, "beta", "bt-1", betaRun.Attempt, 0)
	must.NoError(err)

	withDoctorCapture(t, fixture, func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		require.Equal(t, "codex", opts.Harness)
		if opts.StartedAt.Equal(alphaRun.Execution.StartedAt) {
			require.Equal(t, []string{alphaDir}, opts.ExecutionDirs)
			return doctorCapturedUsage("codex", "alpha-session", 20)
		}
		require.Equal(t, betaRun.Execution.StartedAt, opts.StartedAt)
		require.Equal(t, []string{betaDir}, opts.ExecutionDirs)
		return doctorCapturedUsage("codex", "beta-session", 30)
	})

	stdout, stderr := fixture.mustExecute("doctor")
	is.Empty(stderr)
	is.Contains(stdout, "alpha")
	is.Contains(stdout, "op-1")
	is.Contains(stdout, "alpha-session")
	is.Contains(stdout, "beta")
	is.Contains(stdout, "bt-1")
	is.Contains(stdout, "beta-session")
}

func doctorCodexStartOptions(worktree string) implementation.Reservation {
	return implementation.Reservation{Context: &workmodel.WorkContext{Directory: worktree, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
		Agent:    "codex-profile",
		Profile:  "codex-profile",
		Harness:  "codex",
		Command:  "codex",
		Args:     []string{"exec"},
		Branch:   "main",
		Worktree: worktree,
	}
}

func doctorPiStartOptions(worktree string, sessionName string) implementation.Reservation {
	return implementation.Reservation{Context: &workmodel.WorkContext{Directory: worktree, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
		Agent:       "pi-profile",
		Profile:     "pi-profile",
		Harness:     "pi",
		Command:     "pi",
		SessionName: sessionName,
		Branch:      "main",
		Worktree:    worktree,
	}
}
