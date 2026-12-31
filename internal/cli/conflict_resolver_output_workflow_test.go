//go:build workflow

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/cli"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func numberedLines(prefix string, count int) string {
	var b strings.Builder
	for i := 1; i <= count; i++ {
		fmt.Fprintf(&b, "%s %02d\n", prefix, i)
	}
	return b.String()
}

func aCapturedResolverUsage(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
	usage := aCapturedPiUsage()
	if opts.SessionPath != "" && usage.Session != nil {
		usage.Session.LogPath = opts.SessionPath
	}
	return usage
}

func aCapturedUsageWithoutCost(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
	usage := aCapturedResolverUsage(opts)
	usage.UsageCost = nil
	return usage
}

func configureDirectResolverProfiles(f *taskWorkflowFixture) {
	f.configureAgentProfiles(agent.AgentDefaults{Implementer: "implementer", SyncConflictResolver: "resolver"}, map[string]agent.Profile{
		"implementer": {Command: "unused-implementer"},
		"resolver":    {Harness: "pi", Model: "openai-codex/gpt-5.4-mini"},
	})
}

func assertExternalSyncChildPIDRecorded(t *testing.T, f *syncWorkflowFixture) {
	t.Helper()
	snapshot, _ := f.loadFinalTask(f.taskID)
	require.NotNil(t, snapshot.ActiveSyncConflict)
	require.Equal(t, taskstate.SyncConflictPhaseResolving, snapshot.ActiveSyncConflict.Phase)
	require.NotNil(t, snapshot.ActiveSyncConflict.Execution)
	require.NotZero(t, snapshot.ActiveSyncConflict.Execution.ChildPID)
}

func latestExternalBranchSync(t *testing.T, saved taskstate.TaskState) work.BranchSync {
	t.Helper()
	ext, ok := saved.Work.ActiveWorkflow().LastPhase().(*work.ExternalReviewPhase)
	require.True(t, ok, "expected active ExternalReviewPhase")
	require.NotEmpty(t, ext.BranchSyncs)
	return ext.BranchSyncs[len(ext.BranchSyncs)-1]
}

func TestIntegrationWorkflowConflictResolverRollingOutputClearsOnVerifiedResolutionAndPassesThroughWhenRedirected(t *testing.T) {
	t.Run("direct publication terminal clears display after verified resolution and reports duration excluding git verification", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, direct := f.withCapturedDirectInput()
		direct.conflictFile = "feature.txt"
		configureDirectResolverProfiles(f)
		f.forceInteractiveReviewOutput(80)
		f.options.Dependencies.CaptureUsage = aCapturedResolverUsage
		f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{
			exitWithoutCompletion: true,
			readStdin:             true,
			exitOffset:            12*time.Second + 500*time.Millisecond,
			stdout:                numberedLines("direct resolver stdout", 12) + "direct resolver partial 13",
			stderr:                "direct resolver stderr 14",
			editWorktree: editFixtureCheckout(direct.memoryWorktreeRepo, func(w *memoryWorktree) {
				snapshot, _ := f.loadFinalTask(id)
				p := snapshot.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				sync := p.LatestSync()
				require.NotNil(t, sync)
				require.NotNil(t, sync.Execution)
				assert.NotZero(t, sync.Execution.ChildPID, "direct resolver child PID must be tracked")
				w.write("feature.txt", "resolved content\n")
			}),
		})

		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(80)
		require.NoError(t, f.runWithWriters("a\n", &stdout, stderr, "task", "run", id))

		assert.NotContains(t, stdout.String(), "direct resolver")
		assert.Contains(t, stderr.Raw(), "\x1b[31mdirect resolver stderr 14\x1b[0m", "terminal resolver must use shared rolling display")

		visible := stderr.Visible()
		assert.NotContains(t, visible, "direct resolver stdout", "verified resolution must clear rolling display")
		assert.NotContains(t, visible, "direct resolver partial", "verified resolution must clear flushed partial lines")
		assert.NotContains(t, visible, "direct resolver stderr", "verified resolution must clear stderr lines")

		conflictIdx := strings.Index(visible, "  ! Merge conflicts in feature.txt\n")
		resolverIdx := strings.Index(visible, "  ✓ Conflict resolver exited successfully (12s)\n")
		usageIdx := strings.Index(visible, "  ✓ Captured agent usage and costs\n")
		gitResolvedIdx := strings.Index(visible, "  ✓ Resolved conflicts locally at "+checkout.head[:7]+"\n")
		require.NotEqual(t, -1, conflictIdx)
		require.NotEqual(t, -1, resolverIdx, "duration must come from observed exit timestamp rather than wall-clock time")
		require.NotEqual(t, -1, usageIdx)
		require.NotEqual(t, -1, gitResolvedIdx)
		assert.Less(t, conflictIdx, resolverIdx)
		assert.Less(t, resolverIdx, usageIdx)
		assert.Less(t, usageIdx, gitResolvedIdx)
		assert.NotContains(t, visible, "$", "usage confirmation must omit dollar amounts")

		launch := f.agent.launches[len(f.agent.launches)-1]
		assert.True(t, launch.hasStdin, "non-interactive conflict resolver must preserve empty stdin reader")
		assert.Empty(t, launch.stdin)
		saved, item := f.loadFinalTask(id)
		assert.Equal(t, taskmodel.StatusClosed, item.Status)
		pub := saved.Work.Workflows[0].Phases[3].(*work.PublicationPhase)
		sync := pub.LatestSync()
		require.NotNil(t, sync)
		require.NotNil(t, sync.Execution)
		assert.NotZero(t, sync.Execution.ChildPID)
		assert.NotNil(t, sync.Execution.Usage)
	})

	t.Run("external review single-task terminal clears display after verified resolution and confirms usage without costs", func(t *testing.T) {
		f := newDeliveredSyncFixture(t)
		f.resolvingAgent(nil)
		f.agent.outcomes[len(f.agent.outcomes)-1].stdout = numberedLines("ext resolver stdout", 12) + "ext resolver partial 13"
		f.agent.outcomes[len(f.agent.outcomes)-1].stderr = "ext resolver stderr 14"
		f.agent.outcomes[len(f.agent.outcomes)-1].readStdin = true
		f.forceInteractiveReviewOutput(80)
		f.options.Dependencies.CaptureUsage = aCapturedUsageWithoutCost

		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(80)
		require.NoError(t, f.runWithWriters("", &stdout, stderr, "task", "run", f.taskID))

		assert.Empty(t, stdout.String())
		assert.Contains(t, stderr.Raw(), "\x1b[31mext resolver stderr 14\x1b[0m", "external review resolver must use shared rolling display")

		visible := stderr.Visible()
		assert.NotContains(t, visible, "ext resolver stdout", "verified resolution must clear rolling display")
		assert.NotContains(t, visible, "ext resolver partial")
		assert.NotContains(t, visible, "ext resolver stderr")
		resolverIdx := strings.Index(visible, "  ✓ Conflict resolver exited successfully (")
		usageIdx := strings.Index(visible, "  ✓ Captured agent usage")
		require.NotEqual(t, -1, resolverIdx)
		require.NotEqual(t, -1, usageIdx)
		assert.Less(t, resolverIdx, usageIdx)
		assert.NotContains(t, visible, "Captured agent usage and costs", "usage without cost record must not claim costs")

		launch := f.agent.launches[len(f.agent.launches)-1]
		assert.True(t, launch.hasStdin)
		assert.Empty(t, launch.stdin)
		saved, item := f.loadFinalTask(f.taskID)
		assert.Equal(t, taskmodel.StatusInProgress, item.Status)
		assert.Nil(t, saved.ActiveSyncConflict)
		sync := latestExternalBranchSync(t, saved)
		require.NotNil(t, sync.LocalCommit)
		require.NotNil(t, sync.Push)
		require.NotNil(t, sync.ConflictResolution)
		assert.NotNil(t, sync.ConflictResolution.Execution.Usage)
		assert.Nil(t, sync.ConflictResolution.Execution.Cost)
	})

	t.Run("batch task sync uses shared rolling display across failed and verified resolvers", func(t *testing.T) {
		f := newDeliveredSyncFixture(t)
		firstHead := f.checkout.head
		firstRemote := f.remoteHead()
		cause := errors.New("batch resolver failed")
		f.resolvingAgent(cause)
		f.agent.outcomes[len(f.agent.outcomes)-1].stdout = numberedLines("batch fail line", 35)
		f.agent.outcomes[len(f.agent.outcomes)-1].stderr = "batch fail partial 36"

		secondID := f.createOpenTask("Second conflicted task")
		const secondURL = "https://github.test/org/alpha/pull/202"
		secondBranch, secondDir := f.expectedTarget(secondID)
		secondItem := syncTask(secondID, secondURL)
		secondItem.Title = "Second conflicted task"
		secondItem.Metadata[taskmodel.MetadataBranch] = secondBranch
		secondItem.Metadata[taskmodel.MetadataWorktree] = secondDir
		f.backend.tasks[secondID] = secondItem
		seedPublishedPollingTask(t, f.workflowFixture, "alpha", secondID, secondDir, secondURL)
		f.pr.statuses = map[string]pullrequest.State{
			fixturePRURL: pullrequest.StateOpen,
			secondURL:    pullrequest.StateOpen,
		}
		secondHead := f.pr.repo.originHeads["main"]
		f.pr.repo.addCheckout(secondDir, secondBranch, secondHead)
		f.pr.repo.originHeads[secondBranch] = secondHead
		secondCheckout := f.requireTaskWorktree(f.pr.repo, secondID)

		origSyncGit := f.syncGit
		secondSyncGit := &memorySyncGit{
			checkout:           secondCheckout,
			memoryWorktreeRepo: f.pr.repo,
			behind:             true,
			conflicts:          []string{"second.txt"},
		}
		f.options.Dependencies.SyncGit = &dispatchingSyncGit{
			t:                  t,
			memoryWorktreeRepo: f.pr.repo,
			byDir: map[string]*memorySyncGit{
				f.checkout.dir: origSyncGit,
				secondDir:      secondSyncGit,
			},
		}

		f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{
			exitWithoutCompletion: true,
			stdout:                numberedLines("batch ok line", 12),
			stderr:                "batch ok stderr 13",
			mutateCandidate: func() {
				secondSyncGit.resolved = true
			},
		})
		f.options.Dependencies.CaptureUsage = aCapturedResolverUsage
		f.forceInteractiveReviewOutput(120)

		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(120)
		err := f.runWithWriters("", &stdout, stderr, "task", "sync")
		require.ErrorContains(t, err, "task sync failed for 1 item")

		assert.Empty(t, stdout.String())

		raw := stderr.Raw()
		assert.Contains(t, raw, "\x1b[31mbatch ok stderr 13\x1b[0m", "batch sync resolver must use rolling display")

		visible := stderr.Visible()
		assert.NotContains(t, visible, "batch fail line 06", "failed batch resolver must expand to at most 30 lines")
		assert.Contains(t, visible, "batch fail line 07")
		assert.Contains(t, visible, "batch fail partial 36")
		assert.Contains(t, visible, "  ✗ Conflict resolver exited with code 1 (")
		assert.Contains(t, visible, "    Retry with: orpheus task run "+f.taskID+"\n")

		assert.NotContains(t, visible, "batch ok line", "verified batch resolver must clear its rolling display")
		assert.NotContains(t, visible, "batch ok stderr")
		assert.Contains(t, visible, "  ✓ Conflict resolver exited successfully (")
		assert.Less(t, strings.Index(visible, "batch fail partial 36"), strings.Index(visible, "  ✗ Conflict resolver exited with code 1 ("))
		assert.Less(t, strings.Index(visible, "  ✗ Conflict resolver exited with code 1 ("), strings.Index(visible, secondID+"  Second conflicted task"))
		assert.Less(t, strings.Index(visible, secondID+"  Second conflicted task"), strings.Index(visible, "  ✓ Conflict resolver exited successfully ("))

		assert.Equal(t, 1, origSyncGit.rollbacks)
		assert.Equal(t, firstHead, f.checkout.head)
		assert.Equal(t, firstRemote, f.remoteHead())
		firstSaved, _ := f.loadFinalTask(f.taskID)
		assert.Nil(t, firstSaved.ActiveSyncConflict)
		firstSync := latestExternalBranchSync(t, firstSaved)
		require.NotNil(t, firstSync.Rollback)
		assert.NotNil(t, firstSync.ConflictResolution.Execution.Usage)

		secondSaved, _ := f.loadFinalTask(secondID)
		assert.Nil(t, secondSaved.ActiveSyncConflict)
		secondSync := latestExternalBranchSync(t, secondSaved)
		require.NotNil(t, secondSync.Push)
		assert.NotEqual(t, secondHead, secondCheckout.head)
		assert.Equal(t, secondCheckout.head, f.pr.repo.originHeads[secondBranch])
		assert.NotNil(t, secondSync.ConflictResolution.Execution.Usage)
	})

	for _, path := range []string{"direct", "external"} {
		for _, tc := range []struct {
			name      string
			stdoutTTY bool
			stderrTTY bool
		}{
			{name: "stdout redirected", stdoutTTY: false, stderrTTY: true},
			{name: "stderr redirected", stdoutTTY: true, stderrTTY: false},
			{name: "both redirected", stdoutTTY: false, stderrTTY: false},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				var stdout, stderr bytes.Buffer
				var runErr error
				if path == "direct" {
					f := newCommandWorkflow(t).withTaskRunner()
					id, _, direct := f.withCapturedDirectInput()
					direct.conflictFile = "feature.txt"
					configureDirectResolverProfiles(f)
					f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
					f.options.Dependencies.Terminal.OutputIsTerminal = func(w io.Writer) bool {
						return (tc.stdoutTTY && w == &stdout) || (tc.stderrTTY && w == &stderr)
					}
					f.options.Dependencies.Terminal.OutputWidth = func(io.Writer) (int, bool) { return 80, true }
					f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{
						exitWithoutCompletion: true,
						stdout:                "raw resolver stdout\n",
						stderr:                "raw resolver stderr\n",
						editWorktree: editFixtureCheckout(direct.memoryWorktreeRepo, func(w *memoryWorktree) {
							w.write("feature.txt", "resolved\n")
						}),
					})
					runErr = f.runWithWriters("a\n", &stdout, &stderr, "task", "run", id)
				} else {
					f := newDeliveredSyncFixture(t)
					f.resolvingAgent(nil)
					f.agent.outcomes[len(f.agent.outcomes)-1].stdout = "raw resolver stdout\n"
					f.agent.outcomes[len(f.agent.outcomes)-1].stderr = "raw resolver stderr\n"
					f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
					f.options.Dependencies.Terminal.OutputIsTerminal = func(w io.Writer) bool {
						return (tc.stdoutTTY && w == &stdout) || (tc.stderrTTY && w == &stderr)
					}
					f.options.Dependencies.Terminal.OutputWidth = func(io.Writer) (int, bool) { return 80, true }
					runErr = f.runWithWriters("", &stdout, &stderr, "task", "run", f.taskID)
				}
				require.NoError(t, runErr)
				assert.Contains(t, stdout.String(), "raw resolver stdout\n")
				assert.NotContains(t, stdout.String(), "raw resolver stderr")
				assert.NotContains(t, stdout.String(), "\x1b[")
				assert.Contains(t, stderr.String(), "raw resolver stderr\n")
				assert.NotContains(t, stderr.String(), "raw resolver stdout")
				assert.NotContains(t, stderr.String(), "\x1b[1A")
				assert.NotContains(t, stderr.String(), "\x1b[2K")
				assert.NotContains(t, stderr.String(), "\x1b[31mraw resolver stderr")
				assert.Contains(t, stderr.String(), "  ✓ Conflict resolver exited successfully (")
			})
		}
	}
}

func TestIntegrationWorkflowConflictResolverRollingOutputExpandsOnFailureUnresolvedAndCancellation(t *testing.T) {
	for _, path := range []string{"direct", "external"} {
		for _, tc := range []struct {
			name         string
			unresolved   bool
			startFailure bool
			cancelCtx    bool
			agentErr     error
			wantOutcome  string
			wantLabel    string
			wantErrSub   string
			wantUsage    bool
			wantExpanded bool
		}{
			{
				name:         "unresolved conflicts after zero exit",
				unresolved:   true,
				wantOutcome:  "  ✗ Conflict resolver exited with unresolved conflicts (",
				wantLabel:    "Conflict resolver exited with unresolved conflicts",
				wantErrSub:   "unresolved merge conflicts remain",
				wantUsage:    true,
				wantExpanded: true,
			},
			{
				name:         "nonzero exit",
				agentErr:     errors.New("resolver failed"),
				wantOutcome:  "  ✗ Conflict resolver exited with code 1 (",
				wantLabel:    "Conflict resolver exited with code 1",
				wantErrSub:   "resolver failed",
				wantUsage:    true,
				wantExpanded: true,
			},
			{
				name:         "cancellation",
				cancelCtx:    true,
				agentErr:     context.Canceled,
				wantOutcome:  "  ! Conflict resolver canceled (",
				wantLabel:    "Conflict resolver canceled",
				wantErrSub:   context.Canceled.Error(),
				wantUsage:    true,
				wantExpanded: true,
			},
			{
				name:         "start failure",
				startFailure: true,
				wantOutcome:  "  ✗ Conflict resolver failed to start\n",
				wantLabel:    "Conflict resolver failed to start",
				wantErrSub:   "spawn failed",
				wantUsage:    false,
				wantExpanded: false,
			},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				var (
					taskID      string
					options     cli.CommandOptions
					expectedErr error
					captures    int
					verifyState func()
				)

				outcome := semanticAgentOutcome{
					exitWithoutCompletion: !tc.startFailure && tc.agentErr == nil,
					stdout:                numberedLines("fail line", 35),
					stderr:                "fail partial 36",
					err:                   tc.agentErr,
				}
				if tc.startFailure {
					expectedErr = errors.New("spawn failed")
					outcome.startFailure = &agentexec.StartError{Err: expectedErr}
					outcome.stdout = ""
					outcome.stderr = ""
				}
				if tc.cancelCtx {
					outcome.runCommands = func(cli.CommandOptions) error {
						cancel()
						return nil
					}
				}

				if path == "direct" {
					f := newCommandWorkflow(t).withTaskRunner()
					id, checkout, direct := f.withCapturedDirectInput()
					taskID = id
					baseline := checkout.initial
					root := direct.worktrees[direct.root]
					direct.conflictFile = "feature.txt"
					if tc.unresolved {
						direct.unresolvedConflicts = []string{"feature.txt"}
					}
					configureDirectResolverProfiles(f)
					launchesBefore := len(f.agent.launches)
					f.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
						captures++
						require.Len(t, f.agent.launches, launchesBefore+1)
						last := f.agent.launches[len(f.agent.launches)-1]
						assert.True(t, last.returned, "usage capture must wait for resolver cleanup")
						assert.NoError(t, opts.Context.Err(), "cancellation must not prevent accounting")
						require.NotNil(t, last.exit)
						assert.Equal(t, last.exit.At, opts.ObservedExitAt)
						return aCapturedResolverUsage(opts)
					}
					f.forceInteractiveReviewOutput(160)
					f.agent.outcomes = append(f.agent.outcomes, outcome)
					options = f.options
					verifyState = func() {
						assert.Len(t, f.agent.launches, launchesBefore+1, "resolver execution must run once without telemetry rerun")
						if tc.wantUsage {
							assert.Equal(t, 1, captures)
						} else {
							assert.Zero(t, captures, "start failure must not trigger session discovery")
						}
						assert.Equal(t, baseline, root.head, "failed direct resolver must leave local destination unchanged")
						assert.Equal(t, baseline, direct.originHeads["main"], "failed direct resolver must leave remote destination unchanged")
						saved, item := f.loadFinalTask(id)
						assert.Equal(t, taskmodel.StatusInProgress, item.Status)
						pub, ok := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
						require.True(t, ok)
						sync := pub.LatestSync()
						require.NotNil(t, sync)
						assert.Nil(t, sync.Result)
						assert.Empty(t, pub.Integrations)
						assert.Nil(t, pub.Delivery)
						require.NotNil(t, sync.Execution)
						if tc.startFailure {
							assert.IsType(t, &work.StartFailedProcess{}, sync.Execution.Process)
						} else {
							assert.NotZero(t, sync.Execution.ChildPID)
							assert.IsType(t, &work.ExitedProcess{}, sync.Execution.Process)
						}
						assert.Equal(t, tc.wantUsage, sync.Execution.Usage != nil)
					}
				} else {
					f := newDeliveredSyncFixture(t)
					taskID = f.taskID
					initialHead := f.checkout.head
					initialRemote := f.remoteHead()
					f.resolvingAgent(tc.agentErr)
					idx := len(f.agent.outcomes) - 1
					if !tc.startFailure {
						outcome.mutateCandidate = func() {
							assertExternalSyncChildPIDRecorded(t, f)
						}
					}
					f.agent.outcomes[idx] = outcome
					launchesBefore := len(f.agent.launches)
					f.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
						captures++
						require.Len(t, f.agent.launches, launchesBefore+1)
						last := f.agent.launches[len(f.agent.launches)-1]
						assert.True(t, last.returned, "usage capture must wait for resolver cleanup")
						assert.NoError(t, opts.Context.Err(), "cancellation must not prevent accounting")
						require.NotNil(t, last.exit)
						assert.Equal(t, last.exit.At, opts.ObservedExitAt)
						return aCapturedResolverUsage(opts)
					}
					f.forceInteractiveReviewOutput(160)
					options = f.options
					verifyState = func() {
						assert.Len(t, f.agent.launches, launchesBefore+1, "resolver execution must run once without telemetry rerun")
						if tc.wantUsage {
							assert.Equal(t, 1, captures)
						} else {
							assert.Zero(t, captures, "start failure must not trigger session discovery")
						}
						assert.Equal(t, 1, f.syncGit.rollbacks, "external resolver failure must roll back before Retry advice")
						assert.False(t, f.syncGit.mergeActive)
						assert.Equal(t, initialHead, f.checkout.head)
						assert.Equal(t, initialRemote, f.remoteHead())
						saved, item := f.loadFinalTask(f.taskID)
						assert.Equal(t, taskmodel.StatusInProgress, item.Status)
						assert.Nil(t, saved.ActiveSyncConflict)
						sync := latestExternalBranchSync(t, saved)
						require.NotNil(t, sync.Rollback)
						assert.Nil(t, sync.LocalCommit)
						assert.Nil(t, sync.Push)
						require.NotNil(t, sync.ConflictResolution)
						if tc.startFailure {
							assert.IsType(t, &work.StartFailedProcess{}, sync.ConflictResolution.Execution.Process)
						} else {
							assert.NotZero(t, sync.ConflictResolution.Execution.ChildPID)
							assert.IsType(t, &work.ExitedProcess{}, sync.ConflictResolution.Execution.Process)
						}
						assert.Equal(t, tc.wantUsage, sync.ConflictResolution.Execution.Usage != nil)
					}
				}

				stdin := ""
				if path == "direct" {
					stdin = "a\n"
				}
				var stdout bytes.Buffer
				stderr := newCLIVisualTerminal(160)
				command := cli.NewRootCommandWithOptions(options)
				command.SetContext(ctx)
				command.SetIn(strings.NewReader(stdin))
				command.SetOut(&stdout)
				command.SetErr(stderr)
				command.SetArgs([]string{"task", "run", taskID})
				err := command.Execute()
				require.Error(t, err)
				require.ErrorContains(t, err, tc.wantErrSub)
				if tc.agentErr != nil {
					require.ErrorIs(t, err, tc.agentErr)
				}
				if expectedErr != nil {
					require.ErrorIs(t, err, expectedErr)
				}

				assert.NotContains(t, stdout.String(), "fail line")
				visible := stderr.Visible()
				if tc.wantExpanded {
					assert.NotContains(t, visible, "fail line 06", "expanded tail must retain at most 30 lines")
					assert.Contains(t, visible, "fail line 07")
					assert.Contains(t, visible, "fail line 35")
					assert.Contains(t, visible, "fail partial 36")
					assert.Equal(t, 1, strings.Count(visible, "fail partial 36"), "display must finish strictly once")
					assert.Less(t, strings.Index(visible, "fail partial 36"), strings.Index(visible, tc.wantOutcome))
				}
				assert.Contains(t, visible, tc.wantOutcome)
				assert.Equal(t, 1, strings.Count(visible, tc.wantLabel))
				assert.Contains(t, visible, "    Retry with: orpheus task run "+taskID)
				assert.NotContains(t, visible, "  ✓ Conflict resolver exited successfully")
				if tc.wantUsage {
					assert.Contains(t, visible, "  ✓ Captured agent usage and costs")
					assert.Equal(t, 1, strings.Count(visible, "Captured agent usage"))
					assert.Less(t, strings.Index(visible, tc.wantOutcome), strings.Index(visible, "  ✓ Captured agent usage and costs"))
				} else {
					assert.NotContains(t, visible, "Captured agent usage")
				}
				verifyState()
			})
		}
	}

	t.Run("external review rollback failure keeps original error, observed duration, unresolved state, and inspection advice", func(t *testing.T) {
		f := newDeliveredSyncFixture(t)
		initialHead := f.checkout.head
		initialRemote := f.remoteHead()
		cause := errors.New("resolver failed")
		f.resolvingAgent(cause)
		f.agent.outcomes[len(f.agent.outcomes)-1].stdout = numberedLines("rb line", 12)
		f.agent.outcomes[len(f.agent.outcomes)-1].stderr = "rb partial 13"
		f.agent.outcomes[len(f.agent.outcomes)-1].exitOffset = 12*time.Second + 500*time.Millisecond
		f.syncGit.remoteError = errors.New("origin unreachable")
		f.forceInteractiveReviewOutput(160)

		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(160)
		err := f.runWithWriters("", &stdout, stderr, "task", "run", f.taskID)
		require.ErrorIs(t, err, cause)
		require.ErrorContains(t, err, "unresolved sync conflict recovery")

		visible := stderr.Visible()
		assert.Contains(t, visible, "rb line 01")
		assert.Contains(t, visible, "rb partial 13")
		assert.Contains(t, visible, "  ✗ Conflict resolver exited with code 1 (12s)\n", "external duration must come from observed exit timestamp")
		assert.Contains(t, visible, "    Next: inspect `orpheus task show workflow "+f.taskID+"` before retrying `orpheus task run "+f.taskID+"`")

		assert.Zero(t, f.syncGit.rollbacks, "failed remote inspection must refuse rollback")
		assert.True(t, f.syncGit.mergeActive)
		assert.Equal(t, initialHead, f.checkout.head)
		assert.Equal(t, initialRemote, f.remoteHead())
		saved, item := f.loadFinalTask(f.taskID)
		assert.Equal(t, taskmodel.StatusInProgress, item.Status)
		require.NotNil(t, saved.ActiveSyncConflict, "unresolved recovery must keep ActiveSyncConflict active")
		sync := latestExternalBranchSync(t, saved)
		assert.Nil(t, sync.Rollback)
		assert.Nil(t, sync.Push)
	})
}

func TestIntegrationWorkflowConflictResolverVerificationFailureMidPhaseCancelAndUnknownExit(t *testing.T) {
	t.Run("direct publication checkout inspection failure after merge commit expands display", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, direct := f.withCapturedDirectInput()
		baseline := checkout.initial
		root := direct.worktrees[direct.root]
		direct.conflictFile = "feature.txt"
		configureDirectResolverProfiles(f)
		f.forceInteractiveReviewOutput(160)
		f.options.Dependencies.CaptureUsage = aCapturedResolverUsage

		inspectErr := errors.New("checkout inspection unavailable after commit")
		f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{
			exitWithoutCompletion: true,
			stdout:                numberedLines("direct inspect line", 35),
			stderr:                "direct inspect partial 36",
			editWorktree: editFixtureCheckout(direct.memoryWorktreeRepo, func(w *memoryWorktree) {
				w.write("feature.txt", "resolved content\n")
				direct.memoryWorktreeRepo.afterNextCommit = func(committed *memoryWorktree) error {
					committed.nextIdentityError = inspectErr
					return nil
				}
			}),
		})

		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(160)
		err := f.runWithWriters("a\n", &stdout, stderr, "task", "run", id)
		require.ErrorIs(t, err, inspectErr)

		visible := stderr.Visible()
		assert.NotContains(t, visible, "direct inspect line 06")
		assert.Contains(t, visible, "direct inspect line 07")
		assert.Contains(t, visible, "direct inspect partial 36")
		assert.Contains(t, visible, "  ! Conflict resolver exited successfully; merge verification failed (")
		assert.Contains(t, visible, "    Retry with: orpheus task run "+id)
		assert.Contains(t, visible, "  ✓ Captured agent usage and costs")
		assert.NotContains(t, visible, "  ✓ Conflict resolver exited successfully (")
		assert.Less(t, strings.Index(visible, "direct inspect partial 36"), strings.Index(visible, "  ! Conflict resolver exited successfully; merge verification failed ("))

		assert.Equal(t, baseline, root.head)
		assert.Equal(t, baseline, direct.originHeads["main"])
		saved, item := f.loadFinalTask(id)
		assert.Equal(t, taskmodel.StatusInProgress, item.Status)
		pub := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		sync := pub.LatestSync()
		require.NotNil(t, sync)
		assert.Nil(t, sync.Result)
		assert.Empty(t, pub.Integrations)
		assert.Nil(t, pub.Delivery)
		assert.NotNil(t, sync.Execution.Usage)
	})

	t.Run("external review non-conflict commit failure after zero exit expands display and rolls back", func(t *testing.T) {
		f := newDeliveredSyncFixture(t)
		initialHead := f.checkout.head
		initialRemote := f.remoteHead()
		commitErr := errors.New("git merge commit hook rejected")
		f.resolvingAgent(nil)
		f.syncGit.commitError = commitErr
		f.agent.outcomes[len(f.agent.outcomes)-1].stdout = numberedLines("ext commit fail line", 35)
		f.agent.outcomes[len(f.agent.outcomes)-1].stderr = "ext commit fail partial 36"
		f.forceInteractiveReviewOutput(160)
		f.options.Dependencies.CaptureUsage = aCapturedResolverUsage

		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(160)
		err := f.runWithWriters("", &stdout, stderr, "task", "run", f.taskID)
		require.ErrorIs(t, err, commitErr)

		visible := stderr.Visible()
		assert.NotContains(t, visible, "ext commit fail line 06")
		assert.Contains(t, visible, "ext commit fail line 07")
		assert.Contains(t, visible, "ext commit fail partial 36")
		assert.Contains(t, visible, "  ! Conflict resolver exited successfully; merge verification failed (")
		assert.Contains(t, visible, "    Retry with: orpheus task run "+f.taskID)
		assert.Contains(t, visible, "  ✓ Captured agent usage and costs")
		assert.NotContains(t, visible, "  ✓ Conflict resolver exited successfully (")
		assert.Less(t, strings.Index(visible, "ext commit fail partial 36"), strings.Index(visible, "  ! Conflict resolver exited successfully; merge verification failed ("))

		assert.Equal(t, 1, f.syncGit.rollbacks)
		assert.False(t, f.syncGit.mergeActive)
		assert.Equal(t, initialHead, f.checkout.head)
		assert.Equal(t, initialRemote, f.remoteHead())
		saved, item := f.loadFinalTask(f.taskID)
		assert.Equal(t, taskmodel.StatusInProgress, item.Status)
		assert.Nil(t, saved.ActiveSyncConflict)
		sync := latestExternalBranchSync(t, saved)
		require.NotNil(t, sync.Rollback)
		assert.Nil(t, sync.LocalCommit)
		assert.Nil(t, sync.Push)
		assert.NotNil(t, sync.ConflictResolution.Execution.Usage)
	})

	t.Run("direct publication cancellation between resolver exit and merge verification expands display", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, direct := f.withCapturedDirectInput()
		baseline := checkout.initial
		root := direct.worktrees[direct.root]
		direct.conflictFile = "feature.txt"
		configureDirectResolverProfiles(f)
		f.forceInteractiveReviewOutput(160)
		f.options.Dependencies.CaptureUsage = aCapturedResolverUsage
		f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{
			exitWithoutCompletion: true,
			stdout:                numberedLines("direct midcancel line", 12),
			stderr:                "direct midcancel partial 13",
			editWorktree: editFixtureCheckout(direct.memoryWorktreeRepo, func(w *memoryWorktree) {
				w.write("feature.txt", "resolved content\n")
			}),
		})
		require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
			snapshot, err := workstate.Decode(data)
			if err != nil {
				return nil
			}
			p, ok := snapshot.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
			if ok {
				if sync := p.LatestSync(); sync != nil && sync.Execution != nil {
					if _, exited := sync.Execution.Process.(*work.ExitedProcess); exited {
						cancel()
					}
				}
			}
			return nil
		}))

		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(160)
		command := cli.NewRootCommandWithOptions(f.options)
		command.SetContext(ctx)
		command.SetIn(strings.NewReader("a\n"))
		command.SetOut(&stdout)
		command.SetErr(stderr)
		command.SetArgs([]string{"task", "run", id})
		err := command.Execute()
		require.ErrorIs(t, err, context.Canceled)

		visible := stderr.Visible()
		assert.Contains(t, visible, "direct midcancel line 01")
		assert.Contains(t, visible, "direct midcancel partial 13")
		assert.Contains(t, visible, "  ! Conflict resolver exited successfully; merge verification canceled (")
		assert.Contains(t, visible, "    Retry with: orpheus task run "+id)
		assert.Contains(t, visible, "  ✓ Captured agent usage and costs")
		assert.NotContains(t, visible, "  ✓ Conflict resolver exited successfully (")

		assert.Equal(t, baseline, root.head)
		assert.Equal(t, baseline, direct.originHeads["main"])
		saved, item := f.loadFinalTask(id)
		assert.Equal(t, taskmodel.StatusInProgress, item.Status)
		pub := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		sync := pub.LatestSync()
		require.NotNil(t, sync)
		assert.Nil(t, sync.Result)
		assert.Nil(t, pub.Delivery)
		assert.NotNil(t, sync.Execution.Usage)
	})

	t.Run("external review cancellation between resolver exit and merge verification expands display", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		f := newDeliveredSyncFixture(t)
		initialHead := f.checkout.head
		initialRemote := f.remoteHead()
		f.resolvingAgent(nil)
		f.agent.outcomes[len(f.agent.outcomes)-1].stdout = numberedLines("ext midcancel line", 12)
		f.agent.outcomes[len(f.agent.outcomes)-1].stderr = "ext midcancel partial 13"
		f.forceInteractiveReviewOutput(160)
		f.options.Dependencies.CaptureUsage = aCapturedResolverUsage
		require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
			snapshot, err := workstate.Decode(data)
			if err != nil {
				return nil
			}
			ext, ok := snapshot.ActiveWorkflow().LastPhase().(*work.ExternalReviewPhase)
			if !ok || len(ext.BranchSyncs) == 0 {
				return nil
			}
			sync := ext.BranchSyncs[len(ext.BranchSyncs)-1]
			if sync.ConflictResolution != nil && sync.ConflictResolution.Execution.Usage != nil {
				cancel()
			}
			return nil
		}))

		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(160)
		command := cli.NewRootCommandWithOptions(f.options)
		command.SetContext(ctx)
		command.SetIn(strings.NewReader(""))
		command.SetOut(&stdout)
		command.SetErr(stderr)
		command.SetArgs([]string{"task", "run", f.taskID})
		err := command.Execute()
		require.ErrorIs(t, err, context.Canceled)

		visible := stderr.Visible()
		assert.Contains(t, visible, "ext midcancel line 01")
		assert.Contains(t, visible, "ext midcancel partial 13")
		assert.Contains(t, visible, "  ! Conflict resolver exited successfully; merge verification canceled (")
		assert.Contains(t, visible, "    Retry with: orpheus task run "+f.taskID)
		assert.Contains(t, visible, "  ✓ Captured agent usage and costs")
		assert.NotContains(t, visible, "  ✓ Conflict resolver exited successfully (")

		assert.Zero(t, f.syncGit.commits)
		assert.Equal(t, initialHead, f.checkout.head)
		assert.Equal(t, initialRemote, f.remoteHead())
		saved, item := f.loadFinalTask(f.taskID)
		assert.Equal(t, taskmodel.StatusInProgress, item.Status)
		require.NotNil(t, saved.ActiveSyncConflict)
		sync := latestExternalBranchSync(t, saved)
		assert.Nil(t, sync.LocalCommit)
		assert.Nil(t, sync.Push)
		assert.NotNil(t, sync.ConflictResolution.Execution.Usage)
	})

	t.Run("direct publication unresolved exit expands display without duration or usage", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, direct := f.withCapturedDirectInput()
		baseline := checkout.initial
		root := direct.worktrees[direct.root]
		direct.conflictFile = "feature.txt"
		configureDirectResolverProfiles(f)
		f.forceInteractiveReviewOutput(160)
		f.options.Dependencies.CaptureUsage = aCapturedResolverUsage
		f.options.Dependencies.AgentLauncher = progressTestLauncherFunc(func(_ context.Context, _ agentexec.Command, opts agentexec.LaunchOptions) error {
			if opts.OnStart != nil {
				if err := opts.OnStart(5555); err != nil {
					return err
				}
			}
			_, _ = fmt.Fprint(opts.Stdout, numberedLines("direct unknown line", 12))
			_, _ = fmt.Fprint(opts.Stderr, "direct unknown partial 13")
			// Deliberately omit OnExit so process outcome remains unresolved.
			return nil
		})

		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(160)
		err := f.runWithWriters("a\n", &stdout, stderr, "task", "run", id)
		require.ErrorContains(t, err, "unresolved")

		visible := stderr.Visible()
		assert.Contains(t, visible, "direct unknown line 01")
		assert.Contains(t, visible, "direct unknown partial 13")
		assert.Contains(t, visible, "  ! Conflict resolver process outcome unknown\n")
		assert.NotContains(t, visible, "Conflict resolver process outcome unknown (")
		assert.Contains(t, visible, "    Inspect: orpheus task show workflow "+id)
		assert.NotContains(t, visible, "Captured agent usage")

		assert.Equal(t, baseline, root.head)
		assert.Equal(t, baseline, direct.originHeads["main"])
		saved, item := f.loadFinalTask(id)
		assert.Equal(t, taskmodel.StatusInProgress, item.Status)
		pub := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		sync := pub.LatestSync()
		require.NotNil(t, sync)
		assert.Nil(t, sync.Result)
		assert.Nil(t, pub.Delivery)
		require.NotNil(t, sync.Execution)
		assert.Equal(t, 5555, sync.Execution.ChildPID)
		assert.IsType(t, &work.RunningProcess{}, sync.Execution.Process)
		assert.Nil(t, sync.Execution.Usage)
	})

	t.Run("external review unresolved live exit expands display without duration, usage, or rollback", func(t *testing.T) {
		f := newDeliveredSyncFixture(t)
		initialHead := f.checkout.head
		initialRemote := f.remoteHead()
		f.configureAgentProfiles(agent.AgentDefaults{Implementer: "impl-codex", SyncConflictResolver: "sync-codex"}, map[string]agent.Profile{
			"impl-codex": {Harness: "codex", Model: "gpt-5"},
			"sync-codex": {Harness: "codex", Model: "gpt-5"},
		})
		f.syncGit.behind = true
		f.syncGit.conflicts = []string{"conflict.txt"}
		f.forceInteractiveReviewOutput(160)
		f.options.Dependencies.CaptureUsage = aCapturedResolverUsage
		f.options.Dependencies.ProcessProbe = func(int) (agentexec.ProcessLiveness, error) {
			return agentexec.ProcessLive, nil
		}
		f.options.Dependencies.AgentLauncher = progressTestLauncherFunc(func(_ context.Context, _ agentexec.Command, opts agentexec.LaunchOptions) error {
			if opts.OnStart != nil {
				if err := opts.OnStart(5555); err != nil {
					return err
				}
			}
			_, _ = fmt.Fprint(opts.Stdout, numberedLines("ext unknown line", 12))
			_, _ = fmt.Fprint(opts.Stderr, "ext unknown partial 13")
			// Deliberately omit OnExit so process outcome remains unresolved.
			return nil
		})

		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(160)
		err := f.runWithWriters("", &stdout, stderr, "task", "run", f.taskID)
		require.ErrorContains(t, err, "unresolved")
		require.ErrorContains(t, err, "still live")

		visible := stderr.Visible()
		assert.Contains(t, visible, "ext unknown line 01")
		assert.Contains(t, visible, "ext unknown partial 13")
		assert.Contains(t, visible, "  ! Conflict resolver process outcome unknown\n")
		assert.NotContains(t, visible, "Conflict resolver process outcome unknown (")
		assert.Contains(t, visible, "    Inspect: orpheus task show workflow "+f.taskID)
		assert.NotContains(t, visible, "Captured agent usage")

		assert.Zero(t, f.syncGit.rollbacks, "live unresolved resolver must not be rolled back")
		assert.True(t, f.syncGit.mergeActive)
		assert.Equal(t, initialHead, f.checkout.head)
		assert.Equal(t, initialRemote, f.remoteHead())
		saved, item := f.loadFinalTask(f.taskID)
		assert.Equal(t, taskmodel.StatusInProgress, item.Status)
		require.NotNil(t, saved.ActiveSyncConflict)
		sync := latestExternalBranchSync(t, saved)
		assert.Nil(t, sync.Rollback)
		assert.Nil(t, sync.LocalCommit)
		require.NotNil(t, sync.ConflictResolution)
		assert.Equal(t, 5555, sync.ConflictResolution.Execution.ChildPID)
		assert.IsType(t, &work.RunningProcess{}, sync.ConflictResolution.Execution.Process)
		assert.Nil(t, sync.ConflictResolution.Execution.Usage)
	})
}

func TestIntegrationWorkflowConflictResolverLaterPushFailureDoesNotExpandClearedDisplay(t *testing.T) {
	t.Run("direct publication destination push failure", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, direct := f.withCapturedDirectInput()
		baseline := checkout.initial
		root := direct.worktrees[direct.root]
		direct.conflictFile = "feature.txt"
		pushErr := errors.New("remote destination rejected push")
		direct.pushError = pushErr
		configureDirectResolverProfiles(f)
		f.forceInteractiveReviewOutput(80)
		f.options.Dependencies.CaptureUsage = aCapturedResolverUsage
		f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{
			exitWithoutCompletion: true,
			stdout:                numberedLines("direct push fail resolver", 15),
			stderr:                "direct push fail stderr",
			editWorktree: editFixtureCheckout(direct.memoryWorktreeRepo, func(w *memoryWorktree) {
				w.write("feature.txt", "resolved content\n")
			}),
		})

		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(80)
		err := f.runWithWriters("a\n", &stdout, stderr, "task", "run", id)
		require.ErrorIs(t, err, pushErr)

		visible := stderr.Visible()
		assert.NotContains(t, visible, "direct push fail resolver", "later push failure must not re-expand cleared resolver display")
		assert.NotContains(t, visible, "direct push fail stderr")
		assert.Equal(t, 1, strings.Count(visible, "  ✓ Conflict resolver exited successfully ("))
		assert.Contains(t, visible, "  ✓ Captured agent usage and costs\n")
		assert.Contains(t, visible, "  ✓ Resolved conflicts locally at "+checkout.head[:7]+"\n")
		assert.Contains(t, visible, "  ! Local main integrated at "+checkout.head[:7]+" · remote delivery not confirmed\n")

		assert.Equal(t, checkout.head, root.head, "local destination must retain integrated commit")
		assert.Equal(t, baseline, direct.originHeads["main"], "remote destination must remain unpushed")
		assert.NotEqual(t, checkout.head, direct.originHeads["main"])
		saved, item := f.loadFinalTask(id)
		assert.Equal(t, taskmodel.StatusInProgress, item.Status)
		pub := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		integ := pub.LatestIntegration()
		require.NotNil(t, integ)
		require.NotNil(t, integ.Result)
		assert.Equal(t, checkout.head, integ.Result.Commit)
		assert.Nil(t, pub.Delivery)
		assert.Same(t, pub, saved.Work.Workflows[0].Phases[3].(*work.PublicationPhase), "single publication phase holds both sync and integration")
		sync := pub.LatestSync()
		require.NotNil(t, sync)
		require.NotNil(t, sync.Execution)
		assert.NotNil(t, sync.Execution.Usage)
	})

	t.Run("external review branch push failure", func(t *testing.T) {
		f := newDeliveredSyncFixture(t)
		initialHead := f.checkout.head
		initialRemote := f.remoteHead()
		pushErr := errors.New("remote PR branch rejected push")
		f.resolvingAgent(nil)
		f.syncGit.pushError = pushErr
		f.agent.outcomes[len(f.agent.outcomes)-1].stdout = numberedLines("ext push fail resolver", 15)
		f.agent.outcomes[len(f.agent.outcomes)-1].stderr = "ext push fail stderr"
		f.forceInteractiveReviewOutput(80)
		f.options.Dependencies.CaptureUsage = aCapturedResolverUsage

		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(80)
		err := f.runWithWriters("", &stdout, stderr, "task", "run", f.taskID)
		require.ErrorIs(t, err, pushErr)

		visible := stderr.Visible()
		assert.NotContains(t, visible, "ext push fail resolver", "later push failure must not re-expand cleared resolver display")
		assert.NotContains(t, visible, "ext push fail stderr")
		assert.Equal(t, 1, strings.Count(visible, "  ✓ Conflict resolver exited successfully ("))
		assert.Contains(t, visible, "  ✓ Captured agent usage and costs")
		assert.Equal(t, 1, f.syncGit.rollbacks, "existing rollback policy on push failure must remain intact")
		assert.False(t, f.syncGit.mergeActive)
		assert.Equal(t, initialHead, f.checkout.head)
		assert.Equal(t, initialRemote, f.remoteHead())
		saved, item := f.loadFinalTask(f.taskID)
		assert.Equal(t, taskmodel.StatusInProgress, item.Status)
		assert.Nil(t, saved.ActiveSyncConflict)
		sync := latestExternalBranchSync(t, saved)
		require.NotNil(t, sync.Rollback)
		assert.Nil(t, sync.Push)
		assert.NotNil(t, sync.ConflictResolution.Execution.Usage)
	})
}

func TestIntegrationWorkflowConflictResolverRollingOutputDefersDiagnosticsAndAmbiguousUsageUntilTeardown(t *testing.T) {
	const deferredMarker = "deferred-resolver-diagnostic-marker"

	for _, path := range []string{"direct", "external"} {
		for _, tc := range []struct {
			name        string
			unresolved  bool
			wantOutcome string
		}{
			{
				name:        "verified resolution clears display before diagnostics and receipts",
				wantOutcome: "  ✓ Conflict resolver exited successfully (",
			},
			{
				name:        "unresolved conflicts expands display before diagnostics and receipts",
				unresolved:  true,
				wantOutcome: "  ✗ Conflict resolver exited with unresolved conflicts (",
			},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				var (
					taskID      string
					options     cli.CommandOptions
					verifyUsage func()
				)

				if path == "direct" {
					f := newCommandWorkflow(t).withTaskRunner()
					id, _, direct := f.withCapturedDirectInput()
					taskID = id
					direct.conflictFile = "feature.txt"
					if tc.unresolved {
						direct.unresolvedConflicts = []string{"feature.txt"}
					}
					f.configureAgentProfiles(agent.AgentDefaults{Implementer: "implementer", SyncConflictResolver: "agy-resolver"}, map[string]agent.Profile{
						"implementer":  {Command: "unused-implementer"},
						"agy-resolver": {Harness: "antigravity", Model: "gemini-2.5-pro"},
					})
					f.captureAntigravityAmbiguousSessions("agy-res-a", "agy-res-b")
					baseCapture := f.options.Dependencies.CaptureUsage
					f.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
						if opts.Logger != nil {
							opts.Logger.Warn(deferredMarker)
						}
						return baseCapture(opts)
					}
					f.forceInteractiveReviewOutput(160)
					outcome := semanticAgentOutcome{
						exitWithoutCompletion: true,
						stdout:                numberedLines("diag resolver line", 12),
						stderr:                "diag resolver partial 13",
					}
					if !tc.unresolved {
						outcome.editWorktree = editFixtureCheckout(direct.memoryWorktreeRepo, func(w *memoryWorktree) {
							w.write("feature.txt", "resolved\n")
						})
					}
					f.agent.outcomes = append(f.agent.outcomes, outcome)
					options = f.options
					verifyUsage = func() {
						saved, _ := f.loadFinalTask(id)
						pub := saved.Work.Workflows[0].Phases[3].(*work.PublicationPhase)
						sync := pub.LatestSync()
						require.NotNil(t, sync)
						require.NotNil(t, sync.Execution)
						assert.Nil(t, sync.Execution.Usage)
					}
				} else {
					f := newDeliveredSyncFixture(t)
					taskID = f.taskID
					f.configureAgentProfiles(agent.AgentDefaults{Implementer: "impl-agy", SyncConflictResolver: "sync-agy"}, map[string]agent.Profile{
						"impl-agy": {Harness: "antigravity", Model: "gemini-2.5-pro"},
						"sync-agy": {Harness: "antigravity", Model: "gemini-2.5-pro"},
					})
					f.syncGit.behind = true
					f.syncGit.conflicts = []string{"conflict.txt"}
					f.captureAntigravityAmbiguousSessions("agy-ext-a", "agy-ext-b")
					baseCapture := f.options.Dependencies.CaptureUsage
					f.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
						if opts.Logger != nil {
							opts.Logger.Warn(deferredMarker)
						}
						return baseCapture(opts)
					}
					f.forceInteractiveReviewOutput(160)
					outcome := semanticAgentOutcome{
						exitWithoutCompletion: true,
						stdout:                numberedLines("diag resolver line", 12),
						stderr:                "diag resolver partial 13",
					}
					if !tc.unresolved {
						outcome.mutateCandidate = func() { f.syncGit.resolved = true }
					}
					f.agent.outcomes = append(f.agent.outcomes, outcome)
					options = f.options
					verifyUsage = func() {
						saved, _ := f.loadFinalTask(f.taskID)
						sync := latestExternalBranchSync(t, saved)
						require.NotNil(t, sync.ConflictResolution)
						assert.Nil(t, sync.ConflictResolution.Execution.Usage)
					}
				}

				stdin := ""
				if path == "direct" {
					stdin = "a\n"
				}
				var stdout bytes.Buffer
				stderr := newCLIVisualTerminal(160)
				command := cli.NewRootCommandWithOptions(options)
				command.SetIn(strings.NewReader(stdin))
				command.SetOut(&stdout)
				command.SetErr(stderr)
				command.SetArgs([]string{"--verbose", "task", "run", taskID})
				err := command.Execute()
				if tc.unresolved {
					require.ErrorContains(t, err, "unresolved merge conflicts remain")
				} else {
					require.NoError(t, err)
				}

				raw := stderr.Raw()
				firstRedraw := strings.Index(raw, "diag resolver line 01")
				finalTailMarker := strings.LastIndex(raw, "diag resolver partial 13")
				require.NotEqual(t, -1, firstRedraw)
				require.NotEqual(t, -1, finalTailMarker)
				activeRegion := raw[firstRedraw:finalTailMarker]
				assert.NotContains(t, activeRegion, deferredMarker, "diagnostics must be deferred while rolling display is active")
				assert.NotContains(t, activeRegion, "session attribution is ambiguous", "ambiguous usage warning must wait for teardown")
				assert.NotContains(t, activeRegion, "Conflict resolver exited")

				visible := stderr.Visible()
				diagIdx := strings.Index(visible, deferredMarker)
				ambigIdx := strings.Index(visible, "Warning: antigravity session attribution is ambiguous")
				outcomeIdx := strings.Index(visible, tc.wantOutcome)
				require.NotEqual(t, -1, diagIdx)
				require.NotEqual(t, -1, ambigIdx)
				require.NotEqual(t, -1, outcomeIdx)
				assert.Less(t, diagIdx, outcomeIdx, "deferred diagnostics must be released before permanent receipts")
				assert.Less(t, ambigIdx, outcomeIdx, "ambiguous usage warning must appear before permanent receipts")
				assert.Equal(t, 1, strings.Count(visible, "Warning: antigravity session attribution is ambiguous"))
				assert.NotContains(t, visible, "Captured agent usage", "ambiguous usage must not be confirmed as saved")
				if tc.unresolved {
					tailEndIdx := strings.Index(visible, "diag resolver partial 13")
					require.NotEqual(t, -1, tailEndIdx)
					assert.Less(t, tailEndIdx, diagIdx)
				} else {
					assert.NotContains(t, visible, "diag resolver line")
					assert.NotContains(t, visible, "diag resolver partial 13")
				}
				verifyUsage()
			})
		}
	}
}

func TestIntegrationWorkflowConflictResolverRollingOutputExpandsAndOmitsUsageWhenSaveFails(t *testing.T) {
	t.Run("unsaved direct resolver execution expands display and leaves persisted state unrecorded", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, direct := f.withCapturedDirectInput()
		baseline := checkout.initial
		root := direct.worktrees[direct.root]
		direct.conflictFile = "feature.txt"
		configureDirectResolverProfiles(f)
		f.forceInteractiveReviewOutput(120)
		f.options.Dependencies.CaptureUsage = aCapturedResolverUsage
		f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{
			exitWithoutCompletion: true,
			stdout:                numberedLines("unsaved direct line", 10),
			stderr:                "unsaved direct partial 11",
			editWorktree: editFixtureCheckout(direct.memoryWorktreeRepo, func(w *memoryWorktree) {
				w.write("feature.txt", "resolved\n")
			}),
		})
		saveErr := errors.New("resolver execution save failed")
		require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
			snapshot, err := workstate.Decode(data)
			if err != nil {
				return nil
			}
			p, ok := snapshot.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
			if ok {
				if sync := p.LatestSync(); sync != nil && sync.Execution != nil {
					if _, exited := sync.Execution.Process.(*work.ExitedProcess); exited {
						return saveErr
					}
				}
			}
			return nil
		}))

		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(120)
		err := f.runWithWriters("a\n", &stdout, stderr, "task", "run", id)
		require.ErrorIs(t, err, saveErr)
		require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))

		visible := stderr.Visible()
		assert.Contains(t, visible, "unsaved direct line 01")
		assert.Contains(t, visible, "unsaved direct partial 11")
		assert.Contains(t, visible, "  ! Conflict resolver exited successfully; result not saved (")
		assert.NotContains(t, visible, "Captured agent usage", "unsaved usage must not be confirmed")

		assert.Equal(t, baseline, root.head)
		assert.Equal(t, baseline, direct.originHeads["main"])
		saved, item := f.loadFinalTask(id)
		assert.Equal(t, taskmodel.StatusInProgress, item.Status)
		pub := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		sync := pub.LatestSync()
		require.NotNil(t, sync)
		assert.Nil(t, sync.Result)
		assert.Empty(t, pub.Integrations)
		assert.Nil(t, pub.Delivery)
		require.NotNil(t, sync.Execution)
		assert.IsType(t, &work.RunningProcess{}, sync.Execution.Process, "rejected exit save must leave process running")
		assert.Nil(t, sync.Execution.Usage, "rejected save must not persist usage")
	})

	t.Run("unsaved external resolver usage expands display, rolls back, and leaves usage absent", func(t *testing.T) {
		f := newDeliveredSyncFixture(t)
		initialHead := f.checkout.head
		initialRemote := f.remoteHead()
		f.resolvingAgent(nil)
		f.agent.outcomes[len(f.agent.outcomes)-1].stdout = numberedLines("unsaved ext line", 10)
		f.agent.outcomes[len(f.agent.outcomes)-1].stderr = "unsaved ext partial 11"
		f.forceInteractiveReviewOutput(120)
		f.options.Dependencies.CaptureUsage = aCapturedResolverUsage

		saveErr := errors.New("resolver usage save failed")
		require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
			snapshot, err := workstate.Decode(data)
			if err != nil {
				return nil
			}
			ext, ok := snapshot.ActiveWorkflow().LastPhase().(*work.ExternalReviewPhase)
			if !ok || len(ext.BranchSyncs) == 0 {
				return nil
			}
			sync := ext.BranchSyncs[len(ext.BranchSyncs)-1]
			if sync.ConflictResolution != nil && sync.ConflictResolution.Execution.Usage != nil {
				return saveErr
			}
			return nil
		}))

		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(120)
		err := f.runWithWriters("", &stdout, stderr, "task", "run", f.taskID)
		require.ErrorIs(t, err, saveErr)
		require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))

		visible := stderr.Visible()
		assert.Contains(t, visible, "unsaved ext line 01")
		assert.Contains(t, visible, "unsaved ext partial 11")
		assert.Contains(t, visible, "  ! Conflict resolver exited successfully; usage not saved (")
		assert.NotContains(t, visible, "Captured agent usage", "unsaved usage must not be confirmed")

		assert.Equal(t, 1, f.syncGit.rollbacks)
		assert.False(t, f.syncGit.mergeActive)
		assert.Equal(t, initialHead, f.checkout.head)
		assert.Equal(t, initialRemote, f.remoteHead())
		saved, item := f.loadFinalTask(f.taskID)
		assert.Equal(t, taskmodel.StatusInProgress, item.Status)
		assert.Nil(t, saved.ActiveSyncConflict)
		sync := latestExternalBranchSync(t, saved)
		require.NotNil(t, sync.Rollback)
		assert.Nil(t, sync.LocalCommit)
		assert.Nil(t, sync.Push)
		require.NotNil(t, sync.ConflictResolution)
		assert.IsType(t, &work.ExitedProcess{}, sync.ConflictResolution.Execution.Process)
		assert.Nil(t, sync.ConflictResolution.Execution.Usage, "rejected usage write must remain absent in persisted state")
	})

	t.Run("unsaved external resolver process outcome expands before recovery and still confirms saved usage", func(t *testing.T) {
		f := newDeliveredSyncFixture(t)
		initialHead := f.checkout.head
		initialRemote := f.remoteHead()
		f.resolvingAgent(nil)
		f.agent.outcomes[len(f.agent.outcomes)-1].stdout = numberedLines("partial save line", 10)
		f.agent.outcomes[len(f.agent.outcomes)-1].stderr = "partial save partial 11"
		f.forceInteractiveReviewOutput(160)
		f.options.Dependencies.CaptureUsage = aCapturedResolverUsage
		f.options.Dependencies.ProcessProbe = func(int) (agentexec.ProcessLiveness, error) {
			return agentexec.ProcessLive, nil
		}

		saveErr := errors.New("resolver process save failed")
		require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
			snapshot, err := workstate.Decode(data)
			if err != nil {
				return nil
			}
			ext, ok := snapshot.ActiveWorkflow().LastPhase().(*work.ExternalReviewPhase)
			if !ok || len(ext.BranchSyncs) == 0 {
				return nil
			}
			sync := ext.BranchSyncs[len(ext.BranchSyncs)-1]
			if sync.ConflictResolution != nil {
				if _, exited := sync.ConflictResolution.Execution.Process.(*work.ExitedProcess); exited {
					return saveErr
				}
			}
			return nil
		}))

		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(160)
		err := f.runWithWriters("", &stdout, stderr, "task", "run", f.taskID)
		require.ErrorIs(t, err, saveErr)
		require.ErrorContains(t, err, "still live")
		require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))

		visible := stderr.Visible()
		tailIdx := strings.Index(visible, "partial save partial 11")
		liveIdx := strings.Index(visible, "  ! Conflict resolver is still live (")
		outcomeIdx := strings.Index(visible, "  ! Conflict resolver exited successfully; result not saved (")
		usageIdx := strings.Index(visible, "  ✓ Captured agent usage and costs")
		require.NotEqual(t, -1, tailIdx)
		require.NotEqual(t, -1, liveIdx)
		require.NotEqual(t, -1, outcomeIdx)
		require.NotEqual(t, -1, usageIdx)
		assert.Contains(t, visible, "partial save line 01")
		assert.Less(t, tailIdx, liveIdx, "expanded diagnostics must precede permanent recovery output")
		assert.Less(t, liveIdx, outcomeIdx)
		assert.Less(t, outcomeIdx, usageIdx)
		assert.Equal(t, 1, strings.Count(visible, "Conflict resolver exited successfully; result not saved"))
		assert.Equal(t, 1, strings.Count(visible, "Captured agent usage"))
		assert.Contains(t, visible, "    Next: inspect `orpheus task show workflow "+f.taskID+"` before retrying `orpheus task run "+f.taskID+"`")

		assert.Zero(t, f.syncGit.rollbacks, "live unresolved resolver must not be rolled back")
		assert.True(t, f.syncGit.mergeActive)
		assert.Equal(t, initialHead, f.checkout.head)
		assert.Equal(t, initialRemote, f.remoteHead())
		saved, item := f.loadFinalTask(f.taskID)
		assert.Equal(t, taskmodel.StatusInProgress, item.Status)
		require.NotNil(t, saved.ActiveSyncConflict)
		sync := latestExternalBranchSync(t, saved)
		assert.Nil(t, sync.Rollback)
		assert.Nil(t, sync.LocalCommit)
		assert.Nil(t, sync.Push)
		require.NotNil(t, sync.ConflictResolution)
		assert.IsType(t, &work.RunningProcess{}, sync.ConflictResolution.Execution.Process, "rejected process save must keep process running")
		assert.NotNil(t, sync.ConflictResolution.Execution.Usage, "independent usage save must persist despite process save failure")
	})

	t.Run("direct resolver PID checkpoint failure keeps ownership intact while reaping and records exit and usage", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, checkout, direct := f.withCapturedDirectInput()
			baseline := checkout.initial
			root := direct.worktrees[direct.root]
			direct.conflictFile = "feature.txt"
			configureDirectResolverProfiles(f)
			f.forceInteractiveReviewOutput(120)
			f.options.Dependencies.CaptureUsage = aCapturedResolverUsage

			checkpointErr := errors.New("direct resolver pid checkpoint unavailable")
			require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
				snapshot, err := workstate.Decode(data)
				if err != nil {
					return nil
				}
				p, ok := snapshot.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				if !ok {
					return nil
				}
				sync := p.LatestSync()
				if sync == nil || sync.Execution == nil {
					return nil
				}
				_, stillRunning := sync.Execution.Process.(*work.RunningProcess)
				if stillRunning && sync.Execution.ChildPID > 0 {
					return checkpointErr
				}
				return nil
			}))

			reaped := false
			f.options.Dependencies.AgentLauncher = progressTestLauncherFunc(func(_ context.Context, _ agentexec.Command, opts agentexec.LaunchOptions) error {
				require.NotNil(t, opts.OnStart)
				err := opts.OnStart(6666)
				require.ErrorIs(t, err, checkpointErr)
				_, _, lockErr := f.execute("task", "edit", id, "--title", "must stay locked while reaping")
				var busy *state.LockAcquisitionError
				require.ErrorAs(t, lockErr, &busy, "PID checkpoint failure must not release task ownership")
				_, _ = fmt.Fprint(opts.Stdout, numberedLines("direct pid fail line", 10))
				_, _ = fmt.Fprint(opts.Stderr, "direct pid fail partial 11")
				reaped = true
				if opts.OnExit != nil {
					opts.OnExit(agentexec.ProcessExit{PID: 6666, Code: -1, At: time.Now().UTC()})
				}
				return err
			})

			var stdout bytes.Buffer
			stderr := newCLIVisualTerminal(120)
			err := f.runWithWriters("a\n", &stdout, stderr, "task", "run", id)
			require.ErrorIs(t, err, checkpointErr)
			assert.True(t, reaped)

			visible := stderr.Visible()
			assert.Contains(t, visible, "direct pid fail line 01")
			assert.Contains(t, visible, "direct pid fail partial 11")
			assert.Contains(t, visible, "  ✗ Conflict resolver terminated by signal (")
			assert.Contains(t, visible, "  ✓ Captured agent usage and costs")

			assert.Equal(t, baseline, root.head)
			assert.Equal(t, baseline, direct.originHeads["main"])
			saved, item := f.loadFinalTask(id)
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			pub := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
			sync := pub.LatestSync()
			require.NotNil(t, sync)
			assert.Nil(t, sync.Result)
			assert.Empty(t, pub.Integrations)
			assert.Nil(t, pub.Delivery)
			require.NotNil(t, sync.Execution)
			assert.Equal(t, 6666, sync.Execution.ChildPID)
			require.IsType(t, &work.ExitedProcess{}, sync.Execution.Process)
			assert.Equal(t, -1, *sync.Execution.Process.(*work.ExitedProcess).Code)
			assert.NotNil(t, sync.Execution.Usage)

			require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
			f.mustExecute("task", "edit", id, "--title", "Unlocked after direct resolver PID failure")
		})
	})

	t.Run("external resolver PID checkpoint failure keeps ownership intact while reaping, rolls back, and records exit and usage", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newDeliveredSyncFixture(t)
			initialHead := f.checkout.head
			initialRemote := f.remoteHead()
			f.configureAgentProfiles(agent.AgentDefaults{Implementer: "impl-codex", SyncConflictResolver: "sync-codex"}, map[string]agent.Profile{
				"impl-codex": {Harness: "codex", Model: "gpt-5"},
				"sync-codex": {Harness: "codex", Model: "gpt-5"},
			})
			f.syncGit.behind = true
			f.syncGit.conflicts = []string{"conflict.txt"}
			f.forceInteractiveReviewOutput(120)
			f.options.Dependencies.CaptureUsage = aCapturedResolverUsage

			checkpointErr := errors.New("external resolver pid checkpoint unavailable")
			require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
				snapshot, err := workstate.Decode(data)
				if err != nil {
					return nil
				}
				ext, ok := snapshot.ActiveWorkflow().LastPhase().(*work.ExternalReviewPhase)
				if !ok || len(ext.BranchSyncs) == 0 {
					return nil
				}
				sync := ext.BranchSyncs[len(ext.BranchSyncs)-1]
				if sync.ConflictResolution == nil {
					return nil
				}
				_, stillRunning := sync.ConflictResolution.Execution.Process.(*work.RunningProcess)
				if stillRunning && sync.ConflictResolution.Execution.ChildPID > 0 {
					return checkpointErr
				}
				return nil
			}))

			reaped := false
			f.options.Dependencies.AgentLauncher = progressTestLauncherFunc(func(_ context.Context, _ agentexec.Command, opts agentexec.LaunchOptions) error {
				require.NotNil(t, opts.OnStart)
				err := opts.OnStart(6666)
				require.ErrorIs(t, err, checkpointErr)
				_, _, lockErr := f.execute("task", "edit", f.taskID, "--title", "must stay locked while reaping")
				var busy *state.LockAcquisitionError
				require.ErrorAs(t, lockErr, &busy, "PID checkpoint failure must not release task ownership")
				_, _ = fmt.Fprint(opts.Stdout, numberedLines("ext pid fail line", 10))
				_, _ = fmt.Fprint(opts.Stderr, "ext pid fail partial 11")
				reaped = true
				if opts.OnExit != nil {
					opts.OnExit(agentexec.ProcessExit{PID: 6666, Code: -1, At: time.Now().UTC()})
				}
				return err
			})

			var stdout bytes.Buffer
			stderr := newCLIVisualTerminal(120)
			err := f.runWithWriters("", &stdout, stderr, "task", "run", f.taskID)
			require.ErrorIs(t, err, checkpointErr)
			assert.True(t, reaped)

			visible := stderr.Visible()
			assert.Contains(t, visible, "ext pid fail line 01")
			assert.Contains(t, visible, "ext pid fail partial 11")
			assert.Contains(t, visible, "  ✗ Conflict resolver terminated by signal (")
			assert.Contains(t, visible, "  ✓ Captured agent usage and costs")

			assert.Equal(t, 1, f.syncGit.rollbacks)
			assert.False(t, f.syncGit.mergeActive)
			assert.Equal(t, initialHead, f.checkout.head)
			assert.Equal(t, initialRemote, f.remoteHead())
			saved, item := f.loadFinalTask(f.taskID)
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			assert.Nil(t, saved.ActiveSyncConflict)
			sync := latestExternalBranchSync(t, saved)
			require.NotNil(t, sync.Rollback)
			assert.Nil(t, sync.LocalCommit)
			assert.Nil(t, sync.Push)
			require.NotNil(t, sync.ConflictResolution)
			assert.Equal(t, 6666, sync.ConflictResolution.Execution.ChildPID)
			require.IsType(t, &work.ExitedProcess{}, sync.ConflictResolution.Execution.Process)
			assert.Equal(t, -1, *sync.ConflictResolution.Execution.Process.(*work.ExitedProcess).Code)
			assert.NotNil(t, sync.ConflictResolution.Execution.Usage)

			require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
			f.mustExecute("task", "edit", f.taskID, "--title", "Unlocked after external resolver PID failure")
		})
	})
}

type dispatchingSyncGit struct {
	t *testing.T
	*memoryWorktreeRepo
	byDir map[string]*memorySyncGit
}

func (d *dispatchingSyncGit) gitFor(dir string) (*memorySyncGit, error) {
	if g, ok := d.byDir[dir]; ok {
		return g, nil
	}
	return nil, fmt.Errorf("unexpected sync directory %q", dir)
}

func (d *dispatchingSyncGit) ResolveRef(ctx context.Context, dir, ref string) (string, error) {
	g, err := d.gitFor(dir)
	if err != nil {
		return "", err
	}
	return g.ResolveRef(ctx, dir, ref)
}
func (d *dispatchingSyncGit) RemoteHead(ctx context.Context, dir, branch string) (string, error) {
	g, err := d.gitFor(dir)
	if err != nil {
		return "", err
	}
	return g.RemoteHead(ctx, dir, branch)
}
func (d *dispatchingSyncGit) FetchTaskBranch(ctx context.Context, dir, branch string) (bool, error) {
	g, err := d.gitFor(dir)
	if err != nil {
		return false, err
	}
	return g.FetchTaskBranch(ctx, dir, branch)
}
func (d *dispatchingSyncGit) FastForwardFromOrigin(ctx context.Context, dir, branch string) error {
	g, err := d.gitFor(dir)
	if err != nil {
		return err
	}
	return g.FastForwardFromOrigin(ctx, dir, branch)
}
func (d *dispatchingSyncGit) Contains(ctx context.Context, dir, tip, ancestor string) (bool, error) {
	g, err := d.gitFor(dir)
	if err != nil {
		return false, err
	}
	return g.Contains(ctx, dir, tip, ancestor)
}
func (d *dispatchingSyncGit) CheckMerge(ctx context.Context, dir, ref string) error {
	g, err := d.gitFor(dir)
	if err != nil {
		return err
	}
	return g.CheckMerge(ctx, dir, ref)
}
func (d *dispatchingSyncGit) Merge(ctx context.Context, dir, branch string, before gitmeta.CheckoutIdentity) (string, error) {
	g, err := d.gitFor(dir)
	if err != nil {
		return "", err
	}
	return g.Merge(ctx, dir, branch, before)
}
func (d *dispatchingSyncGit) UnmergedFiles(ctx context.Context, dir string) ([]string, error) {
	g, err := d.gitFor(dir)
	if err != nil {
		return nil, err
	}
	return g.UnmergedFiles(ctx, dir)
}
func (d *dispatchingSyncGit) CommitResolution(ctx context.Context, dir, branch string, files []string) (string, []string, error) {
	g, err := d.gitFor(dir)
	if err != nil {
		return "", nil, err
	}
	return g.CommitResolution(ctx, dir, branch, files)
}
func (d *dispatchingSyncGit) PushTaskBranch(ctx context.Context, dir, branch string) error {
	g, err := d.gitFor(dir)
	if err != nil {
		return err
	}
	return g.PushTaskBranch(ctx, dir, branch)
}
func (d *dispatchingSyncGit) MergeActive(ctx context.Context, dir string) bool {
	g, err := d.gitFor(dir)
	require.NoError(d.t, err)
	return g.MergeActive(ctx, dir)
}
func (d *dispatchingSyncGit) AbortMerge(ctx context.Context, dir string) error {
	g, err := d.gitFor(dir)
	if err != nil {
		return err
	}
	return g.AbortMerge(ctx, dir)
}
func (d *dispatchingSyncGit) ResetHard(ctx context.Context, dir, commit string) error {
	g, err := d.gitFor(dir)
	if err != nil {
		return err
	}
	return g.ResetHard(ctx, dir, commit)
}
func (d *dispatchingSyncGit) CleanFiles(ctx context.Context, dir string) error {
	g, err := d.gitFor(dir)
	if err != nil {
		return err
	}
	return g.CleanFiles(ctx, dir)
}
