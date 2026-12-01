//go:build integration

package cli_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/pullrequest"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowReviewApprovalRequiresConsentBeforeVerifiedPRDelivery(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"filters.conf": "all\n"})
	completion := aCompletion()
	completion.PublicationCommitSubject = "feat: validated task filters"
	completion.PublicationCommitBody = "Cumulative public change rationale.\n"
	f.implementerEditsAndHandsOff(repo, func(checkout *memoryWorktree) { checkout.write("filters.conf", "alpha\n") })
	f.agent.outcomes[0].completion = &completion
	checkout := f.captureImplementationBeforeReview(taskID, repo)
	pr := f.withPRDelivery(repo)
	f.withWorktreeCleanup(repo)
	branch := "orpheus/" + taskID
	reviewedCommit := checkout.head

	reviewOutput, _ := f.run("a\n", "task", "run", taskID)

	assert.Contains(t, reviewOutput, "publication awaits explicit authorization")
	pending := inspectTaskRunWorkflow(t, f, taskID)
	require.NotNil(t, pending.Pending)
	assert.Equal(t, "publication_consent", pending.Pending.Kind)
	before, item := f.loadFinalTask(taskID)
	assertUnconsentedPublication(t, before)
	assert.Empty(t, item.OrpheusMetadata().PRURL)
	assert.Equal(t, reviewedCommit, checkout.head)
	assert.NotContains(t, repo.originHeads, branch)
	assert.Nil(t, pr.request)

	output, _ := f.run("p\n", "task", "run", taskID)

	assert.Contains(t, output, "Published "+taskID)
	assert.Contains(t, output, "authorized input "+reviewedCommit)
	assert.Contains(t, output, "pushed "+branch)
	assert.Contains(t, output, "observed PR "+fixturePRURL)
	assert.Contains(t, output, "Backend task remains open for PR review")
	public := repo.originHeads[branch]
	require.NotEmpty(t, public)
	assert.NotEqual(t, reviewedCommit, public, "public history uses the authored public message")
	assert.Equal(t, public, checkout.head)
	assert.Equal(t, checkout.initial, repo.commits[public].parent)
	assert.Equal(t, map[string]string{"filters.conf": "alpha\n"}, checkout.filesAt(public))
	assert.Equal(t, "feat: validated task filters\n\nCumulative public change rationale.\n", repo.commits[public].message)
	assert.Equal(t, checkout.initial, repo.originHeads["main"], "PR delivery leaves the destination branch alone")

	require.NotNil(t, pr.request)
	assert.Equal(t, pullrequest.StateOpen, pr.state)
	assert.Positive(t, pr.statusReads, "creation alone is not verified delivery")
	assert.Equal(t, taskWorkflowRepoRoot, pr.request.RepositoryPath)
	assert.Equal(t, branch, pr.request.HeadBranch)
	assert.Equal(t, "main", pr.request.BaseBranch)
	assert.Equal(t, "feat: validated task filters", pr.request.Title)
	assert.Contains(t, pr.request.Body, "## Search filters\n\nUsers can limit results to one repository.")
	assert.Contains(t, pr.request.Body, "## Review process")
	for _, unwanted := range []string{"Cumulative public change rationale.", "Created by Orpheus.", "Ready for sync", taskID + ":"} {
		assert.NotContains(t, pr.request.Body, unwanted)
	}
	state, item := f.loadFinalTask(taskID)
	assert.Equal(t, taskmodel.StatusInProgress, item.Status)
	assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
	assert.Contains(t, repo.worktrees, checkout.dir, "PR delivery does not clean up the worktree")
	require.Len(t, state.Runs, 1)
	assert.Equal(t, reviewedCommit, state.Runs[0].Completion.Commit)
	assert.Equal(t, before.Reviews, state.Reviews)
	active := state.Work.ActiveWorkflow()
	external, ok := active.LastPhase().(*work.ExternalReviewPhase)
	require.True(t, ok, "verified delivery hands off to external review")
	plan := active.Phases[external.Publication.Phase].(*work.PublicationPhase)
	require.NotNil(t, plan.Consent)
	require.NotNil(t, plan.Operation)
	require.NotNil(t, plan.Operation.Public)
	assert.Equal(t, reviewedCommit, plan.Input.Code.Commit)
	assert.Equal(t, public, plan.Operation.Public.Commit)
	receipt, ok := plan.Delivery.(*work.PullRequestDelivery)
	require.True(t, ok)
	assert.Equal(t, fixturePRURL, receipt.PullRequest.URL)
}
