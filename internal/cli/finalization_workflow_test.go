//go:build integration

package cli_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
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
			direct := &memoryDirectGit{repo: repo}
			f.options.Dependencies.FinalizationGit = struct{ delivery.Git }{git}
			f.options.Dependencies.DirectPublicationGit = direct
			f.run("a\n", "task", "run", id)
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
			_, _, ownershipErr := f.runError("p\n", "task", "run", id)
			require.ErrorContains(t, ownershipErr, "alpha-root-owner owning repo-root metadata")
			assert.Equal(t, reviewed, checkout.head)
			delete(f.backend.tasks, owner.ID)
			direct.pushError = errors.New("origin unavailable")
			direct.beforeSync = func(opts gitmeta.TaskBranchSyncOptions, destination string) {
				assert.Equal(t, taskWorkflowRepoRoot, opts.RepoPath)
				assert.Equal(t, dir, opts.Worktree)
				assert.Equal(t, branch, opts.Branch)
				assert.Equal(t, "main", opts.DefaultBranch)
				assert.Equal(t, checkout.initial, destination)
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
			direct.beforePush = func(req gitmeta.DirectIntegrationRequest, result gitmeta.Revision) {
				assert.Equal(t, taskWorkflowRepoRoot, req.Repository.Path)
				assert.Equal(t, dir, req.Directory)
				assert.Equal(t, branch, req.Branch)
				assert.Equal(t, "main", req.Destination)
				assert.Equal(t, checkout.initial, req.DestinationCommit)
				assert.Equal(t, public, req.Source.Commit)
				assert.Equal(t, req.Source, result)
				saved, _ := f.loadFinalTask(id)
				p := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				require.NotNil(t, p.Integration.Result, "integration result must be durable before push")
				assert.Equal(t, work.CodeIdentity{Commit: req.Source.Commit, Tree: req.Source.Tree}, *p.Integration.Result)
				assert.Nil(t, p.Delivery)
			}

			stdout, stderr, err := f.runError("p\n", "task", "run", id)

			require.ErrorIs(t, err, direct.pushError, "stdout: %s; stderr: %s", stdout, stderr)
			assert.Empty(t, stdout)
			assert.Contains(t, stderr, "TASK")
			pending, item := f.loadFinalTask(id)
			assert.Equal(t, before.Runs, pending.Runs)
			assert.Equal(t, before.Reviews, pending.Reviews)
			assert.Nil(t, pending.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase).Delivery, "a local fast-forward cannot fabricate delivery")
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			assert.Equal(t, checkout.initial, repo.originHeads["main"])
			assert.Equal(t, public, repo.worktrees[repo.root].head)
			f.run("", "task", "sync", id)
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
			_, _, err = f.runError("", "task", "run", id)
			require.ErrorContains(t, err, "lost destination push response")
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

			stdout, stderr = f.run("", "task", "run", id)

			assert.Contains(t, stderr, "FINALIZATION")
			assert.Contains(t, stdout, "Published "+id)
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
				root := direct.repo.worktrees[direct.repo.root]
				baseline := checkout.initial
				f.run("a\n", "task", "run", id)
				direct.pushError = errors.New("destination push unavailable")
				_, _, err := f.runError("p\n", "task", "run", id)
				require.ErrorIs(t, err, direct.pushError)
				recorded, _ := f.loadFinalTask(id)
				original := recorded.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				require.NotNil(t, original.Integration.Result)
				public := original.Integration.Result.Commit
				assert.Equal(t, public, root.head)
				direct.pushError = nil
				require.NoError(t, direct.ResumeDirectTaskCheckout(t.Context(), checkout.dir, branch))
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
						direct.repo.refs["refs/heads/main"] = baseline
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
				assert.Equal(t, selectedCommit, direct.repo.refs["refs/heads/"+branch])
				assert.Equal(t, baseline, direct.repo.originHeads["main"])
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
					direct.repo.refs["refs/heads/main"] = baseline
				} else {
					require.NoError(t, root.resetTo("main", baseline))
				}
				f.run("c\n", "task", "run", id)
				renewed, _ := f.loadFinalTask(id)
				plan := renewed.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				assert.Nil(t, plan.Consent)
				assert.Nil(t, plan.Integration)
				require.NotNil(t, plan.PreparedFrom)
				assert.Equal(t, work.InputOperator, plan.Input.Provenance)
				assert.Equal(t, selectedCommit, plan.Input.Code.Commit)
				assert.Equal(t, selectedTree, plan.Input.Code.Tree)
				assert.Equal(t, selectedCommit, direct.repo.refs["refs/heads/"+branch])
				assert.Equal(t, recorded.Reviews, renewed.Reviews)
				assert.Equal(t, recorded.Runs, renewed.Runs)
				assert.Equal(t, selectedCommit, checkout.head, "manual repair never requires a later destructive reset")
				f.run("q\n", "task", "run", id)
				paused, _ := f.loadFinalTask(id)
				assert.Equal(t, renewed, paused, "pause leaves the amended input and pending consent intact")

				f.run("p\n", "task", "run", id)

				delivered, item := f.loadFinalTask(id)
				assert.Equal(t, taskmodel.StatusClosed, item.Status)
				assert.Equal(t, recorded.Reviews, delivered.Reviews, "the new exact-input decision does not rerun review")
				assert.Equal(t, recorded.Runs, delivered.Runs)
				assert.Equal(t, selectedCommit, direct.repo.originHeads["main"])
				facts := taskstate.FinalizationFacts(delivered)
				assert.Equal(t, public, facts.Commit, "continuation retains the original public preparation")
				assert.Equal(t, selectedCommit, facts.MergeCommit)
				assert.Equal(t, selectedTree, memoryTreeID(root.filesAt(root.head)))
				assert.NotContains(t, direct.repo.originHeads, branch)
			})
		}
	}
}

func TestIntegrationWorkflowDirectDeliveryReportsCompletionWhenInspectionFails(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, checkout, direct := f.withCapturedDirectInput()
	f.run("a\n", "task", "run", id)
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

	output, _, err := f.runError("p\n", "task", "run", id)

	require.ErrorIs(t, err, injected)
	assert.ErrorContains(t, err, "inspect task "+id)
	assert.NotContains(t, err.Error(), "resume finalization")
	assert.Contains(t, output, "Published "+id)
	assert.Contains(t, output, "backend task was closed")
	assert.Contains(t, output, "Worktree "+checkout.dir+" was removed")
	assert.NotContains(t, direct.repo.worktrees, checkout.dir)
}

func TestIntegrationWorkflowDirectSyncDisclosesUnreviewedPublicHeadBeforeFreshConsent(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprintf("conflict_%t", conflict), func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, checkout, direct := f.withCapturedDirectInput()
			f.run("a\n", "task", "run", id)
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
				f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{captureContext: true, runCommands: checkConflictContextOwnership(t), exitWithoutCompletion: true, editWorktree: editFixtureCheckout(direct.repo, func(w *memoryWorktree) {
					snapshot, _ := f.loadFinalTask(id)
					p := snapshot.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
					require.NotNil(t, p.DirectSync.Execution)
					assert.NotZero(t, p.DirectSync.Execution.ChildPID, "attached work must release mutation protection for PID persistence")
					assert.NotNil(t, p.PrivateRefsReleasedAt)
					assert.Nil(t, p.DirectSync.Result)
					edit(w)
				})})
			}

			_, notice := f.run("p\n\n", "task", "run", id)
			synced := checkout.head

			assert.Contains(t, notice, "Actual input: "+synced)
			assert.Contains(t, notice, "not passed that review")
			assert.Contains(t, notice, aCompletion().PRDescription)
			snapshot, item := f.loadFinalTask(id)
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			assert.Equal(t, checkout.initial, direct.repo.originHeads["main"])
			assert.Equal(t, reviewed.Reviews, snapshot.Reviews, "neither clean sync nor resolver edits rerun task review")
			assert.Equal(t, reviewed.Runs, snapshot.Runs, "sync must not fabricate an implementation handoff")
			p := snapshot.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
			assert.Nil(t, p.Consent)
			assert.Equal(t, work.InputSynchronized, p.Input.Provenance)
			assert.Equal(t, synced, p.Input.Code.Commit)
			require.NotNil(t, p.SyncFrom)
			source := snapshot.Work.ActiveWorkflow().Phases[p.SyncFrom.Phase].(*work.PublicationPhase).DirectSync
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

			f.run("p\n", "task", "run", id)

			delivered, item := f.loadFinalTask(id)
			assert.Equal(t, taskmodel.StatusClosed, item.Status)
			assert.Equal(t, reviewed.Reviews, delivered.Reviews)
			assert.Equal(t, synced, direct.repo.originHeads["main"])
			assert.Equal(t, map[string]string{"filters.conf": "alpha\n", "feature.txt": "resolved default branch changes\n"}, checkout.filesAt(synced))
			assert.Empty(t, item.OrpheusMetadata().PRURL)
		})
	}
}

func TestIntegrationWorkflowDirectPublicRecoveryUsesCheckpointsAndSupportsManualRetry(t *testing.T) {
	for _, repoRoot := range []bool{false, true} {
		for _, stage := range []string{"sync", "integration"} {
			t.Run(fmt.Sprintf("repo_root_%t/%s", repoRoot, stage), func(t *testing.T) {
				f := newCommandWorkflow(t).withTaskRunner()
				var options []string
				if repoRoot {
					options = []string{"--repo-root"}
				}
				id, checkout, direct := f.withCapturedDirectInput(options...)
				root := direct.repo.worktrees[direct.repo.root]
				reviewed := checkout.head
				baseline := checkout.initial
				f.run("a\n", "task", "run", id)
				git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
				packages := 0
				git.beforePackage = func(gitmeta.PublicCommitRequest) { packages++ }
				if stage == "sync" {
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
					if stage == "sync" && p.DirectSync != nil && p.DirectSync.Result != nil {
						return errors.New("local result recording lost")
					}
					if stage == "integration" && p.Integration != nil && p.Integration.Result != nil {
						return errors.New("local result recording lost")
					}
					return nil
				}))
				_, _, err := f.runError("p\n", "task", "run", id)
				require.ErrorContains(t, err, "local result recording lost")
				require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
				delete(checkout.commits, reviewed)
				direct.syncEdit = nil
				pending := inspectTaskRunWorkflow(t, f, id)
				require.NotNil(t, pending.Pending)
				assert.Equal(t, "publication_recovery", pending.Pending.Kind)
				before, item := f.loadFinalTask(id)
				item.Title = "Edited title before public-checkpoint recovery"
				item.Description = "Edited description before public-checkpoint recovery"
				item.AcceptanceCriteria = "Edited criteria before public-checkpoint recovery"
				f.backend.tasks[item.ID] = item
				head := checkout.head

				_, notice := f.run("m\n", "task", "run", id)
				assert.Contains(t, notice, "Directory ")
				assert.Contains(t, notice, "branch ")
				f.run("r", "task", "run", id)
				preserved, _ := f.loadFinalTask(id)
				assert.Equal(t, before, preserved, "manual-repair pause and partial EOF do not authorize reset")
				assert.Equal(t, head, checkout.head)
				assert.Equal(t, baseline, direct.repo.originHeads["main"])

				if stage == "sync" {
					// Explicitly select this repaired clean checkout; do not force a later reset
					// or infer that the lost local receipt was durably recorded.
					f.run("c\n", "task", "run", id)
				} else {
					assert.Contains(t, notice, taskWorkflowRepoRoot)
					assert.Contains(t, notice, "branch main")
					assert.Contains(t, notice, baseline)
					f.run("r\n", "task", "run", id)
				}
				selected, _ := f.loadFinalTask(id)
				p := selected.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				require.NotNil(t, p.PreparedFrom)
				assert.Nil(t, p.Consent, "recovery exposes actual input for fresh consent without review or squash")
				assert.Equal(t, before.Reviews, selected.Reviews)

				f.run("p\n", "task", "run", id)

				closed, item := f.loadFinalTask(id)
				assert.Equal(t, taskmodel.StatusClosed, item.Status)
				assert.Equal(t, before.Reviews, closed.Reviews)
				assert.Equal(t, before.Runs, closed.Runs)
				assert.Equal(t, before.Work.Workflows[0].Phases[3], closed.Work.Workflows[0].Phases[3], "continuation preserves the original consent and historical scope")
				assert.Equal(t, 1, packages)
				assert.Equal(t, root.head, direct.repo.originHeads["main"])
				assert.NotEqual(t, baseline, root.head)
				assert.Empty(t, item.OrpheusMetadata().PRURL)
			})
		}
	}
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
			git.beforePackage = func(gitmeta.PublicCommitRequest) { packages++ }
			git.beforeRelease = func() { releases++ }
			direct.beforeSync = func(gitmeta.TaskBranchSyncOptions, string) { syncs++ }
			f.run("a\n", "task", "run", id)
			approved, _ := f.loadFinalTask(id)
			retained := approved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase).Input.Code.RetainedRef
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

			_, _, err := f.runError("p\n", "task", "run", id)

			require.Error(t, err)
			snapshot, item := f.loadFinalTask(id)
			p := snapshot.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
			assert.Nil(t, p.Delivery)
			assert.Zero(t, syncs, "preparation and private-ref release precede sync")
			assert.Equal(t, baseline, direct.repo.originHeads["main"])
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
			if failure == "cleanup record" || failure == "hook changed tree" {
				assert.NotContains(t, checkout.refs, retained)
				delete(checkout.commits, reviewed)
			}
			require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
			git.hook, git.releaseError = nil, nil
			actual := checkout.head
			switch failure {
			case "public record":
				f.run("r\n", "task", "run", id)
			case "hook changed tree":
				f.run("q\n", "task", "run", id)
				pending, _ := f.loadFinalTask(id)
				selected := pending.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				assert.Equal(t, memoryTreeID(checkout.filesAt(actual)), selected.Input.Code.Tree)
				assert.Nil(t, selected.Consent)
				assert.Contains(t, selected.Comparison.Changes, "hook.txt")
				assert.Equal(t, snapshot.Reviews, pending.Reviews)
				f.run("p\n", "task", "run", id)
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
			assert.Equal(t, taskstate.FinalizationFacts(final).MergeCommit, direct.repo.originHeads["main"])
			assert.NotEmpty(t, taskstate.FinalizationFacts(final).MergeCommit)
		})
	}
}
