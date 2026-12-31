//go:build workflow

package cli_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowPublicationDirectMergeFinalizesAfterDeliveryRecovery(t *testing.T) {
	t.Run("another task claims the root after authorization", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, direct := f.withCapturedDirectInput()
		root := direct.worktrees[taskWorkflowRepoRoot]
		baseline := root.head
		owner := anInProgressTask("alpha-root-owner")
		owner.Metadata = taskmodel.Metadata{taskmodel.MetadataBranch: "other-work", taskmodel.MetadataWorktree: root.dir}
		git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
		git.beforePackage = func() {
			saved, _ := f.loadFinalTask(id)
			require.IsType(t, &work.PublicationPhase{}, saved.Work.ActiveWorkflow().LastPhase())
			require.NoError(t, state.WithGlobalMutationLock(f.paths, "claim root", func() error {
				f.backend.tasks[owner.ID] = owner
				return root.resetTo("other-work", baseline)
			}))
		}
		direct.beforePush = func(string, string, string) { t.Fatal("pushed despite another root owner") }

		_, _, err := f.runError("a\n", "task", "run", id)

		require.ErrorContains(t, err, "alpha-root-owner owning repo-root metadata")
		assert.Equal(t, "other-work", root.branch)
		assert.Equal(t, baseline, root.head)
		assert.Equal(t, root.filesAt(baseline), root.files)
		assert.Equal(t, root.filesAt(baseline), root.index)
		assert.Equal(t, baseline, direct.originHeads["main"])
		saved, _ := f.loadFinalTask(id)
		p := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		sync := p.LatestSync()
		require.NotNil(t, sync)
		require.NotNil(t, sync.Result)
		assert.Equal(t, checkout.head, sync.Result.Commit)
		assert.Empty(t, p.Integrations, "a refused checkout must not require integration recovery")
	})

	for _, repoRoot := range []bool{false, true} {
		t.Run(fmt.Sprintf("repo_root_%t", repoRoot), func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			f.setConfig("publication", map[string]any{"integration_flow": publication.IntegrationFlowDirectMerge})
			id := f.withOpenTask()
			repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			completion := aCompletion()
			completion.PublicationCommitSubject = "feat: public cumulative outcome"
			completion.PublicationCommitBody = "Public change rationale"
			completion.PRDescription = "PR-only cumulative outcome"
			f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "alpha\n") })
			f.agent.outcomes[0].completion = &completion
			var options []string
			if repoRoot {
				options = []string{"--repo-root"}
			}
			checkout := f.captureImplementationBeforeReview(id, repo, options...)
			pr := f.withPRDelivery(repo)
			f.withWorktreeCleanup(repo)
			git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
			direct := &memoryDirectGit{memoryWorktreeRepo: repo}
			f.options.Dependencies.FinalizationGit = struct{ delivery.Git }{git}
			f.options.Dependencies.DirectPublicationGit = direct
			before, item := f.loadFinalTask(id)
			branch, dir := checkout.branch, checkout.dir
			reviewed := checkout.head
			var public string
			require.Equal(t, reviewed, before.Runs[0].Completion.Commit)
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			assert.Equal(t, checkout.initial, repo.originHeads["main"])
			// The registered root is affected even when task work uses a dedicated directory.
			owner := anInProgressTask("alpha-root-owner")
			owner.Metadata = taskmodel.Metadata{taskmodel.MetadataBranch: "unrelated-branch", taskmodel.MetadataWorktree: taskWorkflowRepoRoot}
			f.backend.tasks[owner.ID] = owner
			_, _, ownershipErr := f.runError("a\n", "task", "run", id)
			require.ErrorContains(t, ownershipErr, "alpha-root-owner owning repo-root metadata")
			assert.Equal(t, reviewed, checkout.head)
			delete(f.backend.tasks, owner.ID)
			before, _ = f.loadFinalTask(id)
			require.Len(t, before.Reviews, 1)
			direct.pushError = errors.New("origin unavailable")
			direct.beforeSync = func(path, dest string) {
				assert.Equal(t, dir, path)
				assert.Equal(t, "main", dest)
				assert.Equal(t, branch, repo.worktrees[path].branch)
				assert.Equal(t, checkout.initial, repo.originHeads[dest])
				saved, _ := f.loadFinalTask(id)
				p := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				require.NotNil(t, p.Packaging.Public)
				require.NotNil(t, p.PrivateRefsReleasedAt, "private history release precedes local synchronization")
				assert.Equal(t, reviewed, p.Input.Commit)
				public = p.Packaging.Public.Commit
				assert.Equal(t, checkout.head, public)
				assert.Equal(t, checkout.initial, repo.originHeads["main"])
				for ref, commit := range checkout.refs {
					if strings.HasPrefix(ref, "refs/orpheus/revisions/") {
						assert.NotEqual(t, reviewed, commit)
					}
				}
				delete(checkout.commits, reviewed)
			}
			direct.beforePush = func(path, dest, commit string) {
				assert.Equal(t, taskWorkflowRepoRoot, path)
				assert.Equal(t, "main", dest)
				assert.Equal(t, checkout.initial, repo.originHeads[dest])
				assert.Equal(t, public, commit)
				assert.Equal(t, commit, repo.refs["refs/heads/"+branch])
				saved, _ := f.loadFinalTask(id)
				p := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				integ := p.LatestIntegration()
				require.NotNil(t, integ)
				require.NotNil(t, integ.Result, "integration result must be durable before push")
				assert.Equal(t, work.CodeIdentity{Commit: commit, Tree: memoryTreeID(repo.commits[commit].files)}, *integ.Result)
				assert.Nil(t, p.Delivery)
			}

			stdout, stderr, err := f.runError("", "task", "run", id)

			require.ErrorIs(t, err, direct.pushError, "stdout: %s; stderr: %s", stdout, stderr)
			assert.Empty(t, stdout)
			assert.Equal(t, 1, strings.Count(stderr, id+"  An open task\n"))
			if !repoRoot {
				assert.Contains(t, stderr, strings.Join([]string{
					"◆ PUBLICATION · resumed",
					"  Flow: Direct merge",
					"  Destination: origin/main",
					"  Input: R1 (" + reviewed[:7] + ")",
				}, "\n")+"\n")
				assert.Contains(t, stderr, strings.Join([]string{
					"  ✓ Squashed changes into public commit " + public[:7],
					"  ✓ Integrated into local main",
					"  ! Local main integrated at " + public[:7] + " · remote delivery not confirmed",
					"    Retry with: orpheus task run " + id,
				}, "\n")+"\n")
				assert.NotContains(t, stderr, "Synchronized locally", "no-op local sync must not be reported")
				assert.NotContains(t, stderr, "Pushed main to origin")
				assert.NotContains(t, stderr, "Confirmed origin/main")
				assert.NotContains(t, stderr, "Pushed "+branch)
				assert.NotContains(t, stderr, "Destination changed since review")
				assert.NotContains(t, stderr, "  Public commit: ")
				assert.NotContains(t, stderr, "Packaging changed tree")
			}
			pending, item := f.loadFinalTask(id)
			assert.Equal(t, before.Runs, pending.Runs)
			assert.Equal(t, before.Reviews, pending.Reviews)
			assert.Nil(t, pending.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase).Delivery, "a local fast-forward cannot fabricate delivery")
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			assert.Equal(t, checkout.initial, repo.originHeads["main"])
			assert.Equal(t, public, repo.worktrees[repo.root].head)
			f.run("", "task", "sync")
			stillPending, stillOpen := f.loadFinalTask(id)
			assert.Equal(t, pending, stillPending, "Sync cannot finalize a local integration without delivery")
			assert.Equal(t, item, stillOpen)
			item.Title = "Edited title after direct-delivery authorization"
			item.Description = "Edited description after direct-delivery authorization"
			item.AcceptanceCriteria = "Edited criteria after direct-delivery authorization"
			f.backend.tasks[item.ID] = item
			direct.pushError = nil
			direct.lostPushError = errors.New("lost destination push response")
			git.observeError = direct.lostPushError
			_, resumedStderr, err := f.runError("", "task", "run", id)
			require.ErrorContains(t, err, "lost destination push response")
			if !repoRoot {
				assert.Contains(t, resumedStderr, strings.Join([]string{
					"◆ PUBLICATION · resumed",
					"  Flow: Direct merge",
					"  Destination: origin/main",
					"  Input: R1 (" + reviewed[:7] + ")",
					"  Public commit: " + public[:7],
				}, "\n")+"\n")
				assert.Contains(t, resumedStderr, strings.Join([]string{
					"  ! Local main integrated at " + public[:7] + " · remote delivery not confirmed",
					"    Retry with: orpheus task run " + id,
				}, "\n")+"\n")
				assert.NotContains(t, resumedStderr, "Squashed changes into public commit", "resume must not replay an earlier squash")
				assert.NotContains(t, resumedStderr, "Integrated into local main", "resume must not replay earlier local integration")
				assert.NotContains(t, resumedStderr, "Pushed main to origin")
				assert.NotContains(t, resumedStderr, "Confirmed origin/main")
			}
			assert.Equal(t, public, repo.originHeads["main"])
			direct.lostPushError, git.observeError = nil, nil
			require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
				snapshot, decodeErr := workstate.Decode(data)
				if decodeErr == nil {
					if p, ok := snapshot.ActiveWorkflow().LastPhase().(*work.PublicationPhase); ok && p.Delivery != nil {
						return errors.New("lost delivery recording")
					}
				}
				return nil
			}))
			_, saveErrStderr, err := f.runError("", "task", "run", id)
			require.ErrorContains(t, err, "lost delivery recording")
			if !repoRoot {
				assert.Contains(t, saveErrStderr, strings.Join([]string{
					"  ! Confirmed origin/main at " + public[:7] + " · delivery not saved",
					"    Retry with: orpheus task run " + id,
				}, "\n")+"\n")
				assert.NotContains(t, saveErrStderr, "  ✓ Confirmed origin/main")
				assert.NotContains(t, saveErrStderr, "Pushed main to origin")
			}
			require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))

			release := holdMutationLock(t, f.paths)
			stdout, stderr, err = f.executeContended("task", "run", id)
			var busy *state.LockAcquisitionError
			require.ErrorAs(t, err, &busy)
			confirmed, open := f.loadFinalTask(id)
			require.NotNil(t, taskstate.FinalizationFacts(confirmed).PushedAt, "record verified delivery before waiting to close the task")
			assert.Equal(t, taskmodel.StatusInProgress, open.Status)
			assert.Empty(t, stdout)
			assert.Contains(t, stderr, "◆ FINALIZATION\n")
			assert.Contains(t, stderr, "  ✓ Confirmed origin/main at "+public[:7]+"\n")
			if !repoRoot {
				assert.Contains(t, stderr, strings.Join([]string{
					"◆ PUBLICATION · resumed",
					"  Flow: Direct merge",
					"  Destination: origin/main",
					"  Input: R1 (" + reviewed[:7] + ")",
					"  Public commit: " + public[:7],
					"",
					"  ✓ Confirmed origin/main at " + public[:7],
				}, "\n")+"\n")
				assert.NotContains(t, stderr, "Pushed main to origin", "reconciled remote match must not claim a fresh push")
				assert.NotContains(t, stderr, "Integrated into local main")
				assert.NotContains(t, stderr, "Squashed changes into public commit")
			}
			release()

			var finalStderr string
			stdout, finalStderr = f.run("", "task", "run", id)
			assert.Equal(t, []string{"◆ FINALIZATION · resumed"}, extractPhaseHeadings(finalStderr), "already delivered task enters Finalization directly without replaying Publication")
			assert.Contains(t, finalStderr, strings.Join([]string{
				"◆ FINALIZATION · resumed",
				"  Delivered: origin/main (" + public[:7] + ")",
			}, "\n")+"\n")
			assert.NotContains(t, finalStderr, "Merged PR:")
			assert.NotContains(t, finalStderr, "Task already closed")
			assert.NotContains(t, finalStderr, "Confirmed origin/main")
			assert.NotContains(t, finalStderr, "Pushed main to origin")
			if repoRoot {
				assert.Contains(t, finalStderr, "  ✓ Closed task\n")
				assert.NotContains(t, finalStderr, "Removed worktree", "repo-root execution must stop at closure")
				assert.NotContains(t, finalStderr, "Confirmed worktree absent", "repo-root execution must stop at closure")
				assert.NotContains(t, finalStderr, "Retained worktree", "repo-root execution must stop at closure")
			} else {
				assert.Contains(t, finalStderr, strings.Join([]string{
					"  ✓ Closed task",
					"  ✓ Removed worktree " + dir,
				}, "\n")+"\n")
				assert.NotContains(t, finalStderr, "Confirmed worktree absent")
				assert.NotContains(t, finalStderr, "Retained worktree")
			}
			assert.NotContains(t, finalStderr, "Confirmed task closed")
			assert.Empty(t, stdout)
			if repoRoot {
				assert.True(t, strings.HasSuffix(finalStderr, "  ✓ Closed task\n"))
			} else {
				assert.True(t, strings.HasSuffix(finalStderr, "  ✓ Removed worktree "+dir+"\n"))
			}
			closed, item := f.loadFinalTask(id)
			assert.Equal(t, taskmodel.StatusClosed, item.Status)
			assert.Equal(t, before.Reviews, closed.Reviews)
			assert.Equal(t, before.Runs, closed.Runs)
			assert.IsType(t, &work.PublicationPhase{}, closed.Work.Workflows[0].Phases[3])
			assert.IsType(t, &work.FinalizationPhase{}, closed.Work.Workflows[0].Phases[4], "single PublicationPhase across retries")
			facts := taskstate.FinalizationFacts(closed)
			assert.Equal(t, public, facts.Commit, "prepared history remains distinct from the reviewed revision")
			assert.Equal(t, public, facts.MergeCommit)
			assert.Equal(t, public, repo.originHeads["main"])
			require.NotNil(t, facts.PushedAt)
			require.NotNil(t, facts.ClosedAt)
			terminal := readWorkflowInspection(t, f.workflowFixture, id)
			assert.Equal(t, "finalization", terminal["phase"])
			assert.Equal(t, "completed", workflowJSONObject(t, terminal["next"])["action"])
			assert.Equal(t, map[string]any{"reason": "destination_published", "at": facts.ClosedAt.UTC().Format(time.RFC3339Nano)}, terminal["closure"])
			assert.NotNil(t, terminal["closure_intent_at"])
			assert.Nil(t, terminal["published"], "there was no PR delivery")
			assert.Nil(t, terminal["pending"])
			publication := workflowJSONObject(t, terminal["publication"])
			assert.Equal(t, facts.PushedAt.UTC().Format(time.RFC3339Nano), publication["delivery_observed_at"])
			assert.Nil(t, publication["pr_draft"], "draft is not a direct-merge choice")
			assert.Nil(t, publication["pr_url"])
			assert.Equal(t, "feat: public cumulative outcome\n\nPublic change rationale", repo.commits[public].message)
			assert.NotContains(t, repo.originHeads, branch)
			assert.Nil(t, pr.request)
			if repoRoot {
				assert.Contains(t, repo.worktrees, dir)
			} else {
				assert.NotContains(t, repo.worktrees, dir)
				assert.Equal(t, taskstate.EventWorktreeRemoved, closed.Events[len(closed.Events)-1].Type)
			}
		})
	}
	for _, amend := range []bool{true, false} {
		for _, repoRoot := range []bool{false, true} {
			t.Run(fmt.Sprintf("amended_%t/repo_root_%t", amend, repoRoot), func(t *testing.T) {
				f := newCommandWorkflow(t).withTaskRunner()
				var options []string
				if repoRoot {
					options = []string{"--repo-root"}
				}
				id, checkout, direct := f.withCapturedDirectInput(options...)
				reviewed := checkout.head
				branch := checkout.branch
				root := direct.memoryWorktreeRepo.worktrees[direct.memoryWorktreeRepo.root]
				baseline := checkout.initial
				direct.pushError = errors.New("destination push unavailable")
				_, _, err := f.runError("a\n", "task", "run", id)
				require.ErrorIs(t, err, direct.pushError)
				recorded, _ := f.loadFinalTask(id)
				original := recorded.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				origInteg := original.LatestIntegration()
				require.NotNil(t, origInteg)
				require.NotNil(t, origInteg.Result)
				public := origInteg.Result.Commit
				assert.Equal(t, public, root.head)
				direct.pushError = nil
				require.NoError(t, delivery.ResumeDirectTaskCheckout(t.Context(), direct, checkout.dir, branch))
				source := original.LatestSync().Result
				require.NotNil(t, source)
				selectedCommit := source.Commit
				if amend {
					// The operator selects a new clean committed source after the failed push.
					checkout.write("filters.conf", "operator selected new delivery output\n")
					selectedCommit = f.commitOperatorChanges(checkout, "Operator amends delivery")
				} else {
					// Destination-only manual repair also invalidates the recorded local result.
					if repoRoot {
						direct.memoryWorktreeRepo.refs["refs/heads/main"] = baseline
					} else {
						require.NoError(t, root.resetTo("main", baseline))
					}
				}
				selectedTree := memoryTreeID(checkout.filesAt(selectedCommit))
				if amend {
					assert.NotEqual(t, source.Tree, selectedTree)
				}
				delete(checkout.commits, reviewed)

				_, invalidatedStderr := f.run("m\n", "task", "run", id)
				if !repoRoot {
					assert.Contains(t, invalidatedStderr, "  ! Local integration of main invalidated; recovery required\n")
					assert.NotContains(t, invalidatedStderr, "Integrated into local main")
					assert.NotContains(t, invalidatedStderr, "Pushed main to origin")
					assert.NotContains(t, invalidatedStderr, "Confirmed origin/main")
				}

				invalidated, _ := f.loadFinalTask(id)
				old := invalidated.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				oldInteg := old.LatestIntegration()
				require.NotNil(t, oldInteg)
				require.NotNil(t, oldInteg.InvalidatedAt)
				assert.Equal(t, origInteg.Result, oldInteg.Result, "the old integration is history, not rewritten to match the new source")
				assert.Equal(t, public, old.LatestSync().Result.Commit)
				assert.Equal(t, selectedCommit, direct.memoryWorktreeRepo.refs["refs/heads/"+branch])
				assert.Equal(t, baseline, direct.memoryWorktreeRepo.originHeads["main"])
				pending := inspectTaskRunWorkflow(t, f, id)
				require.NotNil(t, pending.Pending)
				assert.Equal(t, "publication_recovery", pending.Pending.Kind)
				if amend {
					_, _, err = f.runError("c\n", "task", "run", id)
					require.ErrorContains(t, err, "still needs repair")
				}

				// Manual destination restoration must make continuation usable without a
				// forced source reset or editing the recorded integration in workflow state.
				if repoRoot {
					direct.memoryWorktreeRepo.refs["refs/heads/main"] = baseline
				} else {
					require.NoError(t, root.resetTo("main", baseline))
				}
				_, contStderr := f.run("c\n", "task", "run", id)
				if amend && !repoRoot {
					assert.Contains(t, contStderr, "  Selected repaired input "+selectedCommit[:7]+"\n")
					assert.NotContains(t, contStderr, "Restored destination")
					assert.NotContains(t, contStderr, "Restored publication input")
					assert.NotContains(t, contStderr, "Squashed changes into public commit", "direct recovery must not replay initial squash")
					assert.Contains(t, contStderr, "  Reviewed: R1 ("+reviewed[:7]+")\n  Input: "+selectedCommit[:7]+"\n")
					assert.NotContains(t, contStderr, "  Input: R1 ("+selectedCommit[:7]+")", "unreviewed repaired input must not receive the R1 label")
					assert.Contains(t, contStderr, "  ! Operator input "+selectedCommit[:7]+" differs from reviewed "+reviewed[:7]+" (")
					assert.Contains(t, contStderr, strings.Join([]string{
						"  ✓ Integrated into local main",
						"  ✓ Pushed main to origin",
					}, "\n")+"\n")
					assert.NotContains(t, contStderr, "Confirmed origin/main")
					assert.NotContains(t, contStderr, "Pushed "+branch)
					finalIdx := strings.Index(contStderr, "◆ FINALIZATION\n")
					require.NotEqual(t, -1, finalIdx)
					finalSection := contStderr[finalIdx:]
					assert.NotContains(t, finalSection, "Delivered:", "live handoff from direct delivery must not repeat delivery details")
					assert.NotContains(t, finalSection, "Merged PR:")
					assert.NotContains(t, finalSection, "Task already closed")
					assert.Contains(t, finalSection, strings.Join([]string{
						"  ✓ Closed task",
						"  ✓ Removed worktree " + checkout.dir,
					}, "\n")+"\n")
				}
				delivered, item := f.loadFinalTask(id)
				require.Len(t, delivered.Work.Workflows[0].Phases, 5, "single PublicationPhase followed by FinalizationPhase")
				plan := delivered.Work.Workflows[0].Phases[3].(*work.PublicationPhase)
				require.NotNil(t, plan.Delivery)
				require.Len(t, plan.Integrations, 2)
				require.NotNil(t, plan.Integrations[0].InvalidatedAt)
				require.NotNil(t, plan.Integrations[0].Recovery)
				assert.Equal(t, work.DirectRecoveryManualRepair, plan.Integrations[0].Recovery.Kind)
				assert.Equal(t, selectedCommit, plan.Integrations[0].Recovery.Result.Commit)
				assert.Equal(t, selectedTree, plan.Integrations[0].Recovery.Result.Tree)
				require.NotNil(t, plan.Integrations[1].Result)
				assert.Equal(t, selectedCommit, plan.Integrations[1].Result.Commit)
				assert.Equal(t, selectedTree, plan.Integrations[1].Result.Tree)
				assert.Equal(t, selectedCommit, direct.memoryWorktreeRepo.refs["refs/heads/"+branch])
				assert.Equal(t, taskmodel.StatusClosed, item.Status)
				assert.Equal(t, recorded.Reviews, delivered.Reviews, "recovery does not rerun review")
				assert.Equal(t, recorded.Runs, delivered.Runs)
				assert.Equal(t, selectedCommit, direct.memoryWorktreeRepo.originHeads["main"])
				facts := taskstate.FinalizationFacts(delivered)
				assert.Equal(t, public, facts.Commit, "continuation retains the original public preparation")
				assert.Equal(t, selectedCommit, facts.MergeCommit)
				assert.Equal(t, selectedTree, memoryTreeID(root.filesAt(root.head)))
				assert.NotContains(t, direct.memoryWorktreeRepo.originHeads, branch)
			})
		}
	}
}

func TestIntegrationWorkflowDirectSyncDeliversUnreviewedPublicHeadAutomatically(t *testing.T) {
	for _, tc := range []struct {
		name              string
		conflict          bool
		dedicatedResolver bool
		wantProfile       string
	}{
		{name: "clean_sync"},
		{name: "conflict_dedicated_resolver", conflict: true, dedicatedResolver: true, wantProfile: "resolver"},
		{name: "conflict_implementer_fallback", conflict: true, dedicatedResolver: false, wantProfile: "implementer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, checkout, direct := f.withCapturedDirectInput()
			reviewed, _ := f.loadFinalTask(id)
			edit := func(w *memoryWorktree) { w.write("feature.txt", "resolved default branch changes\n") }
			if tc.conflict {
				direct.conflictFile = "feature.txt"
			} else {
				direct.syncEdit = edit
			}
			if tc.conflict {
				resolverProfile := agent.Profile{Harness: "pi", Model: "openai-codex/gpt-5.4-mini", PromptAppend: "Resolve only conflict markers.\nKeep unrelated task work unchanged."}
				if tc.dedicatedResolver {
					f.configureAgentProfiles(agent.AgentDefaults{Implementer: "implementer", SyncConflictResolver: "resolver"}, map[string]agent.Profile{
						"implementer": {Command: "unused-implementer"},
						"resolver":    resolverProfile,
					})
				} else {
					f.configureAgentProfiles(agent.AgentDefaults{Implementer: "implementer"}, map[string]agent.Profile{
						"implementer": resolverProfile,
					})
				}
				f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{captureContext: true, readStdin: true, runCommands: checkConflictContextOwnership(t), exitWithoutCompletion: true, editWorktree: editFixtureCheckout(direct.memoryWorktreeRepo, func(w *memoryWorktree) {
					snapshot, _ := f.loadFinalTask(id)
					p := snapshot.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
					sync := p.LatestSync()
					require.NotNil(t, sync)
					require.NotNil(t, sync.Execution)
					assert.NotZero(t, sync.Execution.ChildPID, "attached work must release mutation protection for PID persistence")
					assert.NotNil(t, p.PrivateRefsReleasedAt)
					assert.Nil(t, sync.Result)
					edit(w)
				})})
			}

			var notice string
			var firstRunStderr bytes.Buffer
			if !tc.conflict {
				root := direct.memoryWorktreeRepo.worktrees[direct.memoryWorktreeRepo.root]
				baseline := checkout.initial
				writeErr := errors.New("stderr closed before synchronized disclosure")
				err := f.runWithWriters("a\n", io.Discard, failingOutputWriter{trigger: "Synchronized input ", err: writeErr, out: &firstRunStderr}, "task", "run", id)
				require.ErrorIs(t, err, writeErr)
				saved, openItem := f.loadFinalTask(id)
				assert.Equal(t, taskmodel.StatusInProgress, openItem.Status)
				blockedPlan := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				require.Len(t, blockedPlan.DirectSyncs, 1)
				require.NotNil(t, blockedPlan.DirectSyncs[0].Result)
				assert.Equal(t, checkout.head, blockedPlan.DirectSyncs[0].Result.Commit)
				assert.Empty(t, blockedPlan.Integrations, "failed synchronized-input disclosure must stop before local integration")
				assert.Nil(t, blockedPlan.Delivery, "failed synchronized-input disclosure must stop before destination delivery")
				assert.Equal(t, baseline, root.head, "local destination must stay at baseline")
				assert.Equal(t, baseline, direct.memoryWorktreeRepo.originHeads["main"], "remote destination must stay at baseline")
				assert.Contains(t, firstRunStderr.String(), "  ✓ Synchronized locally with origin/main at "+checkout.head[:7]+"\n")
				assert.NotContains(t, firstRunStderr.String(), "Integrated into local main")
				assert.NotContains(t, firstRunStderr.String(), "Pushed main to origin")
				_, notice = f.run("", "task", "run", id)
			} else {
				_, notice = f.run("a\n", "task", "run", id)
			}
			synced := checkout.head
			reviewedCommit := reviewed.Runs[0].Completion.Commit
			assert.NotContains(t, notice, "Publication decision")
			assert.Contains(t, notice, strings.Join([]string{
				"  Reviewed: R1 (" + reviewedCommit[:7] + ")",
				"  Input: " + synced[:7],
				"  ! Synchronized input " + synced[:7] + " differs from reviewed " + reviewedCommit[:7] + " (changes not reviewed)",
			}, "\n"))
			assert.Contains(t, notice, strings.Join([]string{
				"  ✓ Integrated into local main",
				"  ✓ Pushed main to origin",
			}, "\n")+"\n")
			assert.NotContains(t, notice, "  Input: R1 ("+synced[:7]+")")
			assert.NotContains(t, notice, "Operator input "+synced[:7])
			assert.NotContains(t, notice, "Confirmed origin/main")
			assert.NotContains(t, notice, "Pushed "+checkout.branch)
			if tc.conflict {
				conflictLine := "  ! Merge conflicts in feature.txt\n"
				resolvedLine := "  ✓ Resolved conflicts locally at " + synced[:7] + "\n"
				disclosureLine := "  ! Synchronized input " + synced[:7] + " differs from reviewed " + reviewedCommit[:7] + " (changes not reviewed)\n"
				integratedLine := "  ✓ Integrated into local main\n"
				pushedLine := "  ✓ Pushed main to origin\n"
				assert.Contains(t, notice, conflictLine)
				assert.Contains(t, notice, resolvedLine)
				assert.Less(t, strings.Index(notice, conflictLine), strings.Index(notice, resolvedLine))
				assert.Less(t, strings.Index(notice, resolvedLine), strings.Index(notice, disclosureLine))
				assert.Less(t, strings.Index(notice, disclosureLine), strings.Index(notice, integratedLine))
				assert.Less(t, strings.Index(notice, integratedLine), strings.Index(notice, pushedLine))
				assert.NotContains(t, notice, "Synchronized locally with")
			} else {
				assert.NotContains(t, notice, "Synchronized locally with", "resume must not replay prior local synchronization")
			}
			snapshot, item := f.loadFinalTask(id)
			require.Len(t, snapshot.Reviews, 1, "neither clean sync nor resolver edits rerun task review")
			assert.Equal(t, reviewed.Runs, snapshot.Runs, "sync must not fabricate an implementation handoff")
			w := &snapshot.Work.Workflows[0]
			require.Len(t, w.Phases, 5, "single PublicationPhase followed by FinalizationPhase")
			p := w.Phases[3].(*work.PublicationPhase)
			require.NotNil(t, p.Delivery)
			assert.Equal(t, reviewed.Runs[0].Completion.Commit, p.Input.Commit)
			source := p.LatestSync()
			require.NotNil(t, source)
			require.NotNil(t, source.Result)
			assert.Equal(t, synced, source.Result.Commit)
			if tc.conflict {
				require.Len(t, f.agent.contexts, 2, "the configured resolver must complete its bootstrap context command")
				for _, fact := range []string{
					"Integration destination: origin/main at " + checkout.initial,
					"Understand the intent of both branches",
					"Leave the repository in a working state",
					"files that Git merged without conflicts",
					"context only",
					`  - "feature.txt"`,
					"local sync after you exit",
				} {
					assert.Contains(t, f.agent.contexts[1], fact)
				}
				assert.NotContains(t, f.agent.contexts[1], "Pull request:")
				assert.NotContains(t, f.agent.contexts[1], "open PR branch")
				assert.NotContains(t, f.agent.contexts[1], "Resolve only the merge conflicts")
				assert.NotContains(t, f.agent.contexts[1], "AGENTS.md")
				require.NotNil(t, source.Execution)
				assert.Equal(t, tc.wantProfile, source.Execution.Profile)
				assert.Equal(t, "openai-codex/gpt-5.4-mini", source.Execution.Model)
				assert.Nil(t, source.Execution.Launch, "direct conflict resolution must not acquire an implicit resume")
				launch := f.agent.launches[len(f.agent.launches)-1]
				assert.Equal(t, "pi", launch.command.Command)
				assert.True(t, launch.hasStdin, "direct conflict resolver must receive explicit empty stdin reader")
				assert.Empty(t, launch.stdin)
				for key, want := range map[string]string{
					"ORPHEUS_REPO_ID":           "alpha",
					"ORPHEUS_TASK_ID":           id,
					"ORPHEUS_WORKTREE":          checkout.dir,
					"ORPHEUS_BRANCH":            checkout.branch,
					"ORPHEUS_WORKFLOW":          "0",
					"ORPHEUS_PHASE":             "3",
					"ORPHEUS_BRANCH_SYNC_INDEX": "0",
					"ORPHEUS_AGENT_PURPOSE":     "conflict_resolution",
					"ORPHEUS_CONFLICT_FILES":    `"feature.txt"`,
					"XDG_CONFIG_HOME":           commandWorkflowRoot(t),
					"XDG_DATA_HOME":             commandWorkflowRoot(t),
				} {
					assert.Equal(t, want, launch.environment[key], "environment variable %s", key)
				}
				for _, excluded := range []string{
					"ORPHEUS_REVIEW_ATTEMPT", "ORPHEUS_REVIEW_STEP", "ORPHEUS_STEP_INDEX",
				} {
					assert.NotContains(t, launch.environment, excluded)
				}
				prompt := launch.environment["ORPHEUS_AGENT_PROMPT"]
				assert.Contains(t, prompt, "Run `orpheus agent context` now")
				assert.Contains(t, prompt, "Supplemental instructions:\nResolve only conflict markers.\nKeep unrelated task work unchanged.")
				require.NotEmpty(t, launch.command.Args)
				assert.Equal(t, prompt, launch.command.Args[len(launch.command.Args)-1])
				assert.Equal(t, launch.command.Args, source.Execution.Args)
				assert.IsType(t, &work.ExitedProcess{}, source.Execution.Process)
				assert.NotEmpty(t, source.Execution.UsageCapture.Status, "actual usage outcome is retained, even when unknown")
			}

			assert.Equal(t, taskmodel.StatusClosed, item.Status)
			assert.Equal(t, synced, direct.memoryWorktreeRepo.originHeads["main"])
			assert.Equal(t, map[string]string{"filters.conf": "alpha\n", "feature.txt": "resolved default branch changes\n"}, checkout.filesAt(synced))
			assert.Empty(t, item.OrpheusMetadata().PRURL)
		})
	}
}

func TestIntegrationWorkflowDirectPublicRecoveryUsesCheckpointsAndSupportsManualRetry(t *testing.T) {
	for _, repoRoot := range []bool{false, true} {
		for _, tc := range []struct {
			name                   string
			sync, hook, sameCommit bool
		}{
			{name: "sync", sync: true},
			{name: "sync after packaging hook", sync: true, hook: true},
			{name: "integration"},
			{name: "integration at reviewed commit", sameCommit: true},
		} {
			t.Run(fmt.Sprintf("repo_root_%t/%s", repoRoot, tc.name), func(t *testing.T) {
				f := newCommandWorkflow(t).withTaskRunner()
				id := f.withOpenTask()
				repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
				f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "alpha\n") })
				if !tc.sameCommit {
					f.agent.outcomes[0].completion.PublicationCommitBody = "Distinct publication message."
				}
				direct := &memoryDirectGit{memoryWorktreeRepo: repo}
				f.options.Dependencies.DirectPublicationGit = direct
				checkout := f.captureImplementationBeforeReview(id, repo, "--integration-flow=direct-merge", fmt.Sprintf("--repo-root=%t", repoRoot))
				root := repo.worktrees[repo.root]
				reviewed := checkout.head
				baseline := checkout.initial
				git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
				packages := 0
				git.beforePackage = func() { packages++ }
				if tc.hook {
					git.hook = func(w *memoryWorktree) error {
						w.write("hook.txt", "hook output\n")
						w.stageWorkingFiles()
						return nil
					}
				}
				if tc.sync {
					direct.syncEdit = func(w *memoryWorktree) { w.write("default.txt", "actual local sync result\n") }
				}
				require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
					snapshot, err := workstate.Decode(data)
					if err != nil {
						return nil
					}
					p, ok := snapshot.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
					if !ok {
						return nil
					}
					if sync := p.LatestSync(); tc.sync && sync != nil && sync.Result != nil {
						return errors.New("local result recording lost")
					}
					if integ := p.LatestIntegration(); !tc.sync && integ != nil && integ.Result != nil {
						return errors.New("local result recording lost")
					}
					return nil
				}))
				_, saveFailStderr, err := f.runError("a\n", "task", "run", id)
				require.ErrorContains(t, err, "local result recording lost")
				if !repoRoot {
					if tc.sync {
						assert.Contains(t, saveFailStderr, strings.Join([]string{
							"  ! Local sync reached " + checkout.head[:7] + " · result not saved",
							"    Retry with: orpheus task run " + id,
						}, "\n")+"\n")
						assert.NotContains(t, saveFailStderr, "  ✓ Synchronized locally")
					} else {
						assert.Contains(t, saveFailStderr, strings.Join([]string{
							"  ! Local main updated to " + checkout.head[:7] + " · integration not saved",
							"    Retry with: orpheus task run " + id,
						}, "\n")+"\n")
						assert.NotContains(t, saveFailStderr, "  ✓ Integrated into local main")
					}
					assert.NotContains(t, saveFailStderr, "Pushed main to origin")
				}
				require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
				direct.syncEdit = nil
				pending := inspectTaskRunWorkflow(t, f, id)
				require.NotNil(t, pending.Pending)
				assert.Equal(t, "publication_recovery", pending.Pending.Kind)
				before, item := f.loadFinalTask(id)
				public := before.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase).Packaging.Public
				if tc.sameCommit {
					require.Equal(t, reviewed, public.Commit)
				} else {
					require.NotEqual(t, reviewed, public.Commit)
					delete(checkout.commits, reviewed)
				}
				item.Title = "Edited title before public-checkpoint recovery"
				item.Description = "Edited description before public-checkpoint recovery"
				item.AcceptanceCriteria = "Edited criteria before public-checkpoint recovery"
				f.backend.tasks[item.ID] = item
				head := checkout.head

				_, notice := f.run("m\n", "task", "run", id)
				assert.NotContains(t, notice, "Saved input: "+reviewed)
				if tc.sync {
					assert.Contains(t, notice, "Directory "+checkout.dir+", target branch "+checkout.branch)
					assert.Contains(t, notice, "to saved input "+public.Commit)
				} else {
					assert.Contains(t, notice, "Directory "+taskWorkflowRepoRoot+", target branch main")
					assert.Contains(t, notice, "to saved input "+baseline)
				}
				f.run("r", "task", "run", id)
				preserved, _ := f.loadFinalTask(id)
				assert.Equal(t, before, preserved, "manual-repair pause and partial EOF do not authorize reset")
				assert.Equal(t, head, checkout.head)
				assert.Equal(t, baseline, repo.originHeads["main"])

				if tc.sync && !tc.hook {
					// Explicitly select this repaired clean checkout; do not force a later reset
					// or infer that the lost local receipt was durably recorded.
					f.run("c\n", "task", "run", id)
					assert.Equal(t, head, repo.originHeads["main"])
				} else {
					if !repoRoot && !tc.sync {
						other := anInProgressTask("alpha-root-owner")
						other.Metadata = taskmodel.Metadata{taskmodel.MetadataBranch: "other-work", taskmodel.MetadataWorktree: taskWorkflowRepoRoot}
						git.beforeReset = func() { t.Fatal("reset ran despite another root owner") }
						claimDuringPrompt := &publicationConsentMutation{Writer: io.Discard, trigger: "Recovery [", mutate: func() {
							f.backend.tasks[other.ID] = other
						}}
						err = f.runWithWriters("r\n", io.Discard, claimDuringPrompt, "task", "run", id)
						require.ErrorContains(t, err, "alpha-root-owner owning repo-root metadata")
						preserved, _ = f.loadFinalTask(id)
						assert.Equal(t, before, preserved)
						assert.Equal(t, head, checkout.head)

						_, blockedNotice, err := f.runError("r\n", "task", "run", id)
						require.ErrorContains(t, err, "alpha-root-owner owning repo-root metadata")
						assert.NotContains(t, blockedNotice, "Recovery [")
						delete(f.backend.tasks, other.ID)
					}

					promptLockChecked, resetLockChecked := false, false
					var restoreStderr bytes.Buffer
					promptWriter := &publicationConsentMutation{Writer: &restoreStderr, trigger: "Recovery [", mutate: func() {
						promptLockChecked = true
						require.NoError(t, state.WithGlobalMutationLock(f.paths, "unrelated mutation during recovery prompt", func() error { return nil }))
					}}
					git.beforeReset = func() {
						resetLockChecked = true
						if tc.sync {
							require.NoError(t, state.WithGlobalMutationLock(f.paths, "unrelated mutation during sync recovery", func() error { return nil }))
						} else {
							f.assertMutationLockHeld()
						}
					}
					require.NoError(t, f.runWithWriters("r\n", io.Discard, promptWriter, "task", "run", id))
					if !repoRoot && !tc.sync && !tc.sameCommit {
						assert.Contains(t, restoreStderr.String(), "  ✓ Restored destination main to "+baseline[:7]+"\n")
						assert.Contains(t, restoreStderr.String(), strings.Join([]string{
							"  ✓ Integrated into local main",
							"  ✓ Pushed main to origin",
						}, "\n")+"\n")
						assert.NotContains(t, restoreStderr.String(), "Selected repaired input")
						assert.NotContains(t, restoreStderr.String(), "Squashed changes into public commit", "direct recovery must not replay initial squash")
					}
					git.beforeReset = nil
					assert.True(t, promptLockChecked)
					assert.True(t, resetLockChecked)
					assert.Equal(t, public.Commit, repo.originHeads["main"])
					if tc.hook {
						assert.Equal(t, "hook output\n", checkout.filesAt(public.Commit)["hook.txt"])
						assert.NotEqual(t, head, public.Commit)
					}
				}
				closed, item := f.loadFinalTask(id)
				require.Len(t, closed.Work.Workflows[0].Phases, 5, "single PublicationPhase followed by FinalizationPhase")
				p := closed.Work.Workflows[0].Phases[3].(*work.PublicationPhase)
				require.NotNil(t, p.Delivery)
				assert.Equal(t, taskmodel.StatusClosed, item.Status)
				assert.Equal(t, before.Reviews, closed.Reviews)
				assert.Equal(t, before.Runs, closed.Runs)
				assert.Equal(t, 1, packages)
				assert.Equal(t, root.head, repo.originHeads["main"])
				assert.NotEqual(t, baseline, root.head)
				assert.Empty(t, item.OrpheusMetadata().PRURL)
			})
		}
	}

	t.Run("active or unverifiable direct-sync resolver prevents recovery until absent", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, direct := f.withCapturedDirectInput()
		direct.conflictFile = "feature.txt"
		f.configureAgentProfiles(agent.AgentDefaults{Implementer: "implementer", SyncConflictResolver: "resolver"}, map[string]agent.Profile{
			"implementer": {Command: "unused-implementer"},
			"resolver":    {Harness: "pi", Model: "openai-codex/gpt-5.4-mini"},
		})
		f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{
			exitWithoutCompletion: true,
			editWorktree: editFixtureCheckout(direct.memoryWorktreeRepo, func(w *memoryWorktree) {
				w.write("feature.txt", "partial resolution\n")
			}),
		})
		lostExit := errors.New("resolver exit recording lost")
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
			if _, exited := sync.Execution.Process.(*work.ExitedProcess); exited {
				return lostExit
			}
			return nil
		}))
		_, _, err := f.runError("a\n", "task", "run", id)
		require.ErrorIs(t, err, lostExit)
		require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))

		before, _ := f.loadFinalTask(id)
		beforeHead := checkout.head
		for _, liveness := range []agentexec.ProcessLiveness{agentexec.ProcessLive, agentexec.ProcessUnknown} {
			f.options.Dependencies.ProcessProbe = func(int) (agentexec.ProcessLiveness, error) {
				return liveness, nil
			}
			_, notice, err := f.runError("r\n", "task", "run", id)
			require.ErrorContains(t, err, "direct resolver prevents recovery")
			assert.NotContains(t, notice, "Recovery [")
			assert.Equal(t, "partial resolution\n", checkout.files["feature.txt"])
			assert.Equal(t, beforeHead, checkout.head)
			preserved, _ := f.loadFinalTask(id)
			assert.Equal(t, before, preserved)
		}

		f.options.Dependencies.ProcessProbe = func(int) (agentexec.ProcessLiveness, error) {
			return agentexec.ProcessAbsent, nil
		}
		direct.conflictFile = ""
		f.run("r\n", "task", "run", id)
		closed, item := f.loadFinalTask(id)
		require.Len(t, closed.Work.Workflows[0].Phases, 5, "single PublicationPhase followed by FinalizationPhase")
		pub := closed.Work.Workflows[0].Phases[3].(*work.PublicationPhase)
		require.Len(t, pub.DirectSyncs, 2)
		assert.IsType(t, &work.InterruptedProcess{}, pub.DirectSyncs[0].Execution.Process)
		require.NotNil(t, pub.DirectSyncs[0].Recovery)
		assert.Equal(t, work.DirectRecoveryRestored, pub.DirectSyncs[0].Recovery.Kind)
		assert.Equal(t, taskmodel.StatusClosed, item.Status)
		assert.Equal(t, before.Reviews, closed.Reviews)
	})
}

func TestIntegrationWorkflowDirectPreparationPersistsMappingBeforeRetryablePrivateRefRelease(t *testing.T) {
	for _, failure := range []string{"public record", "private ref release", "cleanup record", "hook changed tree"} {
		t.Run(failure, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, checkout, direct := f.withCapturedDirectInput()
			git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
			reviewed := checkout.head
			baseline := checkout.initial
			packages, releases, syncs := 0, 0, 0
			git.beforePackage = func() { packages++ }
			git.beforeRelease = func() { releases++ }
			direct.beforeSync = func(string, string) { syncs++ }
			switch failure {
			case "private ref release":
				git.releaseError = errors.New("private cleanup unavailable")
			case "hook changed tree":
				git.hook = func(w *memoryWorktree) error { w.write("hook.txt", "hook output\n"); w.stageWorkingFiles(); return nil }
			default:
				require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
					snapshot, err := workstate.Decode(data)
					if err != nil {
						return nil
					}
					p, ok := snapshot.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
					if !ok {
						return nil
					}
					if failure == "public record" && p.Packaging != nil && p.Packaging.Public != nil {
						return errors.New("publication record unavailable")
					}
					if failure == "cleanup record" && p.PrivateRefsReleasedAt != nil {
						return errors.New("cleanup record unavailable")
					}
					return nil
				}))
			}

			_, _, err := f.runError("a\n", "task", "run", id)

			snapshot, item := f.loadFinalTask(id)
			p := snapshot.Work.Workflows[0].Phases[3].(*work.PublicationPhase)
			retained := p.Input.RetainedRef
			if failure == "hook changed tree" {
				require.NoError(t, err)
				assert.Equal(t, taskmodel.StatusClosed, item.Status)
				assert.Equal(t, 1, packages)
				assert.Equal(t, reviewed, p.Input.Commit)
				assert.NotEqual(t, p.Input.Tree, p.Packaging.Public.Tree)
				assert.Equal(t, p.Packaging.Public, p.LatestIntegration().Result)
				assert.Equal(t, p.Packaging.Public.Commit, direct.memoryWorktreeRepo.originHeads["main"])
				return
			}
			require.Error(t, err)
			assert.Nil(t, p.Delivery)
			assert.Zero(t, syncs, "preparation and private-ref release precede sync")
			assert.Equal(t, baseline, direct.memoryWorktreeRepo.originHeads["main"])
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			if failure == "public record" {
				assert.Nil(t, p.Packaging.Public)
				assert.Zero(t, releases, "failed public persistence cannot authorize ref deletion")
				assert.Contains(t, checkout.refs, retained)
			} else {
				require.NotNil(t, p.Packaging.Public)
				assert.Equal(t, reviewed, p.Input.Commit)
				assert.Equal(t, checkout.head, p.Packaging.Public.Commit)
			}
			if failure == "cleanup record" {
				assert.NotContains(t, checkout.refs, retained)
				delete(checkout.commits, reviewed)
			}
			require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
			git.hook, git.releaseError = nil, nil
			switch failure {
			case "public record":
				f.run("r\n", "task", "run", id)
			default:
				f.run("", "task", "run", id)
			}
			final, item := f.loadFinalTask(id)
			assert.Equal(t, taskmodel.StatusClosed, item.Status)
			assert.Equal(t, snapshot.Reviews, final.Reviews)
			expectedPackages := 1
			if failure == "public record" {
				expectedPackages = 2
			}
			assert.Equal(t, expectedPackages, packages)
			assert.Equal(t, 1, syncs)
			assert.Equal(t, taskstate.FinalizationFacts(final).MergeCommit, direct.memoryWorktreeRepo.originHeads["main"])
			assert.NotEmpty(t, taskstate.FinalizationFacts(final).MergeCommit)
		})
	}
}

func TestIntegrationWorkflowDirectConflictDetectionWithoutSavedResolutionNeverClaimsResolved(t *testing.T) {
	saveErr := errors.New("conflict resolution result write failed")
	for _, tc := range []struct {
		name            string
		wantErrContains string
		wantSaveWarning bool
		configure       func(*taskWorkflowFixture, string, *memoryDirectGit)
	}{
		{
			name:            "missing resolver profile",
			wantErrContains: "missing-resolver",
			configure: func(f *taskWorkflowFixture, _ string, _ *memoryDirectGit) {
				f.configureAgentProfiles(agent.AgentDefaults{Implementer: "implementer", SyncConflictResolver: "missing-resolver"}, map[string]agent.Profile{
					"implementer": {Command: "unused-implementer"},
				})
			},
		},
		{
			name:            "unresolved conflicts after zero resolver exit",
			wantErrContains: "unresolved merge conflicts remain: feature.txt",
			configure: func(f *taskWorkflowFixture, _ string, direct *memoryDirectGit) {
				direct.unresolvedConflicts = []string{"feature.txt"}
				f.configureAgentProfiles(agent.AgentDefaults{Implementer: "implementer", SyncConflictResolver: "resolver"}, map[string]agent.Profile{
					"implementer": {Command: "unused-implementer"},
					"resolver":    {Harness: "pi", Model: "openai-codex/gpt-5.4-mini"},
				})
				f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{exitWithoutCompletion: true})
			},
		},
		{
			name:            "conflict resolution result save failure",
			wantErrContains: saveErr.Error(),
			wantSaveWarning: true,
			configure: func(f *taskWorkflowFixture, _ string, direct *memoryDirectGit) {
				f.configureAgentProfiles(agent.AgentDefaults{Implementer: "implementer", SyncConflictResolver: "resolver"}, map[string]agent.Profile{
					"implementer": {Command: "unused-implementer"},
					"resolver":    {Harness: "pi", Model: "openai-codex/gpt-5.4-mini"},
				})
				f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{
					exitWithoutCompletion: true,
					editWorktree: editFixtureCheckout(direct.memoryWorktreeRepo, func(w *memoryWorktree) {
						w.write("feature.txt", "resolved conflict content\n")
					}),
				})
				require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
					snapshot, err := workstate.Decode(data)
					if err != nil {
						return nil
					}
					p, ok := snapshot.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
					if ok {
						if sync := p.LatestSync(); sync != nil && sync.Result != nil {
							return saveErr
						}
					}
					return nil
				}))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, checkout, direct := f.withCapturedDirectInput()
			root := direct.worktrees[direct.root]
			baseline := checkout.initial
			direct.conflictFile = "feature.txt"
			tc.configure(f, id, direct)

			_, stderr, err := f.runError("a\n", "task", "run", id)
			require.ErrorContains(t, err, tc.wantErrContains)
			if tc.wantSaveWarning {
				require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
			}

			assert.Contains(t, stderr, "  ! Merge conflicts in feature.txt\n")
			assert.NotContains(t, stderr, "  ✓ Resolved conflicts locally", "unverified or unsaved conflict resolution must not claim saved resolution")
			assert.NotContains(t, stderr, "Synchronized locally")
			assert.NotContains(t, stderr, "Integrated into local main")
			assert.NotContains(t, stderr, "Pushed main to origin")
			if tc.wantSaveWarning {
				assert.Contains(t, stderr, strings.Join([]string{
					"  ! Resolved conflicts locally at " + checkout.head[:7] + " · result not saved",
					"    Retry with: orpheus task run " + id,
				}, "\n")+"\n")
				assert.Equal(t, "resolved conflict content\n", checkout.filesAt(checkout.head)["feature.txt"])
				pending := inspectTaskRunWorkflow(t, f, id)
				require.NotNil(t, pending.Pending)
				assert.Equal(t, "publication_recovery", pending.Pending.Kind)
			} else {
				assert.NotContains(t, stderr, "Resolved conflicts locally")
			}

			assert.Equal(t, baseline, root.head)
			assert.Equal(t, baseline, direct.originHeads["main"])
			saved, item := f.loadFinalTask(id)
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			pub, ok := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
			require.True(t, ok)
			sync := pub.LatestSync()
			require.NotNil(t, sync)
			assert.Equal(t, []string{"feature.txt"}, sync.ConflictFiles)
			assert.Nil(t, sync.Result)
			assert.Empty(t, pub.Integrations)
			assert.Nil(t, pub.Delivery)
		})
	}
}

func TestIntegrationWorkflowDirectRecoveryRefreshesDestinationDisclosureBeforeDelivery(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, checkout, direct := f.withCapturedDirectInput()
	root := direct.worktrees[direct.root]
	reviewed := checkout.head
	baseline := checkout.initial

	require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
		snapshot, err := workstate.Decode(data)
		if err != nil {
			return nil
		}
		p, ok := snapshot.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		if ok {
			if integ := p.LatestIntegration(); integ != nil && integ.Result != nil {
				return errors.New("integration result save interrupted")
			}
		}
		return nil
	}))
	_, _, err := f.runError("a\n", "task", "run", id)
	require.ErrorContains(t, err, "integration result save interrupted")
	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))

	advanced := direct.advanceOriginMain("Destination moved before recovery")
	direct.syncEdit = func(w *memoryWorktree) { w.write("synced.txt", "merged after destination change\n") }
	writeErr := errors.New("stderr closed before refreshed destination disclosure")
	var beforeFail bytes.Buffer
	err = f.runWithWriters("r\n", io.Discard, failingOutputWriter{
		trigger: "Destination changed since review:",
		err:     writeErr,
		out:     &beforeFail,
	}, "task", "run", id)
	require.ErrorIs(t, err, writeErr)
	assert.Contains(t, beforeFail.String(), "  ✓ Restored destination main to "+baseline[:7]+"\n")
	assert.NotContains(t, beforeFail.String(), "Synchronized locally")
	assert.NotContains(t, beforeFail.String(), "Integrated into local main")
	assert.NotContains(t, beforeFail.String(), "Pushed main to origin")

	blocked, openItem := f.loadFinalTask(id)
	assert.Equal(t, taskmodel.StatusInProgress, openItem.Status)
	require.Len(t, blocked.Work.ActiveWorkflow().Phases, 4, "single PublicationPhase across direct recovery and re-sync")
	plan := blocked.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
	require.Len(t, plan.DirectSyncs, 1, "failed destination disclosure must stop before recording the new sync")
	require.Len(t, plan.Integrations, 1, "failed destination disclosure must stop before new local integration")
	assert.Nil(t, plan.Delivery, "failed destination disclosure must stop before delivery")
	assert.Equal(t, advanced, direct.originHeads["main"])
	assert.Equal(t, baseline, root.head)

	_, resumedStderr := f.run("", "task", "run", id)
	synced := checkout.head
	assert.Contains(t, resumedStderr, "  ! Destination changed since review: "+baseline[:7]+" → "+advanced[:7]+"\n")
	assert.Contains(t, resumedStderr, "  ✓ Synchronized locally with origin/main at "+synced[:7]+"\n")
	assert.Contains(t, resumedStderr, strings.Join([]string{
		"  Reviewed: R1 (" + reviewed[:7] + ")",
		"  Input: " + synced[:7],
		"  ! Synchronized input " + synced[:7] + " differs from reviewed " + reviewed[:7] + " (changes not reviewed)",
	}, "\n")+"\n")
	assert.Contains(t, resumedStderr, strings.Join([]string{
		"  ✓ Integrated into local main",
		"  ✓ Pushed main to origin",
	}, "\n")+"\n")
	assert.Equal(t, synced, direct.originHeads["main"])
	final, item := f.loadFinalTask(id)
	assert.Equal(t, taskmodel.StatusClosed, item.Status)
	require.Len(t, final.Work.Workflows[0].Phases, 5, "single PublicationPhase followed by FinalizationPhase")
	finalPub := final.Work.Workflows[0].Phases[3].(*work.PublicationPhase)
	require.Len(t, finalPub.DirectSyncs, 2)
	assert.Equal(t, advanced, finalPub.DirectSyncs[1].Destination.Commit)
	assert.Equal(t, synced, taskstate.FinalizationFacts(final).MergeCommit)
	require.NotNil(t, taskstate.FinalizationFacts(final).PushedAt)
}

func TestIntegrationWorkflowDirectDestinationPushDistinguishesConfirmationAndPreservesSaveFailures(t *testing.T) {
	t.Run("reconciled or pre-existing remote match confirms without claiming fresh push", func(t *testing.T) {
		for _, tc := range []struct {
			name          string
			wantPushCalls int
			configure     func(*taskWorkflowFixture, string, *memoryDirectGit)
		}{
			{
				name:          "ambiguous push reconciled",
				wantPushCalls: 1,
				configure: func(_ *taskWorkflowFixture, _ string, direct *memoryDirectGit) {
					direct.ambiguousPushError = errors.New("connection reset after destination push")
				},
			},
			{
				name:          "pre-existing remote match",
				wantPushCalls: 0,
				configure: func(f *taskWorkflowFixture, id string, direct *memoryDirectGit) {
					f.rejectWorkWrite(id, nil, func(w *work.Workflow) bool {
						p, ok := w.LastPhase().(*work.PublicationPhase)
						if ok && p.Delivery == nil {
							if integ := p.LatestIntegration(); integ != nil && integ.Result != nil {
								direct.originHeads["main"] = integ.Result.Commit
							}
						}
						return false
					})
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newCommandWorkflow(t).withTaskRunner()
				id, checkout, direct := f.withCapturedDirectInput()
				tc.configure(f, id, direct)

				_, stderr := f.run("a\n", "task", "run", id)
				public := checkout.head
				assert.Contains(t, stderr, strings.Join([]string{
					"  ✓ Integrated into local main",
					"  ✓ Confirmed origin/main at " + public[:7],
				}, "\n")+"\n")
				assert.NotContains(t, stderr, "Pushed main to origin", "%s must report confirmation rather than a fresh push", tc.name)
				assert.Equal(t, tc.wantPushCalls, direct.pushCalls)
				assert.Equal(t, public, direct.originHeads["main"])

				final, item := f.loadFinalTask(id)
				assert.Equal(t, taskmodel.StatusClosed, item.Status)
				delivered := final.Work.Workflows[0].Phases[3].(*work.PublicationPhase)
				require.IsType(t, &work.DirectDelivery{}, delivered.Delivery)
				integ := delivered.LatestIntegration()
				require.NotNil(t, integ)
				require.NotNil(t, integ.Result)
				assert.Equal(t, public, integ.Result.Commit)
				assert.Equal(t, public, taskstate.FinalizationFacts(final).MergeCommit)
				require.NotNil(t, taskstate.FinalizationFacts(final).PushedAt)
			})
		}
	})

	t.Run("fresh push delivery save failure preserves warning and retry confirms without replaying push", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, direct := f.withCapturedDirectInput()
		saveErr := errors.New("delivery record write failed")
		require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
			snapshot, err := workstate.Decode(data)
			if err != nil {
				return nil
			}
			p, ok := snapshot.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
			if ok && p.Delivery != nil {
				return saveErr
			}
			return nil
		}))

		_, firstStderr, err := f.runError("a\n", "task", "run", id)
		require.ErrorIs(t, err, saveErr)
		public := checkout.head
		assert.Equal(t, 1, direct.pushCalls)
		assert.Equal(t, public, direct.originHeads["main"])
		assert.Contains(t, firstStderr, strings.Join([]string{
			"  ✓ Integrated into local main",
			"  ! Pushed main to origin (" + public[:7] + ") · delivery not saved",
			"    Retry with: orpheus task run " + id,
		}, "\n")+"\n")
		assert.NotContains(t, firstStderr, "  ✓ Pushed main to origin")
		assert.NotContains(t, firstStderr, "  ✓ Confirmed origin/main")

		interrupted, openItem := f.loadFinalTask(id)
		assert.Equal(t, taskmodel.StatusInProgress, openItem.Status)
		pendingPub, ok := interrupted.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		require.True(t, ok)
		integ := pendingPub.LatestIntegration()
		require.NotNil(t, integ)
		require.NotNil(t, integ.Result)
		assert.Equal(t, public, integ.Result.Commit)
		assert.Nil(t, pendingPub.Delivery)

		require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
		_, retryStderr := f.run("", "task", "run", id)
		assert.Contains(t, retryStderr, "  ✓ Confirmed origin/main at "+public[:7]+"\n")
		assert.NotContains(t, retryStderr, "Pushed main to origin", "retry must confirm remote match without replaying fresh push")
		assert.NotContains(t, retryStderr, "Integrated into local main")
		assert.NotContains(t, retryStderr, "Squashed changes into public commit")
		assert.Equal(t, 1, direct.pushCalls, "retry must reconcile remote delivery without pushing a second time")
		assert.Equal(t, public, direct.originHeads["main"])

		final, closedItem := f.loadFinalTask(id)
		assert.Equal(t, taskmodel.StatusClosed, closedItem.Status)
		delivered := final.Work.Workflows[0].Phases[3].(*work.PublicationPhase)
		require.IsType(t, &work.DirectDelivery{}, delivered.Delivery)
		assert.Equal(t, public, taskstate.FinalizationFacts(final).MergeCommit)
		require.NotNil(t, taskstate.FinalizationFacts(final).PushedAt)
	})
}

func TestIntegrationWorkflowDirectSyncAndIntegrationRejectDirtyDestinationAndRemoteDrift(t *testing.T) {
	assertDirectNotDelivered := func(t *testing.T, stateAfter taskstate.TaskState, itemAfter taskmodel.Task) {
		t.Helper()
		assert.NotEqual(t, taskmodel.StatusClosed, itemAfter.Status)
		assert.Empty(t, itemAfter.OrpheusMetadata().PRURL)
		finalization := taskstate.FinalizationFacts(stateAfter)
		assert.Nil(t, finalization.PushedAt)
		assert.Nil(t, finalization.ClosedAt)
		assert.Empty(t, finalization.Commit)
		assert.Empty(t, finalization.MergeCommit)
	}

	t.Run("dirty repo checkout retries cleanly after stash or pushing to destination", func(t *testing.T) {
		for _, pushOperatorChange := range []bool{false, true} {
			name := "cleaned locally"
			if pushOperatorChange {
				name = "committed and pushed to destination"
			}
			t.Run(name, func(t *testing.T) {
				f := newCommandWorkflow(t).withTaskRunner()
				id, checkout, direct := f.withCapturedDirectInput()
				git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
				packages := 0
				git.beforePackage = func() { packages++ }
				root := direct.worktrees[taskWorkflowRepoRoot]
				require.NotNil(t, root)
				headBefore := root.head
				originBefore := direct.originHeads["main"]
				root.write("scratch.txt", "dirty root\n")

				_, firstStderr, err := f.runError("a\n", "task", "run", id)
				require.ErrorIs(t, err, revisions.ErrCheckoutDirty)
				require.ErrorContains(t, err, taskWorkflowRepoRoot)
				require.ErrorContains(t, err, "orpheus task run "+id)
				assert.Zero(t, direct.pushCalls)
				assert.Equal(t, 1, packages)
				assert.Equal(t, "dirty root\n", root.files["scratch.txt"])
				assert.Equal(t, headBefore, root.head)
				assert.Equal(t, originBefore, direct.originHeads["main"])
				public := checkout.head
				assert.Contains(t, firstStderr, "  ✓ Squashed changes into public commit "+public[:7]+"\n")
				assert.Contains(t, firstStderr, strings.Join([]string{
					"  ✗ Cannot synchronize: repository checkout has uncommitted changes",
					"    Directory: " + taskWorkflowRepoRoot,
					"    Commit, stash, or otherwise resolve your local changes.",
					"    Resume with: orpheus task run " + id,
				}, "\n")+"\n")
				assert.NotContains(t, firstStderr, "PUBLICATION RECOVERY")

				stateAfter, itemAfter := f.loadFinalTask(id)
				assertDirectNotDelivered(t, stateAfter, itemAfter)
				pub, ok := stateAfter.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				require.True(t, ok)
				require.NotNil(t, pub.Packaging)
				require.NotNil(t, pub.Packaging.Public)
				assert.NotNil(t, pub.PrivateRefsReleasedAt)
				assert.Empty(t, pub.DirectSyncs, "failed direct-sync precondition must not record recovery intent")
				assert.Empty(t, pub.Integrations)
				assert.Nil(t, pub.Delivery)

				pending := inspectTaskRunWorkflow(t, f, id)
				assert.Nil(t, pending.Pending)
				assert.Equal(t, "publish", pending.Next.Action)
				workflowView := readWorkflowInspection(t, f.workflowFixture, id)
				assert.Equal(t, "deliver-plan", workflowJSONObject(t, workflowView["step"])["name"])
				assert.Nil(t, workflowView["pending"])
				statusOut, statusErr := f.run("", "status")
				assert.Empty(t, statusErr)
				assert.Contains(t, statusOut, "publication authorized")
				assert.NotContains(t, statusOut, "publication recovery")

				// Retrying while still dirty reports the same actionable error without recovery or re-squashing,
				// even in a non-interactive environment.
				f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
				_, stillDirtyStderr, err := f.runError("", "task", "run", id)
				require.ErrorIs(t, err, revisions.ErrCheckoutDirty)
				require.ErrorContains(t, err, taskWorkflowRepoRoot)
				require.ErrorContains(t, err, "orpheus task run "+id)
				assert.Equal(t, 1, packages, "retrying must not repeat initial squash")
				assert.Equal(t, "dirty root\n", root.files["scratch.txt"])
				assert.Contains(t, stillDirtyStderr, "  Public commit: "+public[:7]+"\n")
				assert.Contains(t, stillDirtyStderr, strings.Join([]string{
					"  ✗ Cannot synchronize: repository checkout has uncommitted changes",
					"    Directory: " + taskWorkflowRepoRoot,
					"    Commit, stash, or otherwise resolve your local changes.",
					"    Resume with: orpheus task run " + id,
				}, "\n")+"\n")
				assert.NotContains(t, stillDirtyStderr, "PUBLICATION RECOVERY")
				assert.NotContains(t, stillDirtyStderr, "Recovery [")
				assert.NotContains(t, stillDirtyStderr, "Squashed changes into public commit")

				var operatorCommit string
				if pushOperatorChange {
					operatorCommit = f.commitOperatorChanges(root, "Operator resolves local change on main")
					direct.originHeads["main"] = operatorCommit
					direct.syncEdit = func(w *memoryWorktree) {
						w.write("scratch.txt", "dirty root\n")
					}
				} else {
					delete(root.files, "scratch.txt")
				}

				// Resolving the problem resumes publication non-interactively without recovery.
				_, resumedStderr := f.run("", "task", "run", id)
				assert.NotContains(t, resumedStderr, "PUBLICATION RECOVERY")
				assert.NotContains(t, resumedStderr, "Recovery [")
				assert.NotContains(t, resumedStderr, "Squashed changes into public commit")
				assert.Contains(t, resumedStderr, "◆ PUBLICATION · resumed\n")
				assert.Contains(t, resumedStderr, strings.Join([]string{
					"  ✓ Integrated into local main",
					"  ✓ Pushed main to origin",
				}, "\n")+"\n")
				if pushOperatorChange {
					assert.Contains(t, resumedStderr, "  Public commit: "+public[:7]+"\n")
					assert.Contains(t, resumedStderr, "  ! Destination changed since review: "+originBefore[:7]+" → "+operatorCommit[:7]+"\n")
					assert.Contains(t, resumedStderr, "  ✓ Synchronized locally with origin/main at "+checkout.head[:7]+"\n")
					assert.Equal(t, operatorCommit, direct.mergedAncestors[checkout.head], "sync must incorporate operator's pushed destination commit")
					assert.Equal(t, map[string]string{"filters.conf": "alpha\n", "scratch.txt": "dirty root\n"}, root.filesAt(direct.originHeads["main"]))
				} else {
					assert.Contains(t, resumedStderr, "  Public commit: "+public[:7]+"\n")
					assert.Equal(t, public, direct.originHeads["main"])
				}

				final, itemFinal := f.loadFinalTask(id)
				assert.Equal(t, taskmodel.StatusClosed, itemFinal.Status)
				assert.Equal(t, 1, packages, "completed public preparation must not be repeated")
				assert.Equal(t, stateAfter.Runs, final.Runs, "completed implementation must not be repeated")
				assert.Equal(t, stateAfter.Reviews, final.Reviews, "completed review must not be repeated")
			})
		}
	})

	t.Run("other direct-sync precondition failures allow ordinary retry without recovery", func(t *testing.T) {
		t.Run("fetch failed before merge", func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, checkout, direct := f.withCapturedDirectInput()
			git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
			packages := 0
			git.beforePackage = func() { packages++ }
			fetchErr := errors.New("origin network unreachable")
			direct.fetchError = fetchErr

			_, firstStderr, err := f.runError("a\n", "task", "run", id)
			require.ErrorIs(t, err, fetchErr)
			require.ErrorContains(t, err, "orpheus task run "+id)
			assert.Zero(t, direct.pushCalls)
			assert.Contains(t, firstStderr, strings.Join([]string{
				"  ✗ Cannot synchronize: failed to fetch origin/main",
				"    Directory: " + checkout.dir,
				"    Check remote access and retry.",
				"    Resume with: orpheus task run " + id,
			}, "\n")+"\n")

			stateAfter, itemAfter := f.loadFinalTask(id)
			assertDirectNotDelivered(t, stateAfter, itemAfter)
			pub, ok := stateAfter.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
			require.True(t, ok)
			assert.Empty(t, pub.DirectSyncs)
			pending := inspectTaskRunWorkflow(t, f, id)
			assert.Nil(t, pending.Pending)
			assert.Equal(t, "publish", pending.Next.Action)

			f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
			direct.fetchError = nil
			_, retryStderr := f.run("", "task", "run", id)
			assert.NotContains(t, retryStderr, "PUBLICATION RECOVERY")
			assert.NotContains(t, retryStderr, "Squashed changes into public commit")
			final, itemFinal := f.loadFinalTask(id)
			assert.Equal(t, taskmodel.StatusClosed, itemFinal.Status)
			assert.Equal(t, 1, packages)
			assert.Equal(t, stateAfter.Runs, final.Runs)
			assert.Equal(t, stateAfter.Reviews, final.Reviews)
		})

		t.Run("dirty task checkout before merge", func(t *testing.T) {
			for _, repoRoot := range []bool{false, true} {
				name := "dedicated worktree"
				wantLabel := "task checkout"
				var options []string
				if repoRoot {
					name = "repository root"
					wantLabel = "repository checkout"
					options = []string{"--repo-root"}
				}
				t.Run(name, func(t *testing.T) {
					f := newCommandWorkflow(t).withTaskRunner()
					id, checkout, _ := f.withCapturedDirectInput(options...)
					git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
					packages := 0
					git.beforePackage = func() { packages++ }
					git.beforeRelease = func() {
						checkout.write("wip.txt", "uncommitted task edit\n")
					}

					wantFailure := strings.Join([]string{
						"  ✗ Cannot synchronize: " + wantLabel + " has uncommitted changes",
						"    Directory: " + checkout.dir,
						"    Commit, stash, or otherwise resolve your local changes.",
						"    Resume with: orpheus task run " + id,
					}, "\n") + "\n"

					_, firstStderr, err := f.runError("a\n", "task", "run", id)
					require.ErrorIs(t, err, revisions.ErrCheckoutDirty)
					require.ErrorContains(t, err, checkout.dir)
					require.ErrorContains(t, err, "orpheus task run "+id)
					assert.Equal(t, "uncommitted task edit\n", checkout.files["wip.txt"])
					public := checkout.head
					assert.Contains(t, firstStderr, wantFailure)
					assert.NotContains(t, firstStderr, "PUBLICATION RECOVERY")

					stateAfter, itemAfter := f.loadFinalTask(id)
					assertDirectNotDelivered(t, stateAfter, itemAfter)
					pub, ok := stateAfter.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
					require.True(t, ok)
					assert.Empty(t, pub.DirectSyncs)
					pending := inspectTaskRunWorkflow(t, f, id)
					assert.Nil(t, pending.Pending)

					// Retrying while still dirty reports the same actionable failure and preserves files.
					git.beforeRelease = nil
					f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
					_, stillDirtyStderr, err := f.runError("", "task", "run", id)
					require.ErrorIs(t, err, revisions.ErrCheckoutDirty)
					require.ErrorContains(t, err, checkout.dir)
					require.ErrorContains(t, err, "orpheus task run "+id)
					assert.Equal(t, 1, packages, "retrying while dirty must not repeat initial squash")
					assert.Equal(t, "uncommitted task edit\n", checkout.files["wip.txt"])
					assert.Contains(t, stillDirtyStderr, "◆ PUBLICATION · resumed\n")
					assert.Contains(t, stillDirtyStderr, "  Public commit: "+public[:7]+"\n")
					assert.Contains(t, stillDirtyStderr, wantFailure)
					assert.NotContains(t, stillDirtyStderr, "PUBLICATION RECOVERY")
					assert.NotContains(t, stillDirtyStderr, "Squashed changes into public commit")

					delete(checkout.files, "wip.txt")
					_, retryStderr := f.run("", "task", "run", id)
					assert.NotContains(t, retryStderr, "PUBLICATION RECOVERY")
					assert.NotContains(t, retryStderr, "Squashed changes into public commit")
					final, itemFinal := f.loadFinalTask(id)
					assert.Equal(t, taskmodel.StatusClosed, itemFinal.Status)
					assert.Equal(t, 1, packages)
					assert.Equal(t, stateAfter.Runs, final.Runs)
					assert.Equal(t, stateAfter.Reviews, final.Reviews)
				})
			}
		})
	})

	t.Run("interruption during sync merge still requires explicit recovery even when checkout stays clean", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, direct := f.withCapturedDirectInput()
		mergeErr := errors.New("merge process interrupted")
		direct.syncEdit = func(w *memoryWorktree) { w.write("merged.txt", "synced\n") }
		direct.mergeError = mergeErr

		_, _, err := f.runError("a\n", "task", "run", id)
		require.ErrorIs(t, err, mergeErr)
		dirty, dirtyErr := direct.HasWorkingTreeChanges(t.Context(), checkout.dir)
		require.NoError(t, dirtyErr)
		assert.False(t, dirty, "checkout happens to appear clean after interrupted merge")

		stateAfter, itemAfter := f.loadFinalTask(id)
		assertDirectNotDelivered(t, stateAfter, itemAfter)
		pub, ok := stateAfter.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		require.True(t, ok)
		sync := pub.LatestSync()
		require.NotNil(t, sync, "attempted checkout mutation must persist recovery intent")
		assert.Nil(t, sync.Result)

		pending := inspectTaskRunWorkflow(t, f, id)
		require.NotNil(t, pending.Pending)
		assert.Equal(t, "publication_recovery", pending.Pending.Kind)
		statusOut, statusErr := f.run("", "status")
		assert.Empty(t, statusErr)
		assert.Contains(t, statusOut, "publication recovery pending")

		// Non-interactive retry cannot bypass explicit recovery.
		f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
		_, recoveryNotice, err := f.runError("", "task", "run", id)
		require.ErrorContains(t, err, "interactive terminal")
		assert.Contains(t, recoveryNotice, "PUBLICATION RECOVERY")

		// Explicit interactive recovery restores the saved checkpoint and completes publication.
		f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
		direct.mergeError = nil
		direct.syncEdit = nil
		f.run("r\n", "task", "run", id)
		final, itemFinal := f.loadFinalTask(id)
		assert.Equal(t, taskmodel.StatusClosed, itemFinal.Status)
		assert.Equal(t, stateAfter.Reviews, final.Reviews)
		assert.Equal(t, stateAfter.Runs, final.Runs)
		require.Len(t, final.Work.Workflows[0].Phases, 5, "single PublicationPhase followed by FinalizationPhase")
		finalPub := final.Work.Workflows[0].Phases[3].(*work.PublicationPhase)
		require.Len(t, finalPub.DirectSyncs, 2)
		require.NotNil(t, finalPub.DirectSyncs[0].Recovery)
		assert.Equal(t, work.DirectRecoveryRestored, finalPub.DirectSyncs[0].Recovery.Kind)
	})

	t.Run("integration rejects unrecorded local destination commits", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, _, direct := f.withCapturedDirectInput()
		root := direct.worktrees[taskWorkflowRepoRoot]
		require.NotNil(t, root)
		originBefore := direct.originHeads["main"]
		root.write("local-only.txt", "unpushed main commit\n")
		unrecorded := f.commitOperatorChanges(root, "Unrecorded local main commit")
		assert.NotEqual(t, originBefore, unrecorded)

		_, _, err := f.runError("a\n", "task", "run", id)
		require.ErrorContains(t, err, "local destination has unrecorded work")
		assert.Zero(t, direct.pushCalls)
		assert.Equal(t, unrecorded, root.head)
		assert.Equal(t, "unpushed main commit\n", root.files["local-only.txt"])
		assert.Equal(t, originBefore, direct.originHeads["main"])
		stateAfter, itemAfter := f.loadFinalTask(id)
		assertDirectNotDelivered(t, stateAfter, itemAfter)
		pub, ok := stateAfter.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		require.True(t, ok)
		assert.Empty(t, pub.Integrations, "preflight failure must not append an integration entry")
		assert.Nil(t, pub.Delivery)
	})

	t.Run("destination advanced before merge syncs cleanly in the same run", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, direct := f.withCapturedDirectInput()
		git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
		packages := 0
		git.beforePackage = func() { packages++ }
		var advancedOrigin string
		direct.beforeSync = func(string, string) {
			if advancedOrigin == "" {
				direct.advanceOriginMain("advanced before sync")
				advancedOrigin = direct.originHeads["main"]
			}
		}
		direct.syncEdit = func(w *memoryWorktree) { w.write("upstream.txt", "advanced destination\n") }

		_, stderr := f.run("a\n", "task", "run", id)
		require.NotEmpty(t, advancedOrigin)
		assert.NotContains(t, stderr, "PUBLICATION RECOVERY")
		assert.Contains(t, stderr, "  ✓ Synchronized locally with origin/main at "+checkout.head[:7]+"\n")
		assert.Equal(t, checkout.head, direct.originHeads["main"])
		assert.Equal(t, advancedOrigin, direct.mergedAncestors[checkout.head])
		final, itemFinal := f.loadFinalTask(id)
		assert.Equal(t, taskmodel.StatusClosed, itemFinal.Status)
		assert.Equal(t, 1, packages)
		require.Len(t, final.Work.Workflows[0].Phases, 5, "single PublicationPhase followed by FinalizationPhase")
		pub := final.Work.Workflows[0].Phases[3].(*work.PublicationPhase)
		require.Len(t, pub.DirectSyncs, 1)
		assert.Equal(t, advancedOrigin, pub.DirectSyncs[0].Destination.Commit)
	})

	t.Run("remote destination advancing between DirectSync and local fast-forward auto-resyncs in the same run", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, direct := f.withCapturedDirectInput()
		var advancedOrigin string
		f.rejectWorkWrite(id, nil, func(w *work.Workflow) bool {
			p, ok := w.LastPhase().(*work.PublicationPhase)
			if !ok || advancedOrigin != "" {
				return false
			}
			if len(p.DirectSyncs) == 1 && p.DirectSyncs[0].Result != nil && len(p.Integrations) == 0 {
				direct.advanceOriginMain("remote moved after sync before local fast-forward")
				advancedOrigin = direct.originHeads["main"]
				direct.syncEdit = func(wt *memoryWorktree) { wt.write("resync.txt", "resynced\n") }
			}
			return false
		})

		_, stderr := f.run("a\n", "task", "run", id)
		require.NotEmpty(t, advancedOrigin)
		assert.NotContains(t, stderr, "PUBLICATION RECOVERY")
		assert.Equal(t, checkout.head, direct.originHeads["main"])
		assert.Equal(t, advancedOrigin, direct.mergedAncestors[checkout.head])
		final, itemFinal := f.loadFinalTask(id)
		assert.Equal(t, taskmodel.StatusClosed, itemFinal.Status)
		require.Len(t, final.Work.Workflows[0].Phases, 5, "single PublicationPhase followed by FinalizationPhase")
		pub := final.Work.Workflows[0].Phases[3].(*work.PublicationPhase)
		require.Len(t, pub.DirectSyncs, 2, "auto-resync appends a second DirectSync in the same PublicationPhase")
		assert.Equal(t, advancedOrigin, pub.DirectSyncs[1].Destination.Commit)
		require.Len(t, pub.Integrations, 1, "local fast-forward ran only after the fresh sync")
		assert.Equal(t, 1, pub.Integrations[0].Sync)
	})

	t.Run("push rejected after local fast-forward invalidates integration and recovers inside the same PublicationPhase", func(t *testing.T) {
		for _, duringPush := range []bool{false, true} {
			name := "detected before push"
			if duringPush {
				name = "rejected during push with unfetched remote commit"
			}
			t.Run(name, func(t *testing.T) {
				f := newCommandWorkflow(t).withTaskRunner()
				id, checkout, direct := f.withCapturedDirectInput()
				root := direct.worktrees[taskWorkflowRepoRoot]
				require.NotNil(t, root)
				var advancedOrigin string
				var unfetchedCommit memoryCommit
				if duringPush {
					direct.beforePush = func(_, _, _ string) {
						if advancedOrigin != "" {
							return
						}
						// Simulate a concurrent remote push whose commit object has not been
						// fetched into the local object database yet (so CommitTree fails).
						advancedOrigin = direct.advanceOriginMain("remote moved during PushExactCommit")
						unfetchedCommit = direct.commits[advancedOrigin]
						delete(direct.commits, advancedOrigin)
						direct.pushError = errors.New("non-fast-forward rejected")
					}
					direct.beforeSync = func(_, _ string) {
						if advancedOrigin != "" {
							if _, exists := direct.commits[advancedOrigin]; !exists {
								// Subsequent git fetch brings the remote commit object locally.
								direct.commits[advancedOrigin] = unfetchedCommit
							}
						}
					}
				} else {
					f.rejectWorkWrite(id, nil, func(w *work.Workflow) bool {
						p, ok := w.LastPhase().(*work.PublicationPhase)
						if !ok || advancedOrigin != "" {
							return false
						}
						if integ := p.LatestIntegration(); integ != nil && integ.Result != nil && p.Delivery == nil {
							direct.advanceOriginMain("remote moved after local fast-forward")
							advancedOrigin = direct.originHeads["main"]
						}
						return false
					})
				}

				_, _, err := f.runError("a\n", "task", "run", id)
				require.ErrorIs(t, err, delivery.ErrDestinationAdvanced)
				if duringPush {
					assert.Equal(t, 1, direct.pushCalls)
					require.ErrorContains(t, err, "non-fast-forward rejected")
					direct.pushError = nil
				} else {
					assert.Zero(t, direct.pushCalls)
				}
				require.NotEmpty(t, advancedOrigin)
				assert.Equal(t, advancedOrigin, direct.originHeads["main"])
				stateAfter, itemAfter := f.loadFinalTask(id)
				assertDirectNotDelivered(t, stateAfter, itemAfter)
				pub, ok := stateAfter.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				require.True(t, ok)
				require.Len(t, pub.Integrations, 1)
				require.NotNil(t, pub.Integrations[0].Result)
				require.NotNil(t, pub.Integrations[0].InvalidatedAt, "rejected push must invalidate the integration entry")
				assert.Equal(t, pub.Integrations[0].Result.Commit, root.head)
				assert.Nil(t, pub.Delivery)

				// Recovery restores local main and finishes with a fresh sync and integration
				// inside the SAME PublicationPhase.
				direct.syncEdit = func(wt *memoryWorktree) { wt.write("post-push-resync.txt", "resynced\n") }
				f.run("r\n", "task", "run", id)
				final, itemFinal := f.loadFinalTask(id)
				assert.Equal(t, taskmodel.StatusClosed, itemFinal.Status)
				require.Len(t, final.Work.Workflows[0].Phases, 5, "single PublicationPhase followed by FinalizationPhase")
				finalPub := final.Work.Workflows[0].Phases[3].(*work.PublicationPhase)
				require.Len(t, finalPub.DirectSyncs, 2)
				assert.Equal(t, advancedOrigin, finalPub.DirectSyncs[1].Destination.Commit)
				require.Len(t, finalPub.Integrations, 2)
				require.NotNil(t, finalPub.Integrations[0].Recovery)
				assert.Equal(t, work.DirectRecoveryRestored, finalPub.Integrations[0].Recovery.Kind)
				assert.Equal(t, 1, finalPub.Integrations[1].Sync)
				assert.Equal(t, checkout.head, direct.originHeads["main"])
				assert.Equal(t, advancedOrigin, direct.mergedAncestors[checkout.head])
			})
		}
	})
}
