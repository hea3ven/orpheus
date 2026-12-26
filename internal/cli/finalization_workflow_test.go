//go:build integration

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
			require.NotNil(t, saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase).Consent)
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
		require.NotNil(t, p.DirectSync)
		require.NotNil(t, p.DirectSync.Result)
		assert.Equal(t, checkout.head, p.DirectSync.Result.Commit)
		assert.Nil(t, p.Integration, "a refused checkout must not require integration recovery")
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
				require.NotNil(t, p.Operation.Public)
				require.NotNil(t, p.PrivateRefsReleasedAt, "private history release precedes local synchronization")
				assert.Equal(t, reviewed, p.Input.Code.Commit)
				public = p.Operation.Public.Commit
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
				require.NotNil(t, p.Integration.Result, "integration result must be durable before push")
				assert.Equal(t, work.CodeIdentity{Commit: commit, Tree: memoryTreeID(repo.commits[commit].files)}, *p.Integration.Result)
				assert.Nil(t, p.Delivery)
			}

			stdout, stderr, err := f.runError("", "task", "run", id)

			require.ErrorIs(t, err, direct.pushError, "stdout: %s; stderr: %s", stdout, stderr)
			assert.Empty(t, stdout)
			assert.Contains(t, stderr, "TASK")
			if !repoRoot {
				assert.Contains(t, stderr, strings.Join([]string{
					"◆ PUBLICATION · resumed",
					"  Flow: Direct merge",
					"  Destination: origin/main",
					"  Input: R1 (" + reviewed[:7] + ")",
				}, "\n")+"\n")
				assert.Equal(t, 1, strings.Count(stderr, "  ✓ Squashed changes into public commit "+public[:7]+"\n"))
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
				assert.NotContains(t, resumedStderr, "Squashed changes into public commit", "resume must not replay an earlier squash")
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
			_, _, err = f.runError("", "task", "run", id)
			require.ErrorContains(t, err, "lost delivery recording")
			require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))

			release := holdMutationLock(t, f.paths)
			stdout, stderr, err = f.executeContended("task", "run", id)
			var busy *state.LockAcquisitionError
			require.ErrorAs(t, err, &busy)
			confirmed, open := f.loadFinalTask(id)
			require.NotNil(t, taskstate.FinalizationFacts(confirmed).PushedAt, "record verified delivery before waiting to close the task")
			assert.Equal(t, taskmodel.StatusInProgress, open.Status)
			assert.Contains(t, stderr, "FINALIZATION")
			assert.Contains(t, stdout, "Published "+id)
			release()

			stdout, _ = f.run("", "task", "run", id)

			assert.Contains(t, stdout, "backend task was closed")
			closed, item := f.loadFinalTask(id)
			assert.Equal(t, taskmodel.StatusClosed, item.Status)
			assert.Equal(t, before.Reviews, closed.Reviews)
			assert.Equal(t, before.Runs, closed.Runs)
			assert.Equal(t, pending.Work.Workflows[0].Phases[3].(*work.PublicationPhase).Consent, closed.Work.Workflows[0].Phases[3].(*work.PublicationPhase).Consent)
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
			assert.Equal(t, true, publication["consented"])
			assert.Equal(t, facts.PushedAt.UTC().Format(time.RFC3339Nano), publication["delivery_observed_at"])
			assert.Nil(t, publication["pr_draft"], "draft is not a direct-merge choice")
			assert.Nil(t, publication["pr_url"])
			assert.Equal(t, "feat: public cumulative outcome\n\nPublic change rationale", repo.commits[public].message)
			assert.NotContains(t, repo.originHeads, branch)
			assert.Nil(t, pr.request)
			if repoRoot {
				assert.Contains(t, repo.worktrees, dir)
				assert.NotContains(t, stdout, "was removed")
			} else {
				assert.NotContains(t, repo.worktrees, dir)
				assert.Equal(t, taskstate.EventWorktreeRemoved, closed.Events[len(closed.Events)-1].Type)
				assert.Contains(t, stdout, "Worktree "+dir+" was removed")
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
				require.NotNil(t, original.Integration.Result)
				public := original.Integration.Result.Commit
				assert.Equal(t, public, root.head)
				direct.pushError = nil
				require.NoError(t, delivery.ResumeDirectTaskCheckout(t.Context(), direct, checkout.dir, branch))
				source := recorded.Work.ActiveWorkflow().PublicSync(original).Result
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

				f.run("m\n", "task", "run", id)

				invalidated, _ := f.loadFinalTask(id)
				old := invalidated.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				require.NotNil(t, old.Integration.InvalidatedAt)
				assert.Equal(t, original.Integration.Result, old.Integration.Result, "the old integration is history, not rewritten to match the new source")
				assert.Equal(t, original.Consent, old.Consent)
				assert.Equal(t, public, invalidated.Work.ActiveWorkflow().PublicSync(old).Result.Commit)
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
				}
				delivered, item := f.loadFinalTask(id)
				plan := delivered.Work.Workflows[0].Phases[4].(*work.PublicationPhase)
				require.NotNil(t, plan.Delivery)
				require.NotNil(t, plan.PreparedFrom)
				assert.Equal(t, work.InputOperator, plan.Input.Provenance)
				assert.Equal(t, selectedCommit, plan.Input.Code.Commit)
				assert.Equal(t, selectedTree, plan.Input.Code.Tree)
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

func TestIntegrationWorkflowDirectDeliveryReportsCompletionWhenInspectionFails(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, checkout, direct := f.withCapturedDirectInput()
	backend := &publicationSourceFault{memoryTaskBackend: f.backend}
	f.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) { return backend, nil }
	injected := errors.New("task source unavailable after cleanup")
	require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
		snapshot, err := workstate.Decode(data)
		if err != nil {
			return err
		}
		if final, ok := snapshot.Workflows[0].LastPhase().(*work.FinalizationPhase); ok && len(final.Cleanup) > 0 {
			backend.closedReadError = injected
		}
		return nil
	}))

	output, _, err := f.runError("a\n", "task", "run", id)

	require.ErrorIs(t, err, injected)
	assert.ErrorContains(t, err, "inspect task "+id)
	assert.NotContains(t, err.Error(), "resume finalization")
	assert.Contains(t, output, "Published "+id)
	assert.Contains(t, output, "backend task was closed")
	assert.Contains(t, output, "Worktree "+checkout.dir+" was removed")
	assert.NotContains(t, direct.memoryWorktreeRepo.worktrees, checkout.dir)
}

func TestIntegrationWorkflowDirectSyncDeliversUnreviewedPublicHeadAutomatically(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprintf("conflict_%t", conflict), func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, checkout, direct := f.withCapturedDirectInput()
			reviewed, _ := f.loadFinalTask(id)
			edit := func(w *memoryWorktree) { w.write("feature.txt", "resolved default branch changes\n") }
			if conflict {
				direct.conflictFile = "feature.txt"
			} else {
				direct.syncEdit = edit
			}
			if conflict {
				f.configureAgentProfiles(agent.AgentDefaults{Implementer: "implementer", SyncConflictResolver: "resolver"}, map[string]agent.Profile{
					"implementer": {Command: "unused-implementer"},
					"resolver":    {Harness: "pi", Model: "openai-codex/gpt-5.4-mini", PromptAppend: "Resolve only conflict markers.\nKeep unrelated task work unchanged."},
				})
				f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{captureContext: true, runCommands: checkConflictContextOwnership(t), exitWithoutCompletion: true, editWorktree: editFixtureCheckout(direct.memoryWorktreeRepo, func(w *memoryWorktree) {
					snapshot, _ := f.loadFinalTask(id)
					p := snapshot.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
					require.NotNil(t, p.DirectSync.Execution)
					assert.NotZero(t, p.DirectSync.Execution.ChildPID, "attached work must release mutation protection for PID persistence")
					assert.NotNil(t, p.PrivateRefsReleasedAt)
					assert.Nil(t, p.DirectSync.Result)
					edit(w)
				})})
			}

			var notice string
			if !conflict {
				root := direct.memoryWorktreeRepo.worktrees[direct.memoryWorktreeRepo.root]
				baseline := checkout.initial
				writeErr := errors.New("stderr closed before synchronized disclosure")
				err := f.runWithWriters("a\n", io.Discard, failingOutputWriter{trigger: "Synchronized input ", err: writeErr}, "task", "run", id)
				require.ErrorIs(t, err, writeErr)
				saved, openItem := f.loadFinalTask(id)
				assert.Equal(t, taskmodel.StatusInProgress, openItem.Status)
				blockedPlan := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				assert.Equal(t, work.InputSynchronized, blockedPlan.Input.Provenance)
				assert.Equal(t, checkout.head, blockedPlan.Input.Code.Commit)
				assert.Nil(t, blockedPlan.Consent, "failed synchronized-input disclosure must stop before consent")
				assert.Nil(t, blockedPlan.Integration, "failed synchronized-input disclosure must stop before local integration")
				assert.Nil(t, blockedPlan.Delivery, "failed synchronized-input disclosure must stop before destination delivery")
				assert.Equal(t, baseline, root.head, "local destination must stay at baseline")
				assert.Equal(t, baseline, direct.memoryWorktreeRepo.originHeads["main"], "remote destination must stay at baseline")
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
			assert.NotContains(t, notice, "  Input: R1 ("+synced[:7]+")")
			assert.NotContains(t, notice, "Operator input "+synced[:7])
			snapshot, item := f.loadFinalTask(id)
			require.Len(t, snapshot.Reviews, 1, "neither clean sync nor resolver edits rerun task review")
			assert.Equal(t, reviewed.Runs, snapshot.Runs, "sync must not fabricate an implementation handoff")
			w := &snapshot.Work.Workflows[0]
			p := w.Phases[4].(*work.PublicationPhase)
			require.NotNil(t, p.Delivery)
			assert.Equal(t, reviewed.Runs[0].Completion.Commit, w.Phases[3].(*work.PublicationPhase).Input.Code.Commit)
			assert.Equal(t, work.InputSynchronized, p.Input.Provenance)
			assert.Equal(t, synced, p.Input.Code.Commit)
			require.NotNil(t, p.SyncFrom)
			source := w.Phases[p.SyncFrom.Phase].(*work.PublicationPhase).DirectSync
			require.NotNil(t, source.Result)
			assert.Equal(t, synced, source.Result.Commit)
			if conflict {
				require.Len(t, f.agent.contexts, 2, "the configured resolver must complete its bootstrap context command")
				assert.Contains(t, f.agent.contexts[1], "Integration destination: origin/main at "+checkout.initial)
				assert.Contains(t, f.agent.contexts[1], `  - "feature.txt"`)
				assert.NotContains(t, f.agent.contexts[1], "Pull request:")
				assert.NotContains(t, f.agent.contexts[1], "open PR branch")
				assert.Contains(t, f.agent.contexts[1], "local sync after you exit")
				require.NotNil(t, source.Execution)
				assert.Equal(t, "resolver", source.Execution.Profile)
				assert.Equal(t, "openai-codex/gpt-5.4-mini", source.Execution.Model)
				launch := f.agent.launches[len(f.agent.launches)-1]
				assert.Equal(t, "pi", launch.command.Command)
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
					if tc.sync && p.DirectSync != nil && p.DirectSync.Result != nil {
						return errors.New("local result recording lost")
					}
					if !tc.sync && p.Integration != nil && p.Integration.Result != nil {
						return errors.New("local result recording lost")
					}
					return nil
				}))
				_, _, err := f.runError("a\n", "task", "run", id)
				require.ErrorContains(t, err, "local result recording lost")
				require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
				direct.syncEdit = nil
				pending := inspectTaskRunWorkflow(t, f, id)
				require.NotNil(t, pending.Pending)
				assert.Equal(t, "publication_recovery", pending.Pending.Kind)
				before, item := f.loadFinalTask(id)
				public := before.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase).Operation.Public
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
				p := closed.Work.Workflows[0].Phases[4].(*work.PublicationPhase)
				require.NotNil(t, p.PreparedFrom)
				require.NotNil(t, p.Delivery)
				assert.Equal(t, taskmodel.StatusClosed, item.Status)
				assert.Equal(t, before.Reviews, closed.Reviews)
				assert.Equal(t, before.Runs, closed.Runs)
				assert.Equal(t, before.Work.Workflows[0].Phases[3], closed.Work.Workflows[0].Phases[3], "continuation preserves the original consent and historical scope")
				if tc.sameCommit {
					assert.Equal(t, work.InputReviewed, p.Input.Provenance)
					assert.Equal(t, "reviewed", p.Comparison.Relationship)
				} else {
					assert.Equal(t, work.InputOperator, p.Input.Provenance)
					assert.NotEqual(t, "reviewed", p.Comparison.Relationship)
				}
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
			if !ok || p.DirectSync == nil || p.DirectSync.Execution == nil {
				return nil
			}
			if _, exited := p.DirectSync.Execution.Process.(*work.ExitedProcess); exited {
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
		previous := closed.Work.Workflows[0].Phases[3].(*work.PublicationPhase)
		assert.IsType(t, &work.InterruptedProcess{}, previous.DirectSync.Execution.Process)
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
					if failure == "public record" && p.Operation != nil && p.Operation.Public != nil {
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
			retained := p.Input.Code.RetainedRef
			if failure == "hook changed tree" {
				require.NoError(t, err)
				assert.Equal(t, taskmodel.StatusClosed, item.Status)
				assert.Equal(t, 1, packages)
				assert.Contains(t, p.Operation.InputChanges, "hook.txt")
				assert.Equal(t, reviewed, p.Input.Code.Commit)
				assert.NotEqual(t, p.Input.Code.Tree, p.Operation.Public.Tree)
				assert.Equal(t, p.Operation.Public, p.Integration.Result)
				assert.Equal(t, p.Operation.Public.Commit, direct.memoryWorktreeRepo.originHeads["main"])
				return
			}
			require.Error(t, err)
			assert.Nil(t, p.Delivery)
			assert.Zero(t, syncs, "preparation and private-ref release precede sync")
			assert.Equal(t, baseline, direct.memoryWorktreeRepo.originHeads["main"])
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			if failure == "public record" {
				assert.Nil(t, p.Operation.Public)
				assert.Zero(t, releases, "failed public persistence cannot authorize ref deletion")
				assert.Contains(t, checkout.refs, retained)
			} else {
				require.NotNil(t, p.Operation.Public)
				assert.Equal(t, reviewed, p.Input.Code.Commit)
				assert.Equal(t, checkout.head, p.Operation.Public.Commit)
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
