//go:build workflow

package cli_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowReviewApprovalContinuesToVerifiedPRDelivery(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID := f.withOpenTask()
	f.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		return progressionOnlyTaskBackend{
			ReadBackend:     f.backend,
			DispatchMutator: f.backend,
			PRURLMutator:    f.backend,
		}, nil
	}
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"filters.conf": "all\n"})
	completion := aCompletion()
	completion.PublicationCommitSubject = "feat: validated task filters"
	completion.PublicationCommitBody = "Cumulative public change rationale.\n"
	f.implementerEditsAndHandsOff(repo, func(checkout *memoryWorktree) { checkout.write("filters.conf", "alpha\n") })
	f.agent.outcomes[0].completion = &completion
	f.mustExecute("repo", "config", "set", "alpha", "integration-flow", "direct-merge")
	f.mustExecute("repo", "config", "set", "alpha", "pr-draft", "true")
	checkout := f.captureImplementationBeforeReview(taskID, repo, "--integration-flow=pull-request")
	f.mustExecute("task", "config", taskID, "--pr-draft=false")
	pr := f.withPRDelivery(repo)
	f.withWorktreeCleanup(repo)
	branch := "orpheus/" + taskID
	reviewedCommit := checkout.head

	output, stderr := f.run("a\n", "task", "run", taskID)
	assert.Empty(t, output)
	assert.NotContains(t, stderr, "Publication decision")
	public := repo.originHeads[branch]
	require.NotEmpty(t, public)
	assert.NotEqual(t, reviewedCommit, public, "public history uses the authored public message")
	assert.Equal(t, public, checkout.head)
	assert.Equal(t, checkout.initial, repo.commits[public].parent)
	assert.Equal(t, map[string]string{"filters.conf": "alpha\n"}, checkout.filesAt(public))
	assert.Equal(t, "feat: validated task filters\n\nCumulative public change rationale.\n", repo.commits[public].message)
	assert.Equal(t, checkout.initial, repo.originHeads["main"], "PR delivery leaves the destination branch alone")
	assert.Contains(t, stderr, strings.Join([]string{
		"  ✓ Squashed changes into public commit " + public[:7],
		"  ✓ Pushed " + branch,
		"  ✓ Created PR " + fixturePRURL,
		"  ✓ Linked PR to task",
		"",
		"◆ EXTERNAL REVIEW",
		"  Awaiting external review",
	}, "\n")+"\n")
	headingIdx := strings.Index(stderr, "◆ EXTERNAL REVIEW\n")
	require.NotEqual(t, -1, headingIdx)
	afterHeading := stderr[headingIdx:]
	assert.Equal(t, "◆ EXTERNAL REVIEW\n  Awaiting external review\n", strings.TrimRight(afterHeading, "\n")+"\n", "initial External Review handoff must show only Awaiting external review beneath the heading")
	assert.NotContains(t, stderr, "PR still open")
	assert.NotContains(t, stderr, "Confirmed remote branch")
	assert.NotContains(t, stderr, "Recovered PR")
	assert.NotContains(t, stderr, "Confirmed PR link")
	assert.NotContains(t, stderr, "Verified remote")
	assert.NotContains(t, stderr, "Closed task")

	require.NotNil(t, pr.request)
	assert.False(t, pr.request.Draft, "explicit task false overrides repository true")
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
	assert.Len(t, state.Reviews, 1)
	active := state.Work.ActiveWorkflow()
	external, ok := active.LastPhase().(*work.ExternalReviewPhase)
	require.True(t, ok, "verified delivery hands off to external review")
	plan := active.Phases[external.Publication.Phase].(*work.PublicationPhase)
	require.NotNil(t, plan.Packaging)
	require.NotNil(t, plan.Packaging.Public)
	assert.Equal(t, reviewedCommit, plan.Input.Commit)
	assert.Equal(t, public, plan.Packaging.Public.Commit)
	receipt, ok := plan.Delivery.(*work.PullRequestDelivery)
	require.True(t, ok)
	assert.Equal(t, fixturePRURL, receipt.PullRequest.URL)
}

func TestIntegrationWorkflowPRDeliveryPartialFailuresPreserveVerifiedFactsAndRetryCleanly(t *testing.T) {
	t.Run("post-push observation failure does not claim fresh push and retry confirms remote match", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, pr := f.withCapturedPRInput()
		git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
		observeErr := errors.New("post-push remote observation failed")
		git.afterPush = func(string, string) { git.observeError = observeErr }

		_, firstStderr, err := f.runError("a\n", "task", "run", id)
		require.ErrorIs(t, err, observeErr)
		public := checkout.head
		assert.Contains(t, firstStderr, "  ✓ Squashed changes into public commit "+public[:7]+"\n")
		assert.NotContains(t, firstStderr, "Pushed "+checkout.branch)
		assert.NotContains(t, firstStderr, "Confirmed remote branch")
		assert.NotContains(t, firstStderr, "Created PR")
		assert.Nil(t, pr.request)
		assert.Equal(t, public, git.originHeads[checkout.branch])
		assert.NotContains(t, git.refs, "refs/remotes/origin/"+checkout.branch)
		assertPRDeliveryPending(t, f, id, checkout)

		git.afterPush = nil
		git.observeError = nil
		_, retryStderr := f.run("", "task", "run", id)
		assert.Contains(t, retryStderr, "  Public commit: "+public[:7]+"\n")
		assert.Contains(t, retryStderr, strings.Join([]string{
			"  ✓ Confirmed remote branch " + checkout.branch,
			"  ✓ Created PR " + fixturePRURL,
			"  ✓ Linked PR to task",
		}, "\n")+"\n")
		assert.NotContains(t, retryStderr, "Squashed changes into public commit")
		assert.NotContains(t, retryStderr, "  ✓ Pushed "+checkout.branch)
		assert.NotContains(t, retryStderr, "Recovered PR")
		assert.Equal(t, public, git.refs["refs/remotes/origin/"+checkout.branch])
		assertPRDeliveryCompleted(t, f, id, public)
	})

	t.Run("post-push mismatched remote commit does not claim fresh push", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, pr := f.withCapturedPRInput()
		git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
		git.afterPush = func(branch, _ string) {
			git.originHeads[branch] = checkout.initial
		}

		_, firstStderr, err := f.runError("a\n", "task", "run", id)
		require.ErrorContains(t, err, "public head changed before upstream setup")
		public := checkout.head
		assert.Contains(t, firstStderr, "  ✓ Squashed changes into public commit "+public[:7]+"\n")
		assert.NotContains(t, firstStderr, "Pushed "+checkout.branch)
		assert.NotContains(t, firstStderr, "Confirmed remote branch")
		assert.NotContains(t, firstStderr, "Created PR")
		assert.Nil(t, pr.request)
		assert.NotContains(t, git.refs, "refs/remotes/origin/"+checkout.branch)
		assertPRDeliveryPending(t, f, id, checkout)
	})

	t.Run("tracking failure preserves verified fresh push and retry confirms remote match", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, pr := f.withCapturedPRInput()
		git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
		trackErr := errors.New("upstream tracking failed")
		git.trackError = trackErr

		_, firstStderr, err := f.runError("a\n", "task", "run", id)
		require.ErrorIs(t, err, trackErr)
		public := checkout.head
		assert.Contains(t, firstStderr, strings.Join([]string{
			"  ✓ Squashed changes into public commit " + public[:7],
			"  ✓ Pushed " + checkout.branch,
		}, "\n")+"\n")
		assert.NotContains(t, firstStderr, "Confirmed remote branch")
		assert.NotContains(t, firstStderr, "Created PR")
		assert.Nil(t, pr.request)
		assert.Equal(t, public, git.originHeads[checkout.branch])
		assert.NotContains(t, git.refs, "refs/remotes/origin/"+checkout.branch)
		assertPRDeliveryPending(t, f, id, checkout)

		git.trackError = nil
		_, retryStderr := f.run("", "task", "run", id)
		assert.Contains(t, retryStderr, "  Public commit: "+public[:7]+"\n")
		assert.Contains(t, retryStderr, strings.Join([]string{
			"  ✓ Confirmed remote branch " + checkout.branch,
			"  ✓ Created PR " + fixturePRURL,
			"  ✓ Linked PR to task",
		}, "\n")+"\n")
		assert.NotContains(t, retryStderr, "Squashed changes into public commit")
		assert.NotContains(t, retryStderr, "  ✓ Pushed "+checkout.branch)
		assert.NotContains(t, retryStderr, "Recovered PR")
		assert.Equal(t, public, git.refs["refs/remotes/origin/"+checkout.branch])
		assertPRDeliveryCompleted(t, f, id, public)
	})

	t.Run("content verification incomplete after create preserves created URL and retry recovers", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, pr := f.withCapturedPRInput()
		updateErr := errors.New("hosted PR content update failed")
		pr.afterCreate = func(req *pullrequest.CreateRequest) {
			req.Body = "provider-altered body"
		}
		pr.updateError = updateErr

		_, firstStderr, err := f.runError("a\n", "task", "run", id)
		require.ErrorIs(t, err, updateErr)
		public := checkout.head
		created := pr.request
		require.NotNil(t, created)
		assert.Equal(t, "provider-altered body", created.Body)
		assert.Contains(t, firstStderr, "  ✓ Pushed "+checkout.branch+"\n")
		assert.Contains(t, firstStderr, strings.Join([]string{
			"  ! PR created: " + fixturePRURL + " · content verification incomplete",
			"    Retry with: orpheus task run " + id,
		}, "\n")+"\n")
		assert.NotContains(t, firstStderr, "  ✓ Created PR "+fixturePRURL)
		assert.NotContains(t, firstStderr, "Linked PR to task")
		assertPRDeliveryPending(t, f, id, checkout)

		pr.afterCreate = nil
		pr.updateError = nil
		_, retryStderr := f.run("", "task", "run", id)
		assert.Same(t, created, pr.request)
		assert.Contains(t, pr.request.Body, "## Search filters")
		assert.Contains(t, retryStderr, strings.Join([]string{
			"  ✓ Confirmed remote branch " + checkout.branch,
			"  ✓ Recovered PR " + fixturePRURL,
			"  ✓ Linked PR to task",
		}, "\n")+"\n")
		assert.NotContains(t, retryStderr, "  ✓ Pushed "+checkout.branch)
		assert.NotContains(t, retryStderr, "  ✓ Created PR "+fixturePRURL)
		assertPRDeliveryCompleted(t, f, id, public)
	})

	t.Run("final PR verification incomplete after create preserves created URL and retry recovers", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, pr := f.withCapturedPRInput()
		finalVerifyErr := errors.New("final PR verification failed")
		// ensurePublicationContent and final verifyPublicationPR perform consecutive
		// identical StatusByURL reads with no intervening mutation when content matches.
		faultPR := &finalPRVerificationFault{memoryHostedPR: pr, failOnRead: 3, err: finalVerifyErr}
		f.options.Dependencies.PRProvider = faultPR

		_, firstStderr, err := f.runError("a\n", "task", "run", id)
		require.ErrorIs(t, err, finalVerifyErr)
		public := checkout.head
		created := pr.request
		require.NotNil(t, created)
		assert.Contains(t, firstStderr, "  ✓ Pushed "+checkout.branch+"\n")
		assert.Contains(t, firstStderr, strings.Join([]string{
			"  ! PR created: " + fixturePRURL + " · final PR verification incomplete",
			"    Retry with: orpheus task run " + id,
		}, "\n")+"\n")
		assert.NotContains(t, firstStderr, "  ✓ Created PR "+fixturePRURL)
		assert.NotContains(t, firstStderr, "Linked PR to task")
		assertPRDeliveryPending(t, f, id, checkout)

		f.options.Dependencies.PRProvider = pr
		_, retryStderr := f.run("", "task", "run", id)
		assert.Same(t, created, pr.request)
		assert.Contains(t, retryStderr, strings.Join([]string{
			"  ✓ Confirmed remote branch " + checkout.branch,
			"  ✓ Recovered PR " + fixturePRURL,
			"  ✓ Linked PR to task",
		}, "\n")+"\n")
		assert.NotContains(t, retryStderr, "  ✓ Pushed "+checkout.branch)
		assert.NotContains(t, retryStderr, "  ✓ Created PR "+fixturePRURL)
		assertPRDeliveryCompleted(t, f, id, public)
	})

	t.Run("remote branch verification incomplete after create preserves created URL and retry recovers", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, pr := f.withCapturedPRInput()
		git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
		branchVerifyErr := errors.New("remote branch verification failed")
		git.observeRemoteFunc = func(branch string) error {
			if branch == checkout.branch && pr.request != nil {
				return branchVerifyErr
			}
			return nil
		}

		_, firstStderr, err := f.runError("a\n", "task", "run", id)
		require.ErrorIs(t, err, branchVerifyErr)
		public := checkout.head
		created := pr.request
		require.NotNil(t, created)
		assert.Contains(t, firstStderr, "  ✓ Pushed "+checkout.branch+"\n")
		assert.Contains(t, firstStderr, strings.Join([]string{
			"  ! PR created: " + fixturePRURL + " · remote branch verification incomplete",
			"    Retry with: orpheus task run " + id,
		}, "\n")+"\n")
		assert.NotContains(t, firstStderr, "  ✓ Created PR "+fixturePRURL)
		assert.NotContains(t, firstStderr, "Linked PR to task")
		assertPRDeliveryPending(t, f, id, checkout)

		git.observeRemoteFunc = nil
		_, retryStderr := f.run("", "task", "run", id)
		assert.Same(t, created, pr.request)
		assert.Contains(t, retryStderr, strings.Join([]string{
			"  ✓ Confirmed remote branch " + checkout.branch,
			"  ✓ Recovered PR " + fixturePRURL,
			"  ✓ Linked PR to task",
		}, "\n")+"\n")
		assert.NotContains(t, retryStderr, "  ✓ Pushed "+checkout.branch)
		assert.NotContains(t, retryStderr, "  ✓ Created PR "+fixturePRURL)
		assertPRDeliveryCompleted(t, f, id, public)
	})

	t.Run("recovered PR content reconciliation failure preserves found URL and retry recovers", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, pr := f.withCapturedPRInput()
		createErr := errors.New("connection dropped after PR create")
		pr.createError = createErr
		_, _, err := f.runError("a\n", "task", "run", id)
		require.ErrorIs(t, err, createErr)
		public := checkout.head
		created := pr.request
		require.NotNil(t, created)
		originalTitle := created.Title
		pr.createError = nil

		// Change title template so ensurePublicationContent must update the recovered PR.
		f.setConfig("publication", map[string]any{"title_template": "Updated {{summary}}"})
		updateErr := errors.New("PR update rejected")
		pr.updateError = updateErr

		_, secondStderr, err := f.runError("", "task", "run", id)
		require.ErrorIs(t, err, updateErr)
		assert.Equal(t, originalTitle, pr.request.Title)
		assert.Contains(t, secondStderr, "  ✓ Confirmed remote branch "+checkout.branch+"\n")
		assert.Contains(t, secondStderr, strings.Join([]string{
			"  ! PR found: " + fixturePRURL + " · content verification incomplete",
			"    Retry with: orpheus task run " + id,
		}, "\n")+"\n")
		assert.NotContains(t, secondStderr, "  ✓ Recovered PR "+fixturePRURL)
		assert.NotContains(t, secondStderr, "PR created:")
		assertPRDeliveryPending(t, f, id, checkout)

		pr.updateError = nil
		_, thirdStderr := f.run("", "task", "run", id)
		assert.Same(t, created, pr.request)
		assert.Equal(t, "Updated "+aCompletion().CommitSubject, pr.request.Title)
		assert.Contains(t, thirdStderr, strings.Join([]string{
			"  ✓ Confirmed remote branch " + checkout.branch,
			"  ✓ Recovered PR " + fixturePRURL,
			"  ✓ Linked PR to task",
		}, "\n")+"\n")
		assert.NotContains(t, thirdStderr, "  ✓ Pushed "+checkout.branch)
		assert.NotContains(t, thirdStderr, "  ✓ Created PR "+fixturePRURL)
		assertPRDeliveryCompleted(t, f, id, public)
	})

	t.Run("read-back failure after task link write confirms existing match on retry without closing task", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, pr := f.withCapturedPRInput()
		git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
		var pushes, creates int
		git.beforePush = func() { pushes++ }
		pr.beforeCreate = func() { creates++ }
		readBackErr := errors.New("task read-back unavailable")
		var faultErr = readBackErr
		f.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
			return publicationSourceFault{memoryTaskBackend: f.backend, metadataReadError: faultErr}, nil
		}

		_, firstStderr, err := f.runError("a\n", "task", "run", id)
		require.ErrorIs(t, err, readBackErr)
		public := checkout.head
		created := pr.request
		require.NotNil(t, created)
		assert.Equal(t, 1, pushes)
		assert.Equal(t, 1, creates)
		assert.Contains(t, firstStderr, strings.Join([]string{
			"  ✓ Pushed " + checkout.branch,
			"  ✓ Created PR " + fixturePRURL,
			"  ! PR published at " + fixturePRURL + "; task link not confirmed",
			"    Retry with: orpheus task run " + id,
		}, "\n")+"\n")
		assert.NotContains(t, firstStderr, "task link not saved")
		assert.NotContains(t, firstStderr, "Linked PR to task")
		assert.NotContains(t, firstStderr, "Confirmed PR link on task")
		assert.NotContains(t, firstStderr, "Closed task")
		interrupted, item := f.loadFinalTask(id)
		pub, ok := interrupted.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		require.True(t, ok)
		receipt, ok := pub.Delivery.(*work.PullRequestDelivery)
		require.True(t, ok)
		assert.Equal(t, fixturePRURL, receipt.PullRequest.URL)
		assert.NotNil(t, pub.PrivateRefsReleasedAt)
		assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
		assert.Equal(t, taskmodel.StatusInProgress, item.Status)

		faultErr = nil
		_, retryStderr := f.run("", "task", "run", id)
		assert.Equal(t, 1, pushes)
		assert.Equal(t, 1, creates)
		assert.Same(t, created, pr.request)
		assert.Contains(t, retryStderr, "  PR: "+fixturePRURL+"\n")
		assert.Contains(t, retryStderr, "  ✓ Confirmed PR link on task\n")
		assert.NotContains(t, retryStderr, "Linked PR to task")
		assert.NotContains(t, retryStderr, "task link not saved")
		assert.NotContains(t, retryStderr, "task link not confirmed")
		assert.NotContains(t, retryStderr, "Squashed changes into public commit")
		assert.NotContains(t, retryStderr, "Pushed "+checkout.branch)
		assert.NotContains(t, retryStderr, "Confirmed remote branch")
		assert.NotContains(t, retryStderr, "Created PR")
		assert.NotContains(t, retryStderr, "Recovered PR")
		assert.NotContains(t, retryStderr, "Closed task")
		assertPRDeliveryCompleted(t, f, id, public)
	})

	t.Run("conflicting existing PR URL on task refuses overwrite while preserving delivered URL", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, pr := f.withCapturedPRInput()
		git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
		var pushes, creates int
		git.beforePush = func() { pushes++ }
		pr.beforeCreate = func() { creates++ }
		writeErr := errors.New("task backend offline")
		var faultErr = writeErr
		f.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
			return publicationSourceFault{memoryTaskBackend: f.backend, metadataError: faultErr}, nil
		}

		_, firstStderr, err := f.runError("a\n", "task", "run", id)
		require.ErrorIs(t, err, writeErr)
		assert.Contains(t, firstStderr, strings.Join([]string{
			"  ! PR published at " + fixturePRURL + "; task link not confirmed",
			"    Retry with: orpheus task run " + id,
		}, "\n")+"\n")
		assert.NotContains(t, firstStderr, "task link not saved")
		assert.NotContains(t, firstStderr, "Closed task")

		faultErr = nil
		otherPR := "https://github.test/org/alpha/pull/999"
		require.NoError(t, f.backend.SetPRURL(t.Context(), id, otherPR))

		_, conflictStderr, err := f.runError("", "task", "run", id)
		require.ErrorContains(t, err, "different PR")
		assert.Equal(t, 1, pushes)
		assert.Equal(t, 1, creates)
		assert.Contains(t, conflictStderr, "  PR: "+fixturePRURL+"\n")
		assert.Contains(t, conflictStderr, strings.Join([]string{
			"  ! PR published at " + fixturePRURL + "; conflicting task PR metadata",
			"    Next: reconcile task PR metadata, then run orpheus task run " + id,
		}, "\n")+"\n")
		assert.NotContains(t, conflictStderr, "task link not saved")
		assert.NotContains(t, conflictStderr, "task link not confirmed")
		assert.NotContains(t, conflictStderr, "Pushed "+checkout.branch)
		assert.NotContains(t, conflictStderr, "Created PR")
		assert.NotContains(t, conflictStderr, "Linked PR to task")
		assert.NotContains(t, conflictStderr, "Confirmed PR link on task")
		assert.NotContains(t, conflictStderr, "Closed task")
		conflictState, item := f.loadFinalTask(id)
		pub, ok := conflictState.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		require.True(t, ok, "conflicting PR metadata must keep the workflow in Publication")
		receipt, ok := pub.Delivery.(*work.PullRequestDelivery)
		require.True(t, ok)
		assert.Equal(t, fixturePRURL, receipt.PullRequest.URL)
		assert.NotNil(t, pub.PrivateRefsReleasedAt)
		assert.Equal(t, otherPR, item.OrpheusMetadata().PRURL)
		assert.Equal(t, taskmodel.StatusInProgress, item.Status)
	})

	t.Run("failed PR binding save does not claim awaiting external review", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, pr := f.withCapturedPRInput()
		saveErr := errors.New("external review entry save failed")
		f.rejectWorkWrite(id, saveErr, func(w *work.Workflow) bool {
			_, ok := w.LastPhase().(*work.ExternalReviewPhase)
			return ok
		})

		_, firstStderr, err := f.runError("a\n", "task", "run", id)

		require.ErrorIs(t, err, saveErr)
		assert.Contains(t, firstStderr, "◆ EXTERNAL REVIEW\n")
		assert.NotContains(t, firstStderr, "Awaiting external review", "handoff must not claim waiting before binding is saved")
		pending, item := f.loadFinalTask(id)
		pub, ok := pending.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
		require.True(t, ok, "failed External Review binding save must keep the workflow in Publication")
		require.IsType(t, &work.PullRequestDelivery{}, pub.Delivery)
		assert.NotNil(t, pub.PrivateRefsReleasedAt)
		assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
		readsAfterDelivery := pr.statusReads
		require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))

		_, retryStderr := f.run("", "task", "run", id)
		assert.Contains(t, retryStderr, "◆ EXTERNAL REVIEW\n  Awaiting external review\n")
		assert.Equal(t, readsAfterDelivery, pr.statusReads, "initial handoff retry must bind without polling")
		assertPRDeliveryCompleted(t, f, id, checkout.head)
	})
}

func assertPRDeliveryPending(t *testing.T, f *taskWorkflowFixture, taskID string, checkout *memoryWorktree) {
	t.Helper()
	state, item := f.loadFinalTask(taskID)
	pub, ok := state.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
	require.True(t, ok)
	assert.Nil(t, pub.Delivery)
	assert.Nil(t, pub.PrivateRefsReleasedAt)
	assert.Contains(t, checkout.refs, pub.Input.RetainedRef)
	assert.Empty(t, item.OrpheusMetadata().PRURL)
}

func assertPRDeliveryCompleted(t *testing.T, f *taskWorkflowFixture, taskID, publicCommit string) {
	t.Helper()
	state, item := f.loadFinalTask(taskID)
	assert.Equal(t, taskmodel.StatusInProgress, item.Status)
	assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
	active := state.Work.ActiveWorkflow()
	external, ok := active.LastPhase().(*work.ExternalReviewPhase)
	require.True(t, ok, "verified delivery hands off to external review")
	delivered := active.Phases[external.Publication.Phase].(*work.PublicationPhase)
	require.NotNil(t, delivered.Packaging)
	require.NotNil(t, delivered.Packaging.Public)
	assert.Equal(t, publicCommit, delivered.Packaging.Public.Commit)
	receipt, ok := delivered.Delivery.(*work.PullRequestDelivery)
	require.True(t, ok)
	assert.Equal(t, fixturePRURL, receipt.PullRequest.URL)
	assert.NotNil(t, delivered.PrivateRefsReleasedAt)
}

type finalPRVerificationFault struct {
	*memoryHostedPR
	failOnRead int
	err        error
}

func (p *finalPRVerificationFault) StatusByURL(ctx context.Context, req pullrequest.StatusByURLRequest) (pullrequest.PullRequestStatus, error) {
	if p.statusReads+1 == p.failOnRead {
		p.statusReads++
		return pullrequest.PullRequestStatus{}, p.err
	}
	return p.memoryHostedPR.StatusByURL(ctx, req)
}
