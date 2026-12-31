//go:build workflow

package cli_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskSyncPollsExistingPRURLWithoutPushOrMutation(t *testing.T) {
	for _, missingMetadata := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing metadata=%t", missingMetadata), func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			taskID, checkout, pr := f.withDeliveredPR()
			// Unsupported worktree metadata still permits polling, but never a Git update.
			before, item := f.loadFinalTask(taskID)
			item.Metadata[taskmodel.MetadataWorktree] = "/fixture/unused-worktree"
			item.Metadata[taskmodel.MetadataPRURL] = " " + fixturePRURL + " "
			if missingMetadata {
				delete(item.Metadata, taskmodel.MetadataWorktree)
				delete(item.Metadata, taskmodel.MetadataBranch)
			}
			f.backend.tasks[item.ID] = item
			reads := pr.statusReads
			public := checkout.head

			stdout, stderr := f.run("", "task", "run", item.ID)

			assert.Contains(t, stderr, strings.Join([]string{
				"◆ EXTERNAL REVIEW · resumed",
				"  PR: " + fixturePRURL,
				"  Branch: " + checkout.branch + " → main",
				"",
				"  PR still open",
			}, "\n")+"\n")
			assert.Equal(t, 1, strings.Count(stderr, "  PR still open\n"))
			if missingMetadata {
				assert.Contains(t, stderr, "  ! Branch sync skipped: task metadata target is incomplete or unsupported: orpheus.branch is missing\n")
			} else {
				assert.Contains(t, stderr, `  ! Branch sync skipped: task metadata target is incomplete or unsupported: orpheus.branch="`+checkout.branch+`" and orpheus.worktree="/fixture/unused-worktree" do not match`)
			}
			assert.NotContains(t, stderr, "Branch up to date")
			assert.NotContains(t, stderr, "Pushed "+checkout.branch)
			assert.Empty(t, stdout)
			assert.Equal(t, reads+1, pr.statusReads)
			after, task := f.loadFinalTask(taskID)
			assert.Equal(t, before, after, "polling does not alter the delivered workflow")
			assert.Equal(t, item, task)
			assert.Equal(t, public, checkout.head)
			assert.Equal(t, public, pr.repo.originHeads[checkout.branch])
		})
	}
}

func assertSyncUnchanged(t *testing.T, f *syncWorkflowFixture, initial taskstate.TaskState, before taskmodel.Task) {
	t.Helper()
	state, item := f.loadFinalTask(before.ID)
	assert.Equal(t, before, item)
	assert.Equal(t, initial, state, "polling/refusal cannot alter the already recorded workflow")
	assert.Equal(t, f.checkout.head, f.remoteHead())
}

func TestIntegrationWorkflowTaskSyncRecordsConflictResolutionUsageTelemetry(t *testing.T) {
	for _, batch := range []bool{false, true} {
		t.Run(fmt.Sprintf("batch=%t", batch), func(t *testing.T) {
			f := newDeliveredSyncFixture(t)
			// Configuration can change after the PR was opened. Instructions still
			// describe the destination captured for that PR, including the newer merge source.
			registered := f.loadFinalRegistry()
			registered.Repos[0].DefaultBranch = "release/other"
			require.NoError(t, f.registryStore.Save(registered))
			f.pr.repo.advanceOriginMain("upstream change")
			f.resolvingAgent(nil)
			f.agent.outcomes[0].captureContext = true
			f.agent.outcomes[0].readStdin = true
			f.agent.outcomes[0].runCommands = checkConflictContextOwnership(t)
			origMutate := f.agent.outcomes[0].mutateCandidate
			lockFreeDuringAgent := false
			f.agent.outcomes[0].mutateCandidate = func() {
				// Conflict-resolution agent execution must run without holding the global mutation lock.
				require.NoError(t, state.WithGlobalMutationLock(f.paths, "competing mutation during conflict resolution", func() error {
					lockFreeDuringAgent = true
					return nil
				}))
				origMutate()
			}
			files := []string{"conflict.txt", " café\n.txt "}
			f.syncGit.conflicts = files
			const usageRoot = "/fixture/sync-usage/codex"
			f.options.Environment["CODEX_HOME"] = usageRoot
			f.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				_, dir := f.expectedTarget(f.taskID)
				require.Len(t, f.agent.launches, 2)
				assert.True(t, f.agent.launches[1].returned, "usage capture must wait for resolver cleanup")
				assert.NoError(t, opts.Context.Err())
				require.NotNil(t, f.agent.launches[1].exit)
				assert.Equal(t, f.agent.launches[1].exit.At, opts.ObservedExitAt)
				assert.Equal(t, map[string]string{"CODEX_HOME": usageRoot, "HOME": commandWorkflowRoot(t) + "/home"}, opts.Env)
				assert.Equal(t, "codex", opts.Harness)
				assert.Equal(t, dir, opts.ExecutionDir)
				assert.Equal(t, "sync-conflict-"+f.taskID, opts.SessionName)
				assert.False(t, opts.StartedAt.IsZero())
				return taskstate.RecordRunUsageOptions{
					Session:      &taskstate.AgentSession{ID: "sync-session"},
					Usage:        &taskstate.AgentUsage{InputTokens: 120, OutputTokens: 70, TotalTokens: 190},
					UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_codex_session", CandidateCount: 1},
					Model:        "gpt-5",
				}
			}
			before := f.checkout.head

			command := []string{"task", "run", f.taskID}
			if batch {
				command = []string{"task", "sync"}
			}
			stdout, stderr := f.run("operator input\n", command...)

			assert.True(t, lockFreeDuringAgent, "conflict resolver must execute without holding the global mutation lock")
			assert.Contains(t, stderr, strings.Join([]string{
				"◆ EXTERNAL REVIEW · resumed",
				"  PR: " + fixturePRURL,
				"  Branch: " + f.checkout.branch + " → main",
				"",
				"  PR still open",
			}, "\n")+"\n")
			assert.Equal(t, 1, strings.Count(stderr, "  PR still open\n"))
			conflictsIdx := strings.Index(stderr, "  ! Merge conflicts in conflict.txt")
			resolvedIdx := strings.Index(stderr, "  ✓ Resolved conflicts locally at "+f.checkout.head[:7]+"\n")
			pushedIdx := strings.Index(stderr, "  ✓ Pushed "+f.checkout.branch+" ("+f.checkout.head[:7]+")\n")
			require.NotEqual(t, -1, conflictsIdx)
			require.NotEqual(t, -1, resolvedIdx)
			require.NotEqual(t, -1, pushedIdx)
			assert.Less(t, conflictsIdx, resolvedIdx)
			assert.Less(t, resolvedIdx, pushedIdx)
			assert.Empty(t, stdout)
			assert.True(t, f.syncGit.resolved)
			assert.NotEqual(t, before, f.checkout.head)
			assert.Equal(t, f.checkout.head, f.remoteHead())
			state, item := f.loadFinalTask(f.taskID)
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			assert.Nil(t, state.ActiveSyncConflict)
			events := resolverEvents(state.Events)
			require.Len(t, events, 2)
			started, finished := events[0], events[1]
			assert.Equal(t, taskstate.EventSyncConflictStarted, started.Type)
			require.NotNil(t, started.Execution)
			assert.Equal(t, "sync-codex", started.Execution.Profile)
			assert.Equal(t, taskstate.EventSyncConflictFinished, finished.Type)
			foundPush := false
			for _, event := range state.Events {
				if event.Type == taskstate.EventBranchSyncPushed {
					foundPush = true
					assert.Equal(t, f.checkout.head, event.Commit)
				}
			}
			assert.True(t, foundPush, "resolver success and independently observed remote delivery must remain separate facts")
			require.NotNil(t, finished.Execution)
			assert.Equal(t, taskstate.AgentExecutionPurposeSyncConflictResolution, finished.Execution.Purpose)
			assert.Equal(t, "sync-codex", finished.Execution.Profile)
			assert.Equal(t, "gpt-5", finished.Execution.Model)
			assert.False(t, finished.Execution.StartedAt.IsZero())
			require.NotNil(t, finished.Execution.FinishedAt)
			assert.False(t, finished.Execution.FinishedAt.Before(finished.Execution.StartedAt))
			_, targetDir := f.expectedTarget(f.taskID)
			assert.Equal(t, targetDir, finished.Worktree)
			assert.Equal(t, "main", finished.DefaultBranch)
			assert.Equal(t, f.checkout.branch, finished.Branch)
			assert.Equal(t, fixturePRURL, finished.PRURL)
			assert.Equal(t, files, finished.ConflictFiles)
			assert.Equal(t, taskstate.RunStatusSucceeded, finished.Execution.Status)
			assert.Nil(t, finished.Execution.Launch, "conflict resolution must not acquire an implicit resume")
			require.NotNil(t, finished.Execution.Session)
			assert.Equal(t, "sync-session", finished.Execution.Session.ID)
			require.NotNil(t, finished.Execution.Usage)
			assert.Equal(t, 190, finished.Execution.Usage.TotalTokens)
			assert.Equal(t, 120, finished.Execution.Usage.InputTokens)
			assert.Equal(t, 70, finished.Execution.Usage.OutputTokens)
			assert.Equal(t, taskstate.UsageCaptureCaptured, finished.Execution.UsageCapture.Status)
			assert.Equal(t, "matched_codex_session", finished.Execution.UsageCapture.Reason)
			assert.Equal(t, 1, finished.Execution.UsageCapture.CandidateCount)
			require.Len(t, f.agent.launches, 2)
			launch := f.agent.launches[1]
			assert.True(t, launch.hasStdin, "conflict resolver must receive explicit empty stdin reader")
			assert.Empty(t, launch.stdin)
			for key, want := range map[string]string{
				"ORPHEUS_REPO_ID":           "alpha",
				"ORPHEUS_TASK_ID":           f.taskID,
				"ORPHEUS_WORKTREE":          targetDir,
				"ORPHEUS_BRANCH":            f.checkout.branch,
				"ORPHEUS_WORKFLOW":          "0",
				"ORPHEUS_PHASE":             "4",
				"ORPHEUS_BRANCH_SYNC_INDEX": "0",
				"ORPHEUS_AGENT_PURPOSE":     "conflict_resolution",
				"ORPHEUS_CONFLICT_FILES":    `"conflict.txt"` + "\n" + `" café\n.txt "`,
				"XDG_CONFIG_HOME":           commandWorkflowRoot(t),
				"XDG_DATA_HOME":             commandWorkflowRoot(t),
			} {
				assert.Equal(t, want, launch.environment[key], "environment variable %s", key)
			}
			for _, excluded := range []string{"ORPHEUS_REVIEW_ATTEMPT", "ORPHEUS_REVIEW_STEP", "ORPHEUS_STEP_INDEX"} {
				assert.NotContains(t, launch.environment, excluded)
			}
			require.NotEmpty(t, f.agent.contexts)
			instructions := f.agent.contexts[len(f.agent.contexts)-1]
			for _, fact := range []string{
				"# Orpheus Sync Conflict Resolution Context", "- ID: " + f.taskID, "- Pull request: " + fixturePRURL,
				"- Registered default branch: release/other", "- Integration destination: origin/main at " + f.pr.repo.originHeads["main"],
				"- Current branch: " + f.checkout.branch, `  - "conflict.txt"`, `  - " café\n.txt "`,
				"Understand the intent of both branches", "Leave the repository in a working state", "files that Git merged without conflicts",
				"Do not implement unrelated changes", "context only", "non-interactive sync conflict-resolution session",
				"Do not run `orpheus agent done` or `orpheus task run`", "Do not create commits, push branches", "Leave the merge in progress", "Orpheus sync will commit and push after you exit",
			} {
				assert.Contains(t, instructions, fact)
			}
			assert.NotContains(t, instructions, "Resolve only the merge conflicts")
			assert.NotContains(t, instructions, "AGENTS.md")
			assert.NotContains(t, instructions, "one-time completion handoff")
			assert.NotContains(t, instructions, "PR-ready completion data")
			_, followUpStderr := f.run("", "task", "run", f.taskID)
			assert.Contains(t, followUpStderr, "  PR still open\n")
			assert.Contains(t, followUpStderr, "  ✓ Branch up to date\n")
			assert.NotContains(t, followUpStderr, "Pushed "+f.checkout.branch)
			assert.NotContains(t, followUpStderr, "Resolved conflicts locally")
			assert.Len(t, f.agent.launches, 2)
			assert.Equal(t, 1, f.syncGit.commits)
			require.NotEmpty(t, f.syncGit.calls)
			expectedPolicy := branchsync.TaskBranchUpdateAlways
			if batch {
				expectedPolicy = branchsync.TaskBranchUpdateConflictsOnly
			}
			assert.Equal(t, expectedPolicy, f.syncGit.calls[0].UpdatePolicy)
		})
	}
}

// Exercise the address the actual resolver received, then change one field
// at a time. Neither an unowned file nor a stale sync may yield instructions.
func checkConflictContextOwnership(t *testing.T) func(cli.CommandOptions) error {
	t.Helper()
	return func(child cli.CommandOptions) error {
		dir := child.AgentWorkingDirectory
		child.AgentWorkingDirectory = dir + "/internal"
		out, _, err := executeRootCommand(cli.NewRootCommandWithOptions(child), "agent", "context")
		require.NoError(t, err)
		assert.Contains(t, out, "- Work Directory: "+dir+"\n")
		assert.Contains(t, out, "- Current directory: "+dir+"/internal\n")
		for _, tc := range []struct{ key, value, want string }{
			{"ORPHEUS_CONFLICT_FILES", `"unowned.txt"`, "conflict files differ"},
			{"ORPHEUS_BRANCH_SYNC_INDEX", "1", "active last work"},
			{"ORPHEUS_PHASE", "2", "active last work"},
		} {
			invalid := child
			invalid.Environment = maps.Clone(child.Environment)
			invalid.Environment[tc.key] = tc.value
			out, _, err := executeRootCommand(cli.NewRootCommandWithOptions(invalid), "agent", "context")
			require.ErrorContains(t, err, tc.want)
			assert.Empty(t, out)
		}
		return nil
	}
}

func TestIntegrationWorkflowTaskSyncClosesBackendAndRecordsLocalAuditForMergedPR(t *testing.T) {
	f := newDeliveredSyncFixture(t)
	initial, item := f.loadFinalTask(f.taskID)
	reads := f.pr.statusReads
	f.pr.state = pullrequest.StateMerged

	stdout, stderr := f.run("", "task", "run", item.ID)

	banner := f.taskID + "  An open task"
	assert.Equal(t, 1, strings.Count(stderr, banner), "resumed invocation announces task once")
	assert.Less(t, strings.Index(stderr, banner), strings.Index(stderr, "◆ EXTERNAL REVIEW · resumed"))
	assert.Equal(t, []string{
		"◆ EXTERNAL REVIEW · resumed",
		"◆ FINALIZATION",
	}, extractPhaseHeadings(stderr))
	assert.Contains(t, stderr, strings.Join([]string{
		"◆ EXTERNAL REVIEW · resumed",
		"  PR: " + fixturePRURL,
		"  Branch: " + f.checkout.branch + " → main",
		"",
		"  ✓ PR merged",
	}, "\n")+"\n")
	assert.Equal(t, 1, strings.Count(stderr, "  ✓ PR merged\n"))
	assert.Less(t, strings.Index(stderr, "  ✓ PR merged\n"), strings.Index(stderr, "◆ FINALIZATION\n"))
	finalizationSection := stderr[strings.Index(stderr, "◆ FINALIZATION\n"):]
	assert.NotContains(t, finalizationSection, "Merged PR:", "live handoff from External Review must not repeat PR delivery details")
	assert.NotContains(t, finalizationSection, "Delivered:", "live handoff from External Review must not repeat delivery details")
	assert.NotContains(t, finalizationSection, "Task already closed")
	assert.Contains(t, finalizationSection, strings.Join([]string{
		"  ✓ Closed task",
		"  ✓ Removed worktree " + f.checkout.dir,
	}, "\n")+"\n")
	assert.NotContains(t, finalizationSection, "Confirmed task closed")
	assert.NotContains(t, finalizationSection, "Confirmed worktree absent")
	assert.NotContains(t, finalizationSection, "Retained worktree")
	assert.Empty(t, stdout)
	assert.Equal(t, reads+1, f.pr.statusReads)
	state, item := f.loadFinalTask(item.ID)
	assert.Equal(t, taskmodel.StatusClosed, item.Status)
	require.Len(t, state.Events, len(initial.Events)+2)
	assertMergedAudit(t, state.Events[len(state.Events)-2], fixturePRURL)
	_, _, retryRunErr := f.runError("", "task", "run", item.ID)
	require.ErrorContains(t, retryRunErr, "task is closed")
	retrySyncOut, retrySyncErr := f.run("", "task", "sync")
	assert.Empty(t, retrySyncOut)
	assert.Contains(t, retrySyncErr, "No published tasks awaiting sync across registered repositories.")
	after, _ := f.loadFinalTask(item.ID)
	assert.Equal(t, state, after)
	assert.Equal(t, reads+1, f.pr.statusReads)
}

func assertMergedAudit(t *testing.T, event taskstate.Event, url string) {
	t.Helper()
	assert.Equal(t, taskstate.EventTaskClosed, event.Type)
	assert.Equal(t, taskstate.CloseReasonPRMerged, event.CloseReason)
	assert.Equal(t, url, event.PRURL)
	assert.Equal(t, "merged", event.ObservedPRState)
}

func TestIntegrationWorkflowTaskSyncExistingPRErrorsDoNotMutateBackendOrAudit(t *testing.T) {
	// Parsing and error translation are asserted by the GH adapter contracts.
	for _, message := range []string{
		"provider request failed", "closed without merge", "unsupported provider state",
	} {
		t.Run(message, func(t *testing.T) {
			f := newDeliveredSyncFixture(t)
			if message == "closed without merge" {
				f.syncGit.behind = true
				f.run("", "task", "run", f.taskID)
			}
			initial, before := f.loadFinalTask(f.taskID)
			reads, syncCalls := f.pr.statusReads, len(f.syncGit.calls)
			if message == "closed without merge" {
				f.pr.state = pullrequest.StateClosed
				_, _, err := f.runError("y\n", "task", "cancel", before.ID)
				require.ErrorContains(t, err, "may still be open")
				assertSyncUnchanged(t, f, initial, before)
			} else if message == "unsupported provider state" {
				f.pr.state = pullrequest.State("draft")
			} else {
				f.pr.statusError = errors.New(message)
			}

			stdout, stderr, err := f.runError("", "task", "run", f.taskID)

			require.ErrorContains(t, err, message)
			if f.pr.statusError != nil {
				assert.ErrorIs(t, err, f.pr.statusError)
			}
			assert.Empty(t, stdout)
			assert.Contains(t, stderr, strings.Join([]string{
				"◆ EXTERNAL REVIEW · resumed",
				"  PR: " + fixturePRURL,
				"  Branch: " + f.checkout.branch + " → main",
			}, "\n")+"\n")
			assert.Equal(t, reads+1, f.pr.statusReads)
			assert.Len(t, f.syncGit.calls, syncCalls, "provider failure or closure must not start another branch sync")
			if message == "closed without merge" {
				assert.Contains(t, stderr, strings.Join([]string{
					"  ! PR closed without merging",
					"    Task remains open",
					"    Cancel with: orpheus task cancel " + before.ID,
				}, "\n")+"\n")
				assert.Equal(t, 1, strings.Count(stderr, "PR closed without merging"))
				require.ErrorContains(t, err, "orpheus task cancel "+before.ID)
				saved, item := f.loadFinalTask(before.ID)
				assert.Equal(t, before, item)
				external := saved.Work.Workflows[0].LastPhase().(*work.ExternalReviewPhase)
				require.NotNil(t, external.Outcome)
				assert.Equal(t, work.PRClosedUnmerged, external.Outcome.State)
				assert.Nil(t, taskstate.FinalizationFacts(saved).ClosedAt)
				inspection := readWorkflowInspection(t, f.workflowFixture, before.ID)
				assert.Equal(t, float64(1), inspection["branch_sync"])
				assert.Equal(t, "needs_attention", workflowJSONObject(t, inspection["next"])["action"])
				publication := workflowJSONObject(t, inspection["publication"])
				assert.Equal(t, "closed_unmerged", workflowJSONObject(t, publication["pr_outcome"])["state"])
				shown, _ := f.run("", "task", "show", before.ID)
				assert.Contains(t, shown, "Status: needs_attention")
				assert.Contains(t, shown, "PR is closed without merge")
				assert.Contains(t, shown, "orpheus task cancel")
				assert.NotContains(t, shown, "lifecycle conflicts")
				shownJSON, _ := f.run("", "task", "show", before.ID, "--json")
				var detail struct {
					Detail struct{ Kind string }
				}
				require.NoError(t, json.Unmarshal([]byte(shownJSON), &detail))
				assert.Equal(t, "pr_closed_unmerged", detail.Detail.Kind)
				_, retryStderr, retryErr := f.runError("", "task", "run", before.ID)
				require.ErrorContains(t, retryErr, "orpheus task cancel "+before.ID)
				assert.Contains(t, retryStderr, strings.Join([]string{
					"◆ EXTERNAL REVIEW · resumed",
					"  PR: " + fixturePRURL,
					"  Branch: " + f.checkout.branch + " → main",
					"  Status: PR closed without merging",
					"    Task remains open",
					"    Cancel with: orpheus task cancel " + before.ID,
				}, "\n")+"\n")
				assert.NotContains(t, retryStderr, "  ! PR closed without merging", "saved terminal outcome is context, not a new observation")
				assert.Equal(t, reads+1, f.pr.statusReads)
				assertSyncUnchanged(t, f, saved, item)
				checkCancellationAfterClosedPR(t, f, saved, item)
			} else {
				assert.NotContains(t, stderr, "PR still open")
				assert.NotContains(t, stderr, "PR merged")
				assert.NotContains(t, stderr, "PR closed without merging")
				assertSyncUnchanged(t, f, initial, before)
			}
		})
	}
}

func TestIntegrationWorkflowTaskSyncSkipsUnpublishedTargetsWithoutEffects(t *testing.T) {
	for _, target := range []string{"repository root", "worktree", "malformed metadata"} {
		t.Run(target, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			var options []string
			if target == "repository root" {
				options = []string{"--repo-root"}
			}
			taskID, checkout, pr := f.withCapturedPRInput(options...)
			f.interruptBeforePackaging(taskID)
			if target == "malformed metadata" {
				item := f.backend.tasks[taskID]
				delete(item.Metadata, taskmodel.MetadataBranch)
				f.backend.tasks[taskID] = item
			}
			before, item := f.loadFinalTask(taskID)

			stdout, stderr := f.run("", "task", "sync")

			assert.Empty(t, stdout)
			assert.Contains(t, stderr, "No published tasks awaiting sync across registered repositories.")
			after, got := f.loadFinalTask(item.ID)
			assert.Equal(t, before, after)
			assert.Equal(t, item, got)
			assert.Empty(t, got.OrpheusMetadata().PRURL)
			assert.Zero(t, pr.statusReads)
			assert.NotContains(t, pr.repo.originHeads, checkout.branch)
		})
	}
}

func TestIntegrationWorkflowTaskSyncDispatchesStructuredAntigravityConflictResolver(t *testing.T) {
	t.Run("unique match", func(t *testing.T) {
		f := newDeliveredSyncFixture(t)
		f.pr.repo.advanceOriginMain("upstream change")
		f.resolvingAgent(nil)
		f.configureAgentProfiles(agent.AgentDefaults{Implementer: "impl-agy", SyncConflictResolver: "sync-agy"}, map[string]agent.Profile{
			"impl-agy": {Harness: "antigravity", Model: "gemini-2.5-pro"},
			"sync-agy": {Harness: "antigravity", Model: "gemini-2.5-flash", Thinking: "medium"},
		})
		sessions := f.captureAntigravitySession("agy-sync-conv")
		before := f.checkout.head

		stdout, stderr := f.run("", "task", "run", f.taskID)

		assert.Empty(t, stdout)
		assert.Contains(t, stderr, "◆ EXTERNAL REVIEW · resumed\n")
		assert.Contains(t, stderr, "  ✓ Resolved conflicts locally at "+f.checkout.head[:7]+"\n")
		assert.Contains(t, stderr, "  ✓ Pushed "+f.checkout.branch+" ("+f.checkout.head[:7]+")\n")
		assert.NotContains(t, stderr, "session attribution is ambiguous")
		assert.True(t, f.syncGit.resolved)
		assert.NotEqual(t, before, f.checkout.head)
		assert.Equal(t, f.checkout.head, f.remoteHead())
		launch := f.agent.launches[len(f.agent.launches)-1]
		wantPrompt := launch.environment["ORPHEUS_AGENT_PROMPT"]
		assert.True(t, strings.HasPrefix(wantPrompt, "sync-conflict-"+f.taskID+" - "))
		assert.Equal(t, "agy", launch.command.Command)
		assert.Equal(t, []string{
			"--model",
			"gemini-2.5-flash",
			"--dangerously-skip-permissions",
			"--effort",
			"medium",
			"--print",
			wantPrompt,
		}, launch.command.Args)

		capture := sessions.onlyCapture(t)
		assert.Equal(t, "antigravity", capture.Harness)
		assert.Equal(t, launch.dir, capture.ExecutionDir)
		assert.Equal(t, "sync-conflict-"+f.taskID, capture.SessionName)
		assert.Equal(t, antigravityWorkflowFixtureRoot, capture.Env["ANTIGRAVITY_CLI_DIR"])

		state, _ := f.loadFinalTask(f.taskID)
		events := resolverEvents(state.Events)
		require.Len(t, events, 2)
		finished := events[1]
		require.NotNil(t, finished.Execution)
		assert.Equal(t, "sync-agy", finished.Execution.Profile)
		assert.Equal(t, "antigravity", finished.Execution.Harness)
		assert.Equal(t, "gemini-4-neon-high", finished.Execution.Model)
		assert.Equal(t, "medium", finished.Execution.Thinking)
		assert.Equal(t, &sessions.session, finished.Execution.Session)
		assert.Equal(t, "gemini-4-neon-high", finished.Execution.ObservedModel)
		require.NotNil(t, finished.Execution.Usage)
		assert.Equal(t, 22_800, finished.Execution.Usage.TotalTokens)
		require.NotNil(t, finished.Execution.UsageCost)
		assert.Equal(t, int64(49_500), finished.Execution.UsageCost.AmountMicroUSD)
		assert.Equal(t, taskstate.UsageCaptureCaptured, finished.Execution.UsageCapture.Status)
		assert.Equal(t, "matched_antigravity_session", finished.Execution.UsageCapture.Reason)
		assert.Equal(t, 1, finished.Execution.UsageCapture.CandidateCount)
	})

	t.Run("ambiguous match reports candidate details without selecting session", func(t *testing.T) {
		f := newDeliveredSyncFixture(t)
		f.pr.repo.advanceOriginMain("upstream change")
		f.resolvingAgent(nil)
		f.configureAgentProfiles(agent.AgentDefaults{Implementer: "impl-agy", SyncConflictResolver: "sync-agy"}, map[string]agent.Profile{
			"impl-agy": {Harness: "antigravity", Model: "gemini-2.5-pro"},
			"sync-agy": {Harness: "antigravity", Model: "gemini-2.5-flash", Thinking: "medium"},
		})
		sessions := f.captureAntigravityAmbiguousSessions("agy-sync-a", "agy-sync-b")

		stdout, stderr := f.run("", "task", "run", f.taskID)

		assert.Empty(t, stdout)
		assert.Contains(t, stderr, "◆ EXTERNAL REVIEW · resumed\n")
		assert.Contains(t, stderr, "  ✓ Resolved conflicts locally at "+f.checkout.head[:7]+"\n")
		assert.Contains(t, stderr, "  ✓ Pushed "+f.checkout.branch+" ("+f.checkout.head[:7]+")\n")
		launch := f.agent.launches[len(f.agent.launches)-1]
		sessionName := "sync-conflict-" + f.taskID
		capture := sessions.onlyCapture(t)
		assert.Equal(t, "antigravity", capture.Harness)
		assert.Equal(t, launch.dir, capture.ExecutionDir)
		assert.Equal(t, sessionName, capture.SessionName)
		assertAmbiguousAntigravityOutput(t, stderr, sessionName, launch.dir, "agy-sync-a", "agy-sync-b")

		state, _ := f.loadFinalTask(f.taskID)
		finished := finishedSyncConflictExecution(t, state)
		assert.Nil(t, finished.Session)
		assert.Nil(t, finished.Usage)
		assert.Equal(t, taskstate.UsageCaptureAmbiguous, finished.UsageCapture.Status)
		assert.Equal(t, "multiple_matching_antigravity_sessions", finished.UsageCapture.Reason)
		assert.Equal(t, 2, finished.UsageCapture.CandidateCount)
	})
}

type failOnStderrToken struct {
	token string
	err   error
	buf   bytes.Buffer
}

func (w *failOnStderrToken) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(w.token)) {
		return 0, w.err
	}
	return w.buf.Write(p)
}

func TestIntegrationWorkflowTaskSyncStopsBeforePollingWhenContextWriteFails(t *testing.T) {
	f := newDeliveredSyncFixture(t)
	before, beforeItem := f.loadFinalTask(f.taskID)
	reads := f.pr.statusReads
	writeErr := errors.New("stderr unavailable")
	stderr := &failOnStderrToken{token: "  PR: ", err: writeErr}

	err := f.runWithWriters("", io.Discard, stderr, "task", "run", f.taskID)

	require.ErrorIs(t, err, writeErr)
	assert.Contains(t, stderr.buf.String(), "◆ EXTERNAL REVIEW · resumed\n")
	assert.Equal(t, reads, f.pr.statusReads, "failed context write must stop before polling the PR provider")
	assert.Empty(t, f.syncGit.calls, "failed context write must not start branch synchronization")
	after, afterItem := f.loadFinalTask(f.taskID)
	assert.Equal(t, before, after)
	assert.Equal(t, beforeItem, afterItem)
}

func TestIntegrationWorkflowTaskSyncDistinguishesLocalAheadBranchPolicies(t *testing.T) {
	f := newDeliveredSyncFixture(t)
	remoteBefore := f.remoteHead()
	f.checkout.write("local-followup.txt", "operator commit\n")
	f.checkout.stageWorkingFiles()
	require.NoError(t, f.checkout.commitIndex("chore: local follow-up", "operator"))
	localHead := f.checkout.head
	require.NotEqual(t, remoteBefore, localHead)

	_, batchStderr := f.run("", "task", "sync")
	assert.Contains(t, batchStderr, "  PR still open\n")
	assert.Contains(t, batchStderr, "  Local branch "+f.checkout.branch+" already includes main; batch sync left remote unchanged\n")
	assert.NotContains(t, batchStderr, "Branch up to date")
	assert.NotContains(t, batchStderr, "  ✓ Pushed "+f.checkout.branch)
	assert.Equal(t, remoteBefore, f.remoteHead())

	pushErr := errors.New("origin push unavailable")
	f.syncGit.pushError = pushErr
	_, pushFailStderr, err := f.runError("", "task", "run", f.taskID)
	require.ErrorIs(t, err, pushErr)
	assert.Contains(t, pushFailStderr, "  Local branch "+f.checkout.branch+" already includes main ("+localHead[:7]+"); remote is behind\n")
	assert.Contains(t, pushFailStderr, strings.Join([]string{
		"  ! Local " + f.checkout.branch + " at " + localHead[:7] + " · remote push not confirmed",
		"    Retry with: orpheus task run " + f.taskID,
	}, "\n")+"\n")
	assert.NotContains(t, pushFailStderr, "updated at", "local-ahead push failure must not claim a local branch update")
	assert.NotContains(t, pushFailStderr, "Merged ")
	assert.Equal(t, remoteBefore, f.remoteHead())

	f.syncGit.pushError = nil
	_, runStderr := f.run("", "task", "run", f.taskID)
	assert.Contains(t, runStderr, "  ✓ Verified branch checkpoint "+localHead[:7]+" unchanged\n")
	assert.Contains(t, runStderr, "  PR still open\n")
	aheadIdx := strings.Index(runStderr, "  Local branch "+f.checkout.branch+" already includes main ("+localHead[:7]+"); remote is behind\n")
	pushedIdx := strings.Index(runStderr, "  ✓ Pushed "+f.checkout.branch+" ("+localHead[:7]+")\n")
	require.NotEqual(t, -1, aheadIdx)
	require.NotEqual(t, -1, pushedIdx)
	assert.Less(t, aheadIdx, pushedIdx)
	assert.Equal(t, localHead, f.remoteHead())
}
