//go:build integration

package cli_test

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const antigravityWorkflowFixtureRoot = "/fixture/antigravity"

type antigravitySessionRecorder struct {
	session      taskstate.AgentSession
	captures     []agent.UsageCaptureOptions
	inspectCalls int
}

func (r *antigravitySessionRecorder) onlyCapture(t *testing.T) agent.UsageCaptureOptions {
	t.Helper()
	require.Len(t, r.captures, 1)
	return r.captures[0]
}

func antigravityWorkflowSession(convID string) taskstate.AgentSession {
	return taskstate.AgentSession{
		ID:      convID,
		LogPath: filepath.Join(antigravityWorkflowFixtureRoot, "brain", convID, ".system_generated", "logs", "transcript.jsonl"),
	}
}

func antigravityMatchedSessionUsage(convID string, resumed bool) taskstate.RecordRunUsageOptions {
	session := antigravityWorkflowSession(convID)
	reason := "matched_antigravity_session"
	if resumed {
		reason = "matched_resumed_antigravity_session"
	}
	return taskstate.RecordRunUsageOptions{
		Session: &session,
		Model:   "gemini-4-neon-high",
		Usage: &taskstate.AgentUsage{
			InputTokens:       12_000,
			CachedInputTokens: 10_000,
			OutputTokens:      800,
			TotalTokens:       22_800,
		},
		UsageCost: &taskstate.AgentUsageCost{
			Kind:           agent.UsageCostKindEstimatedAPIEquivalent,
			Currency:       "USD",
			AmountMicroUSD: 49_500,
			Source:         "Google Gemini API pricing",
			Notes:          "API-equivalent estimate only; may not match subscription billing or vendor invoices.",
			Pricing: &taskstate.AgentUsagePricing{
				Provider:                  "google",
				Model:                     "gemini-4-neon",
				ServiceTier:               "standard",
				EffectiveDate:             "2026-11-18",
				Unit:                      "usd_per_1m_tokens",
				InputUSDPerMillionTokens:  "3",
				CachedUSDPerMillionTokens: "0.15",
				OutputUSDPerMillionTokens: "15",
				Source:                    "Google Gemini API pricing",
				SourceAccessed:            "2026-12-10",
			},
		},
		UsageCapture: taskstate.AgentUsageCapture{
			Status:         taskstate.UsageCaptureCaptured,
			Reason:         reason,
			CandidateCount: 1,
		},
	}
}

func antigravityAmbiguousSessionUsage(sessionName, dir string, convIDs ...string) taskstate.RecordRunUsageOptions {
	startedAt := workflowTime("2026-07-07T10:20:00Z")
	candidates := make([]taskstate.UsageCaptureCandidate, 0, len(convIDs))
	for i, convID := range convIDs {
		session := antigravityWorkflowSession(convID)
		offset := time.Duration(i*2+1) * time.Second
		candidates = append(candidates, taskstate.UsageCaptureCandidate{
			SessionID:         session.ID,
			SessionName:       sessionName,
			LogPath:           session.LogPath,
			CWD:               dir,
			StartedAt:         startedAt.Add(offset),
			StartOffsetMillis: offset.Milliseconds(),
		})
	}
	return taskstate.RecordRunUsageOptions{
		UsageCapture: taskstate.AgentUsageCapture{
			Status:         taskstate.UsageCaptureAmbiguous,
			Reason:         "multiple_matching_antigravity_sessions",
			CandidateCount: len(candidates),
		},
		Candidates: candidates,
	}
}

func (f *workflowFixture) captureAntigravitySession(convID string) *antigravitySessionRecorder {
	f.t.Helper()
	f.options.Environment["ANTIGRAVITY_CLI_DIR"] = antigravityWorkflowFixtureRoot
	recorder := &antigravitySessionRecorder{session: antigravityWorkflowSession(convID)}
	captured := antigravityMatchedSessionUsage(convID, false)
	f.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		recorder.captures = append(recorder.captures, opts)
		return captured
	}
	return recorder
}

func (f *workflowFixture) captureAntigravityAmbiguousSessions(convIDs ...string) *antigravitySessionRecorder {
	f.t.Helper()
	f.options.Environment["ANTIGRAVITY_CLI_DIR"] = antigravityWorkflowFixtureRoot
	recorder := &antigravitySessionRecorder{}
	f.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		recorder.captures = append(recorder.captures, opts)
		return antigravityAmbiguousSessionUsage(opts.SessionName, opts.ExecutionDir, convIDs...)
	}
	return recorder
}

func assertAmbiguousAntigravityOutput(t *testing.T, stderr, sessionName, dir string, convIDs ...string) {
	t.Helper()
	assert.Contains(t, stderr, "antigravity session attribution is ambiguous")
	assert.Contains(t, stderr, "multiple_matching_antigravity_sessions")
	assert.Contains(t, stderr, fmt.Sprintf("candidates=%d", len(convIDs)))
	assert.Contains(t, stderr, "name="+sessionName)
	assert.Contains(t, stderr, "cwd="+dir)
	for i, convID := range convIDs {
		session := antigravityWorkflowSession(convID)
		assert.Contains(t, stderr, "id="+convID)
		assert.Contains(t, stderr, "log="+session.LogPath)
		assert.Contains(t, stderr, fmt.Sprintf("offset=%ds", i*2+1))
	}
}

func (f *taskWorkflowFixture) withAntigravityTaskReadyForRepair(profileName string) string {
	f.t.Helper()
	taskID := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	f.options.Dependencies.FinalizationGit = publicationPreviewFor(repo)
	f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "original\n") })
	f.configureImplementer(profileName, agent.Profile{Harness: "antigravity", Model: "gemini-2.5-pro", Interactive: true})
	f.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) { w.write("filters.conf", "fixed\n") })
	return taskID
}

func (f *taskWorkflowFixture) resumeAntigravitySession(taskID, convID string) *antigravitySessionRecorder {
	f.t.Helper()
	return f.wireAntigravityRepairSession(taskID, convID, nil)
}

func (f *taskWorkflowFixture) failAntigravityResumeSession(taskID, convID string, inspectErr error) *antigravitySessionRecorder {
	f.t.Helper()
	return f.wireAntigravityRepairSession(taskID, convID, inspectErr)
}

func (f *taskWorkflowFixture) wireAntigravityRepairSession(taskID, convID string, inspectErr error) *antigravitySessionRecorder {
	f.t.Helper()
	f.options.Environment["ANTIGRAVITY_CLI_DIR"] = antigravityWorkflowFixtureRoot
	_, worktree := f.expectedTarget(taskID)
	recorder := &antigravitySessionRecorder{session: antigravityWorkflowSession(convID)}
	var startedAt time.Time
	var sessionName string

	f.options.Dependencies.InspectResumeSession = func(harness string, recorded *taskstate.AgentSession, dir string, env map[string]string) (agent.ResumeSessionSnapshot, error) {
		recorder.inspectCalls++
		require.Equal(f.t, "antigravity", harness)
		require.Equal(f.t, antigravityWorkflowFixtureRoot, env["ANTIGRAVITY_CLI_DIR"])
		require.Equal(f.t, &recorder.session, recorded)
		require.Equal(f.t, worktree, dir)
		if inspectErr != nil {
			return agent.ResumeSessionSnapshot{}, inspectErr
		}
		return agent.ResumeSessionSnapshot{
			Session:    recorder.session,
			StartedAt:  startedAt,
			LaunchName: sessionName + " - " + agent.RenderBootstrapPrompt(),
		}, nil
	}
	f.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		recorder.captures = append(recorder.captures, opts)
		require.Equal(f.t, "antigravity", opts.Harness)
		require.Equal(f.t, worktree, opts.ExecutionDir)
		require.Equal(f.t, antigravityWorkflowFixtureRoot, opts.Env["ANTIGRAVITY_CLI_DIR"])
		if len(recorder.captures) == 1 {
			startedAt = opts.StartedAt
			sessionName = opts.SessionName
			return antigravityMatchedSessionUsage(convID, false)
		}
		if inspectErr != nil {
			return taskstate.RecordRunUsageOptions{
				UsageCapture: taskstate.AgentUsageCapture{
					Status: taskstate.UsageCaptureUnknown,
					Reason: "no_matching_antigravity_session",
				},
			}
		}
		return antigravityMatchedSessionUsage(convID, true)
	}
	return recorder
}

type antigravityExecutionSeed struct {
	implementationName      string
	reviewName              string
	recordedReviewSessionID string
	syncConflictName        string
}

func (f *workflowFixture) seedAntigravityExecutions(repoID, taskID, repoDir string, seed antigravityExecutionSeed) {
	f.t.Helper()
	start := workflowTime("2026-07-07T10:00:00Z")
	snapshot := readerDeliveredHistory(f.t, repoID, taskID, repoDir, "orpheus/"+taskID, start)
	w := &snapshot.Workflows[0]

	impl := &w.Phases[1].(*workmodel.ImplementationPhase).Execution
	impl.Profile, impl.Harness, impl.Model, impl.Command = "agy-impl", "antigravity", "gemini-2.5-pro", "agy"
	impl.SessionName = seed.implementationName
	impl.Session = nil
	impl.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageUnknown, Reason: "no_matching_antigravity_session"}

	review := &w.Phases[2].(*workmodel.ReviewPhase).Steps[0].(*workmodel.AgentReviewStep).Execution
	review.Profile, review.Harness, review.Model, review.Command = "agy-review", "antigravity", "gemini-2.5-flash", "agy"
	review.SessionName = seed.reviewName
	review.Session = &workmodel.Session{ID: seed.recordedReviewSessionID}
	review.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageUnknown, Reason: "no_matching_antigravity_session"}

	syncStart := workflowTime("2026-07-07T10:20:00Z")
	w.Phases[4].(*workmodel.ExternalReviewPhase).BranchSyncs = []workmodel.BranchSync{{
		StartedAt:  syncStart,
		Checkpoint: workmodel.BranchSyncCheckpoint{LocalHead: "fixture-output", RemoteHead: "fixture-output", MergeSource: "destination-head"},
		ConflictResolution: &workmodel.ConflictResolution{
			Files: []string{"conflict.txt"},
			Execution: workmodel.AgentExecution{
				Profile:      "agy-sync",
				Harness:      "antigravity",
				Model:        "gemini-2.5-flash",
				Command:      "agy",
				SessionName:  seed.syncConflictName,
				StartedAt:    syncStart,
				Process:      &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: syncStart.Add(2 * time.Minute)},
				UsageCapture: workmodel.UsageCapture{Status: workmodel.UsageUnknown, Reason: "no_matching_antigravity_session"},
			},
		},
		LocalCommit: &workmodel.BranchSyncCommit{Head: "merge123", ObservedAt: syncStart.Add(3 * time.Minute)},
		Push:        &workmodel.BranchSyncPush{ObservedAt: syncStart.Add(4 * time.Minute)},
	}}
	saveReaderHistory(f.t, f, snapshot)
}

func (f *workflowFixture) supplyAntigravityDoctorCaptures(repoDir string, bySessionName map[string]taskstate.RecordRunUsageOptions) {
	f.t.Helper()
	f.options.Environment["ANTIGRAVITY_CLI_DIR"] = antigravityWorkflowFixtureRoot
	f.options.Dependencies.DoctorEffects.SameSession = func(left, right *taskstate.AgentSession) (bool, error) {
		return left != nil && right != nil && *left == *right, nil
	}
	withDoctorCapture(f.t, f, func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		require.Equal(f.t, "antigravity", opts.Harness)
		require.Equal(f.t, []string{repoDir}, opts.ExecutionDirs)
		require.Equal(f.t, antigravityWorkflowFixtureRoot, opts.Env["ANTIGRAVITY_CLI_DIR"])
		result, ok := bySessionName[opts.SessionName]
		if !ok {
			f.t.Fatalf("unexpected capture session name %q", opts.SessionName)
		}
		return result
	})
}

func finishedSyncConflictExecution(t *testing.T, state taskstate.TaskState) *taskstate.AgentExecution {
	t.Helper()
	for _, ev := range state.Events {
		if ev.Type == taskstate.EventSyncConflictFinished && ev.Execution != nil {
			return ev.Execution
		}
	}
	t.Fatal("missing finished sync-conflict execution")
	return nil
}
