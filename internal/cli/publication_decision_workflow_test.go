//go:build workflow

package cli_test

import (
	"bytes"
	"context"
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
	"github.com/hea3ven/orpheus/internal/workflow/review"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowPublicationRetryPreservesConfiguredTargetAndVerifiedHistory(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, checkout, pr := f.withCapturedPRInput("--pr-draft=true")
	branch, reviewed := checkout.branch, checkout.head
	git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
	git.observeError = errors.New("preflight unavailable")
	_, _, err := f.runError("a\n", "task", "run", id)
	require.ErrorIs(t, err, git.observeError)
	original := inspectTaskRunWorkflow(t, f, id)
	assert.Nil(t, original.Pending)
	assert.Equal(t, "create-pr", original.Publication.Operation)
	assert.True(t, *original.Publication.PRDraft)
	assert.Equal(t, checkout.initial, original.Publication.Destination.Commit)
	assert.Equal(t, "passed", original.Publication.ReviewOutcome)
	assert.Equal(t, reviewed, original.Revision.Code.Commit)
	assert.Nil(t, pr.request)
	assert.NotContains(t, pr.repo.originHeads, branch)

	f.mustExecute("task", "config", id, "--integration-flow=direct-merge", "--pr-draft=false")
	item := f.backend.tasks[id]
	item.Title = "Edited title during interruption"
	f.backend.tasks[id] = item
	_, _, err = f.runError("", "task", "run", id)
	require.ErrorIs(t, err, git.observeError)
	git.observeError = nil
	refreshed := inspectTaskRunWorkflow(t, f, id)
	assert.Equal(t, checkout.initial, refreshed.Publication.Destination.Commit)
	assert.True(t, *refreshed.Publication.PRDraft, "selection survives refreshed input context")
	assert.Equal(t, checkout.initial, refreshed.Publication.ReviewedDestination.Commit)
	assert.Equal(t, original.Publication.Review, refreshed.Publication.Review, "retry does not replay review")
	before, _ := f.loadFinalTask(id)
	assert.True(t, before.Work.ActiveWorkflow().PublicationLocked(), "publication content locks as soon as Publication starts")
	checkout.write("operator.txt", "dirty operator changes\n")
	_, _, err = f.runError("", "task", "run", id)
	require.ErrorContains(t, err, "uncommitted changes")
	refused, _ := f.loadFinalTask(id)
	assert.Equal(t, before, refused)
	checkout.remove("operator.txt")
	assert.Nil(t, pr.request)
	assert.NotContains(t, pr.repo.originHeads, branch)

	// Interrupt after PR creation succeeded but before its observation can be
	// saved. The same single PublicationPhase must reconcile on retry.
	pr.statusError = errors.New("observation disconnected")
	_, pubStderr, err := f.runError("", "task", "run", id)
	require.ErrorIs(t, err, pr.statusError)
	assert.Contains(t, pubStderr, strings.Join([]string{
		"◆ PUBLICATION · resumed",
		"  Flow: Pull request (draft)",
		"  Destination: origin/main",
		"  Input: R1 (" + reviewed[:7] + ")",
	}, "\n")+"\n")
	assert.Equal(t, 1, strings.Count(pubStderr, "  ✓ Squashed changes into public commit "+pr.repo.originHeads[branch][:7]+"\n"))
	assert.Contains(t, pubStderr, "  ✓ Pushed "+branch+"\n")
	assert.NotContains(t, pubStderr, "Created PR", "create response alone without verified identity is not delivery")
	assert.NotContains(t, pubStderr, "PR created:", "unverified create response must not report verified PR identity")
	assert.NotContains(t, pubStderr, "Recovered PR")
	assert.NotContains(t, pubStderr, "Linked PR to task")
	authorized, _ := f.loadFinalTask(id)
	plan := authorized.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
	assert.Len(t, authorized.Work.ActiveWorkflow().Phases, 4, "single PublicationPhase per entry")
	assert.True(t, plan.Target.(*work.PullRequestTarget).Draft)
	assert.Nil(t, plan.Delivery)
	unobserved := readWorkflowInspection(t, f.workflowFixture, id)
	assert.Equal(t, true, unobserved["publication_content_locked"])
	assert.Nil(t, unobserved["published"], "provider creation without recorded observation is not delivery")
	assert.Equal(t, map[string]any{
		"phase_number": float64(len(authorized.Work.ActiveWorkflow().Phases)), "review": map[string]any{"workflow": float64(1), "attempt": float64(1)}, "review_outcome": "passed",
		"reviewed_destination": map[string]any{"remote": "origin", "branch": "main", "commit": checkout.initial},
		"input": map[string]any{
			"code":         map[string]any{"commit": reviewed, "tree": memoryTreeID(checkout.filesAt(reviewed))},
			"retained_ref": plan.Input.RetainedRef, "provenance": "reviewed_output",
		},
		"flow": "pull-request", "pr_draft": true, "destination": map[string]any{"remote": "origin", "branch": "main", "commit": checkout.initial},
		"operation": "create-pr", "effects": []any{
			"Squash selected input in the existing task checkout", "Push task branch", "Create pull request",
			"Release obsolete private refs after durable delivery", "Record pull request URL; keep task open",
		},
		"public_commit": pr.repo.originHeads[branch], "delivery_observed_at": nil, "pr_url": nil, "pr_outcome": nil,
		"public_tree": memoryTreeID(checkout.filesAt(reviewed)), "delivered": nil,
	}, unobserved["publication"])
	assert.Len(t, authorized.Reviews, 1, "flow edits do not repeat review")
	require.NotNil(t, pr.request)
	assert.True(t, pr.request.Draft)
	created := pr.request
	assert.Equal(t, aCompletion().CommitSubject, created.Title)
	item = f.backend.tasks[id]
	item.Description = "Edited description after authorization"
	item.AcceptanceCriteria = "Edited acceptance criteria after authorization"
	f.backend.tasks[item.ID] = item
	pr.statusError = nil
	for _, lifecycle := range []pullrequest.State{pullrequest.StateClosed, pullrequest.StateMerged} {
		pr.state = lifecycle
		_, _, err = f.runError("", "task", "run", id)
		require.ErrorContains(t, err, "reconcile lifecycle")
		assert.Same(t, created, pr.request)
	}
	pr.state = pullrequest.StateOpen
	pr.crossRepository = true
	_, _, err = f.runError("", "task", "run", id)
	require.ErrorContains(t, err, "repository, destination")
	pr.crossRepository = false
	pr.request.BaseBranch = "retargeted"
	_, _, err = f.runError("", "task", "run", id)
	require.ErrorContains(t, err, "destination, branch or public head changed")
	pr.request.BaseBranch = "main"
	f.setConfig("publication", map[string]any{"integration_flow": "direct-merge", "title_template": "Changed {{summary}}", "pr_draft": false})
	f.pipelines("new-policy", map[string][]map[string]any{"new-policy": {{"kind": "manual", "name": "new-earlier-requirement"}}})
	f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
	_, retryStderr := f.run("", "task", "run", id)
	assert.Contains(t, retryStderr, "  Public commit: "+pr.repo.originHeads[branch][:7]+"\n")
	assert.Contains(t, retryStderr, strings.Join([]string{
		"  ✓ Confirmed remote branch " + branch,
		"  ✓ Recovered PR " + fixturePRURL,
		"  ✓ Linked PR to task",
	}, "\n")+"\n")
	assert.NotContains(t, retryStderr, "Squashed changes into public commit")
	assert.NotContains(t, retryStderr, "  ✓ Pushed "+branch)
	assert.NotContains(t, retryStderr, "Created PR")
	assert.NotContains(t, retryStderr, "Confirmed PR link")
	final, item := f.loadFinalTask(id)
	assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
	assert.Same(t, created, pr.request)
	assert.Equal(t, 4, refreshed.Publication.PhaseNumber, "single PublicationPhase across retries")
	assert.Len(t, final.Reviews, 1, "task and configuration edits do not retrospectively invalidate reviewed evidence")
	assert.Equal(t, authorized.Reviews, final.Reviews, "task and configuration edits preserve actual review results and findings")
	assert.Equal(t, authorized.Work.Workflows[0].ReviewContracts, final.Work.Workflows[0].ReviewContracts, "delivery does not reconcile earlier review requirements")
	assert.Equal(t, authorized.Runs, final.Runs, "requirement edits do not launch agents")
	assert.Equal(t, "Changed "+aCompletion().CommitSubject, pr.request.Title, "current title template uses the locked authored subject")
	observed := readWorkflowInspection(t, f.workflowFixture, id)
	publication := workflowJSONObject(t, observed["publication"])
	assert.Equal(t, true, publication["pr_draft"])
	assert.Equal(t, fixturePRURL, publication["pr_url"])
	assert.NotEmpty(t, publication["delivery_observed_at"])
	assert.Nil(t, publication["pr_outcome"], "PR delivery is not a terminal PR observation")
	assert.Equal(t, map[string]any{
		"input":         map[string]any{"commit": reviewed, "tree": memoryTreeID(checkout.filesAt(reviewed))},
		"revision":      map[string]any{"number": float64(1), "code": map[string]any{"commit": reviewed, "tree": memoryTreeID(checkout.filesAt(reviewed))}},
		"public_commit": pr.repo.originHeads[branch], "pr_url": fixturePRURL,
	}, observed["published"])
	assert.Equal(t, map[string]any{"action": "open_pr", "attempt": nil, "step": nil, "advice": "", "pr_url": fixturePRURL, "recovery": nil}, observed["next"])

	// A confirmed restart preserves this delivered workflow without lending its
	// review pass or publication consent to the new work, or touching the PR.
	f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
	remoteHead := pr.repo.originHeads[branch]
	f.run("y\n", "task", "reset", id)
	restarted, _ := f.loadFinalTask(id)
	require.Len(t, restarted.Work.Workflows, 2)
	assert.Equal(t, final.Work.Workflows[0], restarted.Work.Workflows[0])
	assert.NotNil(t, restarted.Work.ActiveWorkflow().ResetRequestedAt)
	assert.Empty(t, restarted.Work.ActiveWorkflow().Phases)
	assert.Nil(t, restarted.Work.ActiveWorkflow().Publication)
	assert.Empty(t, restarted.Work.ActiveWorkflow().ReviewContracts)
	assert.Nil(t, restarted.Finalization)
	_, hasReview := taskstate.LatestReview(restarted)
	assert.False(t, hasReview)
	assert.Equal(t, remoteHead, pr.repo.originHeads[branch])

	// Preparation retains recorded public output before moving the task branch;
	// released private revision refs are not reconstructed from historical SHAs.
	stopped := errors.New("stop reset after branch move")
	f.configureImplementer("restart", agent.Profile{Command: "unused-implementer"})
	resetGit := &resetFixtureGit{memoryWorktreeRepo: pr.repo, cleanError: stopped}
	f.options.Dependencies.DispatchGit = resetGit
	pr.repo.advanceOriginMain("Default branch after restart")
	_, _, err = f.runError("", "task", "run", id)
	require.ErrorIs(t, err, stopped)
	require.Len(t, resetGit.applies, 1)
	var retained []string
	for ref, commit := range pr.repo.refs {
		if strings.Contains(ref, "-history/") {
			retained = append(retained, commit)
		}
	}
	assert.Contains(t, retained, final.Finalization.Commit)
	assert.NotContains(t, retained, reviewed)
	assert.Equal(t, remoteHead, pr.repo.originHeads[branch])
}

func TestIntegrationWorkflowNoninteractiveDecisionsRetainWorkAndResumeWithoutReplay(t *testing.T) {
	for _, boundary := range []string{"manual assessment", "findings", "automated review with advisory finding"} {
		t.Run(boundary, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			taskID, checkout, pr := f.withCapturedPRInput()
			script := f.withReviewCommands()
			prior := script.check("prior", checkResult{})
			steps := []map[string]any{{"kind": "check", "name": "prior", "command": prior}}
			input := "\n"
			switch boundary {
			case "manual assessment":
				steps = append(steps, map[string]any{"kind": "manual", "name": "assessment"})
				input = "a\n"

			case "findings":
				command := script.check("blocker", checkResult{code: 7})
				steps = append(steps, map[string]any{"kind": "check", "name": "blocker", "command": command})
				input = "w\nAccepted risk\n"
			case "automated review with advisory finding":
				f.reviewers(semanticAgentOutcome{findings: []taskstate.ReviewFinding{{Type: taskstate.FindingTypeSeparateTask, Title: "Follow up", Description: "Retain this proposal", TaskProposal: taskstate.ReviewTaskProposal{Title: "Separate improvement", Description: "Improve it later", AcceptanceCriteria: "Verified separately"}}}})
				steps = append(steps, map[string]any{"kind": "agent_review", "name": "reviewer"})
				input = "n\n"
			}
			f.pipelines("standard", map[string][]map[string]any{"standard": steps})
			f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
			piped := &countedDecisionInput{Reader: strings.NewReader(input)}
			command := cli.NewRootCommandWithOptions(f.options)
			command.SetIn(piped)
			command.SetOut(io.Discard)
			command.SetErr(io.Discard)
			command.SetArgs([]string{"task", "run", taskID})
			err := command.Execute()
			assert.Zero(t, piped.reads)
			if boundary == "automated review with advisory finding" {
				require.NoError(t, err)
				final, _ := f.loadFinalTask(taskID)
				assertPRDelivered(t, final)
				require.Len(t, final.Reviews, 1)
				assert.Contains(t, readThreadFixture(t, f, taskID).Comments[0].Body, "Retain this proposal")
				assert.Len(t, f.agent.launches, 2)
				assert.Len(t, f.loadFinalTaskIDs(), 1)
				return
			}
			require.ErrorIs(t, err, review.ErrInteractionRequired)
			require.ErrorContains(t, err, "orpheus task run "+taskID)
			require.ErrorContains(t, err, "interactive terminal")
			state, item := f.loadFinalTask(taskID)
			assert.Empty(t, item.OrpheusMetadata().PRURL)
			assert.Empty(t, taskstate.FinalizationFacts(state).Commit)
			assert.Nil(t, pr.request)
			assert.NotContains(t, pr.repo.originHeads, checkout.branch)
			before, _ := f.loadFinalTask(taskID)
			require.Len(t, before.Reviews, 1)
			assert.NotEqual(t, taskstate.ReviewStatusFailed, before.Reviews[0].Status)
			_, _, err = f.runError(input, "task", "run", taskID)
			require.ErrorIs(t, err, review.ErrInteractionRequired)
			preserved, _ := f.loadFinalTask(taskID)
			assert.Equal(t, before, preserved, "unavailable input must retain the exact pending work")
			f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
			f.run(input, "task", "run", taskID)
			_, delivered := f.loadFinalTask(taskID)
			assert.Equal(t, fixturePRURL, delivered.OrpheusMetadata().PRURL)
			final, _ := f.loadFinalTask(taskID)
			assert.Len(t, final.Reviews, 1)
			assert.Equal(t, before.Reviews[0].StartedAt, final.Reviews[0].StartedAt)
			assert.Equal(t, 1, strings.Count(strings.Join(script.checkCalls, ","), "prior"), "completed checks must not replay")
			assert.Len(t, f.loadFinalTaskIDs(), 1)
		})
	}
}

func (f *taskWorkflowFixture) interruptBeforePackaging(id string) {
	f.t.Helper()
	interrupted := errors.New("stop before packaging")
	f.rejectWorkWrite(id, interrupted, func(w *work.Workflow) bool {
		p, ok := w.LastPhase().(*work.PublicationPhase)
		return ok && p.Packaging != nil
	})
	_, _, err := f.runError("a\n", "task", "run", id)
	require.ErrorIs(f.t, err, interrupted)
	require.NoError(f.t, state.SetMemoryDataWriteError(f.paths, nil))
}

type countedDecisionInput struct {
	io.Reader
	reads int
}

func (r *countedDecisionInput) Read(p []byte) (int, error) {
	r.reads++
	return r.Reader.Read(p)
}

func TestIntegrationWorkflowPublicationOperatorInputIsDeliveredWithoutRepeatingReview(t *testing.T) {
	for _, flow := range []string{"pull-request", "direct-merge"} {
		for _, repoRoot := range []bool{false, true} {
			for _, kind := range []string{"added", "amended", "rewritten"} {
				t.Run(fmt.Sprintf("%s/root_%t/%s", flow, repoRoot, kind), func(t *testing.T) {
					f := newCommandWorkflow(t).withTaskRunner()
					f.setConfig("publication", map[string]any{"integration_flow": flow})
					var options []string
					if repoRoot {
						options = []string{"--repo-root"}
					}
					id, checkout, pr := f.withCapturedPRInput(options...)
					direct := &memoryDirectGit{memoryWorktreeRepo: pr.repo}
					f.options.Dependencies.DirectPublicationGit = direct
					f.withWorktreeCleanup(pr.repo)
					f.interruptBeforePackaging(id)
					before, _ := f.loadFinalTask(id)
					require.Len(t, before.Reviews, 1)
					reviewed := inspectTaskRunWorkflow(t, f, id)
					reviewedCommit := checkout.head
					assert.Equal(t, reviewedCommit, reviewed.Revision.Code.Commit)
					content := "operator " + kind + " output\n"
					if kind == "amended" {
						content = checkout.files["filters.conf"]
					}
					if kind != "added" {
						parent := checkout.commits[reviewedCommit].parent
						require.NoError(t, checkout.resetTo(checkout.branch, parent))
					}
					checkout.write("filters.conf", content)
					actual := f.commitOperatorChanges(checkout, "Operator "+kind)
					actualTree := memoryTreeID(checkout.filesAt(actual))
					registered := f.loadFinalRegistry()
					registered.Repos[0].DefaultBranch = "other-default"
					require.NoError(t, f.registryStore.Save(registered))
					f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
					if flow == "pull-request" && !repoRoot && kind == "added" {
						writeErr := errors.New("stderr closed before disclosure")
						err := f.runWithWriters("", io.Discard, failingOutputWriter{trigger: "Operator input ", err: writeErr}, "task", "run", id)
						require.ErrorIs(t, err, writeErr)
						blocked, _ := f.loadFinalTask(id)
						blockedPhase := blocked.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
						assert.Equal(t, actual, blockedPhase.Input.Commit)
						assert.Nil(t, blockedPhase.Packaging, "failed mandatory disclosure must stop before packaging")
						assert.NotContains(t, pr.repo.originHeads, checkout.branch)
						assert.Nil(t, pr.request)
					}
					var pubStderr string
					if flow == "direct-merge" && repoRoot && kind == "rewritten" {
						direct.pushError = errors.New("destination disconnected")
						_, _, err := f.runError("", "task", "run", id)
						require.ErrorIs(t, err, direct.pushError)
						direct.pushError = nil
						_, pubStderr = f.run("", "task", "run", id)
						recovered, _ := f.loadFinalTask(id)
						assert.IsType(t, &work.PublicationPhase{}, recovered.Work.Workflows[0].Phases[3])
						assert.IsType(t, &work.FinalizationPhase{}, recovered.Work.Workflows[0].Phases[4], "single PublicationPhase even across push retry")
					} else {
						_, pubStderr = f.run("", "task", "run", id)
					}
					if flow == "pull-request" && !repoRoot && (kind == "added" || kind == "amended") {
						wantDisclosure := "changes not reviewed"
						if kind == "amended" {
							wantDisclosure = "tree unchanged, not separately reviewed"
						}
						assert.Contains(t, pubStderr, strings.Join([]string{
							"  Reviewed: R1 (" + reviewedCommit[:7] + ")",
							"  Input: " + actual[:7],
							"  ! Operator input " + actual[:7] + " differs from reviewed " + reviewedCommit[:7] + " (" + wantDisclosure + ")",
						}, "\n")+"\n")
						assert.NotContains(t, pubStderr, "  Input: R1", "unreviewed operator input must never be labelled as R1")
						assert.NotContains(t, pubStderr, "Packaging changed tree", "different commit ID with unchanged packaging tree must not claim a packaging tree change")
					}
					pending := inspectTaskRunWorkflow(t, f, id)
					require.Nil(t, pending.Pending)
					assert.Equal(t, "operator_selected", pending.Publication.Input.Provenance)
					assert.Equal(t, actual, pending.Publication.Input.Code.Commit)
					assert.Equal(t, actualTree, pending.Publication.Input.Code.Tree)
					assert.Equal(t, reviewedCommit, pending.Revision.Code.Commit)
					assert.Equal(t, "main", pending.Publication.Destination.Branch)
					assert.Equal(t, reviewed.Publication.Review, pending.Publication.Review)
					final, item := f.loadFinalTask(id)
					assert.Equal(t, before.Reviews, final.Reviews, "operator input must not replay or fabricate review")
					assert.Equal(t, before.Runs, final.Runs, "operator commits must not manufacture an agent effort or completion")
					plan := final.Work.Workflows[0].Phases[pending.Publication.PhaseNumber-1].(*work.PublicationPhase)
					assert.Equal(t, 4, pending.Publication.PhaseNumber, "single PublicationPhase")
					assert.Equal(t, actual, plan.Input.Commit)
					if kind == "amended" {
						assert.Equal(t, reviewed.Revision.Code.Tree, actualTree)
					}
					assert.Equal(t, reviewedCommit, final.Runs[0].Completion.Commit)
					public := taskstate.FinalizationFacts(final).Commit
					assert.NotEqual(t, actual, public)
					if flow == "pull-request" {
						assert.Equal(t, taskmodel.StatusInProgress, item.Status)
						assert.Equal(t, public, pr.repo.originHeads[before.GitFacts.Branch])
						assert.Equal(t, "main", pr.request.BaseBranch)
						assert.Contains(t, pr.request.Body, reviewedCommit)
						assert.Contains(t, pr.request.Body, actual)
						assert.Contains(t, pr.request.Body, "not reviewed")
						require.IsType(t, &work.PullRequestDelivery{}, plan.Delivery)
						assert.Equal(t, actualTree, plan.Packaging.Public.Tree)
						assert.Equal(t, actualTree, memoryTreeID(checkout.filesAt(pr.repo.originHeads[before.GitFacts.Branch])))
					} else {
						assert.Equal(t, taskmodel.StatusClosed, item.Status)
						assert.Equal(t, public, pr.repo.originHeads["main"])
						require.IsType(t, &work.DirectDelivery{}, plan.Delivery)
						assert.Equal(t, actualTree, plan.LatestIntegration().Result.Tree)
						assert.Equal(t, actualTree, memoryTreeID(checkout.filesAt(pr.repo.originHeads["main"])))
						assert.Nil(t, pr.request)
					}
				})
			}
		}
	}
}

func TestIntegrationWorkflowPublicationInputChangingBeforePackagingIsReselectedOnRetry(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout, pr := f.withCapturedPRInput()
	reviewed := checkout.head
	var moved string
	require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
		if moved != "" {
			return nil
		}
		snapshot, decodeErr := workstate.Decode(data)
		if decodeErr != nil {
			return nil
		}
		if w := snapshot.ActiveWorkflow(); w != nil {
			if p, ok := w.LastPhase().(*work.PublicationPhase); ok && p.Packaging == nil {
				checkout.write("operator.txt", "operator race output\n")
				moved = f.commitOperatorChanges(checkout, "Operator change before packaging")
			}
		}
		return nil
	}))
	_, _, err := f.runError("a\n", "task", "run", taskID)
	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
	require.ErrorIs(t, err, revisions.ErrCheckoutIdentityMismatch)
	require.NotEmpty(t, moved)
	assert.Nil(t, pr.request)
	assert.NotContains(t, pr.repo.originHeads, checkout.branch)
	beforeRetry, _ := f.loadFinalTask(taskID)
	old := beforeRetry.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
	assert.Nil(t, old.Packaging, "preflight failure before packaging leaves Packaging unset")
	assert.Equal(t, reviewed, old.Input.Commit)
	f.run("", "task", "run", taskID)
	pending := inspectTaskRunWorkflow(t, f, taskID)
	require.Nil(t, pending.Pending)
	assert.Equal(t, 4, pending.Publication.PhaseNumber, "retry updates input in place inside the same PublicationPhase")
	assert.Equal(t, moved, pending.Publication.Input.Code.Commit)
	final, item := f.loadFinalTask(taskID)
	assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
	public := pr.repo.originHeads[checkout.branch]
	assert.Equal(t, checkout.head, public)
	assert.Equal(t, checkout.filesAt(moved), checkout.filesAt(public))
	assert.Len(t, final.Reviews, 1)
	assert.Len(t, final.Runs, 1)
}

func TestIntegrationWorkflowPublicationRejectsManualBranchChangesAfterPackaging(t *testing.T) {
	for _, flow := range []string{"pull-request", "direct-merge"} {
		t.Run(flow, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			var (
				taskID   string
				checkout *memoryWorktree
				pr       *memoryHostedPR
				direct   *memoryDirectGit
			)
			if flow == "pull-request" {
				taskID, checkout, pr = f.withCapturedPRInput()
			} else {
				taskID, checkout, direct = f.withCapturedDirectInput()
			}
			git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
			packages := 0
			stopErr := errors.New("stop right after packaging")
			if flow == "pull-request" {
				git.beforePackage = func() {
					packages++
					git.observeError = stopErr
				}
			} else {
				git.beforePackage = func() { packages++ }
				direct.fetchError = stopErr
			}
			_, _, err := f.runError("a\n", "task", "run", taskID)
			require.ErrorIs(t, err, stopErr)
			git.beforePackage = func() { packages++ }
			git.observeError = nil
			if direct != nil {
				direct.fetchError = nil
			}
			assert.Equal(t, 1, packages)
			packaged := checkout.head
			beforeRefusal, _ := f.loadFinalTask(taskID)

			// Mutating the task branch after Packaging.Public is recorded must be rejected
			// with clear guidance rather than re-squashing, preserving files and state.
			checkout.write("post-package.txt", "manual edit after packaging\n")
			edited := f.commitOperatorChanges(checkout, "Manual edit after packaging")
			_, _, err = f.runError("", "task", "run", taskID)
			require.ErrorContains(t, err, "task branch changed after public commit "+packaged[:7]+" was packaged")
			require.ErrorContains(t, err, "orpheus task reset "+taskID)
			assert.Equal(t, 1, packages, "refusal must not re-squash")
			assert.Equal(t, edited, checkout.head)
			assert.Equal(t, "manual edit after packaging\n", checkout.files["post-package.txt"])
			afterRefusal, _ := f.loadFinalTask(taskID)
			assert.Equal(t, beforeRefusal, afterRefusal, "refusal must preserve persisted workflow state")
			if flow == "pull-request" {
				assert.Nil(t, pr.request)
				assert.NotContains(t, pr.repo.originHeads, checkout.branch)
			} else {
				assert.Equal(t, checkout.initial, direct.originHeads["main"])
			}

			// Restoring the checkout to the packaged public commit allows delivery to finish
			// in the same PublicationPhase without re-squashing.
			require.NoError(t, checkout.resetTo(checkout.branch, packaged))
			f.run("", "task", "run", taskID)
			assert.Equal(t, 1, packages, "resuming after restore must reuse packaged commit")
			final, item := f.loadFinalTask(taskID)
			require.Len(t, final.Work.Workflows[0].Phases, 5, "single PublicationPhase followed by next phase")
			pub := final.Work.Workflows[0].Phases[3].(*work.PublicationPhase)
			assert.Equal(t, packaged, pub.Packaging.Public.Commit)
			if flow == "pull-request" {
				assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
				assertPRDelivered(t, final)
				assert.Equal(t, packaged, pr.repo.originHeads[checkout.branch])
			} else {
				assert.Equal(t, taskmodel.StatusClosed, item.Status)
				assert.IsType(t, &work.FinalizationPhase{}, final.Work.Workflows[0].Phases[4])
				assert.Equal(t, packaged, direct.originHeads["main"])
			}
		})
	}
}

type publicationConsentMutation struct {
	trigger string
	io.Writer
	mutate func()
}

func (w *publicationConsentMutation) Write(p []byte) (int, error) {
	if w.mutate != nil && w.trigger != "" && strings.Contains(string(p), w.trigger) {
		w.mutate()
		w.mutate = nil
	}
	return w.Writer.Write(p)
}

func TestIntegrationWorkflowInitialPublicationRefusesUnrelatedRemoteHistory(t *testing.T) {
	for _, remoteChange := range []string{"branch exists", "PR appears after push"} {
		t.Run(remoteChange, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, checkout, pr := f.withCapturedPRInput()
			reviewed := checkout.head
			if remoteChange == "branch exists" {
				pr.repo.originHeads[checkout.branch] = "unexpected-remote"
			} else {
				g := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
				g.beforePush = func() {
					pr.request = &pullrequest.CreateRequest{RepositoryPath: taskWorkflowRepoRoot, HeadBranch: checkout.branch, BaseBranch: "main", Title: "Unrelated PR", Body: "Not created by this operation"}
					pr.state = pullrequest.StateOpen
				}
			}
			_, _, err := f.runError("a\n", "task", "run", id)
			if remoteChange == "branch exists" {
				require.ErrorContains(t, err, "unexpected public head")
				assert.Equal(t, "unexpected-remote", pr.repo.originHeads[checkout.branch])
				assert.Equal(t, reviewed, checkout.head)
				assert.Nil(t, pr.request)
			} else {
				require.ErrorContains(t, err, "without this operation's creation intent")
				saved, _ := f.loadFinalTask(id)
				p := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				assert.Nil(t, p.PRCreationStartedAt)
				assert.Nil(t, p.Delivery)
				_, _, err = f.runError("", "task", "run", id)
				require.ErrorContains(t, err, "cannot import")
				assert.Equal(t, "Unrelated PR", pr.request.Title)
			}
			_, item := f.loadFinalTask(id)
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			assert.Empty(t, item.OrpheusMetadata().PRURL)
		})
	}
}

func TestIntegrationWorkflowPackagingTreeChangesDeliverActualCommitAndDiscloseReviewGap(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, checkout, pr := f.withCapturedPRInput()
	reviewed := checkout.head
	git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
	git.hook = func(w *memoryWorktree) error {
		w.write("hook.txt", "actual hook output\n")
		w.stageWorkingFiles()
		return nil
	}
	writeErr := errors.New("stderr closed before packaging disclosure")
	err := f.runWithWriters("a\n", io.Discard, failingOutputWriter{trigger: "Packaging changed tree", err: writeErr}, "task", "run", id)
	require.ErrorIs(t, err, writeErr)
	afterDisclosureErr, _ := f.loadFinalTask(id)
	pendingPub := afterDisclosureErr.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
	require.NotNil(t, pendingPub.Packaging)
	require.NotNil(t, pendingPub.Packaging.Public)
	assert.NotContains(t, pr.repo.originHeads, checkout.branch, "failed packaging disclosure must stop before push")
	assert.Nil(t, pr.request)

	git.losePush = true
	_, stderr2, err := f.runError("", "task", "run", id)
	require.ErrorIs(t, err, git.observeError)
	git.losePush, git.observeError = false, nil
	_, _ = f.run("", "task", "run", id)
	final, _ := f.loadFinalTask(id)
	p := assertPRDelivered(t, final)
	hookCommit := checkout.head
	disclosure := "  ! Packaging changed tree " + p.Input.Tree[:7] + " → " + p.Packaging.Public.Tree[:7] + " (commit " + hookCommit[:7] + "); changes not reviewed\n"
	assert.Contains(t, stderr2, "  Public commit: "+hookCommit[:7]+"\n"+disclosure)
	assert.NotContains(t, stderr2, "Squashed changes into public commit", "resuming an already-packaged commit reports it as context, not a new squash")
	assert.Equal(t, memoryTreeID(map[string]string{"filters.conf": "alpha\n", "hook.txt": "actual hook output\n"}), p.Packaging.Public.Tree)
	assert.Equal(t, p.Packaging.Public.Commit, hookCommit)
	assert.Equal(t, reviewed, p.Input.Commit)
	assert.Equal(t, hookCommit, pr.repo.originHeads[checkout.branch])
	inspection := readWorkflowInspection(t, f.workflowFixture, id)
	delivered := workflowJSONObject(t, workflowJSONObject(t, inspection["publication"])["delivered"])
	assert.Equal(t, hookCommit, delivered["commit"])
	assert.Equal(t, p.Packaging.Public.Tree, delivered["tree"])
	assert.Len(t, final.Reviews, 1)
	assert.Contains(t, pr.request.Body, "## Packaging changes")
	assert.Contains(t, pr.request.Body, p.Input.Tree)
	assert.Contains(t, pr.request.Body, p.Packaging.Public.Tree)
	assert.Contains(t, pr.request.Body, "not reviewed")
	assert.Equal(t, checkout.filesAt(hookCommit), checkout.filesAt(pr.repo.originHeads[checkout.branch]))
}

func TestIntegrationWorkflowPublicationRepairVerifiesSavedSelectionUntilNextInvocation(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, checkout, pr := f.withCapturedPRInput()
	reviewed := checkout.head
	git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
	interrupted := errors.New("commit interrupted")
	git.hook = func(*memoryWorktree) error { return interrupted }
	_, _, err := f.runError("a\n", "task", "run", id)
	require.ErrorIs(t, err, interrupted)
	git.hook = nil
	before, _ := f.loadFinalTask(id)
	beforeHead := checkout.head
	checkout.write("repair.txt", "operator repair\n")
	_, _, err = f.runError("c\n", "task", "run", id)
	require.ErrorContains(t, err, "uncommitted changes")
	assert.Equal(t, "operator repair\n", checkout.files["repair.txt"])
	assert.Equal(t, beforeHead, checkout.head)
	refused, _ := f.loadFinalTask(id)
	assert.Equal(t, before, refused)
	repaired := f.commitOperatorChanges(checkout, "Complete repair")

	// Failing mandatory disclosure after selecting the repaired input must stop
	// before packaging, leaving the updated input and cleared Packaging in place
	// inside the single PublicationPhase.
	writeErr := errors.New("stderr closed before repaired input disclosure")
	var notice bytes.Buffer
	err = f.runWithWriters("c\n", io.Discard, failingOutputWriter{trigger: "Operator input " + repaired[:7], err: writeErr, out: &notice}, "task", "run", id)
	require.ErrorIs(t, err, writeErr)
	assert.Equal(t, 1, strings.Count(notice.String(), "Recovery ["))
	assert.Contains(t, notice.String(), "  Selected repaired input "+repaired[:7]+"\n")
	assert.NotContains(t, notice.String(), "Restored publication input")
	assert.NotContains(t, notice.String(), "Squashed changes into public commit")
	selected, _ := f.loadFinalTask(id)
	assert.Len(t, selected.Work.ActiveWorkflow().Phases, 4, "recovery option c updates the single PublicationPhase in place")
	plan := selected.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
	assert.Equal(t, repaired, plan.Input.Commit)
	assert.Nil(t, plan.Packaging, "failed disclosure on repaired selection must stop before packaging")
	assert.Equal(t, repaired, checkout.head)
	assert.NotContains(t, pr.repo.originHeads, checkout.branch)
	assert.Nil(t, pr.request)

	_, retryNotice := f.run("", "task", "run", id)
	assert.NotContains(t, retryNotice, "Recovery [")
	final, _ := f.loadFinalTask(id)
	delivered := assertPRDelivered(t, final)
	assert.Len(t, final.Work.Workflows[0].Phases, 5, "single PublicationPhase followed by ExternalReviewPhase")
	assert.Contains(t, retryNotice, "  Reviewed: R1 ("+reviewed[:7]+")\n  Input: "+repaired[:7]+"\n")
	assert.Equal(t, 1, strings.Count(retryNotice, "  ✓ Squashed changes into public commit "+delivered.Packaging.Public.Commit[:7]+"\n"))
	assert.NotContains(t, retryNotice, "Selected repaired input", "retry must not replay previous recovery selection")
	assert.Equal(t, repaired, delivered.Input.Commit)
	assert.Equal(t, "operator repair\n", checkout.filesAt(pr.repo.originHeads[checkout.branch])["repair.txt"])
	assert.Equal(t, before.Runs, final.Runs)
	assert.Equal(t, before.Reviews, final.Reviews)
}

func TestIntegrationWorkflowInPlacePublicationOrdersPersistenceRecoveryAndPrivateRefRelease(t *testing.T) {
	for _, failure := range []string{"intent save", "packaging", "public commit save", "lost push response", "lost PR creation response", "delivery save", "private ref cleanup", "cleanup record save", "source metadata write"} {
		t.Run(failure, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, checkout, pr := f.withCapturedPRInput()
			git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
			reviewed := checkout.head
			branch := checkout.branch
			var sourceFault error
			f.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
				return publicationSourceFault{memoryTaskBackend: f.backend, metadataError: sourceFault}, nil
			}
			packages, releases := 0, 0
			var public string
			persistenceFailure := errors.New("injected publication persistence failure")
			git.losePush = failure == "lost push response"
			if failure == "lost PR creation response" {
				pr.createError = errors.New("PR created before connection dropped")
			}
			if failure == "source metadata write" {
				sourceFault = errors.New("task source unavailable")
			}
			packagingFailure := errors.New("ordinary commit failed")
			if failure == "packaging" {
				git.hook = func(*memoryWorktree) error { return packagingFailure }
			}
			if failure == "private ref cleanup" {
				git.releaseError = errors.New("private ref deletion unavailable")
			}
			require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(rel string, data []byte) error {
				if !strings.HasSuffix(rel, "/"+id+".yaml") {
					return nil
				}
				snapshot, err := workstate.Decode(data)
				if err != nil {
					return nil
				}
				p, ok := snapshot.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				if !ok {
					return nil
				}
				if failure == "intent save" && p.Packaging != nil && p.Packaging.Public == nil {
					return persistenceFailure
				}
				if failure == "public commit save" && p.Packaging != nil && p.Packaging.Public != nil && p.Delivery == nil {
					return persistenceFailure
				}
				if failure == "cleanup record save" && p.PrivateRefsReleasedAt != nil {
					return persistenceFailure
				}
				if failure == "delivery save" && p.Delivery != nil {
					return persistenceFailure
				}
				return nil
			}))
			git.beforePackage = func() {
				packages++
				persisted, _ := f.loadFinalTask(id)
				p := persisted.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				require.NotNil(t, p.Packaging, "intent must be durable before branch rewriting")
				assert.Nil(t, p.Packaging.Public)
				assert.Equal(t, p.Input.Commit, checkout.refs[p.Packaging.Ref+"/input"])
			}
			git.beforePush = func() {
				persisted, _ := f.loadFinalTask(id)
				p := persisted.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				require.NotNil(t, p.Packaging.Public, "public commit must be durable before push")
				assert.Equal(t, checkout.head, p.Packaging.Public.Commit)
				assert.Nil(t, p.Delivery)
				assert.Nil(t, p.PrivateRefsReleasedAt)
				assert.Contains(t, checkout.refs, p.Packaging.Ref+"/input")
			}
			pr.beforeCreate = func() {
				persisted, _ := f.loadFinalTask(id)
				p := persisted.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				require.NotNil(t, p.Packaging.Public)
				require.NotNil(t, p.PRCreationStartedAt, "creation intent must be durable before the provider write")
			}
			git.beforeRelease = func() {
				releases++
				persisted, _ := f.loadFinalTask(id)
				p := persisted.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				require.NotNil(t, p.Delivery, "verified delivery must be durable before private ref deletion")
			}
			_, firstStderr, err := f.runError("a\n", "task", "run", id)
			require.Error(t, err)
			interrupted, _ := f.loadFinalTask(id)
			p := interrupted.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
			retained := p.Input.RetainedRef
			if p.Packaging != nil && p.Packaging.Public != nil {
				public = p.Packaging.Public.Commit
			}
			_, item := f.loadFinalTask(id)
			if failure == "source metadata write" {
				require.ErrorIs(t, err, sourceFault)
				require.NotNil(t, p.Delivery)
				require.NotNil(t, p.PrivateRefsReleasedAt)
				assert.Empty(t, item.OrpheusMetadata().PRURL)
				assert.Contains(t, firstStderr, strings.Join([]string{
					"  ✓ Squashed changes into public commit " + public[:7],
					"  ✓ Pushed " + branch,
					"  ✓ Created PR " + fixturePRURL,
					"  ! PR published at " + fixturePRURL + "; task link not confirmed",
					"    Retry with: orpheus task run " + id,
				}, "\n")+"\n")
				assert.NotContains(t, firstStderr, "task link not saved")
				assert.NotContains(t, firstStderr, "Linked PR to task")
				assert.NotContains(t, firstStderr, "Closed task")
			} else {
				assert.Nil(t, p.PrivateRefsReleasedAt)
				if failure == "cleanup record save" {
					assert.NotNil(t, p.Delivery)
					assert.Contains(t, firstStderr, strings.Join([]string{
						"  ✓ Created PR " + fixturePRURL,
						"  ! PR published at " + fixturePRURL + "; private ref cleanup not saved; task link pending",
						"    Retry with: orpheus task run " + id,
					}, "\n")+"\n")
					assert.NotContains(t, firstStderr, "Linked PR to task")
				} else {
					assert.Contains(t, checkout.refs, retained, "incomplete delivery must not release private history")
				}
			}
			if failure == "private ref cleanup" {
				assert.Contains(t, firstStderr, strings.Join([]string{
					"  ✓ Created PR " + fixturePRURL,
					"  ! PR published at " + fixturePRURL + "; private ref cleanup incomplete; task link pending",
					"    Retry with: orpheus task run " + id,
				}, "\n")+"\n")
				assert.NotContains(t, firstStderr, "Linked PR to task")
			}
			if failure == "delivery save" {
				assert.Contains(t, firstStderr, strings.Join([]string{
					"  ✓ Squashed changes into public commit " + public[:7],
					"  ✓ Pushed " + branch,
					"  ! PR created: " + fixturePRURL + " · delivery not saved",
					"    Retry with: orpheus task run " + id,
				}, "\n")+"\n")
				assert.NotContains(t, firstStderr, "  ✓ Created PR "+fixturePRURL)
				assert.NotContains(t, firstStderr, "Linked PR to task")
			}
			if failure == "lost push response" {
				require.ErrorIs(t, err, git.observeError)
				assert.Equal(t, public, pr.repo.originHeads[branch])
				assert.Nil(t, pr.request)
				assert.Nil(t, p.Delivery)
				assert.Contains(t, firstStderr, "  ✓ Squashed changes into public commit "+public[:7]+"\n")
				assert.NotContains(t, firstStderr, "Pushed "+branch)
				assert.NotContains(t, firstStderr, "Confirmed remote branch")
				assert.NotContains(t, firstStderr, "Created PR")
			}
			if failure == "lost PR creation response" {
				require.ErrorIs(t, err, pr.createError)
				require.NotNil(t, pr.request)
				assert.Nil(t, p.Delivery)
				assert.Contains(t, firstStderr, strings.Join([]string{
					"  ✓ Squashed changes into public commit " + public[:7],
					"  ✓ Pushed " + branch,
				}, "\n")+"\n")
				assert.NotContains(t, firstStderr, "Created PR")
				assert.NotContains(t, firstStderr, "PR created:")
				assert.NotContains(t, firstStderr, "Recovered PR")
			}
			if failure == "intent save" {
				assert.Equal(t, reviewed, checkout.head)
				assert.Zero(t, packages)
			}
			requiresRecovery := failure == "packaging" || failure == "public commit save"
			if requiresRecovery {
				// The same failure during an accepted restore must stop delivery,
				// even when Git rewrote the checkout before the save failed.
				_, notice, err := f.runError("r\nr\n", "task", "run", id)
				if failure == "packaging" {
					require.ErrorIs(t, err, packagingFailure)
				} else {
					require.ErrorIs(t, err, persistenceFailure)
				}
				assert.Equal(t, 1, strings.Count(notice, "Recovery ["))
				assert.Contains(t, notice, "  ✓ Restored publication input "+reviewed[:7]+"\n", "confirmed restoration stays visible when repackaging or save fails")
				assert.NotContains(t, notice, "Squashed changes into public commit", "failed repackaging or save must not report a squash")
				preserved, _ := f.loadFinalTask(id)
				assert.Equal(t, interrupted, preserved)
				assert.NotContains(t, pr.repo.originHeads, branch)
				assert.Nil(t, pr.request)
				assert.Zero(t, releases)
			}
			require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
			git.hook, git.releaseError = nil, nil
			sourceFault = nil
			git.losePush, git.observeError = false, nil
			item = f.backend.tasks[id]
			item.Title = "Edited title during interrupted publication"
			item.Description = "Edited description during interrupted publication"
			item.AcceptanceCriteria = "Edited acceptance criteria during interrupted publication"
			f.backend.tasks[item.ID] = item
			if requiresRecovery {
				checkout.write("notes.txt", "untracked during recovery\n")
				pending := inspectTaskRunWorkflow(t, f, id)
				require.NotNil(t, pending.Pending)
				assert.Equal(t, "publication_recovery", pending.Pending.Kind)
				assert.Equal(t, "await_decision", pending.Next.Action)
				assert.Equal(t, []string{"pause", "authorize"}, pending.Pending.Responses)
				assert.Empty(t, pending.Pending.Findings)
				assert.NotEmpty(t, pending.Pending.ID)
				beforeHead, beforeContents := checkout.head, checkout.files["filters.conf"]
				stdout, notice := f.run("m\nr\n", "task", "run", id)
				assert.Empty(t, stdout)
				assert.Equal(t, 1, strings.Count(notice, "Recovery ["))
				assert.Contains(t, notice, "to saved input "+reviewed)
				assert.Contains(t, notice, "Tracked changes and these untracked paths will be discarded")
				assert.Contains(t, notice, "?? notes.txt")
				assert.Contains(t, notice, "  ⏸ Left checkout untouched for manual repair\n    Resume with: orpheus task run "+id+"\n")
				assert.NotContains(t, notice, "Restored publication input")
				assert.NotContains(t, notice, "Selected repaired input")
				assert.Equal(t, beforeHead, checkout.head)
				assert.Equal(t, beforeContents, checkout.files["filters.conf"])
				for _, input := range []string{"q\nr\n", "invalid\nr\n", "r", ""} {
					stdout, notice := f.run(input, "task", "run", id)
					assert.Empty(t, stdout, "input %q", input)
					assert.Equal(t, 1, strings.Count(notice, "Recovery ["), "input %q", input)
					assert.Contains(t, notice, "  ⏸ Publication recovery paused\n    Resume with: orpheus task run "+id+"\n", "input %q", input)
					assert.NotContains(t, notice, "Left checkout untouched", "input %q", input)
				}
				outputFault := errors.New("recovery output unavailable")
				for _, trigger := range []string{"◆ PUBLICATION · resumed", "Flow:", "PUBLICATION RECOVERY", "Recovery ["} {
					piped := &countedDecisionInput{Reader: strings.NewReader("r\n")}
					command := cli.NewRootCommandWithOptions(f.options)
					command.SetIn(piped)
					command.SetOut(io.Discard)
					command.SetErr(failingOutputWriter{trigger: trigger, err: outputFault})
					command.SetArgs([]string{"task", "run", id})
					err = command.Execute()
					require.ErrorIs(t, err, outputFault, "trigger %q", trigger)
					assert.Zero(t, piped.reads, "trigger %q", trigger)
					assert.Equal(t, beforeHead, checkout.head, "trigger %q", trigger)
					assert.Equal(t, beforeContents, checkout.files["filters.conf"], "trigger %q", trigger)
					assert.Equal(t, "untracked during recovery\n", checkout.files["notes.txt"], "trigger %q", trigger)
					preserved, _ := f.loadFinalTask(id)
					assert.Equal(t, interrupted, preserved, "trigger %q", trigger)
				}
				f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
				piped := &countedDecisionInput{Reader: strings.NewReader("r\n")}
				command := cli.NewRootCommandWithOptions(f.options)
				command.SetIn(piped)
				command.SetOut(io.Discard)
				command.SetErr(io.Discard)
				command.SetArgs([]string{"task", "run", id})
				err = command.Execute()
				require.ErrorIs(t, err, review.ErrInteractionRequired)
				assert.Zero(t, piped.reads)
				preserved, _ := f.loadFinalTask(id)
				assert.Equal(t, interrupted, preserved, "manual repair, EOF and noninteractive input preserve pending recovery")
				f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
				canceled, cancel := context.WithCancel(context.Background())
				var canceledOutput bytes.Buffer
				command = cli.NewRootCommandWithOptions(f.options)
				command.SetContext(canceled)
				command.SetIn(strings.NewReader("r\n"))
				command.SetOut(io.Discard)
				command.SetErr(&publicationConsentMutation{Writer: &canceledOutput, trigger: "Recovery [", mutate: cancel})
				command.SetArgs([]string{"task", "run", id})
				err = command.Execute()
				cancel()
				require.ErrorIs(t, err, context.Canceled)
				assert.Equal(t, "untracked during recovery\n", checkout.files["notes.txt"], "only confirmed restoration may discard the file")
				changed := &publicationConsentMutation{Writer: io.Discard, trigger: "Recovery [", mutate: func() {
					checkout.write("later.txt", "not disclosed\n")
				}}
				err = f.runWithWriters("r\n", io.Discard, changed, "task", "run", id)
				require.ErrorContains(t, err, "recovery checkout changed")
				assert.Equal(t, "not disclosed\n", checkout.files["later.txt"])
				assert.Equal(t, beforeHead, checkout.head)
				assert.Equal(t, pending.Pending, inspectTaskRunWorkflow(t, f, id).Pending)
				closedDuringPrompt := &publicationConsentMutation{Writer: io.Discard, trigger: "Recovery [", mutate: func() {
					closedItem := f.backend.tasks[id]
					closedItem.Status = taskmodel.StatusClosed
					f.backend.tasks[id] = closedItem
				}}
				err = f.runWithWriters("r\n", io.Discard, closedDuringPrompt, "task", "run", id)
				require.ErrorContains(t, err, "to be in progress and own the checkout")
				assert.Equal(t, "untracked during recovery\n", checkout.files["notes.txt"])
				assert.Equal(t, beforeHead, checkout.head)
				preserved, _ = f.loadFinalTask(id)
				assert.Equal(t, interrupted, preserved)
				reopened := f.backend.tasks[id]
				reopened.Status = taskmodel.StatusInProgress
				f.backend.tasks[id] = reopened
				_, recoveryNotice := f.run("r\n", "task", "run", id)
				assert.Equal(t, 1, strings.Count(recoveryNotice, id+"  Edited title during interrupted publication"), "attached recovery prompt must not repeat task banner")
				assert.Equal(t, []string{
					"◆ PUBLICATION · resumed",
					"◆ EXTERNAL REVIEW",
				}, extractPhaseHeadings(recoveryNotice))
				assert.NotContains(t, checkout.files, "notes.txt")
				assert.Contains(t, recoveryNotice, "  ✓ Restored publication input "+reviewed[:7]+"\n")
				assert.Equal(t, 1, strings.Count(recoveryNotice, "  ✓ Squashed changes into public commit "+checkout.head[:7]+"\n"))
				assert.Less(t,
					strings.Index(recoveryNotice, "  ✓ Restored publication input "+reviewed[:7]+"\n"),
					strings.Index(recoveryNotice, "  ✓ Squashed changes into public commit "+checkout.head[:7]+"\n"),
				)
				assert.NotContains(t, recoveryNotice, "Selected repaired input")
			} else {
				_, retryStderr := f.run("", "task", "run", id)
				switch failure {
				case "lost push response":
					assert.Contains(t, retryStderr, "  Public commit: "+public[:7]+"\n")
					assert.Contains(t, retryStderr, strings.Join([]string{
						"  ✓ Confirmed remote branch " + branch,
						"  ✓ Created PR " + fixturePRURL,
						"  ✓ Linked PR to task",
					}, "\n")+"\n")
					assert.NotContains(t, retryStderr, "Squashed changes into public commit")
					assert.NotContains(t, retryStderr, "  ✓ Pushed "+branch)
					assert.NotContains(t, retryStderr, "Recovered PR")
				case "lost PR creation response", "delivery save":
					assert.Contains(t, retryStderr, "  Public commit: "+public[:7]+"\n")
					assert.Contains(t, retryStderr, strings.Join([]string{
						"  ✓ Confirmed remote branch " + branch,
						"  ✓ Recovered PR " + fixturePRURL,
						"  ✓ Linked PR to task",
					}, "\n")+"\n")
					assert.NotContains(t, retryStderr, "Squashed changes into public commit")
					assert.NotContains(t, retryStderr, "  ✓ Pushed "+branch)
					assert.NotContains(t, retryStderr, "Created PR")
				case "private ref cleanup", "cleanup record save", "source metadata write":
					assert.Contains(t, retryStderr, "  Public commit: "+public[:7]+"\n")
					assert.Contains(t, retryStderr, "  PR: "+fixturePRURL+"\n")
					assert.Contains(t, retryStderr, "  ✓ Linked PR to task\n")
					assert.NotContains(t, retryStderr, "Confirmed PR link")
					assert.NotContains(t, retryStderr, "Squashed changes into public commit")
					assert.NotContains(t, retryStderr, "Pushed "+branch)
					assert.NotContains(t, retryStderr, "Confirmed remote branch")
					assert.NotContains(t, retryStderr, "Created PR")
					assert.NotContains(t, retryStderr, "Recovered PR")
				}
			}
			final, item := f.loadFinalTask(id)
			assert.IsType(t, &work.ExternalReviewPhase{}, final.Work.ActiveWorkflow().LastPhase())
			assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
			delivered := final.Work.Workflows[0].Phases[3].(*work.PublicationPhase)
			require.NotNil(t, delivered.Delivery)
			require.NotNil(t, delivered.PrivateRefsReleasedAt)
			assert.Equal(t, reviewed, delivered.Input.Commit)
			if public != "" {
				assert.Equal(t, public, checkout.head)
			}
			public = checkout.head
			assert.Equal(t, checkout.head, pr.repo.originHeads[branch])
			assert.Equal(t, interrupted.Runs, final.Runs)
			assert.Equal(t, interrupted.Reviews, final.Reviews)
			assert.NotNil(t, pr.request)
			expectedPackages := 1
			if requiresRecovery {
				expectedPackages = 3
			}
			assert.Equal(t, expectedPackages, packages)
			expectedReleases := 1
			if failure == "cleanup record save" || failure == "private ref cleanup" {
				expectedReleases = 2
			}
			assert.Equal(t, expectedReleases, releases)
			for ref, commit := range checkout.refs {
				if commit == reviewed {
					assert.False(t, strings.HasPrefix(ref, "refs/orpheus/revisions/") || strings.HasPrefix(ref, "refs/orpheus/publication-inputs/"))
				}
			}
			delete(checkout.commits, reviewed)
			inspection, _ := f.run("", "task", "show", "workflow", id)
			assert.Contains(t, inspection, reviewed)
			assert.Contains(t, inspection, public)
			checkout.write("later.txt", "ordinary later public work\n")
			later := f.commitOperatorChanges(checkout, "Later public work")
			f.withSyncGit(id, checkout, pr)
			f.run("", "task", "sync")
			assert.Equal(t, later, checkout.head)
			assert.Equal(t, public, pr.repo.originHeads[branch], "conflict-only batch sync leaves unconflicted local commits unpushed")
			assert.Equal(t, expectedPackages, packages, "recorded delivery and later public work must never re-squash")
			f.run("", "task", "run", id)
			assert.Equal(t, later, checkout.head)
			assert.Equal(t, later, pr.repo.originHeads[branch], "task run updates open PR branch under Always policy")
			assert.Equal(t, expectedPackages, packages, "recorded delivery and later public work must never re-squash")
			assert.NotNil(t, pr.request)
		})
	}
}

type publicationSourceFault struct {
	*memoryTaskBackend
	metadataError                                                      error
	metadataReadError                                                  error
	beforeCloseReadError, closeError, afterCloseError, closedReadError error
	beforeClose                                                        func()
}

func (b publicationSourceFault) Close(ctx context.Context, id string) error {
	if b.beforeClose != nil {
		b.beforeClose()
	}
	if b.closeError != nil {
		return b.closeError
	}
	if err := b.memoryTaskBackend.Close(ctx, id); err != nil {
		return err
	}
	return b.afterCloseError
}

func (b publicationSourceFault) Get(ctx context.Context, id string) (taskmodel.Task, error) {
	if b.beforeCloseReadError != nil {
		return taskmodel.Task{}, b.beforeCloseReadError
	}
	item, err := b.memoryTaskBackend.Get(ctx, id)
	if err == nil && item.Status == taskmodel.StatusClosed && b.closedReadError != nil {
		return taskmodel.Task{}, b.closedReadError
	}
	if err == nil && item.OrpheusMetadata().PRURL != "" && b.metadataReadError != nil {
		return taskmodel.Task{}, b.metadataReadError
	}
	return item, err
}

func (b publicationSourceFault) SetPRURL(ctx context.Context, id, url string) error {
	if b.metadataError != nil {
		return b.metadataError
	}
	return b.memoryTaskBackend.SetPRURL(ctx, id, url)
}

type failingOutputWriter struct {
	trigger string
	err     error
	hits    *int
	out     io.Writer
}

func (w failingOutputWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), w.trigger) {
		if w.hits != nil {
			*w.hits++
		}
		return 0, w.err
	}
	if w.out != nil {
		return w.out.Write(p)
	}
	return len(p), nil
}

func TestIntegrationWorkflowPublicationInputAndRestoreRefuseWrongBranchAndMissingCommit(t *testing.T) {
	t.Run("publication input requires checkout on owned task branch", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, pr := f.withCapturedPRInput()
		// Stop right after manual review approval so the next invocation enters publication directly.
		stopBeforePub := errors.New("stop before publication")
		f.rejectWorkWrite(id, stopBeforePub, func(w *work.Workflow) bool {
			_, isPub := w.LastPhase().(*work.PublicationPhase)
			return isPub
		})
		_, _, err := f.runError("a\n", "task", "run", id)
		require.ErrorIs(t, err, stopBeforePub)
		require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))

		before, _ := f.loadFinalTask(id)
		headBefore := checkout.head
		refsBefore := maps.Clone(pr.repo.refs)
		checkout.branch = "operator-branch"
		_, _, err = f.runError("", "task", "run", id)
		require.ErrorContains(t, err, "requires HEAD attached to owned task branch")

		after, itemAfter := f.loadFinalTask(id)
		assert.Equal(t, before, after)
		_, isPub := after.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		assert.False(t, isPub, "refused publication input must not record a PublicationPhase")
		assertTaskNotPublished(t, after, itemAfter)
		assert.Equal(t, headBefore, checkout.head)
		assert.Equal(t, "alpha\n", checkout.files["filters.conf"])
		assert.Equal(t, refsBefore, pr.repo.refs)
		for ref := range pr.repo.refs {
			assert.False(t, strings.HasPrefix(ref, "refs/orpheus/publication-inputs/"), "refused publication input must not create ref %q", ref)
		}
	})

	t.Run("publication recovery refuses restore off target branch, wrong worktree root, and missing saved commit", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, pr := f.withCapturedPRInput()
		git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
		interrupted := errors.New("packaging interrupted")
		git.hook = func(*memoryWorktree) error { return interrupted }
		_, _, err := f.runError("a\n", "task", "run", id)
		require.ErrorIs(t, err, interrupted)
		git.hook = nil

		savedBranch := checkout.branch
		checkout.branch = "operator-other"
		checkout.write("notes.txt", "operator edits\n")
		_, _, err = f.runError("r\n", "task", "run", id)
		require.ErrorContains(t, err, "target branch to be checked out")
		assert.Equal(t, "operator edits\n", checkout.files["notes.txt"])

		checkout.branch = savedBranch
		headBeforeRecovery := checkout.head
		git.worktreeRootOverride = "/fixture/enclosing-repo"
		_, _, err = f.runError("r\n", "task", "run", id)
		require.ErrorContains(t, err, "recovery requires the owned worktree root")
		assert.Equal(t, "operator edits\n", checkout.files["notes.txt"])
		assert.Equal(t, headBeforeRecovery, checkout.head)
		git.worktreeRootOverride = ""

		for ref := range pr.repo.refs {
			if strings.HasSuffix(ref, "/input") {
				delete(pr.repo.refs, ref)
			}
		}
		_, _, err = f.runError("r\n", "task", "run", id)
		require.ErrorContains(t, err, "retention ref no longer identifies")
		assert.Equal(t, "operator edits\n", checkout.files["notes.txt"])
	})
}
