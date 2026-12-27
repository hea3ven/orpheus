//go:build integration

package cli_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func piSessionArgValue(t *testing.T, args []string) string {
	t.Helper()
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--session" {
			return args[i+1]
		}
	}
	t.Fatalf("Pi command args missing --session: %#v", args)
	return ""
}

func TestIntegrationWorkflowPiSessionsIsolateSameWorkdirExecutionsAndSupportRepair(t *testing.T) {
	t.Run("same-workdir implementer, multiple reviewers, and resumed repair", func(t *testing.T) {
		is := assert.New(t)
		must := require.New(t)
		fixture := newCommandWorkflow(t).withTaskRunner()
		taskID := fixture.withOpenTask()
		repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		fixture.options.Dependencies.FinalizationGit = publicationPreviewFor(repo)
		fixture.budget(4)
		fixture.configureAgentProfiles(agent.AgentDefaults{
			Implementer: "pi-impl",
			Reviewer:    "pi-reviewer",
		}, map[string]agent.Profile{
			"pi-impl":     {Harness: "pi", Model: "openai-codex/gpt-5.5", Thinking: "high"},
			"pi-reviewer": {Harness: "pi", Model: "openai-codex/gpt-5.5-mini"},
		})
		fixture.pipelines("multi-pi", map[string][]map[string]any{
			"multi-pi": {
				{"kind": "agent_review", "name": "correctness"},
				{"kind": "agent_review", "name": "architecture"},
			},
		})

		expectedSessionDir, err := fixture.paths.DataPath(filepath.Join("repos", "alpha", "sessions", taskID))
		must.NoError(err)

		type observedCapture struct {
			sessionID string
			tokens    int
			costMicro int64
			timing    *workmodel.ExecutionTiming
		}
		fixtures := []observedCapture{
			{sessionID: "pi-impl-1", tokens: 1200, costMicro: 2400, timing: &workmodel.ExecutionTiming{WorkingMillis: 10, ToolMillis: 3}},
			{sessionID: "pi-rev-correctness-1", tokens: 500, costMicro: 900},
			{sessionID: "pi-impl-1", tokens: 650, costMicro: 1300, timing: &workmodel.ExecutionTiming{WorkingMillis: 6, ToolMillis: 2}}, // resumed Attempt 2 on impl-1's session
			{sessionID: "pi-rev-correctness-2", tokens: 400, costMicro: 700},
			{sessionID: "pi-rev-architecture-2", tokens: 800, costMicro: 1500},
		}
		var captured []agent.UsageCaptureOptions
		var implSession taskstate.AgentSession
		var implStartedAt time.Time
		fixture.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			idx := len(captured)
			captured = append(captured, opts)
			must.Less(idx, len(fixtures), "unexpected extra usage capture %d", idx)
			item := fixtures[idx]
			resumed := opts.Launch != nil && opts.Launch.Mode == taskstate.AgentLaunchResumed
			logPath := opts.SessionPath
			reason := "matched_pi_session"
			if resumed {
				logPath = opts.Launch.SourceSession.LogPath
				reason = "matched_resumed_pi_session"
			} else {
				is.Equal(expectedSessionDir, filepath.Dir(logPath))
				is.Equal(".jsonl", filepath.Ext(logPath))
			}
			session := taskstate.AgentSession{ID: item.sessionID, LogPath: logPath}
			if idx == 0 {
				implSession = session
				implStartedAt = opts.StartedAt
			}
			return taskstate.RecordRunUsageOptions{
				Session:      &session,
				Model:        opts.Model,
				Usage:        &taskstate.AgentUsage{InputTokens: item.tokens - 100, OutputTokens: 100, TotalTokens: item.tokens},
				Timing:       item.timing,
				UsageCost:    piReportedCost(item.costMicro),
				UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: reason, CandidateCount: 1},
			}
		}
		fixture.options.Dependencies.InspectResumeSession = func(harness string, recorded *taskstate.AgentSession, dir string, _ map[string]string) (agent.ResumeSessionSnapshot, error) {
			must.Equal("pi", harness)
			must.Equal(&implSession, recorded)
			must.Equal(taskWorkflowRepoRoot, dir)
			return agent.ResumeSessionSnapshot{Session: implSession, StartedAt: implStartedAt}, nil
		}

		initialDone := aCompletion()
		repairDone := aRepairCompletion()
		fixture.agent.outcomes = append(fixture.agent.outcomes,
			// Attempt 1 implementation
			semanticAgentOutcome{completion: &initialDone, editWorktree: editFixtureCheckout(repo, func(w *memoryWorktree) { w.write("app.go", "package app\n") })},
			// Review 1 step 1 (correctness) sends back -> triggers autonomous follow-up repair
			semanticAgentOutcome{review: true, verdict: "send-back", findings: []taskstate.ReviewFinding{{
				Type: taskstate.FindingTypeBlocking, Title: "Add helper", Description: "Need helper", SuggestedAction: "Add it",
			}}},
			// Attempt 2 follow-up repair (resumes Attempt 1 Pi session)
			semanticAgentOutcome{completion: &repairDone, editWorktree: editFixtureCheckout(repo, func(w *memoryWorktree) { w.write("app.go", "package app\nfunc helper() {}\n") })},
			// Review 2 step 1 (correctness) approves
			semanticAgentOutcome{review: true},
			// Review 2 step 2 (architecture) approves
			semanticAgentOutcome{review: true},
		)

		fixture.mustExecute("task", "start", "--repo-root", "--interactive", "--pipeline", "multi-pi", taskID)
		stdout, stderr := fixture.run("", "task", "run", taskID)
		is.Contains(stdout, "Recorded completion for "+taskID)
		is.Contains(stderr, "◆ IMPLEMENTATION\n  Implementer: pi-impl\n")
		is.NotContains(stderr, "Attempt: 1\n")
		is.Contains(stderr, "◆ IMPLEMENTATION\n  Attempt: 2\n  Implementer: pi-impl\n  Follow-up: R1\n  Session: reused from attempt 1 (pi-impl-1)\n")
		is.NotContains(stderr, "◆ IMPLEMENTATION · resumed", "session reuse must not be presented as workflow resumption")
		is.Contains(stderr, "  ✓ Captured agent usage and costs\n")
		is.Equal([]string{
			"◆ PREPARATION",
			"◆ IMPLEMENTATION",
			"◆ REVIEW",
			"◆ IMPLEMENTATION",
			"◆ REVIEW",
			"◆ PUBLICATION",
			"◆ EXTERNAL REVIEW",
		}, extractPhaseHeadings(stderr), "multiple agent reviewers in one review attempt share one Review phase heading")
		is.Equal([]string{
			"  ◇ 1/2 · correctness · agent review · pi-reviewer",
			"  ◇ 1/2 · correctness · agent review · pi-reviewer",
			"  ◇ 2/2 · architecture · agent review · pi-reviewer",
		}, extractStepHeadings(stderr))
		beforeRepair, afterRepair, found := strings.Cut(stderr, "◆ IMPLEMENTATION\n  Attempt: 2\n")
		must.True(found)
		is.Regexp(`    ↩ Sent back for changes \(.+\)\n    Threads: 1 opened\n`, beforeRepair)
		is.Equal(2, strings.Count(afterRepair, "    ✓ Approved ("))
		is.NotContains(afterRepair, "    Threads:", "clean approvals must not repeat the prior attempt's thread activity")

		_, listErr := fixture.paths.ListDataFiles(filepath.Join("repos", "alpha", "sessions", taskID))
		must.NoError(listErr, "per-repo Pi sessions directory must exist")

		must.Len(fixture.agent.launches, 5)
		is.NotContains(fixture.agent.launches[0].command.Args, "--print")
		is.Contains(fixture.agent.launches[1].command.Args, "--print", "review stays non-interactive")
		must.Len(captured, 5)

		// All 5 executions ran in the same working directory.
		for i, launch := range fixture.agent.launches {
			is.Equal(taskWorkflowRepoRoot, launch.dir, "launch %d workdir", i)
		}

		// Fresh launches (0: impl, 1: correctness-1, 3: correctness-2, 4: architecture-2)
		// each got distinct per-repo session paths and preserved --name.
		freshIndices := []int{0, 1, 3, 4}
		distinctPaths := map[string]struct{}{}
		for _, idx := range freshIndices {
			args := fixture.agent.launches[idx].command.Args
			path := piSessionArgValue(t, args)
			is.Equal(expectedSessionDir, filepath.Dir(path))
			is.Equal(path, captured[idx].SessionPath)
			is.Contains(args, "--name")
			is.NotContains(distinctPaths, path, "fresh Pi launch %d must have a distinct session path", idx)
			distinctPaths[path] = struct{}{}
		}

		// Resumed repair (launch 2) reused Attempt 1's exact per-repo session file via --session.
		resumedArgs := fixture.agent.launches[2].command.Args
		is.Equal(implSession.LogPath, piSessionArgValue(t, resumedArgs))
		is.NotContains(resumedArgs, "--name")
		is.Empty(captured[2].SessionPath)
		must.NotNil(captured[2].Launch)
		is.Equal(taskstate.AgentLaunchResumed, captured[2].Launch.Mode)
		is.Equal(&implSession, captured[2].Launch.SourceSession)
		is.False(captured[2].StartedAt.Before(captured[0].StartedAt))

		// Persisted telemetry keeps each execution's native session ID, path, tokens, and cost distinct.
		saved, _ := fixture.loadFinalTask(taskID)
		must.Len(saved.Runs, 2)
		is.Equal("pi-impl-1", saved.Runs[0].Execution.Session.ID)
		is.Equal(implSession.LogPath, saved.Runs[0].Execution.Session.LogPath)
		is.Equal(1200, saved.Runs[0].Execution.Usage.TotalTokens)
		is.Equal(int64(2400), saved.Runs[0].Execution.UsageCost.AmountMicroUSD)
		is.Equal("pi-impl-1", saved.Runs[1].Execution.Session.ID)
		is.Equal(implSession.LogPath, saved.Runs[1].Execution.Session.LogPath)
		is.Equal(650, saved.Runs[1].Execution.Usage.TotalTokens)
		is.Equal(int64(1300), saved.Runs[1].Execution.UsageCost.AmountMicroUSD)
		stats, _ := fixture.mustExecute("task", "stats", taskID)
		is.Regexp(`(?m)^implementation\s+2\s+\S+\s+16ms\s+11ms\s+5ms\s+2/2\s+2/2\s`, stats)

		must.Len(saved.Reviews, 2)
		rev1Step := saved.Reviews[0].Steps[0].Execution
		rev2Step1 := saved.Reviews[1].Steps[0].Execution
		rev2Step2 := saved.Reviews[1].Steps[1].Execution
		is.False(rev1Step.Interactive)
		is.Equal("pi-rev-correctness-1", rev1Step.Session.ID)
		is.Equal(int64(900), rev1Step.UsageCost.AmountMicroUSD)
		is.Equal("pi-rev-correctness-2", rev2Step1.Session.ID)
		is.Equal(int64(700), rev2Step1.UsageCost.AmountMicroUSD)
		is.Equal("pi-rev-architecture-2", rev2Step2.Session.ID)
		is.Equal(int64(1500), rev2Step2.UsageCost.AmountMicroUSD)
		is.NotEqual(rev2Step1.Session.LogPath, rev2Step2.Session.LogPath)
	})

	t.Run("sync-conflict resolution allocates per-repo Pi session path", func(t *testing.T) {
		is := assert.New(t)
		must := require.New(t)
		f := newDeliveredSyncFixture(t)
		f.pr.repo.advanceOriginMain("upstream change")
		f.resolvingAgent(nil)
		f.mustExecute("task", "config", f.taskID, "--interactive")
		f.configureAgentProfiles(agent.AgentDefaults{
			Implementer:          "impl-pi",
			SyncConflictResolver: "sync-pi",
		}, map[string]agent.Profile{
			"impl-pi": {Harness: "pi", Model: "openai-codex/gpt-5.5"},
			"sync-pi": {Harness: "pi", Model: "openai-codex/gpt-5.5-mini", Thinking: "medium"},
		})
		expectedSessionDir, err := f.paths.DataPath(filepath.Join("repos", "alpha", "sessions", f.taskID))
		must.NoError(err)

		var syncCapture agent.UsageCaptureOptions
		f.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			syncCapture = opts
			return taskstate.RecordRunUsageOptions{
				Session:      &taskstate.AgentSession{ID: "pi-sync-1", LogPath: opts.SessionPath},
				Model:        opts.Model,
				Usage:        &taskstate.AgentUsage{InputTokens: 200, OutputTokens: 50, TotalTokens: 250},
				UsageCost:    piReportedCost(610),
				UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session", CandidateCount: 1},
			}
		}

		stdout, stderr := f.run("", "task", "run", f.taskID)
		is.Empty(stdout)
		is.Contains(stderr, "  ✓ Resolved conflicts locally at ")
		is.Contains(stderr, "  ✓ Pushed orpheus/"+f.taskID+" (")

		launch := f.agent.launches[len(f.agent.launches)-1]
		syncSessionPath := piSessionArgValue(t, launch.command.Args)
		is.Equal(expectedSessionDir, filepath.Dir(syncSessionPath))
		is.Equal(".jsonl", filepath.Ext(syncSessionPath))
		is.Equal(syncSessionPath, syncCapture.SessionPath)
		is.Contains(launch.command.Args, "--print")
		is.Contains(launch.command.Args, "--name")

		saved, _ := f.loadFinalTask(f.taskID)
		finished := finishedSyncConflictExecution(t, saved)
		is.False(finished.Interactive)
		must.NotNil(finished.Session)
		is.Equal("pi-sync-1", finished.Session.ID)
		is.Equal(syncSessionPath, finished.Session.LogPath)
		must.NotNil(finished.Usage)
		is.Equal(250, finished.Usage.TotalTokens)
		must.NotNil(finished.UsageCost)
		is.Equal(int64(610), finished.UsageCost.AmountMicroUSD)
	})
}

func TestIntegrationWorkflowDoctorUsesDirectPiSessionPathAndPreservesHistoricalFallback(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t)
	repoDir := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repoDir: {tasks: []taskmodel.Task{
		{ID: "op-direct", Title: "Direct", Status: taskmodel.StatusInProgress, IssueType: taskmodel.IssueTypeTask},
		{ID: "op-legacy", Title: "Legacy", Status: taskmodel.StatusInProgress, IssueType: taskmodel.IssueTypeTask},
	}}})
	fixture.options.Dependencies.DoctorEffects.SameSession = func(left, right *taskstate.AgentSession) (bool, error) {
		return *left == *right, nil
	}
	start := workflowTime("2026-12-10T10:00:00Z")

	// 1. Interrupted fresh Pi run with a pre-allocated per-repo session path and empty native ID.
	directPath, err := fixture.paths.DataPath(filepath.Join("repos", "alpha", "sessions", "op-direct", "2026-12-10T10-00-00-000Z_abc.jsonl"))
	must.NoError(err)
	directWork := workmodel.State{
		RepositoryID: "alpha",
		TaskID:       "op-direct",
		Workflows: []workmodel.Workflow{{
			Config: workmodel.WorkflowConfig{Implementer: "pi-impl"},
			Phases: []workmodel.Phase{
				&workmodel.PreparationPhase{
					Context:       &workmodel.WorkContext{Directory: repoDir, TaskBranch: "orpheus/op-direct", CheckpointRef: "refs/orpheus/b1", Baseline: workmodel.CodeIdentity{Commit: "b1", Tree: "t1"}},
					EstablishedAt: new(start),
				},
				&workmodel.ImplementationPhase{
					Execution: workmodel.AgentExecution{
						Profile:     "pi-impl",
						Harness:     "pi",
						Model:       "openai-codex/gpt-5.5",
						Command:     "pi",
						Args:        []string{"--session", directPath, "--model", "openai-codex/gpt-5.5"},
						SessionName: "(op-direct) Direct",
						Session:     &workmodel.Session{LogPath: directPath},
						StartedAt:   start.Add(time.Minute),
						Process:     &workmodel.InterruptedProcess{At: start.Add(2 * time.Minute), Reason: "process absent", Trigger: "doctor"},
					},
				},
			},
		}},
	}
	saveReaderHistory(t, fixture, directWork)

	// 2. Historical Pi run without a recorded session path (must fall back to discovery).
	legacyPath := "/fixture/legacy-pi/2026-12-10T10-05-00-000Z_legacy.jsonl"
	legacyWork := workmodel.State{
		RepositoryID: "alpha",
		TaskID:       "op-legacy",
		Workflows: []workmodel.Workflow{{
			Config: workmodel.WorkflowConfig{Implementer: "pi-impl"},
			Phases: []workmodel.Phase{
				&workmodel.PreparationPhase{
					Context:       &workmodel.WorkContext{Directory: repoDir, TaskBranch: "orpheus/op-legacy", CheckpointRef: "refs/orpheus/b2", Baseline: workmodel.CodeIdentity{Commit: "b2", Tree: "t2"}},
					EstablishedAt: new(start.Add(4 * time.Minute)),
				},
				&workmodel.ImplementationPhase{
					Execution: workmodel.AgentExecution{
						Profile:     "pi-impl",
						Harness:     "pi",
						Model:       "openai-codex/gpt-5.5",
						Command:     "pi",
						Args:        []string{"--model", "openai-codex/gpt-5.5"},
						SessionName: "(op-legacy) Legacy",
						StartedAt:   start.Add(5 * time.Minute),
						Process:     &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: start.Add(6 * time.Minute)},
					},
				},
			},
		}},
	}
	saveReaderHistory(t, fixture, legacyWork)

	var seenDirectPath, seenLegacyFallback bool
	withDoctorCapture(t, fixture, func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		must.Equal("pi", opts.Harness)
		must.Equal([]string{repoDir}, opts.ExecutionDirs)
		switch opts.SessionName {
		case "(op-direct) Direct":
			seenDirectPath = true
			must.Equal(directPath, opts.SessionPath)
			must.True(opts.ObservedExitAt.IsZero(), "interrupted Pi run has no observed exit timestamp")
			return taskstate.RecordRunUsageOptions{
				Session:      &taskstate.AgentSession{ID: "pi-direct-native", LogPath: directPath},
				Model:        "openai-codex/gpt-5.5",
				Usage:        &taskstate.AgentUsage{InputTokens: 300, OutputTokens: 80, TotalTokens: 380},
				Timing:       &workmodel.ExecutionTiming{WorkingMillis: 12500, ToolMillis: 2500},
				UsageCost:    piReportedCost(1420),
				UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session", CandidateCount: 1},
			}
		case "(op-legacy) Legacy":
			seenLegacyFallback = true
			must.Empty(opts.SessionPath, "historical Pi execution without recorded path must use directory discovery fallback")
			return taskstate.RecordRunUsageOptions{
				Session:      &taskstate.AgentSession{ID: "pi-legacy-native", LogPath: legacyPath},
				Model:        "openai-codex/gpt-5.5",
				Usage:        &taskstate.AgentUsage{InputTokens: 150, OutputTokens: 40, TotalTokens: 190},
				Timing:       &workmodel.ExecutionTiming{WorkingMillis: 12000},
				UsageCost:    piReportedCost(710),
				UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session", CandidateCount: 1},
			}
		default:
			t.Fatalf("unexpected doctor capture options: %#v", opts)
			return taskstate.RecordRunUsageOptions{}
		}
	})

	preview, stderr, err := fixture.execute("doctor")
	must.NoError(err, stderr)
	is.True(seenDirectPath)
	is.True(seenLegacyFallback)
	is.Contains(preview, "op-direct")
	is.Contains(preview, "op-legacy")
	is.Contains(preview, "would_recover")

	fixOut, stderr, err := fixture.execute("doctor", "--fix")
	must.NoError(err, stderr)
	is.Contains(fixOut, "recovered")

	store := taskstate.NewStore(fixture.paths)
	directSaved, err := store.Load("alpha", "op-direct")
	must.NoError(err)
	must.Len(directSaved.Runs, 1)
	is.Equal(&taskstate.AgentSession{ID: "pi-direct-native", LogPath: directPath}, directSaved.Runs[0].Execution.Session)
	is.Equal(380, directSaved.Runs[0].Execution.Usage.TotalTokens)
	is.Equal(int64(1420), directSaved.Runs[0].Execution.UsageCost.AmountMicroUSD)
	stats, _ := fixture.mustExecute("task", "stats", "op-direct")
	is.Regexp(`(?m)^implementation\s+1\s+-\s+12\.5s\s+10s\s+2\.5s\s+0/1\s+1/1\s`, stats)

	legacySaved, err := store.Load("alpha", "op-legacy")
	must.NoError(err)
	must.Len(legacySaved.Runs, 1)
	is.Equal(&taskstate.AgentSession{ID: "pi-legacy-native", LogPath: legacyPath}, legacySaved.Runs[0].Execution.Session)
	is.Equal(190, legacySaved.Runs[0].Execution.Usage.TotalTokens)
	is.Equal(int64(710), legacySaved.Runs[0].Execution.UsageCost.AmountMicroUSD)

	rejectDoctorCapture(t, fixture)
	repeat, stderr, err := fixture.execute("doctor")
	must.NoError(err, stderr)
	is.Contains(repeat, "No supported agent usage telemetry issues found.")
}
