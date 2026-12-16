//go:build integration

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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

func TestIntegrationWorkflowPublicationFlowEditsAndInterruptedConsentNeverDeliverAnotherIntent(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, checkout, pr := f.withCapturedPRInput()
	branch, reviewed := checkout.branch, checkout.head
	f.run("a\nq\np\n", "task", "run", id)
	original := inspectTaskRunWorkflow(t, f, id)
	require.NotNil(t, original.Pending)
	assert.Equal(t, "create-pr", original.Publication.Operation)
	assert.False(t, *original.Publication.PRDraft, "unconfigured publication is ready for review")
	assert.Equal(t, checkout.initial, original.Publication.Destination.Commit)
	assert.Equal(t, "passed", original.Publication.ReviewOutcome)
	assert.Equal(t, reviewed, original.Revision.Code.Commit)
	assert.False(t, original.Publication.Consented, "q returns without reading another answer")
	assert.Equal(t, "publication_consent", original.Pending.Kind)
	assert.Equal(t, []string{"authorize", "revise", "pause"}, original.Pending.Responses)
	assert.NotEmpty(t, original.Pending.ID)
	assert.Nil(t, pr.request)
	assert.NotContains(t, pr.repo.originHeads, branch)

	beforeEdits, _ := f.loadFinalTask(id)
	for _, input := range []string{"i\nother\n"} {
		_, _, err := f.runError(input, "task", "run", id)
		require.Error(t, err)
		preserved, _ := f.loadFinalTask(id)
		assert.Equal(t, beforeEdits, preserved)
	}
	item := f.backend.tasks[id]
	item.Title = "Edited title before authorization"
	f.backend.tasks[item.ID] = item
	f.run("i\ndirect-merge\ni\npull-request\nd\nq\n", "task", "run", id)
	edited := inspectTaskRunWorkflow(t, f, id)
	require.NotNil(t, edited.Pending)
	assert.NotEqual(t, original.Pending.ID, edited.Pending.ID)
	assert.Equal(t, original.Publication.Review, edited.Publication.Review)
	assert.Equal(t, original.Revision, edited.Revision)
	assert.Equal(t, original.PublicationContent, edited.PublicationContent)
	assert.False(t, edited.Publication.Consented)
	assert.True(t, *edited.Publication.PRDraft, "explicit draft selection survives pause")
	f.run("i\npull-request\nq\n", "task", "run", id)
	assert.Equal(t, edited.Pending.ID, inspectTaskRunWorkflow(t, f, id).Pending.ID, "unchanged intent does not create a new operation")

	advanced := pr.repo.advanceOriginMain("Advance destination")
	_, notice := f.run("q\n", "task", "run", id)
	assert.Contains(t, notice, advanced)
	refreshed := inspectTaskRunWorkflow(t, f, id)
	assert.Equal(t, advanced, refreshed.Publication.Destination.Commit)
	assert.True(t, *refreshed.Publication.PRDraft, "selection survives refreshed input context")
	assert.Equal(t, checkout.initial, refreshed.Publication.ReviewedDestination.Commit)
	assert.Equal(t, original.Publication.Review, refreshed.Publication.Review, "same-branch advancement does not replay review")
	before, _ := f.loadFinalTask(id)
	checkout.write("operator.txt", "dirty operator changes\n")
	_, _, err := f.runError("p\n", "task", "run", id)
	require.ErrorContains(t, err, "uncommitted changes")
	refused, _ := f.loadFinalTask(id)
	assert.Equal(t, before, refused)
	checkout.remove("operator.txt")
	assert.Nil(t, pr.request)
	assert.NotContains(t, pr.repo.originHeads, branch)

	// Authorization continues immediately; interrupt after PR creation succeeded
	// but before its observation can be saved. The same operation must reconcile.
	pr.statusError = errors.New("observation disconnected")
	_, _, err = f.runError("p\n", "task", "run", id)
	require.ErrorIs(t, err, pr.statusError)
	authorized, _ := f.loadFinalTask(id)
	grant := authorized.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase).Consent
	require.NotNil(t, grant)
	assert.NotZero(t, grant.IntentDigest)
	plan := authorized.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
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
			"retained_ref": plan.Input.Code.RetainedRef, "provenance": "reviewed_output",
		},
		"comparison": map[string]any{"relationship": "reviewed", "changes": ""},
		"flow":       "pull-request", "pr_draft": true, "destination": map[string]any{"remote": "origin", "branch": "main", "commit": advanced},
		"operation": "create-pr", "effects": []any{
			"Squash authorized input in the existing task checkout", "Push task branch", "Create pull request",
			"Release obsolete private refs after durable delivery", "Record pull request URL; keep task open",
		},
		"consented": true, "public_commit": pr.repo.originHeads[branch], "delivery_observed_at": nil, "pr_url": nil, "pr_outcome": nil,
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
	f.run("", "task", "run", id)
	final, item := f.loadFinalTask(id)
	assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
	assert.Same(t, created, pr.request)
	assert.Equal(t, grant, final.Work.Workflows[0].Phases[refreshed.Publication.PhaseNumber-1].(*work.PublicationPhase).Consent)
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
	git := &resetFixtureGit{memoryWorktreeRepo: pr.repo, cleanError: stopped}
	f.options.Dependencies.DispatchGit = git
	pr.repo.advanceOriginMain("Default branch after restart")
	_, _, err = f.runError("", "task", "run", id)
	require.ErrorIs(t, err, stopped)
	require.Len(t, git.applies, 1)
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

func TestIntegrationWorkflowPublicationPromptRequiresFreshInputWithRedirectedOutput(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout, pr := f.withCapturedPRInput()
	direct := &memoryDirectGit{memoryWorktreeRepo: pr.repo}
	f.options.Dependencies.DirectPublicationGit = direct
	f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
	f.options.Dependencies.Terminal.OutputIsTerminal = func(io.Writer) bool { return false }
	f.setConfig("publication", map[string]any{"pr_draft": true})
	_, output := f.run("a\nd\np", "task", "run", taskID)
	for _, fact := range []string{"PUBLICATION", "publication-decision (manual)", "PUBLICATION COMMIT", aCompletion().CommitSubject, "FLOW", "DESTINATION", "EFFECTS", "PR MODE", "ready for review", "d=change draft/ready", "Publication decision [p=publish (Enter), i=flow, q=pause"} {
		assert.Contains(t, output, fact)
	}
	assert.NotContains(t, output, "\x1b")
	paused := inspectTaskRunWorkflow(t, f, taskID)
	require.NotNil(t, paused.Pending, "an unterminated answer at EOF is not consent")
	assert.False(t, *paused.Publication.PRDraft, "explicit ready selection overrides global draft default")
	assert.Nil(t, pr.request)
	assert.NotContains(t, pr.repo.originHeads, checkout.branch)
	assert.Equal(t, checkout.initial, pr.repo.originHeads["main"])

	_, output = f.run("i\ndirect-merge\nq\n", "task", "run", taskID)
	assert.Contains(t, output, "Push destination")
	// The last displayed decision belongs to direct merge, which has no PR mode editor.
	require.Contains(t, output, "Publication decision")
	directPrompt := output[strings.LastIndex(output, "Publication decision"):]
	assert.Contains(t, directPrompt, "p=publish (Enter)")
	assert.NotContains(t, directPrompt, "draft")
	changed := inspectTaskRunWorkflow(t, f, taskID)
	require.NotNil(t, changed.Pending)
	assert.Equal(t, "direct-merge", changed.Publication.Flow)
	assert.NotEqual(t, paused.Pending.ID, changed.Pending.ID)
	assert.Nil(t, pr.request)
	assert.NotContains(t, pr.repo.originHeads, checkout.branch)
	assert.Equal(t, checkout.initial, pr.repo.originHeads["main"])

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	command := cli.NewRootCommandWithOptions(f.options)
	command.SetIn(strings.NewReader("\n"))
	command.SetOut(io.Discard)
	command.SetErr(&publicationConsentMutation{Writer: io.Discard, trigger: "Publication decision [", mutate: cancel})
	command.SetArgs([]string{"task", "run", taskID})
	require.ErrorIs(t, command.ExecuteContext(ctx), context.Canceled)
	canceled := inspectTaskRunWorkflow(t, f, taskID)
	require.NotNil(t, canceled.Pending)
	assert.Equal(t, changed.Pending.ID, canceled.Pending.ID)
	assert.False(t, canceled.Publication.Consented)
	assert.Equal(t, checkout.initial, pr.repo.originHeads["main"])

	f.withWorktreeCleanup(pr.repo)
	var diagnostics bytes.Buffer
	err := f.runWithWriters("\n", unavailableOutput{}, &diagnostics, "task", "run", taskID)
	require.ErrorContains(t, err, "output unavailable")
	accepted := inspectTaskRunWorkflow(t, f, taskID)
	assert.Nil(t, accepted.Pending)
	assert.True(t, accepted.Publication.Consented)
	final, item := f.loadFinalTask(taskID)
	assert.Equal(t, taskmodel.StatusClosed, item.Status, "failed result output cannot undo closure")
	assert.NotNil(t, taskstate.FinalizationFacts(final).ClosedAt)
	assert.NotContains(t, pr.repo.worktrees, checkout.dir, "result output cannot block cleanup")
	assert.NotNil(t, taskstate.FinalizationFacts(final).PushedAt, "failed result output cannot erase verified delivery")
	assert.Equal(t, checkout.head, pr.repo.originHeads["main"])
	assert.Equal(t, checkout.head, taskstate.FinalizationFacts(final).MergeCommit)
	assert.Nil(t, pr.request)
}

func TestIntegrationWorkflowNoninteractiveDecisionsRetainWorkAndResumeWithoutReplay(t *testing.T) {
	for _, boundary := range []string{"manual assessment", "manual command", "findings", "follow-up selection", "publication"} {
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
				input = "a\np\n"
			case "manual command":
				command := script.check("inspection", checkResult{})
				steps = append(steps, map[string]any{"kind": "manual", "name": "assessment", "command": command})
				input = "y\na\np\n"
			case "findings":
				command := script.check("blocker", checkResult{code: 7})
				steps = append(steps, map[string]any{"kind": "check", "name": "blocker", "command": command})
				input = "w\nAccepted risk\np\n"
			case "follow-up selection":
				f.reviewers(semanticAgentOutcome{findings: []taskstate.ReviewFinding{{Type: taskstate.FindingTypeSeparateTask, Title: "Follow up", Description: "Retain this proposal", TaskProposal: taskstate.ReviewTaskProposal{Title: "Separate improvement", Description: "Improve it later", AcceptanceCriteria: "Verified separately"}}}})
				steps = append(steps, map[string]any{"kind": "agent_review", "name": "reviewer"})
				input = "n\np\n"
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
			require.ErrorIs(t, err, review.ErrInteractionRequired)
			require.ErrorContains(t, err, "orpheus task run "+taskID)
			require.ErrorContains(t, err, "interactive terminal")
			assert.Zero(t, piped.reads, "piped answers must never be read as operator decisions")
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
			if boundary == "follow-up selection" {
				assert.Len(t, f.agent.launches, 2)
				assert.Equal(t, before.Reviews[0].Findings, final.Reviews[0].Findings)
			}
		})
	}
}

type countedDecisionInput struct {
	io.Reader
	reads int
}

func (r *countedDecisionInput) Read(p []byte) (int, error) {
	r.reads++
	return r.Reader.Read(p)
}

func TestIntegrationWorkflowPublicationOperatorInputRequiresExplicitPublish(t *testing.T) {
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
					f.run("a\n", "task", "run", id)
					before, _ := f.loadFinalTask(id)
					require.Len(t, before.Reviews, 1)
					reviewed := inspectTaskRunWorkflow(t, f, id)
					reviewedCommit := checkout.head
					assert.Equal(t, reviewedCommit, reviewed.Revision.Code.Commit)
					content := "operator " + kind + " output\n"
					relation := "amended or rewritten history"
					if kind == "added" {
						relation = "additional commits after review"
					}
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
					_, notice := f.run("\np\n", "task", "run", id)
					for _, fact := range []string{"NOTICE", reviewedCommit, actual, relation, "review gap", "Publication decision [p=publish, i=flow, q=pause"} {
						assert.Contains(t, notice, fact)
					}
					assert.NotContains(t, notice, "(Enter)")
					assert.NotContains(t, notice, "d=destination")
					pending := inspectTaskRunWorkflow(t, f, id)
					require.NotNil(t, pending.Pending)
					assert.False(t, pending.Publication.Consented, "blank input does not accept a review gap")
					assert.Equal(t, "operator_selected", pending.Publication.Input.Provenance)
					assert.Equal(t, actual, pending.Publication.Input.Code.Commit)
					assert.Equal(t, actualTree, pending.Publication.Input.Code.Tree)
					assert.NotEqual(t, reviewedCommit, pending.Publication.Input.Code.Commit)
					if kind == "amended" {
						assert.Equal(t, reviewed.Revision.Code.Tree, actualTree, "an identity-only change still needs consent")
						assert.Contains(t, notice, "No tree differences; commit identity changed.")
					}
					assert.Equal(t, "main", pending.Publication.Destination.Branch)
					assert.Equal(t, reviewed.Publication.Review, pending.Publication.Review)
					assert.Nil(t, pr.request)
					assert.NotContains(t, pr.repo.originHeads, checkout.branch)
					assert.Equal(t, checkout.initial, pr.repo.originHeads["main"])
					if flow == "direct-merge" && repoRoot && kind == "rewritten" {
						direct.pushError = errors.New("destination disconnected")
						_, _, err := f.runError("p\n", "task", "run", id)
						require.ErrorIs(t, err, direct.pushError)
						accepted, _ := f.loadFinalTask(id)
						grant := *accepted.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase).Consent
						direct.pushError = nil
						f.run("", "task", "run", id)
						recovered, _ := f.loadFinalTask(id)
						assert.Equal(t, grant, *recovered.Work.Workflows[0].Phases[pending.Publication.PhaseNumber-1].(*work.PublicationPhase).Consent)
					} else {
						f.run("p\n", "task", "run", id)
					}
					final, item := f.loadFinalTask(id)
					assert.Equal(t, before.Reviews, final.Reviews, "operator input must not replay or fabricate review")
					assert.Equal(t, before.Runs, final.Runs, "operator commits must not manufacture an agent effort or completion")
					plan := final.Work.Workflows[0].Phases[pending.Publication.PhaseNumber-1].(*work.PublicationPhase)
					require.NotNil(t, plan.Consent)
					assert.Equal(t, actual, plan.Input.Code.Commit)
					assert.Equal(t, reviewedCommit, final.Runs[0].Completion.Commit)
					public := taskstate.FinalizationFacts(final).Commit
					assert.NotEqual(t, actual, public)
					if flow == "pull-request" {
						assert.Equal(t, taskmodel.StatusInProgress, item.Status)
						assert.Equal(t, public, pr.repo.originHeads[before.GitFacts.Branch])
						assert.Equal(t, "main", pr.request.BaseBranch)
						require.IsType(t, &work.PullRequestDelivery{}, plan.Delivery)
						assert.Equal(t, actualTree, plan.Operation.Public.Tree)
						assert.Equal(t, actualTree, memoryTreeID(checkout.filesAt(pr.repo.originHeads[before.GitFacts.Branch])))
					} else {
						assert.Equal(t, taskmodel.StatusClosed, item.Status)
						assert.Equal(t, public, pr.repo.originHeads["main"])
						require.IsType(t, &work.DirectDelivery{}, plan.Delivery)
						assert.Equal(t, actualTree, plan.Integration.Result.Tree)
						assert.Equal(t, actualTree, memoryTreeID(checkout.filesAt(pr.repo.originHeads["main"])))
						assert.Nil(t, pr.request)
					}
				})
			}
		}
	}
}

func TestIntegrationWorkflowPublicationInputChangingBetweenConsentAndDeliveryNeedsNewDecision(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout, pr := f.withCapturedPRInput()
	reviewed := checkout.head
	var moved string
	var diagnostics bytes.Buffer
	writer := &publicationConsentMutation{Writer: &diagnostics, mutate: func() {
		checkout.write("operator.txt", "operator race output\n")
		moved = f.commitOperatorChanges(checkout, "Operator change between consent and delivery")
	}}
	err := f.runWithWriters("a\np\n", io.Discard, writer, "task", "run", taskID)
	require.ErrorIs(t, err, revisions.ErrCheckoutIdentityMismatch)
	require.NotEmpty(t, moved)
	assert.Nil(t, pr.request)
	assert.NotContains(t, pr.repo.originHeads, checkout.branch)
	accepted, _ := f.loadFinalTask(taskID)
	old := accepted.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
	require.NotNil(t, old.Consent)
	assert.Equal(t, reviewed, old.Input.Code.Commit)
	f.run("q\n", "task", "run", taskID)
	pending := inspectTaskRunWorkflow(t, f, taskID)
	require.NotNil(t, pending.Pending)
	assert.Equal(t, moved, pending.Publication.Input.Code.Commit)
	assert.False(t, pending.Publication.Consented)
	retained, _ := f.loadFinalTask(taskID)
	assert.Equal(t, old, retained.Work.Workflows[0].Phases[len(accepted.Work.Workflows[0].Phases)-1])
	f.run("p\n", "task", "run", taskID)
	final, item := f.loadFinalTask(taskID)
	assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
	public := pr.repo.originHeads[checkout.branch]
	assert.Equal(t, checkout.head, public)
	assert.Equal(t, checkout.filesAt(moved), checkout.filesAt(public))
	assert.Len(t, final.Reviews, 1)
	assert.Len(t, final.Runs, 1)
}

type publicationConsentMutation struct {
	trigger string
	io.Writer
	mutate func()
}

func (w *publicationConsentMutation) Write(p []byte) (int, error) {
	trigger := w.trigger
	if trigger == "" {
		trigger = "Recorded for this unchanged plan"
	}
	if w.mutate != nil && strings.Contains(string(p), trigger) {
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
			f.run("a\n", "task", "run", id)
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
			_, _, err := f.runError("p\n", "task", "run", id)
			if remoteChange == "branch exists" {
				require.ErrorContains(t, err, "unexpected public head")
				assert.Equal(t, "unexpected-remote", pr.repo.originHeads[checkout.branch])
				assert.Equal(t, reviewed, checkout.head)
				assert.Nil(t, pr.request)
			} else {
				require.ErrorContains(t, err, "without this operation's creation intent")
				saved, _ := f.loadFinalTask(id)
				p := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				assert.Nil(t, p.Operation.PRCreationStartedAt)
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

func TestIntegrationWorkflowPackagingTreeChangesRequireActualInputAndRenewedConsent(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, checkout, pr := f.withCapturedPRInput()
	f.run("a\n", "task", "run", id)
	git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
	git.hook = func(w *memoryWorktree) error {
		w.write("hook.txt", "actual hook output\n")
		w.stageWorkingFiles()
		return nil
	}
	_, _, err := f.runError("p\n", "task", "run", id)
	require.ErrorContains(t, err, "packaging changed authorized tree")
	saved, _ := f.loadFinalTask(id)
	p := saved.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
	hookCommit := checkout.head
	assert.Equal(t, memoryTreeID(map[string]string{"filters.conf": "alpha\n", "hook.txt": "actual hook output\n"}), p.Operation.Public.Tree)
	assert.Equal(t, p.Operation.Public.Commit, hookCommit)
	assert.Nil(t, p.Delivery)
	assert.NotContains(t, pr.repo.originHeads, checkout.branch)
	assert.Nil(t, pr.request)
	grant := *p.Consent
	git.hook = nil
	f.run("q\n", "task", "run", id)
	pending := inspectTaskRunWorkflow(t, f, id)
	require.NotNil(t, pending.Pending)
	assert.Equal(t, hookCommit, pending.Publication.Input.Code.Commit)
	assert.Equal(t, "operator_selected", pending.Publication.Input.Provenance)
	f.run("p\n", "task", "run", id)
	final, _ := f.loadFinalTask(id)
	assert.Equal(t, grant, *final.Work.Workflows[0].Phases[3].(*work.PublicationPhase).Consent)
	assert.Len(t, final.Reviews, 1)
	assert.Contains(t, pr.request.Body, "not reported as reviewed")
	assert.Equal(t, checkout.filesAt(hookCommit), checkout.filesAt(pr.repo.originHeads[checkout.branch]))
}

func TestIntegrationWorkflowInPlacePublicationOrdersPersistenceRecoveryAndPrivateRefRelease(t *testing.T) {
	for _, failure := range []string{"intent save", "packaging", "public commit save", "lost push response", "lost PR creation response", "delivery save", "private ref cleanup", "cleanup record save", "source metadata write"} {
		t.Run(failure, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, checkout, pr := f.withCapturedPRInput()
			git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
			f.run("a\n", "task", "run", id)
			initial, _ := f.loadFinalTask(id)
			reviewed := checkout.head
			retained := initial.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase).Input.Code.RetainedRef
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
			if failure == "packaging" {
				git.hook = func(*memoryWorktree) error { return errors.New("ordinary commit failed") }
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
				if failure == "intent save" && p.Operation != nil && p.Operation.Public == nil {
					return persistenceFailure
				}
				if failure == "public commit save" && p.Operation != nil && p.Operation.Public != nil && p.Delivery == nil {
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
				require.NotNil(t, p.Operation, "intent must be durable before branch rewriting")
				assert.Nil(t, p.Operation.Public)
				assert.Equal(t, p.Input.Code.Commit, checkout.refs[p.Operation.Ref+"/input"])
			}
			git.beforePush = func() {
				persisted, _ := f.loadFinalTask(id)
				p := persisted.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				require.NotNil(t, p.Operation.Public, "public commit must be durable before push")
				assert.Equal(t, checkout.head, p.Operation.Public.Commit)
				assert.Nil(t, p.Delivery)
				assert.Nil(t, p.PrivateRefsReleasedAt)
				assert.Contains(t, checkout.refs, p.Operation.Ref+"/input")
			}
			pr.beforeCreate = func() {
				persisted, _ := f.loadFinalTask(id)
				p := persisted.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				require.NotNil(t, p.Operation.Public)
				require.NotNil(t, p.Operation.PRCreationStartedAt, "creation intent must be durable before the provider write")
			}
			git.beforeRelease = func() {
				releases++
				persisted, _ := f.loadFinalTask(id)
				p := persisted.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
				require.NotNil(t, p.Delivery, "verified delivery must be durable before private ref deletion")
				require.NotNil(t, p.Consent)
			}
			_, _, err := f.runError("p\n", "task", "run", id)
			require.Error(t, err)
			interrupted, _ := f.loadFinalTask(id)
			p := interrupted.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
			require.NotNil(t, p.Consent)
			grant := *p.Consent
			if p.Operation != nil && p.Operation.Public != nil {
				public = p.Operation.Public.Commit
			}
			_, item := f.loadFinalTask(id)
			if failure == "source metadata write" {
				require.ErrorIs(t, err, sourceFault)
				require.NotNil(t, p.Delivery)
				require.NotNil(t, p.PrivateRefsReleasedAt)
				assert.Empty(t, item.OrpheusMetadata().PRURL)
			} else {
				assert.Nil(t, p.PrivateRefsReleasedAt)
				if failure == "cleanup record save" {
					assert.NotNil(t, p.Delivery)
				} else {
					assert.Contains(t, checkout.refs, retained, "incomplete delivery must not release private history")
				}
			}
			if failure == "lost push response" {
				require.ErrorIs(t, err, git.observeError)
				assert.Equal(t, public, pr.repo.originHeads[branch])
				assert.Nil(t, pr.request)
				assert.Nil(t, p.Delivery)
			}
			if failure == "lost PR creation response" {
				require.ErrorIs(t, err, pr.createError)
				require.NotNil(t, pr.request)
				assert.Nil(t, p.Delivery)
			}
			if failure == "intent save" {
				assert.Equal(t, reviewed, checkout.head)
				assert.Zero(t, packages)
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
			requiresRecovery := failure == "packaging" || failure == "public commit save"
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
				_, notice := f.run("m\n", "task", "run", id)
				assert.Contains(t, notice, "Saved input: "+reviewed)
				assert.Contains(t, notice, "Tracked changes and these untracked paths will be discarded")
				assert.Contains(t, notice, "?? notes.txt")
				assert.Equal(t, beforeHead, checkout.head)
				assert.Equal(t, beforeContents, checkout.files["filters.conf"])
				f.run("r", "task", "run", id)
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
				f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
				assert.Equal(t, "untracked during recovery\n", checkout.files["notes.txt"], "only confirmed restoration may discard the file")
				f.run("r\n", "task", "run", id)
				assert.NotContains(t, checkout.files, "notes.txt")
			} else {
				f.run("", "task", "run", id)
			}
			final, item := f.loadFinalTask(id)
			assert.IsType(t, &work.ExternalReviewPhase{}, final.Work.ActiveWorkflow().LastPhase())
			assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
			delivered := final.Work.Workflows[0].Phases[3].(*work.PublicationPhase)
			require.NotNil(t, delivered.Delivery)
			require.NotNil(t, delivered.PrivateRefsReleasedAt)
			assert.Equal(t, grant, *delivered.Consent)
			assert.Equal(t, reviewed, delivered.Input.Code.Commit)
			if public != "" {
				assert.Equal(t, public, checkout.head)
			}
			public = checkout.head
			assert.Equal(t, checkout.head, pr.repo.originHeads[branch])
			assert.Equal(t, initial.Runs, final.Runs)
			assert.Equal(t, initial.Reviews, final.Reviews)
			assert.NotNil(t, pr.request)
			expectedPackages := 1
			if requiresRecovery {
				expectedPackages = 2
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
	metadataError                                error
	closeError, afterCloseError, closedReadError error
	beforeClose                                  func()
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
	item, err := b.memoryTaskBackend.Get(ctx, id)
	if err == nil && item.Status == taskmodel.StatusClosed && b.closedReadError != nil {
		return taskmodel.Task{}, b.closedReadError
	}
	return item, err
}

func (b publicationSourceFault) SetPRURL(ctx context.Context, id, url string) error {
	if b.metadataError != nil {
		return b.metadataError
	}
	return b.memoryTaskBackend.SetPRURL(ctx, id, url)
}
