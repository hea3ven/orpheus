//go:build workflow

package cli_test

import (
	"encoding/json"
	"io/fs"
	"path/filepath"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/registry"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workfixture"
	implementation "github.com/hea3ven/orpheus/internal/workflow/implementation"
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
	storedCost := &workmodel.UsageCost{Kind: workmodel.UsageCostKindEstimatedAPIEquivalent, Currency: "USD", AmountMicroUSD: 42, Pricing: &workmodel.UsagePricing{Provider: "openai", Model: "gpt-5", ServiceTier: "standard", Source: "old pricing snapshot"}}
	snapshot.Workflows[0].Phases[1].(*workmodel.ImplementationPhase).Execution.Cost = storedCost
	review := &snapshot.Workflows[0].Phases[2].(*workmodel.ReviewPhase).Steps[0].(*workmodel.AgentReviewStep).Execution
	review.Model, review.ObservedModel = "gpt-5.5", "gpt-5.5"
	review.Args = []string{"exec", "--model", "gpt-5.5", "Review"}
	review.Session = &workmodel.Session{ID: "review-session", LogPath: "/fixture/sessions/review-session.jsonl"}
	saveReaderHistory(t, fixture, snapshot)

	fixture.options.Dependencies.DoctorEffects.SameSession = func(left, right *taskstate.AgentSession) (bool, error) {
		return *left == *right, nil
	}
	reviewLogSession := "other-review-session"
	var runTiming *workmodel.ExecutionTiming
	withDoctorCapture(t, fixture, func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		require.Equal(t, "codex", opts.Harness)
		require.Equal(t, []string{repoDir}, opts.ExecutionDirs)
		switch opts.StartedAt.Format("15:04") {
		case "10:00":
			result := doctorCapturedUsage("codex", "run-session", 190)
			result.Timing = runTiming
			return result
		case "10:10":
			result := doctorCapturedUsage("codex", reviewLogSession, 2_050)
			result.Model = "gpt-5.5"
			result.Usage = &taskstate.AgentUsage{InputTokens: 2_000, CachedInputTokens: 1_024, OutputTokens: 50, TotalTokens: 2_050}
			result.UsageCost = &taskstate.AgentUsageCost{
				Kind:           workmodel.UsageCostKindEstimatedAPIEquivalent,
				Currency:       "USD",
				AmountMicroUSD: 6_892,
				Pricing:        &taskstate.AgentUsagePricing{Provider: "openai", Model: "gpt-5.5", ServiceTier: "standard", Source: "capture fixture"},
			}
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
	is.Contains(stdout, "session_recovery_conflicts_with_recorded_session")
	is.Contains(stdout, "$0.000042")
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
	is.Contains(stdout, "session_recovery_conflicts_with_recorded_session")

	loaded, err = store.Load("alpha", "op-1")
	must.NoError(err)
	must.NotNil(loaded.Runs[0].Execution.Session)
	must.NotNil(loaded.Runs[0].Execution.Usage)
	is.Equal("run-session", loaded.Runs[0].Execution.Session.ID)
	is.NotEmpty(loaded.Runs[0].Execution.Session.LogPath)
	is.Equal("gpt-5", loaded.Runs[0].Execution.Model)
	is.Equal(190, loaded.Runs[0].Execution.Usage.TotalTokens)
	recoveredCost := loaded.Runs[0].Execution.UsageCost
	must.NotNil(recoveredCost)
	must.NotNil(recoveredCost.Pricing)
	is.Equal(int64(42), recoveredCost.AmountMicroUSD)
	is.Equal("old pricing snapshot", recoveredCost.Pricing.Source)
	is.Equal(taskstate.UsageCaptureCaptured, loaded.Runs[0].Execution.UsageCapture.Status)
	is.Equal(originalReview, loaded.Reviews[0].Steps[0].Execution, "conflicting session recovery must not change any review facts")

	beforeTiming := loaded.Runs[0].Execution
	runTiming = &workmodel.ExecutionTiming{WorkingMillis: 35000, ToolMillis: 8500}
	reviewLogSession = "review-session"
	stdout, stderr = fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Regexp(`timing_only\s+recovered\s+session_timing_available`, stdout)
	is.Contains(stdout, "recovered")
	is.Contains(stdout, "review-session")
	loaded, err = store.Load("alpha", "op-1")
	must.NoError(err)
	beforeTiming.Timing = runTiming
	is.Equal(beforeTiming, loaded.Runs[0].Execution, "repair only missing timing, retaining stored cost and capture provenance")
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
	is.Regexp(`2m0s\s+35s\s+26\.5s\s+8\.5s`, statsOut)
	is.Contains(statsOut, "total=190")
	is.Contains(statsOut, "total=2050")
	is.Contains(statsOut, "UNKNOWN_USAGE")
	is.Contains(statsOut, "combined")
}

func TestIntegrationWorkflowDoctorRecalculatesCompleteUsageOnClosedTask(t *testing.T) {
	t.Parallel()
	f := newCommandWorkflow(t)
	repo := registerWorkflowRepo(t, f, "alpha", "Alpha", "op")
	const id = "op-closed"
	withWorkflowSources(t, f, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{
		taskWFTask(id, "Closed", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-07T10:30:00Z")),
	}}})
	start := workflowTime("2026-07-07T10:00:00Z")
	snapshot := readerDeliveredHistory(t, "alpha", id, repo, "main", start)
	w := &snapshot.Workflows[0]
	at := start.Add(30 * time.Minute)
	w.LastPhase().(*workmodel.ExternalReviewPhase).Outcome = &workmodel.PROutcome{State: workmodel.PRMerged, ObservedAt: at}
	w.Phases = append(w.Phases, &workmodel.FinalizationPhase{ClosureIntentAt: &at, Closure: &workmodel.TaskClosure{At: at, Reason: taskstate.CloseReasonPRMerged}})
	run := &w.Phases[1].(*workmodel.ImplementationPhase).Execution
	review := &w.Phases[2].(*workmodel.ReviewPhase).Steps[0].(*workmodel.AgentReviewStep).Execution
	for name, execution := range map[string]*workmodel.AgentExecution{"run": run, "review": review} {
		execution.Session = &workmodel.Session{ID: name, LogPath: "/fixture/sessions/" + name + ".jsonl"}
		execution.ObservedModel = "gpt-5"
		execution.Timing = &workmodel.ExecutionTiming{WorkingMillis: 60000}
		execution.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageCaptured, Reason: "original", CapturedAt: &at}
		execution.Usage = &workmodel.Usage{InputTokens: 10, TotalTokens: 10}
		execution.Cost = &workmodel.UsageCost{Kind: workmodel.UsageCostKindEstimatedAPIEquivalent, Currency: "USD", AmountMicroUSD: 42, Source: "obsolete"}
	}
	saveReaderHistory(t, f, snapshot)
	store := workfixture.NewStore(f.paths)
	before, err := store.Load("alpha", id)
	require.NoError(t, err)
	rejectDoctorCapture(t, f)
	f.mustExecute("doctor", "--fix")

	f.options.Dependencies.DoctorEffects.SameSession = func(left, right *taskstate.AgentSession) (bool, error) {
		return *left == *right, nil
	}
	withDoctorCapture(t, f, func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		if opts.StartedAt.Equal(start) {
			require.Equal(t, run.Session.LogPath, opts.SessionPath)
			return doctorCapturedUsage("codex", "run", 120)
		}
		require.Equal(t, review.Session.LogPath, opts.SessionPath)
		observed := doctorCapturedUsage("codex", "review", 230)
		observed.UsageCost, observed.UsageCostUnknownReason = nil, agent.UsageCostUnknownPricingMetadataMissing
		return observed
	})
	preview, _ := f.mustExecute("doctor", "--recalculate-usage")
	assert.Contains(t, preview, "would_recover")
	assert.Contains(t, preview, "120")
	assert.Contains(t, preview, "$0.000099")
	assert.Contains(t, preview, "230")
	assert.Contains(t, preview, agent.UsageCostUnknownPricingMetadataMissing)
	assert.NotContains(t, preview, "$0.000042")
	afterPreview, err := store.Load("alpha", id)
	require.NoError(t, err)
	assert.Equal(t, before, afterPreview)

	fixed, _ := f.mustExecute("doctor", "--recalculate-usage", "--fix")
	assert.Contains(t, fixed, "recovered")
	after, err := store.Load("alpha", id)
	require.NoError(t, err)
	assert.Equal(t, 120, after.Runs[0].Execution.Usage.TotalTokens)
	assert.Equal(t, int64(99), after.Runs[0].Execution.UsageCost.AmountMicroUSD)
	assert.Equal(t, "capture fixture", after.Runs[0].Execution.UsageCost.Pricing.Source)
	assert.Equal(t, 230, after.Reviews[0].Steps[0].Execution.Usage.TotalTokens)
	assert.Nil(t, after.Reviews[0].Steps[0].Execution.UsageCost)
	assert.Equal(t, before.Runs[0].Execution.Session, after.Runs[0].Execution.Session)
	assert.Equal(t, before.Runs[0].Execution.UsageCapture, after.Runs[0].Execution.UsageCapture)
	assert.Equal(t, before.Work.Workflows[0].Phases[3:], after.Work.Workflows[0].Phases[3:])

	stats, _ := f.mustExecute("task", "stats", id)
	assert.Contains(t, stats, "total=120")
	assert.Contains(t, stats, "total=230")
	assert.Contains(t, stats, "unknown: cost was not recorded")
	aggregate, _ := f.mustExecute("task", "stats", "--group", "day", "--view", "consumption", "--from", "2026-07-07", "--to", "2026-07-07", "--detail")
	assert.Regexp(t, `(?m)^2026-07-07\s+1\s+350\s+350\s+<\$0\.01\*\s+-$`, aggregate)
	assert.Contains(t, aggregate, "$0.000099 partial")
	assert.Contains(t, aggregate, "0/1")
}

func TestIntegrationWorkflowDoctorBoundsInterruptedSharedSessionWithUpperBoundAt(t *testing.T) {
	t.Parallel()
	fixture := newCommandWorkflow(t)
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	const taskID = "op-codex-resume"
	start := workflowTime("2026-07-07T10:00:00Z")
	resumedAt, laterAt := start.Add(2*time.Minute), start.Add(4*time.Minute)
	store := workfixture.NewStoreWithClock(fixture.paths, clockSequence(start, resumedAt, laterAt))
	opts := doctorCodexStartOptions(repoDir)
	fresh, err := store.SeedImplementation("alpha", taskID, opts)
	require.NoError(t, err)
	session := &taskstate.AgentSession{ID: "codex-shared", LogPath: "/fixture/codex/sessions/codex-shared.jsonl"}
	_, err = store.SupplementUsage(fresh.Address, taskstate.RecordRunUsageOptions{Session: session})
	require.NoError(t, err)
	_, err = store.ObserveProcess(fresh.Address, &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: start.Add(75 * time.Second)}, 0)
	require.NoError(t, err)

	opts.Launch = &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchResumed, SourceExecution: &fresh.Address}
	opts.Model = "gpt-5"
	opts.Args = []string{"exec", "resume", "--model", "gpt-5", session.ID, "Repair"}
	resumed, err := store.SeedImplementation("alpha", taskID, opts)
	require.NoError(t, err)
	_, err = store.ObserveProcess(resumed.Address, &workmodel.InterruptedProcess{At: start.Add(3 * time.Minute), Reason: "supervisor lost"}, 0)
	require.NoError(t, err)

	later, err := store.SeedImplementation("alpha", taskID, opts)
	require.NoError(t, err)
	_, err = store.ObserveProcess(later.Address, &workmodel.ExitedProcess{Code: fixtureExitCode(1), At: start.Add(5 * time.Minute)}, 0)
	require.NoError(t, err)

	fixture.options.Dependencies.DoctorEffects.SameSession = func(left, right *taskstate.AgentSession) (bool, error) {
		return left != nil && right != nil && *left == *right, nil
	}
	wantTokens := &taskstate.AgentUsage{InputTokens: 100, CachedInputTokens: 80, OutputTokens: 10, TotalTokens: 110}
	wantCost := &taskstate.AgentUsageCost{
		Kind:           workmodel.UsageCostKindEstimatedAPIEquivalent,
		Currency:       "USD",
		AmountMicroUSD: 135,
		Pricing:        &taskstate.AgentUsagePricing{Provider: "openai", Model: "gpt-5", ServiceTier: "standard", Source: "capture fixture"},
	}
	checkedInterruptedRun := false
	withDoctorCapture(t, fixture, func(got agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		if !got.StartedAt.Equal(resumedAt) {
			return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "no_matching_codex_session"}}
		}
		checkedInterruptedRun = true
		require.Equal(t, "codex", got.Harness)
		require.Equal(t, []string{repoDir}, got.ExecutionDirs)
		require.True(t, got.ObservedExitAt.IsZero(), "interruption is not an observed exit")
		require.Equal(t, laterAt, got.UpperBoundAt, "interrupted shared session must be bounded by the next resumed start")
		require.NotNil(t, got.Launch)
		assert.Equal(t, taskstate.AgentLaunchResumed, got.Launch.Mode)
		assert.Equal(t, &fresh.Address, got.Launch.SourceExecution)
		assert.Equal(t, session, got.Launch.SourceSession)
		return taskstate.RecordRunUsageOptions{
			Session:      session,
			Model:        "gpt-5",
			Usage:        wantTokens,
			UsageCost:    wantCost,
			UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_resumed_codex_session", CandidateCount: 1},
		}
	})

	stdout, stderr := fixture.mustExecute("doctor", "--fix")

	assert.Empty(t, stderr)
	assert.True(t, checkedInterruptedRun, "doctor must capture usage for the interrupted launch")
	assert.Contains(t, stdout, "matched_resumed_codex_session")
	loaded, err := store.Load("alpha", taskID)
	require.NoError(t, err)
	require.Len(t, loaded.Runs, 3)
	assert.Nil(t, loaded.Runs[0].Execution.Usage, "unresolved observation must not mutate the fresh launch")
	execution := loaded.Runs[1].Execution
	assert.Equal(t, taskstate.RunStatusInterrupted, execution.Status)
	assert.Equal(t, session, execution.Session)
	assert.Equal(t, wantTokens, execution.Usage)
	require.NotNil(t, execution.UsageCost)
	assert.Equal(t, int64(135), execution.UsageCost.AmountMicroUSD)
	assert.Equal(t, taskstate.UsageCaptureCaptured, execution.UsageCapture.Status)
}

func TestIntegrationWorkflowDoctorFallsBackToStoredCodexCostEstimationWhenLogAbsent(t *testing.T) {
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
		{"gpt-5", &workmodel.Usage{TotalTokens: 100}},
		{"unknown-model", &workmodel.Usage{InputTokens: 200, OutputTokens: 50, TotalTokens: 250}},
	} {
		review.Steps = append(review.Steps, &workmodel.AgentReviewStep{Execution: workmodel.AgentExecution{
			Harness: "codex", Command: "codex", Model: candidate.model, Args: []string{"exec", "--model", candidate.model, "Review"},
			StartedAt: start.Add(13 * time.Minute), Process: &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: start.Add(14 * time.Minute)},
			Usage: candidate.usage,
		}})
	}
	w.Phases[4].(*workmodel.ExternalReviewPhase).BranchSyncs = []workmodel.BranchSync{{
		StartedAt:  start.Add(20 * time.Minute),
		Checkpoint: workmodel.BranchSyncCheckpoint{LocalHead: "fixture-output", RemoteHead: "fixture-output", MergeSource: "destination-head"},
		ConflictResolution: &workmodel.ConflictResolution{
			Files: []string{"conflict.txt"},
			Execution: workmodel.AgentExecution{
				Harness: "codex", Model: "gpt-5", Command: "codex",
				StartedAt: start.Add(20 * time.Minute),
				Process:   &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: start.Add(21 * time.Minute)},
				Usage:     usage,
			},
		},
		LocalCommit: &workmodel.BranchSyncCommit{Head: "sync-output", ObservedAt: start.Add(22 * time.Minute)},
		Push:        &workmodel.BranchSyncPush{ObservedAt: start.Add(23 * time.Minute)},
	}}
	saveReaderHistory(t, fixture, snapshot)

	before, err := store.Load("alpha", "op-stored-cost")
	must.NoError(err)

	// Read-time task stats never estimates missing costs before doctor --fix persists them.
	statsBefore, _ := fixture.mustExecute("task", "stats", "op-stored-cost")
	is.NotContains(statsBefore, "estimated API-equivalent cost=")

	withDoctorCapture(t, fixture, func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		return taskstate.RecordRunUsageOptions{
			UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "no_matching_codex_session"},
		}
	})

	recalculated, _ := fixture.mustExecute("doctor", "--recalculate-usage", "--fix")
	is.Contains(recalculated, "no_matching_codex_session")
	unchanged, err := store.Load("alpha", "op-stored-cost")
	must.NoError(err)
	is.Equal(before, unchanged, "recalculation must not estimate from stored tokens without a matching log")

	stdout, stderr := fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "recovered")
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

	totalOnly := loaded.Reviews[0].Steps[2].Execution
	is.Nil(totalOnly.UsageCost, "total-only stored usage without input/output breakdown must remain unpriced")
	is.Equal(beforeReview.Steps[2].Execution, totalOnly)

	unknownModel := loaded.Reviews[0].Steps[3].Execution
	is.Nil(unknownModel.UsageCost, "unknown model must remain unpriced")
	is.Equal(beforeReview.Steps[3].Execution, unknownModel)

	statsAfter, _ := fixture.mustExecute("task", "stats", "op-stored-cost")
	is.Contains(statsAfter, "estimated API-equivalent cost=$0.006892 kind=estimated_api_equivalent pricing=openai/gpt-5.5/standard")
	is.Contains(statsAfter, "estimated API-equivalent cost=$0.003500 kind=estimated_api_equivalent pricing=openai/gpt-6-astra/standard")

	for _, event := range loaded.Events {
		if event.Type == taskstate.EventSyncConflictFinished {
			must.NotNil(event.Execution)
			assertDoctorCodexCostSnapshot(t, event.Execution.UsageCost)
			return
		}
	}
	t.Fatal("missing finished sync-conflict execution")
}

func assertDoctorCodexCostSnapshot(t *testing.T, cost *taskstate.AgentUsageCost) {
	t.Helper()
	must := require.New(t)
	must.NotNil(cost)
	must.NotNil(cost.Pricing)
	must.Equal(workmodel.UsageCostKindEstimatedAPIEquivalent, cost.Kind)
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

	// After reset, attempt 1 in the new checkout must not take ownership of
	// the old log. The capture seam above requires the original directory.
	history, err := store.Workflows.Load("alpha", "op-legacy")
	must.NoError(err)
	current := testutil.ReviewableWork("alpha", "op-legacy", workflowDirectory(t), "main").Workflows[0]
	current.Phases[1].(*workmodel.ImplementationPhase).Execution.Harness = "raw"
	history.Workflows = append(history.Workflows, current)
	saveReaderHistory(t, fixture, history)
	fixture.mustExecute("doctor", "--recalculate-usage", "--fix")
	updated, err := store.Load("alpha", "op-legacy")
	must.NoError(err)
	is.Equal(42, updated.Runs[0].Execution.Usage.TotalTokens)
	is.Equal(current, updated.Work.Workflows[1])
}

func TestIntegrationWorkflowDoctorPreviewsAndPersistsMeasuredPiZero(t *testing.T) {
	f := newCommandWorkflow(t)
	repo := registerWorkflowRepo(t, f, "alpha", "Alpha", "op")
	store := workfixture.NewStoreWithClock(f.paths, func() time.Time { return workflowTime("2026-07-07T10:00:00Z") })
	const id = "op-pi"
	run, err := store.SeedImplementation("alpha", id, doctorPiStartOptions(repo, "Pi task"))
	require.NoError(t, err)
	_, err = seedFixtureExit(store, "alpha", id, run.Attempt, 0)
	require.NoError(t, err)
	capture := doctorCapturedUsage("pi", "pi-session", 0)
	capture.Usage, capture.UsageCost = &taskstate.AgentUsage{}, piReportedCost(0)
	capture.UsageCapture.Reason = "matched_pi_session"
	supplyDoctorUsage(t, f, "pi", repo, capture)
	before, err := store.Load("alpha", id)
	require.NoError(t, err)

	preview, _ := f.mustExecute("doctor")
	assert.Contains(t, preview, "would_recover")
	assert.Regexp(t, `openai-codex/gpt-5\.5\s+0\s+\$0\.000000\s`, preview)
	afterPreview, err := store.Load("alpha", id)
	require.NoError(t, err)
	assert.Equal(t, before, afterPreview)

	fixed, _ := f.mustExecute("doctor", "--fix")
	assert.Contains(t, fixed, "recovered")
	assert.Contains(t, fixed, "pi-session")
	assert.Regexp(t, `openai-codex/gpt-5\.5\s+0\s+\$0\.000000\s`, fixed)
	after, err := store.Load("alpha", id)
	require.NoError(t, err)
	got := after.Runs[0].Execution
	assert.Equal(t, capture.Session, got.Session)
	assert.Equal(t, capture.Model, got.Model)
	assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
	assert.Equal(t, "matched_pi_session", got.UsageCapture.Reason)
	assert.Equal(t, &taskstate.AgentUsage{}, got.Usage)
	assert.Equal(t, piReportedCost(0), got.UsageCost)

	// A later probe can supply timing alone. Do not recalculate already
	// captured zero measurements or change the launch/session provenance.
	f.options.Dependencies.DoctorEffects.SameSession = func(left, right *taskstate.AgentSession) (bool, error) {
		return *left == *right, nil
	}
	unresolved, _ := f.mustExecute("doctor", "--fix")
	assert.Regexp(t, `timing_only\s+unknown\s+session_timing_unavailable`, unresolved)
	reprobe := doctorCapturedUsage("pi", "pi-session", 180)
	reprobe.Timing = &workmodel.ExecutionTiming{}
	supplyDoctorUsage(t, f, "pi", repo, reprobe)
	preview, _ = f.mustExecute("doctor")
	assert.Regexp(t, `timing_only\s+would_recover.*\s0s\s+0s\s+0s\s+pi-session`, preview)
	fixed, _ = f.mustExecute("doctor", "--fix")
	assert.Regexp(t, `timing_only\s+recovered`, fixed)
	reloaded, err := store.Load("alpha", id)
	require.NoError(t, err)
	got.Timing = &workmodel.ExecutionTiming{}
	assert.Equal(t, got, reloaded.Runs[0].Execution)
	rejectDoctorCapture(t, f)
	f.mustExecute("doctor")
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
	opts.Launch = &taskstate.AgentLaunch{
		Mode: taskstate.AgentLaunchResumed, SourceExecution: &fresh.Address,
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
			require.True(t, sessionStart.After(opts.ObservedExitAt))
			return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "no_matching_pi_session"}}
		case freshStart:
			require.Equal(t, freshExit, opts.ObservedExitAt)
			result := doctorCapturedUsage("pi", session.ID, 180)
			result.Usage = &taskstate.AgentUsage{InputTokens: 150, OutputTokens: 30, TotalTokens: 180}
			return result
		case resumedStart:
			require.Equal(t, resumedExit, opts.ObservedExitAt)
			require.Equal(t, session, opts.Launch.SourceSession)
			result := doctorCapturedUsage("pi", session.ID, 18)
			result.Usage = &taskstate.AgentUsage{InputTokens: 11, OutputTokens: 7, TotalTokens: 18}
			result.UsageCost = piReportedCost(321)
			return result
		case costStart:
			require.Equal(t, costExit, opts.ObservedExitAt)
			require.Equal(t, session, opts.Launch.SourceSession)
			reason := "matching_pi_session_has_no_assistant_usage"
			if logPruned {
				reason = "read_pi_session_failed: session log is unavailable"
			}
			return taskstate.RecordRunUsageOptions{Session: session, UsageCapture: taskstate.AgentUsageCapture{
				Status: taskstate.UsageCaptureUnknown, Reason: reason, CandidateCount: 1,
			}}
		default:
			require.Equal(t, interrupted.Execution.StartedAt, opts.StartedAt)
			require.True(t, opts.ObservedExitAt.IsZero(), "interruption time is not an observed exit")
			return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "no_matching_pi_session"}}
		}
	})

	stdout, stderr := fixture.mustExecute("doctor", "--fix")
	assert.Empty(t, stderr)
	assert.Contains(t, stdout, "no_matching_pi_session")
	assert.Regexp(t, `cost_and_timing\s+unknown\s+matching_pi_session_has_no_assistant_usage`, stdout)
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
	assert.Nil(t, unknown.Usage)
	assert.Nil(t, unknown.UsageCost)

	logPruned = true
	stdout, stderr = fixture.mustExecute("doctor", "--fix")
	assert.Empty(t, stderr)
	assert.Regexp(t, `cost_and_timing\s+unknown\s+read_pi_session_failed`, stdout)
	loaded, err = store.Load("alpha", taskID)
	require.NoError(t, err)
	assert.Equal(t, missingCost, loaded.Runs[3].Execution)
}

func TestIntegrationWorkflowDoctorRecoversPiReviewerCostOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		storedID   string
		wantReason string
	}{
		{name: "matched cost only"},
		{name: "conflicting stored session", storedID: "different-session", wantReason: "session_recovery_conflicts_with_recorded_session"},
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
			saveReaderHistory(t, fixture, snapshot)

			capture := doctorCapturedUsage("pi", "review-cost-only", 0)
			capture.Usage = nil
			capture.UsageCost = piReportedCost(0)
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
				stats, _ := fixture.mustExecute("task", "stats", taskID)
				assert.Contains(t, stats, "Pi-reported estimated cost=$0.000000")
				assert.Regexp(t, `(?m)^review-agent\s+1\s+2m0s\s+-\s+-\s+-\s+1/1\s+0/1\s+0\s+0\s+0\s+0\s+0\s+\$0\.000000\s+1\s+0$`, stats)
			} else {
				assert.Contains(t, fixed, tc.wantReason)
				assert.NotContains(t, fixed, "$0.000000")
			}
			assert.Equal(t, original, *loaded.Reviews[0].Steps[0].Execution, "only the verified cost may change")
		})
	}

	t.Run("timing alone still requires session agreement", func(t *testing.T) {
		for _, agrees := range []bool{false, true} {
			name := "conflicting"
			if agrees {
				name = "matching"
			}
			t.Run(name, func(t *testing.T) {
				fixture := newCommandWorkflow(t)
				repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
				const taskID = "op-pi-timing-only"
				withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{taskWFTask(taskID, "Timing only", taskmodel.StatusInProgress, taskmodel.IssueTypeTask)}}})
				start := workflowTime("2026-07-07T10:00:00Z")
				snapshot := readerDeliveredHistory(t, "alpha", taskID, repo, "orpheus/"+taskID, start)
				w := &snapshot.Workflows[0]
				w.Phases[1].(*workmodel.ImplementationPhase).Execution.Harness = ""
				w.Phases = w.Phases[:3]
				step := w.Phases[2].(*workmodel.ReviewPhase).Steps[0].(*workmodel.AgentReviewStep)
				step.Execution.Harness, step.Execution.Command, step.Execution.Model = "pi", "pi", "openai-codex/gpt-5.5"
				step.Execution.Args = nil
				step.Execution.Process = &workmodel.ExitedProcess{At: start.Add(12 * time.Minute), Code: fixtureExitCode(0)}
				step.Execution.Session = &workmodel.Session{ID: "recorded", LogPath: "/fixture/sessions/recorded.jsonl"}
				step.Execution.Usage = &workmodel.Usage{TotalTokens: 180}
				step.Execution.Cost = &workmodel.UsageCost{Kind: agent.PiReportedUsageCost(1240).Kind, Currency: "USD", AmountMicroUSD: 1240}
				step.Execution.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageCaptured, Reason: "matched_pi_session", CandidateCount: 1}
				step.Execution.Timing = nil
				saveReaderHistory(t, fixture, snapshot)

				probeSession := &taskstate.AgentSession{ID: "recorded", LogPath: "/fixture/sessions/recorded.jsonl"}
				if !agrees {
					probeSession = &taskstate.AgentSession{ID: "different", LogPath: "/fixture/sessions/different.jsonl"}
				}
				probe := taskstate.RecordRunUsageOptions{
					Session:      probeSession,
					Timing:       &workmodel.ExecutionTiming{WorkingMillis: 1000, ToolMillis: 100},
					UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "pi_session_token_usage_incomplete"},
				}
				supplyDoctorUsage(t, fixture, "pi", repo, probe)
				store := workfixture.NewStore(fixture.paths)
				before, err := store.Load("alpha", taskID)
				require.NoError(t, err)
				original := *before.Reviews[0].Steps[0].Execution

				fixed, _ := fixture.mustExecute("doctor", "--fix")
				loaded, err := store.Load("alpha", taskID)
				require.NoError(t, err)
				got := loaded.Reviews[0].Steps[0].Execution
				if !agrees {
					assert.Contains(t, fixed, "session_recovery_conflicts_with_recorded_session")
					assert.Equal(t, original, *got, "conflicting timing probe must leave stored execution unchanged")
					return
				}
				assert.Contains(t, fixed, "recovered")
				original.Timing = probe.Timing
				assert.Equal(t, original, *got, "only missing timing may be supplemented")
			})
		}
	})

	t.Run("fills only missing session ID without overwriting existing telemetry", func(t *testing.T) {
		fixture := newCommandWorkflow(t)
		repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
		const taskID = "op-pi-fill-missing"
		withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{taskWFTask(taskID, "Fill missing", taskmodel.StatusInProgress, taskmodel.IssueTypeTask)}}})
		start := workflowTime("2026-07-07T10:00:00Z")
		snapshot := readerDeliveredHistory(t, "alpha", taskID, repo, "orpheus/"+taskID, start)
		w := &snapshot.Workflows[0]
		w.Phases[1].(*workmodel.ImplementationPhase).Execution.Harness = ""
		w.Phases = w.Phases[:3]
		step := w.Phases[2].(*workmodel.ReviewPhase).Steps[0].(*workmodel.AgentReviewStep)
		step.Execution.Harness, step.Execution.Command, step.Execution.Model = "pi", "pi", "openai-codex/gpt-5.5"
		step.Execution.ObservedModel = "stored-model"
		step.Execution.Args = nil
		step.Execution.Process = &workmodel.ExitedProcess{At: start.Add(12 * time.Minute), Code: fixtureExitCode(0)}
		step.Execution.Session = &workmodel.Session{LogPath: "/fixture/sessions/recorded-alias.jsonl"}
		step.Execution.Usage = &workmodel.Usage{InputTokens: 1, TotalTokens: 1}
		step.Execution.Cost = &workmodel.UsageCost{Kind: agent.PiReportedUsageCost(1).Kind, Currency: "USD", AmountMicroUSD: 1}
		step.Execution.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageCaptured, Reason: "original-capture", CandidateCount: 1}
		step.Execution.Timing = nil
		saveReaderHistory(t, fixture, snapshot)

		observed := doctorCapturedUsage("pi", "observed", 180)
		observed.Model = "observed-model"
		observed.UsageCost = piReportedCost(1240)
		observed.Timing = &workmodel.ExecutionTiming{WorkingMillis: 500}
		fixture.options.Dependencies.DoctorEffects.SameSession = func(a, b *taskstate.AgentSession) (bool, error) {
			return a != nil && b != nil && a.LogPath == "/fixture/sessions/recorded-alias.jsonl" && b.LogPath == observed.Session.LogPath, nil
		}
		supplyDoctorUsage(t, fixture, "pi", repo, observed)

		fixed, _ := fixture.mustExecute("doctor", "--fix")
		assert.Contains(t, fixed, "recovered")
		loaded, err := workfixture.NewStore(fixture.paths).Load("alpha", taskID)
		require.NoError(t, err)
		got := loaded.Reviews[0].Steps[0].Execution
		assert.Equal(t, &taskstate.AgentSession{ID: "observed", LogPath: "/fixture/sessions/recorded-alias.jsonl"}, got.Session)
		assert.Equal(t, "stored-model", got.ObservedModel)
		assert.Equal(t, 1, got.Usage.TotalTokens)
		assert.Equal(t, int64(1), got.UsageCost.AmountMicroUSD)
		assert.Equal(t, observed.Timing, got.Timing)
	})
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
			reason: "matched_pi_session", wantRow: `(?m)cost_and_timing\s+unknown\s+pi_reported_cost_not_captured.*\b0[ \t]+-[ \t]+-[ \t]*$`,
		},
		{
			name: "missing tokens", cost: piReportedCost(0), status: taskstate.UsageCaptureUnknown,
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
				capture.UsageCost = piReportedCost(1240)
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
	opts := doctorCodexStartOptions(repoDir)
	opts.SupervisorPID = 10
	run, err := store.SeedImplementation("alpha", "op-running", opts)
	must.NoError(err)
	_, err = store.CheckpointPID(run.Address, 11)
	must.NoError(err)

	supplyDoctorUsage(t, fixture, "codex", repoDir, doctorCapturedUsage("codex", "running-session", 42))
	before, err := store.Load("alpha", "op-running")
	must.NoError(err)
	must.Equal(taskstate.RunStatusRunning, before.Runs[0].Status)
	fixture.options.Dependencies.ProcessProbe = func(int) (agentexec.ProcessLiveness, error) { return agentexec.ProcessLive, nil }
	stdout, stderr := fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "running-session")
	live, err := store.Load("alpha", "op-running")
	must.NoError(err)
	is.Equal(taskstate.RunStatusRunning, live.Runs[0].Status)
	must.NotNil(live.Runs[0].Execution.Usage)
	is.Equal(42, live.Runs[0].Execution.Usage.TotalTokens)

	fixture.options.Dependencies.ProcessProbe = func(int) (agentexec.ProcessLiveness, error) { return agentexec.ProcessAbsent, nil }
	preview, _ := fixture.mustExecute("doctor")
	is.Regexp(`op-running\s+1\s+recoverable`, preview)
	is.Contains(preview, "No lingering closed-task worktrees found.")
	unchanged, err := store.Load("alpha", "op-running")
	must.NoError(err)
	is.Equal(live, unchanged)

	stdout, stderr = fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Regexp(`op-running\s+1\s+interrupted`, stdout)
	is.Contains(stdout, "No lingering closed-task worktrees found.")
	is.NotContains(stdout, "execution_not_finished")

	loaded, err := store.Load("alpha", "op-running")
	must.NoError(err)
	must.NotNil(loaded.Runs[0].Execution.Session)
	must.NotNil(loaded.Runs[0].Execution.Usage)
	is.Equal(taskstate.RunStatusInterrupted, loaded.Runs[0].Status)
	is.Equal("running-session", loaded.Runs[0].Execution.Session.ID)
	is.Equal(42, loaded.Runs[0].Execution.Usage.TotalTokens)
	is.Equal(taskstate.UsageCaptureCaptured, loaded.Runs[0].Execution.UsageCapture.Status)
}

func TestIntegrationWorkflowDoctorRepairsInterruptedReviewerAndRecoversItsCost(t *testing.T) {
	f := newCommandWorkflow(t)
	repo := registerWorkflowRepo(t, f, "alpha", "Alpha", "op")
	const id = "op-review"
	snapshot := readerDeliveredHistory(t, "alpha", id, repo, "task-branch", workflowTime("2026-07-07T10:00:00Z"))
	w := snapshot.ActiveWorkflow()
	w.Phases = w.Phases[:3]
	execution := &w.LastPhase().(*workmodel.ReviewPhase).Steps[0].(*workmodel.AgentReviewStep).Execution
	execution.SupervisorPID, execution.ChildPID = 10, 11
	execution.Process = &workmodel.RunningProcess{}
	execution.Session = &workmodel.Session{ID: "review-session"}
	execution.Usage = &workmodel.Usage{InputTokens: 100, TotalTokens: 100}
	execution.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageCaptured}
	saveReaderHistory(t, f, snapshot)
	store := taskstate.NewStore(f.paths)
	before, err := store.Load("alpha", id)
	require.NoError(t, err)

	preview, _ := f.mustExecute("doctor")
	assert.Regexp(t, `op-review\s+1\s+ai-review\s+recoverable`, preview)
	unchanged, err := store.Load("alpha", id)
	require.NoError(t, err)
	assert.Equal(t, before, unchanged)

	fixed, _ := f.mustExecute("doctor", "--fix")
	assert.Regexp(t, `op-review\s+1\s+ai-review\s+interrupted`, fixed)
	assert.Regexp(t, `op-review\s+review-agent\s+1\s+ai-review\s+\S+\s+recovered`, fixed)
	after, err := store.Load("alpha", id)
	require.NoError(t, err)
	latest, ok := taskstate.LatestReview(after)
	require.True(t, ok)
	assert.Equal(t, taskstate.ReviewStatusFailed, latest.Status)
	assert.True(t, taskstate.ReviewExecutionInterrupted(latest))
	require.NotNil(t, latest.Steps[0].Execution.UsageCost)
	assert.Positive(t, latest.Steps[0].Execution.UsageCost.AmountMicroUSD)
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

func TestIntegrationWorkflowDoctorReportsPiAmbiguityCandidatesWithoutMutating(t *testing.T) {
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
	before, err := store.Load("alpha", "op-pi-ambiguous")
	must.NoError(err)
	supplyDoctorUsage(t, fixture, "pi", repoDir, ambiguous)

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

	stdout, stderr = fixture.mustExecute("doctor", "--fix")
	is.Empty(stderr)
	is.Contains(stdout, "multiple_matching_pi_sessions")
	is.NotContains(stdout, "recovered")
	loaded, err := store.Load("alpha", "op-pi-ambiguous")
	must.NoError(err)
	got := loaded.Runs[0].Execution
	is.Nil(got.Session)
	is.Nil(got.Usage)
	is.Nil(got.UsageCost)
	is.Empty(got.ObservedModel)
	is.Equal(before.Runs[0].Execution, got, "ambiguity must not mutate persisted execution facts")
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
			captured.UsageCost = &taskstate.AgentUsageCost{
				Kind:           workmodel.UsageCostKindEstimatedAPIEquivalent,
				Currency:       "USD",
				AmountMicroUSD: 578,
				Pricing:        &taskstate.AgentUsagePricing{Provider: "openai", Model: "gpt-5", ServiceTier: "standard", Source: "capture fixture"},
			}
			return captured
		}
		require.Equal(t, "pi", opts.Harness)
		require.Equal(t, piStart, opts.StartedAt)
		captured := doctorCapturedUsage("pi", "sync-pi-session", 180)
		captured.Timing = &workmodel.ExecutionTiming{WorkingMillis: 60500, ToolMillis: 500}
		return captured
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
	is.Regexp(`ELAPSED\s+WORKING\s+AGENT\s+TOOL\s+ELAPSED_COVERAGE\s+TIMING_COVERAGE`, statsOut)
	is.Regexp(`5m0s\s+1m0\.5s\s+1m0s\s+500ms\s+failed`, statsOut)
	is.Regexp(`(?m)^combined\s+4\s+\S+\s+1m0\.5s\s+1m0s\s+500ms\s+4/4\s+1/4\s`, statsOut)
	is.Regexp(`(?m)^sync-conflict-resolution\s+2\s+10m0s\s+1m0\.5s\s+1m0s\s+500ms\s+2/2\s+1/2\s+345\s+270\s+40\s+75\s+9\s+\$0\.001818\s+0\s+0$`, statsOut)
}

func TestIntegrationWorkflowDoctorRecalculatesHistoricalDirectSyncOnlyWithMatchingTokens(t *testing.T) {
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
	w.Phases = w.Phases[:4]
	testutil.SeedDirectCheckpoints(owner, workmodel.Destination{Remote: "origin", Branch: "main", Commit: "dest-1"}, start.Add(14*time.Minute), "public-commit", "")
	owner.Integrations = nil
	owner.DirectSyncs[0].Result = &workmodel.CodeIdentity{Commit: "sync-result-1", Tree: "synced-tree-1"}
	owner.DirectSyncs[0].ConflictFiles = []string{"conflict.txt"}
	owner.DirectSyncs[0].Execution = &workmodel.AgentExecution{
		Harness: "pi", Command: "pi", StartedAt: start.Add(20 * time.Minute),
		Process:      &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: start.Add(21 * time.Minute)},
		Usage:        &workmodel.Usage{TotalTokens: 17},
		UsageCapture: workmodel.UsageCapture{Status: workmodel.UsageCaptured, Reason: "matched_pi_session", CandidateCount: 1},
	}
	owner.DirectSyncs = append(owner.DirectSyncs, workmodel.DirectPublicationSync{
		StartedAt:     start.Add(25 * time.Minute),
		Source:        *owner.DirectSyncs[0].Result,
		Destination:   workmodel.Destination{Remote: "origin", Branch: "main", Commit: "dest-2"},
		Result:        &workmodel.CodeIdentity{Commit: "sync-result-2", Tree: "synced-tree-2"},
		ConflictFiles: []string{"conflict.txt"},
		Execution: &workmodel.AgentExecution{
			Harness: "pi", Command: "pi", StartedAt: start.Add(25 * time.Minute),
			Process: &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: start.Add(26 * time.Minute)},
		},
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
	assert.Equal(t, before.Work.Workflows[0].Phases, loaded.Work.Workflows[0].Phases, "ambiguity must not mutate historical direct-sync state")

	measuredFirst := doctorCapturedUsage("pi", "direct-1", 180)
	measuredSecond := doctorCapturedUsage("pi", "direct-2", 240)
	withDoctorCapture(t, fixture, func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		require.Equal(t, "pi", opts.Harness)
		require.Equal(t, []string{repoDir}, opts.ExecutionDirs)
		if opts.StartedAt.Equal(start.Add(20 * time.Minute)) {
			return measuredFirst
		}
		require.Equal(t, start.Add(25*time.Minute), opts.StartedAt)
		return measuredSecond
	})
	fixture.mustExecute("doctor", "--recalculate-usage", "--fix")
	updated, err := store.Load("alpha", taskID)
	require.NoError(t, err)
	pub := updated.Work.Workflows[0].Phases[3].(*workmodel.PublicationPhase)
	require.Len(t, pub.DirectSyncs, 2)
	assert.Equal(t, int64(180), pub.DirectSyncs[0].Execution.Usage.TotalTokens)
	assert.Equal(t, int64(1240), pub.DirectSyncs[0].Execution.Cost.AmountMicroUSD)
	assert.Equal(t, "direct-1", pub.DirectSyncs[0].Execution.Session.ID)
	assert.Equal(t, int64(240), pub.DirectSyncs[1].Execution.Usage.TotalTokens)
	assert.Equal(t, "direct-2", pub.DirectSyncs[1].Execution.Session.ID)

	fixture.options.Dependencies.DoctorEffects.SameSession = func(left, right *taskstate.AgentSession) (bool, error) {
		return *left == *right, nil
	}
	for reason, observation := range map[string]taskstate.RecordRunUsageOptions{
		"multiple_matching_pi_sessions":                    {UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureAmbiguous, Reason: "multiple_matching_pi_sessions", CandidateCount: 2}},
		"read_pi_session_failed":                           {UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "read_pi_session_failed"}},
		"missing_total":                                    {Session: measuredFirst.Session, UsageCost: piReportedCost(777), UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "missing_total"}},
		"session_recovery_conflicts_with_recorded_session": doctorCapturedUsage("pi", "other", 999),
	} {
		withDoctorCapture(t, fixture, func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			if reason == "missing_total" && opts.StartedAt.Equal(start.Add(25*time.Minute)) {
				return taskstate.RecordRunUsageOptions{Session: measuredSecond.Session, UsageCost: piReportedCost(777), UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "missing_total"}}
			}
			return observation
		})
		output, _ := fixture.mustExecute("doctor", "--recalculate-usage", "--fix")
		assert.Contains(t, output, reason)
		unchanged, err := store.Load("alpha", taskID)
		require.NoError(t, err)
		assert.Equal(t, updated, unchanged, reason)
	}
}

func TestIntegrationWorkflowDoctorUsesRecordedSyncExecutionDirectory(t *testing.T) {
	for _, tc := range []struct {
		name          string
		harness       string
		logInWorktree bool
		recalculate   bool
	}{
		{name: "Codex recalculation rejects repository root log", harness: "codex", recalculate: true},
		{name: "Codex prefers recorded directory over source metadata", harness: "codex", logInWorktree: true},
		{name: "Pi recovers from recorded directory", harness: "pi", logInWorktree: true},
		{name: "Pi rejects repository root log", harness: "pi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testDoctorSyncExecutionDirectory(t, tc.harness, tc.logInWorktree, tc.recalculate)
		})
	}
}

func testDoctorSyncExecutionDirectory(t *testing.T, harness string, logInWorktree, recalculate bool) {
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
	args := []string{"doctor", "--fix"}
	if recalculate {
		args = append(args, "--recalculate-usage")
		resolver := &w.Phases[4].(*workmodel.ExternalReviewPhase).BranchSyncs[0].ConflictResolution.Execution
		resolver.Usage = &workmodel.Usage{TotalTokens: 17}
		resolver.Cost = &workmodel.UsageCost{Kind: workmodel.UsageCostKindEstimatedAPIEquivalent, Currency: "USD", AmountMicroUSD: 42}
		resolver.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageCaptured}
	}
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

	stdout, stderr := fixture.mustExecute(args...)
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
		is.Contains(stdout, "no_matching_"+harness+"_session")
		is.NotContains(stdout, "recovered")
		is.Nil(execution.Session)
		is.Equal(w.Phases[4], loaded.Work.Workflows[0].Phases[4], "a miss must preserve the resolver and its measurements")
		if recalculate {
			ordinary, _ := fixture.mustExecute("doctor")
			is.Contains(ordinary, "wrong-root-session", "ordinary Codex recovery still tries the repository root")
		}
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

func TestIntegrationWorkflowDoctorRecoversAntigravitySessionsAndProtectsConflicts(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repoDir: {tasks: []taskmodel.Task{
		taskWFTask("op-1", "Antigravity feature", taskmodel.StatusInProgress, taskmodel.IssueTypeTask),
		taskWFTask("op-2", "Antigravity fallback", taskmodel.StatusInProgress, taskmodel.IssueTypeTask),
		taskWFTask("op-3", "Antigravity mixed unpriced", taskmodel.StatusInProgress, taskmodel.IssueTypeTask),
		taskWFTask("op-4", "Antigravity mixed providers", taskmodel.StatusInProgress, taskmodel.IssueTypeTask),
	}}})
	fixture.seedAntigravityExecutions("alpha", "op-1", repoDir, antigravityExecutionSeed{
		implementationName:      "Implementing op-1 Feature",
		reviewName:              "Reviewing op-1 Feature",
		recordedReviewSessionID: "recorded-review-session",
		syncConflictName:        "sync-conflict-op-1",
	})
	captures := map[string]taskstate.RecordRunUsageOptions{
		"Implementing op-1 Feature": antigravityMatchedSessionUsage("impl-conv", false),
		"Reviewing op-1 Feature":    antigravityMatchedSessionUsage("other-review-conv", false),
		"sync-conflict-op-1":        antigravityAmbiguousSessionUsage("sync-conflict-op-1", repoDir, "sync-conv-1", "sync-conv-2"),
	}
	fixture.supplyAntigravityDoctorCaptures(repoDir, captures)

	store := workfixture.NewStore(fixture.paths)
	before, err := store.Load("alpha", "op-1")
	must.NoError(err)

	// Preview mode must report recoverable, conflict, and ambiguity without mutating state.
	previewOut, previewErr := fixture.mustExecute("doctor")
	is.Empty(previewErr)
	is.Contains(previewOut, "usage_missing")
	is.Contains(previewOut, "would_recover")
	is.Contains(previewOut, "impl-conv")
	is.Contains(previewOut, "gemini-4-neon-high")
	is.Contains(previewOut, "22800")
	is.Contains(previewOut, "$0.049500")
	is.Contains(previewOut, "session_recovery_conflicts_with_recorded_session")
	is.Contains(previewOut, "multiple_matching_antigravity_sessions")
	is.Contains(previewOut, "sync-conv-1")
	is.Contains(previewOut, "sync-conv-2")

	afterPreview, err := store.Load("alpha", "op-1")
	must.NoError(err)
	is.Nil(afterPreview.Runs[0].Execution.Session)
	is.Nil(afterPreview.Runs[0].Execution.Usage)
	is.Nil(afterPreview.Runs[0].Execution.UsageCost)
	is.Equal(before.Reviews[0].Steps[0].Execution.Session, afterPreview.Reviews[0].Steps[0].Execution.Session)

	// Fix mode recovers only the uniquely matched missing usage/session/cost and preserves conflicts/ambiguity.
	fixOut, fixErr := fixture.mustExecute("doctor", "--fix")
	is.Empty(fixErr)
	is.Contains(fixOut, "recovered")
	is.Contains(fixOut, "impl-conv")
	is.Contains(fixOut, "$0.049500")
	is.Contains(fixOut, "session_recovery_conflicts_with_recorded_session")
	is.Contains(fixOut, "multiple_matching_antigravity_sessions")

	afterFix, err := store.Load("alpha", "op-1")
	must.NoError(err)
	wantImplSession := antigravityWorkflowSession("impl-conv")
	is.Equal(&wantImplSession, afterFix.Runs[0].Execution.Session)
	is.Equal("gemini-4-neon-high", afterFix.Runs[0].Execution.ObservedModel)
	must.NotNil(afterFix.Runs[0].Execution.Usage)
	is.Equal(22_800, afterFix.Runs[0].Execution.Usage.TotalTokens)
	must.NotNil(afterFix.Runs[0].Execution.UsageCost)
	is.Equal(int64(49_500), afterFix.Runs[0].Execution.UsageCost.AmountMicroUSD)
	is.Equal(taskstate.UsageCaptureCaptured, afterFix.Runs[0].Execution.UsageCapture.Status)
	is.Equal("matched_antigravity_session", afterFix.Runs[0].Execution.UsageCapture.Reason)
	is.Equal(&taskstate.AgentSession{ID: "recorded-review-session"}, afterFix.Reviews[0].Steps[0].Execution.Session, "conflicting recorded session must not be modified")
	syncExec := finishedSyncConflictExecution(t, afterFix)
	is.Nil(syncExec.Session, "ambiguous sync-conflict session must not mutate state")

	// The conversation database becomes available after transcript recovery.
	probe := antigravityMatchedSessionUsage("impl-conv", false)
	probe.Timing = &workmodel.ExecutionTiming{WorkingMillis: 9000, ToolMillis: 2000}
	probe.Usage.TotalTokens++
	probe.UsageCost.AmountMicroUSD++
	captures["Implementing op-1 Feature"] = probe
	timingOut, timingErr := fixture.mustExecute("doctor", "--fix")
	is.Empty(timingErr)
	is.Regexp(`timing_only\s+recovered\s+session_timing_available`, timingOut)
	timed, err := store.Load("alpha", "op-1")
	must.NoError(err)
	is.Equal(probe.Timing, timed.Runs[0].Execution.Timing)
	is.Equal(afterFix.Runs[0].Execution.Usage, timed.Runs[0].Execution.Usage)
	is.Equal(afterFix.Runs[0].Execution.UsageCost, timed.Runs[0].Execution.UsageCost)
	is.Equal(&wantImplSession, timed.Runs[0].Execution.Session)

	rerunOut, rerunErr := fixture.mustExecute("doctor")
	is.Empty(rerunErr)
	is.NotContains(rerunOut, "impl-conv")
	is.NotContains(rerunOut, "would_recover")

	// Log-absent doctor --fix fallback estimates cost from stored Antigravity usage
	// while task stats and task show remain strictly read-only beforehand.
	fallbackStart := workflowTime("2026-12-05T10:00:00Z")
	fallbackSnapshot := readerDeliveredHistory(t, "alpha", "op-2", repoDir, "orpheus/op-2", fallbackStart)
	fallbackImpl := &fallbackSnapshot.Workflows[0].Phases[1].(*workmodel.ImplementationPhase).Execution
	fallbackImpl.Profile, fallbackImpl.Harness, fallbackImpl.Model, fallbackImpl.Command = "agy-impl", "antigravity", "gemini-4-carbon", "agy"
	fallbackImpl.ObservedModel = "gemini-4-carbon-high"
	fallbackImpl.SessionName = "Implementing op-2 Fallback"
	fallbackSession := antigravityWorkflowSession("missing-log-conv")
	fallbackImpl.Session = &workmodel.Session{ID: fallbackSession.ID, LogPath: fallbackSession.LogPath}
	fallbackImpl.Usage = &workmodel.Usage{InputTokens: 20_000, CachedInputTokens: 300_000, OutputTokens: 2_000, TotalTokens: 322_000}
	fallbackImpl.Cost = nil
	fallbackImpl.Timing = &workmodel.ExecutionTiming{WorkingMillis: 1000}
	fallbackImpl.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageCaptured, Reason: "matched_antigravity_session", CandidateCount: 1}
	fallbackReview := &fallbackSnapshot.Workflows[0].Phases[2].(*workmodel.ReviewPhase).Steps[0].(*workmodel.AgentReviewStep).Execution
	fallbackReview.Profile, fallbackReview.Harness, fallbackReview.Model, fallbackReview.Command = "agy-review", "antigravity", "gemini-4-neon", "agy"
	fallbackReview.ObservedModel = "gemini-4-neon-high"
	fallbackReview.SessionName = "Reviewing op-2 Fallback"
	fallbackReviewSession := antigravityWorkflowSession("review-captured-conv")
	fallbackReview.Session = &workmodel.Session{ID: fallbackReviewSession.ID, LogPath: fallbackReviewSession.LogPath}
	fallbackReview.Usage = &workmodel.Usage{InputTokens: 10_000, CachedInputTokens: 5_000, OutputTokens: 500, TotalTokens: 15_500}
	fallbackReview.Cost = nil
	fallbackReview.Timing = &workmodel.ExecutionTiming{WorkingMillis: 1000}
	fallbackReview.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageCaptured, Reason: "matched_antigravity_session", CandidateCount: 1}
	saveReaderHistory(t, fixture, fallbackSnapshot)

	fixture.supplyAntigravityDoctorCaptures(repoDir, map[string]taskstate.RecordRunUsageOptions{
		"Reviewing op-1 Feature":     antigravityMatchedSessionUsage("other-review-conv", false),
		"sync-conflict-op-1":         antigravityAmbiguousSessionUsage("sync-conflict-op-1", repoDir, "sync-conv-1", "sync-conv-2"),
		"Implementing op-2 Fallback": {UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "read_antigravity_session_failed: missing"}},
		"Reviewing op-2 Fallback":    {UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "read_antigravity_session_failed: missing"}},
	})

	// Read-only commands must not synthesize missing cost at read time.
	beforeStats, beforeStatsErr := fixture.mustExecute("task", "stats", "op-2")
	is.Empty(beforeStatsErr)
	is.Contains(beforeStats, "total=322000 input=20000 cached_input=300000 output=2000 reasoning_output=0")
	is.Contains(beforeStats, "unknown: cost was not recorded")
	is.NotContains(beforeStats, "$0.180000")
	beforeShowReview, beforeShowErr := fixture.mustExecute("task", "show", "review", "op-2", "1", "--step", "1")
	is.Empty(beforeShowErr)
	is.Contains(beforeShowReview, "Usage: input=10000 cached_input=5000 output=500 reasoning_output=0 total=15500")
	is.NotContains(beforeShowReview, "Usage cost:")

	fallbackFixOut, fallbackFixErr := fixture.mustExecute("doctor", "--fix")
	is.Empty(fallbackFixErr)
	is.Contains(fallbackFixOut, "cost_only")
	is.Contains(fallbackFixOut, "$0.180000")

	afterFallback, err := store.Load("alpha", "op-2")
	must.NoError(err)
	must.NotNil(afterFallback.Runs[0].Execution.UsageCost)
	is.Equal(int64(180_000), afterFallback.Runs[0].Execution.UsageCost.AmountMicroUSD)
	is.NotContains(afterFallback.Runs[0].Execution.UsageCost.Notes, "Long-context")
	must.NotNil(afterFallback.Reviews[0].Steps[0].Execution.UsageCost)
	// Neon ($3/$0.15/$15): 10k*3 (30k) + 5k*0.15 (750) + 500*15 (7500) = 38_250 micro-USD.
	is.Equal(int64(38_250), afterFallback.Reviews[0].Steps[0].Execution.UsageCost.AmountMicroUSD)

	afterStats, afterStatsErr := fixture.mustExecute("task", "stats", "op-2")
	is.Empty(afterStatsErr)
	is.Contains(afterStats, "estimated API-equivalent cost=$0.180000 kind=estimated_api_equivalent pricing=google/gemini-4-carbon/standard")
	afterShowReview, afterShowErr := fixture.mustExecute("task", "show", "review", "op-2", "1", "--step", "1")
	is.Empty(afterShowErr)
	is.Contains(afterShowReview, "Usage cost: 38250 micro-USD (estimated_api_equivalent; USD; Google Gemini API pricing)")

	// An unpriced-then-priced Antigravity conversation captures summed Usage and
	// the final priced ObservedModel with nil UsageCost; repeated doctor --fix
	// passes must preserve Unknown Cost rather than inventing an aggregate cost.
	mixedStart := workflowTime("2026-12-05T11:00:00Z")
	mixedSnapshot := readerDeliveredHistory(t, "alpha", "op-3", repoDir, "orpheus/op-3", mixedStart)
	mixedSnapshot.Workflows[0].Phases = mixedSnapshot.Workflows[0].Phases[:2]
	mixedImpl := &mixedSnapshot.Workflows[0].Phases[1].(*workmodel.ImplementationPhase).Execution
	mixedImpl.Profile, mixedImpl.Harness, mixedImpl.Model, mixedImpl.Command = "agy-impl", "antigravity", "gemini-4-neon", "agy"
	mixedImpl.SessionName = "Implementing op-3 Mixed Unpriced"
	mixedImpl.Session = nil
	mixedImpl.Usage = nil
	mixedImpl.Cost = nil
	mixedImpl.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageUnknown, Reason: "no_matching_antigravity_session"}
	saveReaderHistory(t, fixture, mixedSnapshot)

	mixedSession := antigravityWorkflowSession("mixed-unpriced-conv")
	mixedUsage := &taskstate.AgentUsage{InputTokens: 6_000, CachedInputTokens: 4_000, OutputTokens: 400, TotalTokens: 10_400}
	mixedObservation := taskstate.RecordRunUsageOptions{
		Session:                &mixedSession,
		Timing:                 &workmodel.ExecutionTiming{WorkingMillis: 1000},
		Model:                  "gemini-4-neon-high",
		Usage:                  mixedUsage,
		UsageCostUnknownReason: agent.UsageCostUnknownPricingMetadataMissing,
		UsageCapture: taskstate.AgentUsageCapture{
			Status:         taskstate.UsageCaptureCaptured,
			Reason:         "matched_antigravity_session",
			CandidateCount: 1,
		},
	}
	fixture.supplyAntigravityDoctorCaptures(repoDir, map[string]taskstate.RecordRunUsageOptions{
		"Reviewing op-1 Feature":           antigravityMatchedSessionUsage("other-review-conv", false),
		"sync-conflict-op-1":               antigravityAmbiguousSessionUsage("sync-conflict-op-1", repoDir, "sync-conv-1", "sync-conv-2"),
		"Implementing op-3 Mixed Unpriced": mixedObservation,
	})

	mixedFix1, mixedFix1Err := fixture.mustExecute("doctor", "--fix")
	is.Empty(mixedFix1Err)
	is.Contains(mixedFix1, "mixed-unpriced-conv")
	is.Contains(mixedFix1, "recovered")

	afterMixed1, err := store.Load("alpha", "op-3")
	must.NoError(err)
	is.Equal(&mixedSession, afterMixed1.Runs[0].Execution.Session)
	is.Equal("gemini-4-neon-high", afterMixed1.Runs[0].Execution.ObservedModel)
	is.Equal(mixedUsage, afterMixed1.Runs[0].Execution.Usage)
	is.Nil(afterMixed1.Runs[0].Execution.UsageCost)

	for range 2 {
		mixedRepeatOut, mixedRepeatErr := fixture.mustExecute("doctor", "--fix")
		is.Empty(mixedRepeatErr)
		is.Regexp(`op-3\s+implementation\s+1\s+-\s+cost_only\s+unknown\s+pricing_metadata_missing`, mixedRepeatOut)
		is.NotContains(mixedRepeatOut, "recovered")

		afterRepeat, err := store.Load("alpha", "op-3")
		must.NoError(err)
		is.Equal(&mixedSession, afterRepeat.Runs[0].Execution.Session)
		is.Equal("gemini-4-neon-high", afterRepeat.Runs[0].Execution.ObservedModel)
		is.Equal(mixedUsage, afterRepeat.Runs[0].Execution.Usage)
		is.Nil(afterRepeat.Runs[0].Execution.UsageCost, "repeated doctor --fix must not replace unpriced turn with aggregate cost")
	}

	mixedObservation.UsageCostUnknownReason = ""
	fixture.supplyAntigravityDoctorCaptures(repoDir, map[string]taskstate.RecordRunUsageOptions{
		"Reviewing op-1 Feature":           antigravityMatchedSessionUsage("other-review-conv", false),
		"sync-conflict-op-1":               antigravityAmbiguousSessionUsage("sync-conflict-op-1", repoDir, "sync-conv-1", "sync-conv-2"),
		"Implementing op-3 Mixed Unpriced": mixedObservation,
	})
	noCostOut, noCostErr := fixture.mustExecute("doctor", "--fix")
	is.Empty(noCostErr)
	is.Regexp(`op-3\s+implementation\s+1\s+-\s+cost_only\s+unknown\s+matching_session_has_no_cost`, noCostOut)
	afterNoCost, err := store.Load("alpha", "op-3")
	must.NoError(err)
	is.Nil(afterNoCost.Runs[0].Execution.UsageCost)

	mixedStats, mixedStatsErr := fixture.mustExecute("task", "stats", "op-3")
	is.Empty(mixedStatsErr)
	is.Contains(mixedStats, "total=10400 input=6000 cached_input=4000 output=400 reasoning_output=0")
	is.Contains(mixedStats, "unknown: cost was not recorded")

	// Multi-provider Antigravity executions persist aggregate pricing provenance
	// plus all distinct contributor rate rows, and expose them in task stats and
	// task show review (text and JSON).
	multiStart := workflowTime("2026-12-05T12:00:00Z")
	multiSnapshot := readerDeliveredHistory(t, "alpha", "op-4", repoDir, "orpheus/op-4", multiStart)
	multiImpl := &multiSnapshot.Workflows[0].Phases[1].(*workmodel.ImplementationPhase).Execution
	multiImpl.Profile, multiImpl.Harness, multiImpl.Model, multiImpl.Command = "agy-impl", "antigravity", "gemini-4-neon", "agy"
	multiImpl.SessionName = "Implementing op-4 Mixed Providers"
	multiImpl.Session, multiImpl.Usage, multiImpl.Cost = nil, nil, nil
	multiImpl.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageUnknown, Reason: "no_matching_antigravity_session"}
	multiReview := &multiSnapshot.Workflows[0].Phases[2].(*workmodel.ReviewPhase).Steps[0].(*workmodel.AgentReviewStep).Execution
	multiReview.Profile, multiReview.Harness, multiReview.Model, multiReview.Command = "agy-review", "antigravity", "gemini-4-neon", "agy"
	multiReview.SessionName = "Reviewing op-4 Mixed Providers"
	multiReview.Session, multiReview.Usage, multiReview.Cost = nil, nil, nil
	multiReview.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageUnknown, Reason: "no_matching_antigravity_session"}
	saveReaderHistory(t, fixture, multiSnapshot)

	multiSessionImpl := antigravityWorkflowSession("mixed-providers-impl")
	multiSessionReview := antigravityWorkflowSession("mixed-providers-review")
	multiCost := &taskstate.AgentUsageCost{
		Kind:           workmodel.UsageCostKindEstimatedAPIEquivalent,
		Currency:       "USD",
		AmountMicroUSD: 20_600,
		Source:         "Google Gemini API pricing; Anthropic API pricing",
		Notes:          "API-equivalent estimate only; unmeasured cache writes priced at 5m cache-write rate (1.25x input). May not match subscription billing or vendor invoices. Summed across multiple turn models.",
		Pricing: &taskstate.AgentUsagePricing{
			Provider:       "aggregate",
			Model:          "aggregate",
			ServiceTier:    "standard",
			Unit:           "usd_per_1m_tokens",
			Source:         "Google Gemini API pricing; Anthropic API pricing",
			SourceURL:      "https://ai.google.dev/gemini-api/docs/pricing; https://platform.claude.com/docs/en/about-claude/pricing",
			SourceAccessed: "2026-12-10",
		},
		PricingContributors: []taskstate.AgentUsagePricing{
			{
				Provider:                  "google",
				Model:                     "gemini-4-neon",
				ServiceTier:               "standard",
				EffectiveDate:             "2026-11-18",
				Unit:                      "usd_per_1m_tokens",
				InputUSDPerMillionTokens:  "3",
				CachedUSDPerMillionTokens: "0.15",
				OutputUSDPerMillionTokens: "15",
				Source:                    "Google Gemini API pricing",
				SourceURL:                 "https://ai.google.dev/gemini-api/docs/pricing",
				SourceAccessed:            "2026-12-10",
			},
			{
				Provider:                  "anthropic",
				Model:                     "claude-opus-5-5",
				ServiceTier:               "standard",
				EffectiveDate:             "2026-09-22",
				Unit:                      "usd_per_1m_tokens",
				InputUSDPerMillionTokens:  "4",
				CachedUSDPerMillionTokens: "0.2",
				OutputUSDPerMillionTokens: "20",
				Source:                    "Anthropic API pricing",
				SourceURL:                 "https://platform.claude.com/docs/en/about-claude/pricing",
				SourceAccessed:            "2026-12-10",
			},
		},
	}
	multiUsage := &taskstate.AgentUsage{InputTokens: 4_000, CachedInputTokens: 2_000, OutputTokens: 350, TotalTokens: 6_350}
	fixture.supplyAntigravityDoctorCaptures(repoDir, map[string]taskstate.RecordRunUsageOptions{
		"Reviewing op-1 Feature":            antigravityMatchedSessionUsage("other-review-conv", false),
		"sync-conflict-op-1":                antigravityAmbiguousSessionUsage("sync-conflict-op-1", repoDir, "sync-conv-1", "sync-conv-2"),
		"Implementing op-3 Mixed Unpriced":  mixedObservation,
		"Implementing op-4 Mixed Providers": {Session: &multiSessionImpl, Model: "gemini-4-neon-low", Usage: multiUsage, UsageCost: multiCost, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_antigravity_session", CandidateCount: 1}},
		"Reviewing op-4 Mixed Providers":    {Session: &multiSessionReview, Model: "gemini-4-neon-low", Usage: multiUsage, UsageCost: multiCost, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_antigravity_session", CandidateCount: 1}},
	})

	multiFixOut, multiFixErr := fixture.mustExecute("doctor", "--fix")
	is.Empty(multiFixErr)
	is.Contains(multiFixOut, "mixed-providers-impl")
	is.Contains(multiFixOut, "mixed-providers-review")

	multiStats, multiStatsErr := fixture.mustExecute("task", "stats", "op-4")
	is.Empty(multiStatsErr)
	is.Contains(multiStats, "estimated API-equivalent cost=$0.020600 kind=estimated_api_equivalent pricing=aggregate/aggregate/standard contributors=google/gemini-4-neon/standard,anthropic/claude-opus-5-5/standard source=2026-12-10")

	multiReviewText, multiReviewTextErr := fixture.mustExecute("task", "show", "review", "op-4", "1", "--step", "1")
	is.Empty(multiReviewTextErr)
	is.Contains(multiReviewText, "Usage cost: 20600 micro-USD (estimated_api_equivalent; USD; Google Gemini API pricing; Anthropic API pricing)")
	is.Contains(multiReviewText, "Usage cost pricing contributors: google/gemini-4-neon/standard (2026-11-18), anthropic/claude-opus-5-5/standard (2026-09-22)")

	multiReviewJSON, multiReviewJSONErr := fixture.mustExecute("task", "show", "review", "op-4", "1", "--step", "1", "--json")
	is.Empty(multiReviewJSONErr)
	var stepPayload struct {
		Execution struct {
			UsageCost struct {
				AmountMicroUSD int64  `json:"amount_micro_usd"`
				Source         string `json:"source"`
				Pricing        struct {
					Provider string `json:"provider"`
					Model    string `json:"model"`
					Source   string `json:"source"`
				} `json:"pricing"`
				PricingContributors []struct {
					Provider      string `json:"provider"`
					Model         string `json:"model"`
					EffectiveDate string `json:"effective_date"`
					InputRate     string `json:"input_usd_per_million_tokens"`
					Source        string `json:"source"`
				} `json:"pricing_contributors"`
			} `json:"usage_cost"`
		} `json:"execution"`
	}
	must.NoError(json.Unmarshal([]byte(multiReviewJSON), &stepPayload))
	is.Equal(int64(20_600), stepPayload.Execution.UsageCost.AmountMicroUSD)
	is.Equal("Google Gemini API pricing; Anthropic API pricing", stepPayload.Execution.UsageCost.Source)
	is.Equal("aggregate", stepPayload.Execution.UsageCost.Pricing.Provider)
	is.Equal("aggregate", stepPayload.Execution.UsageCost.Pricing.Model)
	must.Len(stepPayload.Execution.UsageCost.PricingContributors, 2)
	is.Equal("google", stepPayload.Execution.UsageCost.PricingContributors[0].Provider)
	is.Equal("gemini-4-neon", stepPayload.Execution.UsageCost.PricingContributors[0].Model)
	is.Equal("2026-11-18", stepPayload.Execution.UsageCost.PricingContributors[0].EffectiveDate)
	is.Equal("3", stepPayload.Execution.UsageCost.PricingContributors[0].InputRate)
	is.Equal("anthropic", stepPayload.Execution.UsageCost.PricingContributors[1].Provider)
	is.Equal("claude-opus-5-5", stepPayload.Execution.UsageCost.PricingContributors[1].Model)
	is.Equal("2026-09-22", stepPayload.Execution.UsageCost.PricingContributors[1].EffectiveDate)
	is.Equal("4", stepPayload.Execution.UsageCost.PricingContributors[1].InputRate)
}

func TestIntegrationWorkflowDoctorRollsUpCodexAndAntigravitySubagentUsage(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repoDir: {tasks: []taskmodel.Task{
		taskWFTask("op-codex-sub", "Codex subagents", taskmodel.StatusInProgress, taskmodel.IssueTypeTask),
		taskWFTask("op-agy-sub", "Antigravity subagents", taskmodel.StatusInProgress, taskmodel.IssueTypeTask),
	}}})

	codexSourceSession := &taskstate.AgentSession{
		ID:      "codex-parent-root",
		LogPath: "/fixture/codex/sessions/2026/11/20/rollout-parent.jsonl",
	}
	agySourceSession := antigravityWorkflowSession("agy-parent-root")

	// Seed Codex fresh Attempt 1 + interrupted resumed Attempt 2 + later resumed Attempt 3
	// sharing the root rollout, verifying fresh, UpperBoundAt-bounded, and resumed subagent rollups.
	codexStart1 := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	codexExit1 := time.Date(2026, 11, 20, 10, 5, 0, 0, time.UTC)
	codexStart2 := time.Date(2026, 11, 20, 10, 10, 0, 0, time.UTC)
	codexStart3 := time.Date(2026, 11, 20, 10, 20, 0, 0, time.UTC)
	codexExit3 := time.Date(2026, 11, 20, 10, 26, 0, 0, time.UTC)
	codexStore := workfixture.NewStoreWithClock(fixture.paths, clockSequence(codexStart1, codexStart2, codexStart3))
	codexOpts := doctorCodexStartOptions(repoDir)
	codexOpts.Model = "gpt-6.2-astra"
	codexRun1, err := codexStore.SeedImplementation("alpha", "op-codex-sub", codexOpts)
	must.NoError(err)
	_, err = codexStore.SupplementUsage(codexRun1.Address, taskstate.RecordRunUsageOptions{Session: codexSourceSession})
	must.NoError(err)
	_, err = codexStore.ObserveProcess(codexRun1.Address, &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: codexExit1}, 0)
	must.NoError(err)

	codexOpts.Launch = &taskstate.AgentLaunch{
		Mode:            taskstate.AgentLaunchResumed,
		SourceExecution: &codexRun1.Address,
		SourceSession:   codexSourceSession,
	}
	codexRun2, err := codexStore.SeedImplementation("alpha", "op-codex-sub", codexOpts)
	must.NoError(err)
	_, err = codexStore.ObserveProcess(codexRun2.Address, &workmodel.InterruptedProcess{At: codexStart2.Add(4 * time.Minute), Reason: "interrupted"}, 0)
	must.NoError(err)

	codexRun3, err := codexStore.SeedImplementation("alpha", "op-codex-sub", codexOpts)
	must.NoError(err)
	_, err = codexStore.ObserveProcess(codexRun3.Address, &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: codexExit3}, 0)
	must.NoError(err)

	// Seed Antigravity fresh Attempt 1 + resumed Attempt 2 sharing the root conversation.
	agyStart1 := time.Date(2026, 12, 5, 10, 0, 0, 650_000_000, time.UTC)
	agyExit1 := time.Date(2026, 12, 5, 10, 5, 0, 0, time.UTC)
	agyStart2 := time.Date(2026, 12, 5, 10, 10, 0, 400_000_000, time.UTC)
	agyExit2 := time.Date(2026, 12, 5, 10, 15, 0, 0, time.UTC)
	agyStore := workfixture.NewStoreWithClock(fixture.paths, clockSequence(agyStart1, agyStart2))
	agyOpts := implementation.Reservation{
		Context:     &workmodel.WorkContext{Directory: repoDir, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
		Agent:       "agy-profile",
		Profile:     "agy-profile",
		Harness:     "antigravity",
		Model:       "gemini-4-neon",
		Command:     "agy",
		SessionName: "Implementing op-20 Subagents",
		Branch:      "main",
		Worktree:    repoDir,
	}
	agyRun1, err := agyStore.SeedImplementation("alpha", "op-agy-sub", agyOpts)
	must.NoError(err)
	_, err = agyStore.SupplementUsage(agyRun1.Address, taskstate.RecordRunUsageOptions{Session: &agySourceSession})
	must.NoError(err)
	_, err = agyStore.ObserveProcess(agyRun1.Address, &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: agyExit1}, 0)
	must.NoError(err)

	agyOpts.Launch = &taskstate.AgentLaunch{
		Mode:            taskstate.AgentLaunchResumed,
		SourceExecution: &agyRun1.Address,
		SourceSession:   &agySourceSession,
	}
	agyRun2, err := agyStore.SeedImplementation("alpha", "op-agy-sub", agyOpts)
	must.NoError(err)
	_, err = agyStore.ObserveProcess(agyRun2.Address, &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: agyExit2}, 0)
	must.NoError(err)

	// Test doctor in-memory up to the CaptureUsage and SameSession seams, verifying exact
	// execution windows, UpperBoundAt boundaries, and mixed-model rollup persistence.
	fixture.options.Environment["CODEX_HOME"] = "/fixture/codex"
	fixture.options.Environment["ANTIGRAVITY_CLI_DIR"] = antigravityWorkflowFixtureRoot
	fixture.options.Dependencies.DoctorEffects.SameSession = func(left, right *taskstate.AgentSession) (bool, error) {
		return left != nil && right != nil && *left == *right, nil
	}

	codexPricing := func(model, effectiveDate, inputRate, cachedRate, outputRate string) taskstate.AgentUsagePricing {
		return taskstate.AgentUsagePricing{
			Provider:                  "openai",
			Model:                     model,
			ServiceTier:               "standard",
			EffectiveDate:             effectiveDate,
			Unit:                      "usd_per_1m_tokens",
			InputUSDPerMillionTokens:  inputRate,
			CachedUSDPerMillionTokens: cachedRate,
			OutputUSDPerMillionTokens: outputRate,
			Source:                    "OpenAI API pricing",
			SourceAccessed:            "2026-12-10",
		}
	}
	codexAggregateCost := func(amount int64, contributors ...taskstate.AgentUsagePricing) *taskstate.AgentUsageCost {
		return &taskstate.AgentUsageCost{
			Kind:           workmodel.UsageCostKindEstimatedAPIEquivalent,
			Currency:       "USD",
			AmountMicroUSD: amount,
			Source:         "OpenAI API pricing",
			Notes:          "API-equivalent estimate only; may not match subscription billing or vendor invoices. Summed across multiple turn models.",
			Pricing: &taskstate.AgentUsagePricing{
				Provider:       "openai",
				Model:          "aggregate",
				ServiceTier:    "standard",
				Unit:           "usd_per_1m_tokens",
				Source:         "OpenAI API pricing",
				SourceAccessed: "2026-12-10",
			},
			PricingContributors: contributors,
		}
	}
	agyPricing := func(provider, model, effectiveDate, inputRate, cachedRate, outputRate, source string) taskstate.AgentUsagePricing {
		return taskstate.AgentUsagePricing{
			Provider:                  provider,
			Model:                     model,
			ServiceTier:               "standard",
			EffectiveDate:             effectiveDate,
			Unit:                      "usd_per_1m_tokens",
			InputUSDPerMillionTokens:  inputRate,
			CachedUSDPerMillionTokens: cachedRate,
			OutputUSDPerMillionTokens: outputRate,
			Source:                    source,
			SourceAccessed:            "2026-12-10",
		}
	}
	agyAggregateCost := func(amount int64, contributors ...taskstate.AgentUsagePricing) *taskstate.AgentUsageCost {
		return &taskstate.AgentUsageCost{
			Kind:           workmodel.UsageCostKindEstimatedAPIEquivalent,
			Currency:       "USD",
			AmountMicroUSD: amount,
			Source:         "Google Gemini API pricing; Anthropic API pricing",
			Notes:          "API-equivalent estimate only; unmeasured cache writes priced at 5m cache-write rate (1.25x input). May not match subscription billing or vendor invoices. Summed across multiple turn models.",
			Pricing: &taskstate.AgentUsagePricing{
				Provider:       "aggregate",
				Model:          "aggregate",
				ServiceTier:    "standard",
				Unit:           "usd_per_1m_tokens",
				Source:         "Google Gemini API pricing; Anthropic API pricing",
				SourceAccessed: "2026-12-10",
			},
			PricingContributors: contributors,
		}
	}

	withDoctorCapture(t, fixture, func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		must.Equal([]string{repoDir}, opts.ExecutionDirs)
		switch opts.Harness {
		case "codex":
			must.Equal("/fixture/codex", opts.Env["CODEX_HOME"])
			must.Equal(codexSourceSession.LogPath, opts.SessionPath)
			switch opts.StartedAt {
			case codexStart1:
				must.Equal(codexExit1, opts.ObservedExitAt)
				must.Equal(codexStart2, opts.UpperBoundAt)
				must.Nil(opts.Launch)
				return taskstate.RecordRunUsageOptions{
					Session: codexSourceSession,
					Model:   "gpt-6.2-astra",
					Usage:   &taskstate.AgentUsage{InputTokens: 38_000, CachedInputTokens: 20_000, OutputTokens: 3_000, ReasoningOutputTokens: 300, TotalTokens: 41_000},
					Timing:  &workmodel.ExecutionTiming{WorkingMillis: 119000, ToolMillis: 40000},
					UsageCost: codexAggregateCost(136_380,
						codexPricing("gpt-6.2-astra", "2026-10-15", "8", "0.4", "40"),
						codexPricing("gpt-5.4-mini", "2026-03-17", "0.75", "0.075", "4.5"),
						codexPricing("gpt-5.6-luna", "2026-07-30", "0.25", "0.02", "1.2"),
					),
					UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_codex_session", CandidateCount: 1},
				}
			case codexStart2:
				must.True(opts.ObservedExitAt.IsZero(), "interrupted attempt must not pass an observed exit")
				must.Equal(codexStart3, opts.UpperBoundAt, "interrupted shared session must be bounded by the next resumed start")
				must.NotNil(opts.Launch)
				must.Equal(taskstate.AgentLaunchResumed, opts.Launch.Mode)
				must.Equal(codexSourceSession, opts.Launch.SourceSession)
				return taskstate.RecordRunUsageOptions{
					Session: codexSourceSession,
					Model:   "gpt-6.2-astra",
					Usage:   &taskstate.AgentUsage{InputTokens: 28_000, CachedInputTokens: 20_000, OutputTokens: 1_900, ReasoningOutputTokens: 300, TotalTokens: 29_900},
					Timing:  &workmodel.ExecutionTiming{WorkingMillis: 60000, ToolMillis: 10000},
					UsageCost: codexAggregateCost(67_600,
						codexPricing("gpt-6.2-astra", "2026-10-15", "8", "0.4", "40"),
						codexPricing("gpt-5.4-mini", "2026-03-17", "0.75", "0.075", "4.5"),
						codexPricing("gpt-6.2-sol", "2026-10-15", "2.5", "0.1", "10"),
					),
					UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_resumed_codex_session", CandidateCount: 1},
				}
			case codexStart3:
				must.Equal(codexExit3, opts.ObservedExitAt)
				must.True(opts.UpperBoundAt.IsZero())
				must.NotNil(opts.Launch)
				must.Equal(taskstate.AgentLaunchResumed, opts.Launch.Mode)
				must.Equal(codexSourceSession, opts.Launch.SourceSession)
				return taskstate.RecordRunUsageOptions{
					Session: codexSourceSession,
					Model:   "gpt-6.2-astra",
					Usage:   &taskstate.AgentUsage{InputTokens: 28_000, CachedInputTokens: 19_000, OutputTokens: 2_000, ReasoningOutputTokens: 400, TotalTokens: 30_000},
					Timing:  &workmodel.ExecutionTiming{WorkingMillis: 101000, ToolMillis: 20000},
					UsageCost: codexAggregateCost(116_400,
						codexPricing("gpt-6.2-astra", "2026-10-15", "8", "0.4", "40"),
						codexPricing("gpt-6.2-sol", "2026-10-15", "2.5", "0.1", "10"),
					),
					UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_resumed_codex_session", CandidateCount: 1},
				}
			}
		case "antigravity":
			must.Equal(antigravityWorkflowFixtureRoot, opts.Env["ANTIGRAVITY_CLI_DIR"])
			must.Equal("Implementing op-20 Subagents", opts.SessionName)
			must.Equal(agySourceSession.LogPath, opts.SessionPath)
			switch opts.StartedAt {
			case agyStart1:
				must.Equal(agyExit1, opts.ObservedExitAt)
				must.Equal(agyStart2, opts.UpperBoundAt)
				must.Nil(opts.Launch)
				return taskstate.RecordRunUsageOptions{
					Session: &agySourceSession,
					Model:   "gemini-4-neon-high",
					Usage:   &taskstate.AgentUsage{InputTokens: 24_000, CachedInputTokens: 13_000, OutputTokens: 1_600, TotalTokens: 38_600},
					Timing:  &workmodel.ExecutionTiming{WorkingMillis: 87000, ToolMillis: 17000},
					UsageCost: agyAggregateCost(84_550,
						agyPricing("google", "gemini-4-neon", "2026-11-18", "3", "0.15", "15", "Google Gemini API pricing"),
						agyPricing("google", "gemini-4-hydrogen", "2026-11-18", "1", "0.05", "5", "Google Gemini API pricing"),
						agyPricing("google", "gemini-4-carbon", "2026-12-01", "4", "0.2", "20", "Google Gemini API pricing"),
						agyPricing("anthropic", "claude-sonnet-5-5", "2026-09-22", "2", "0.1", "10", "Anthropic API pricing"),
					),
					UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_antigravity_session", CandidateCount: 1},
				}
			case agyStart2:
				must.Equal(agyExit2, opts.ObservedExitAt)
				must.True(opts.UpperBoundAt.IsZero())
				must.NotNil(opts.Launch)
				must.Equal(taskstate.AgentLaunchResumed, opts.Launch.Mode)
				must.Equal(&agySourceSession, opts.Launch.SourceSession)
				return taskstate.RecordRunUsageOptions{
					Session: &agySourceSession,
					Model:   "gemini-4-neon-high",
					Usage:   &taskstate.AgentUsage{InputTokens: 7_000, CachedInputTokens: 19_000, OutputTokens: 800, TotalTokens: 26_800},
					Timing:  &workmodel.ExecutionTiming{WorkingMillis: 43000, ToolMillis: 8000},
					UsageCost: agyAggregateCost(33_800,
						agyPricing("google", "gemini-4-neon", "2026-11-18", "3", "0.15", "15", "Google Gemini API pricing"),
						agyPricing("google", "gemini-4-hydrogen", "2026-11-18", "1", "0.05", "5", "Google Gemini API pricing"),
						agyPricing("anthropic", "claude-opus-5-5", "2026-09-22", "4", "0.2", "20", "Anthropic API pricing"),
					),
					UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_resumed_antigravity_session", CandidateCount: 1},
				}
			}
		}
		t.Fatalf("unexpected capture request: harness=%q startedAt=%v", opts.Harness, opts.StartedAt)
		return taskstate.RecordRunUsageOptions{}
	})

	store := workfixture.NewStore(fixture.paths)
	codexBefore, err := store.Load("alpha", "op-codex-sub")
	must.NoError(err)
	agyBefore, err := store.Load("alpha", "op-agy-sub")
	must.NoError(err)

	previewOut, previewErr := fixture.mustExecute("doctor")
	is.Empty(previewErr)
	is.Contains(previewOut, "would_recover")
	is.Contains(previewOut, "41000")
	is.Contains(previewOut, "$0.136380")
	is.Contains(previewOut, "29900")
	is.Contains(previewOut, "$0.067600")
	is.Contains(previewOut, "30000")
	is.Contains(previewOut, "$0.116400")
	is.Contains(previewOut, "38600")
	is.Contains(previewOut, "$0.084550")
	is.Contains(previewOut, "26800")
	is.Contains(previewOut, "$0.033800")

	codexAfterPreview, err := store.Load("alpha", "op-codex-sub")
	must.NoError(err)
	is.Equal(codexBefore, codexAfterPreview, "doctor preview must not mutate Codex state")
	agyAfterPreview, err := store.Load("alpha", "op-agy-sub")
	must.NoError(err)
	is.Equal(agyBefore, agyAfterPreview, "doctor preview must not mutate Antigravity state")

	fixOut, fixErr := fixture.mustExecute("doctor", "--fix")
	is.Empty(fixErr)
	is.Contains(fixOut, "recovered")

	codexLoaded, err := store.Load("alpha", "op-codex-sub")
	must.NoError(err)
	must.Len(codexLoaded.Runs, 3)
	is.Equal(codexSourceSession, codexLoaded.Runs[0].Execution.Session)
	is.Equal("gpt-6.2-astra", codexLoaded.Runs[0].Execution.ObservedModel)
	is.Equal(&taskstate.AgentUsage{
		InputTokens: 38_000, CachedInputTokens: 20_000, OutputTokens: 3_000, ReasoningOutputTokens: 300, TotalTokens: 41_000,
	}, codexLoaded.Runs[0].Execution.Usage)
	must.NotNil(codexLoaded.Runs[0].Execution.UsageCost)
	is.Equal(int64(136_380), codexLoaded.Runs[0].Execution.UsageCost.AmountMicroUSD)
	must.Len(codexLoaded.Runs[0].Execution.UsageCost.PricingContributors, 3)

	is.Equal(codexSourceSession, codexLoaded.Runs[1].Execution.Session)
	is.Equal("gpt-6.2-astra", codexLoaded.Runs[1].Execution.ObservedModel)
	is.Equal(&taskstate.AgentUsage{
		InputTokens: 28_000, CachedInputTokens: 20_000, OutputTokens: 1_900, ReasoningOutputTokens: 300, TotalTokens: 29_900,
	}, codexLoaded.Runs[1].Execution.Usage)
	must.NotNil(codexLoaded.Runs[1].Execution.UsageCost)
	is.Equal(int64(67_600), codexLoaded.Runs[1].Execution.UsageCost.AmountMicroUSD)
	must.Len(codexLoaded.Runs[1].Execution.UsageCost.PricingContributors, 3)

	is.Equal(codexSourceSession, codexLoaded.Runs[2].Execution.Session)
	is.Equal("gpt-6.2-astra", codexLoaded.Runs[2].Execution.ObservedModel)
	is.Equal(&taskstate.AgentUsage{
		InputTokens: 28_000, CachedInputTokens: 19_000, OutputTokens: 2_000, ReasoningOutputTokens: 400, TotalTokens: 30_000,
	}, codexLoaded.Runs[2].Execution.Usage)
	must.NotNil(codexLoaded.Runs[2].Execution.UsageCost)
	is.Equal(int64(116_400), codexLoaded.Runs[2].Execution.UsageCost.AmountMicroUSD)
	must.Len(codexLoaded.Runs[2].Execution.UsageCost.PricingContributors, 2)

	agyLoaded, err := store.Load("alpha", "op-agy-sub")
	must.NoError(err)
	must.Len(agyLoaded.Runs, 2)
	is.Equal(&agySourceSession, agyLoaded.Runs[0].Execution.Session)
	is.Equal("gemini-4-neon-high", agyLoaded.Runs[0].Execution.ObservedModel)
	is.Equal(&taskstate.AgentUsage{
		InputTokens: 24_000, CachedInputTokens: 13_000, OutputTokens: 1_600, TotalTokens: 38_600,
	}, agyLoaded.Runs[0].Execution.Usage)
	must.NotNil(agyLoaded.Runs[0].Execution.UsageCost)
	is.Equal(int64(84_550), agyLoaded.Runs[0].Execution.UsageCost.AmountMicroUSD)
	must.Len(agyLoaded.Runs[0].Execution.UsageCost.PricingContributors, 4)

	is.Equal(&agySourceSession, agyLoaded.Runs[1].Execution.Session)
	is.Equal("gemini-4-neon-high", agyLoaded.Runs[1].Execution.ObservedModel)
	is.Equal(&taskstate.AgentUsage{
		InputTokens: 7_000, CachedInputTokens: 19_000, OutputTokens: 800, TotalTokens: 26_800,
	}, agyLoaded.Runs[1].Execution.Usage)
	must.NotNil(agyLoaded.Runs[1].Execution.UsageCost)
	is.Equal(int64(33_800), agyLoaded.Runs[1].Execution.UsageCost.AmountMicroUSD)
	must.Len(agyLoaded.Runs[1].Execution.UsageCost.PricingContributors, 3)

	// Re-running doctor reports no remaining telemetry gaps.
	cleanOut, cleanErr := fixture.mustExecute("doctor")
	is.Empty(cleanErr)
	is.Contains(cleanOut, "No supported agent usage telemetry issues found.")

	// Forced capture must revisit the complete shared sessions using the same
	// exit times, resume boundaries and contributor accounting checked above.
	recalculated, _ := fixture.mustExecute("doctor", "--recalculate-usage")
	is.Contains(recalculated, "29900")
	is.Contains(recalculated, "$0.067600")
	is.Contains(recalculated, "26800")
	is.Contains(recalculated, "$0.033800")

	// A missing linked transcript must not replace the recorded rollup with
	// a parent-only result, even when the root session still matches.
	withDoctorCapture(t, fixture, func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		must.True(opts.ForRecalculation)
		return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{
			Status: taskstate.UsageCaptureUnknown, Reason: "read_" + opts.Harness + "_session_failed: missing child transcript",
		}}
	})
	unresolved, _ := fixture.mustExecute("doctor", "--recalculate-usage", "--fix")
	is.Contains(unresolved, "read_antigravity_session_failed: missing child transcript")
	afterMissing, err := store.Load("alpha", "op-agy-sub")
	must.NoError(err)
	is.Equal(agyLoaded, afterMissing)

	// task stats displays persisted rolled-up totals and mixed-model pricing contributors.
	codexStats, codexStatsErr := fixture.mustExecute("task", "stats", "op-codex-sub")
	is.Empty(codexStatsErr)
	is.Regexp(`(?m)^combined\s+3\s+11m0s\s+4m40s\s+3m30s\s+1m10s\s+2/3\s+3/3\s`, codexStats)
	is.Contains(codexStats, "total=41000")
	is.Contains(codexStats, "$0.136380")
	is.Contains(codexStats, "pricing=openai/aggregate/standard contributors=openai/gpt-6.2-astra/standard,openai/gpt-5.4-mini/standard,openai/gpt-5.6-luna/standard")
	is.Contains(codexStats, "total=29900")
	is.Contains(codexStats, "$0.067600")
	is.Contains(codexStats, "total=30000")
	is.Contains(codexStats, "$0.116400")

	agyStats, agyStatsErr := fixture.mustExecute("task", "stats", "op-agy-sub")
	is.Empty(agyStatsErr)
	is.Regexp(`(?m)^combined\s+2\s+\S+\s+2m10s\s+1m45s\s+25s\s+2/2\s+2/2\s`, agyStats)
	is.Contains(agyStats, "total=38600")
	is.Contains(agyStats, "$0.084550")
	is.Contains(agyStats, "pricing=aggregate/aggregate/standard contributors=google/gemini-4-neon/standard,google/gemini-4-hydrogen/standard,google/gemini-4-carbon/standard,anthropic/claude-sonnet-5-5/standard")
	is.Contains(agyStats, "total=26800")
	is.Contains(agyStats, "$0.033800")
}
