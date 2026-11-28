//go:build integration

package cli_test

import (
	"io"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/workflow/implementation"

	"context"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskReviewFreshBlockerDispositionsStartFreshCLIPipeline(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newReviewWorkflowFixture(t, "op-main", "Review fresh dispositions", "Resolve old blockers first.")
	paths := fixture.paths
	check := fixture.check("fresh-check", checkResult{stdout: "fresh pipeline\n"})
	fixture.pipelines("standard", map[string][]map[string]any{
		"standard": {{"kind": "check", "name": "unit", "command": check}},
	})
	seedReviewBeforeCapturedContinuation(t, fixture)
	before, _ := fixture.loadFinalTask("op-main")
	fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
	_, _, err := fixture.runError("a\nVerified\nw\nAccepted\n", "task", "run", "op-main")
	must.ErrorIs(err, review.ErrInteractionRequired)
	preserved, _ := fixture.loadFinalTask("op-main")
	is.Equal(before, preserved)
	is.Empty(fixture.checkCalls)
	fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }

	stdout, stderr := fixture.run("a\nVerified direct repair.\nw\nAccepted compatibility risk.\n", "task", "run", "op-main")

	is.Contains(stdout, "fresh pipeline")
	is.Contains(stdout, "Review passed for op-main")
	is.Contains(stderr, "Open blocking findings from the latest review")
	is.Contains(stderr, "Manual address reason")
	is.Contains(stderr, "Waiver reason")
	var state taskstate.TaskState
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-main.yaml"), &state))
	must.Len(state.Reviews, 2)
	prior := state.Reviews[0]
	must.Len(prior.Findings, 2)
	is.Equal("Verified direct repair.", prior.Findings[0].AddressedManually)
	is.Equal("Accepted compatibility risk.", prior.Findings[1].Waiver)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(2, latest.Attempt)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	is.Empty(latest.Findings)
	assertUnconsentedPublication(t, state)
}

func TestIntegrationWorkflowTaskReviewAutonomousFollowUpResumesCompatiblePiSession(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newReviewDispatchFixture(t, "op-resume-session")
	paths := fixture.paths
	fixture.pipelines("standard", map[string][]map[string]any{
		"standard": {
			{"kind": "manual", "name": "approval"},
			{"kind": "check", "name": "status", "command": fixture.candidateCheck()},
		},
	})
	fixture.budget(4)
	fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "pi-impl"}, map[string]agent.Profile{
		"pi-impl": {Harness: "pi", Model: "gpt-5"},
	})
	session := taskstate.AgentSession{ID: "session-1", LogPath: "/fixture/pi/session-1.jsonl"}
	fixture.mustRemainOffDisk(session.LogPath)
	fixture.options.Dependencies.InspectResumeSession = func(harness string, recorded *taskstate.AgentSession, dir string, _ map[string]string) (agent.ResumeSessionSnapshot, error) {
		must.Equal("pi", harness)
		must.Equal(&session, recorded)
		must.Equal(taskWorkflowRepoRoot, dir)
		return agent.ResumeSessionSnapshot{
			Session: session,
			// The session's current totals can differ from the earlier capture.
			Usage: &taskstate.AgentUsage{InputTokens: 10, OutputTokens: 8, TotalTokens: 18},
		}, nil
	}
	captures := 0
	fixture.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		captures++
		if captures == 1 {
			is.Equal("pi", opts.Harness)
			is.Equal(taskWorkflowRepoRoot, opts.ExecutionDir)
			return taskstate.RecordRunUsageOptions{
				Session:      &session,
				Usage:        &taskstate.AgentUsage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15},
				UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session"},
			}
		}
		return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "not checked by scenario"}}
	}
	implementation := aCompletion()
	repair := aRepairCompletion()
	fixture.agent.outcomes = append(fixture.agent.outcomes,
		semanticAgentOutcome{completion: &implementation},
		semanticAgentOutcome{completion: &repair, mutateCandidate: func() { fixture.candidate.contents = "pass\n" }},
	)

	runStdout, runStderr := fixture.run("", "task", "run", "--repo-root", "--agent", "pi-impl", "op-resume-session")
	is.Contains(runStdout, "Recorded completion for op-resume-session")
	is.Contains(runStderr, "Review for op-resume-session is waiting for manual step \"approval\"")
	reviewStdout, reviewStderr := fixture.run("a\nk\na\n", "task", "run", "op-resume-session")

	is.Contains(reviewStdout, "Review passed for op-resume-session")
	is.Contains(reviewStderr, "Autonomous review follow-up for op-resume-session targets review attempt 1 finding(s) 1.")
	must.Len(fixture.agent.launches, 2)
	must.Len(fixture.agent.contexts, 2)
	is.Contains(fixture.agent.contexts[0], "- Run attempt: 1")
	is.Contains(fixture.agent.contexts[1], "- Run attempt: 2")
	is.Contains(fixture.agent.contexts[1], "Required blocking findings:")
	is.Contains(fixture.agent.contexts[1], "call `orpheus agent done` exactly once for the current attempt")
	args := fixture.agent.launches[1].command.Args
	sessionArg := -1
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--session" {
			sessionArg = i
			break
		}
	}
	must.NotEqual(-1, sessionArg, "resumed command args: %#v", args)
	is.Equal(session.LogPath, args[sessionArg+1])
	var state taskstate.TaskState
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-resume-session.yaml"), &state))
	must.Len(state.Runs, 2)
	is.Nil(state.Runs[0].Execution.Launch, "initial implementations must not select a prior session")
	must.NotNil(state.Runs[0].Completion)
	is.Equal(implementation.CommitSubject, state.Runs[0].Completion.CommitSubject)
	must.NotNil(state.Runs[1].Completion)
	is.Equal(repair.CommitSubject, state.Runs[1].Completion.CommitSubject)
	launch := state.Runs[1].Execution.Launch
	must.NotNil(launch)
	is.Equal(taskstate.AgentLaunchResumed, launch.Mode)
	is.Equal(1, launch.SourceRunAttempt)
	is.Equal(&state.Runs[0].Address, launch.SourceExecution)
	must.NotNil(launch.SourceSession)
	is.Equal(session, *launch.SourceSession)
	must.NotNil(launch.UsageBaseline)
	is.Equal(18, launch.UsageBaseline.TotalTokens, "resume uses the inspected total, not prior usage capture")
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
}

func seedReviewBeforeCapturedContinuation(t *testing.T, f *reviewWorkflowFixture) {
	t.Helper()
	capture := implementation.Service{Paths: f.paths, Store: workstate.NewStore(f.paths), Git: f.candidate}
	view, _ := f.loadFinalTask("op-main")
	_, err := capture.Capture(context.Background(), view.Runs[0].Address)
	require.NoError(t, err)
	prior, err := f.taskStore.SeedReview("alpha", "op-main", review.Reservation{Pipeline: "prior", Contract: work.ReviewContract{PipelineKey: "prior", Slots: []work.ReviewSlot{{Kind: work.ReviewCheck, ConfigKey: "lint"}}}, Scope: work.ReviewScope{Requirements: "Prior task requirements", Output: work.OutputRef{Phase: 1}, Destination: &work.Destination{Remote: "origin", Branch: "main", Commit: "initial-commit"}}})
	require.NoError(t, err)
	_, err = f.taskStore.ObserveStep("alpha", "op-main", prior.Attempt, review.StepObservation{Address: prior.Address, Kind: taskstate.ReviewStepKindCheck, Name: "lint", ExitCode: fixtureExitCode(7), ObservedAt: time.Now().UTC(), Findings: []taskstate.ReviewFinding{{Type: taskstate.FindingTypeBlocking, Step: "lint", Title: "Lint failure", Description: "Fix the lint failure."}, {Type: taskstate.FindingTypeBlocking, Step: "lint", Title: "Second blocker", Description: "Waive with an explicit reason."}}})
	require.NoError(t, err)
	continuation, err := f.taskStore.SeedImplementation("alpha", "op-main", implementation.Reservation{Agent: "fixture-manual-continuation"})
	require.NoError(t, err)
	_, err = f.taskStore.CompleteImplementation(continuation.Address, taskstate.CompleteRunOptions{CommitSubject: "fix: direct operator repair", CommitBody: "An independently completed continuation before fresh review.", PRDescription: "Original feature content remains authoritative.", TechnicalExplanation: "Explicit synthetic continuation history."})
	require.NoError(t, err)
	_, err = f.taskStore.ObserveProcess(continuation.Address, &work.ExitedProcess{Code: fixtureExitCode(0), At: time.Now().UTC()}, 0)
	require.NoError(t, err)
	_, err = capture.Capture(context.Background(), continuation.Address)
	require.NoError(t, err)
}
