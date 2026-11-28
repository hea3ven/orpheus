//go:build integration

package cli_test

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/cli"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/stretchr/testify/require"
)

// withCapturedImplementation leaves a fresh task ready to enter its first review.
func (f *taskWorkflowFixture) withCapturedImplementation() (string, *memoryWorktree) {
	f.t.Helper()
	taskID := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	f.implementerEditsAndHandsOff(repo, func(checkout *memoryWorktree) {
		checkout.write("filters.conf", "alpha\n")
	})
	return taskID, f.captureImplementationBeforeReview(taskID, repo)
}

func (f *taskWorkflowFixture) captureImplementationBeforeReview(taskID string, repo *memoryWorktreeRepo, options ...string) *memoryWorktree {
	f.t.Helper()
	// task run normally enters review immediately after capture. A post-commit
	// edit lets capture finish but stops admission before any review starts.
	const leftover = "review-setup.txt"
	repo.writeAfterNextCommit(leftover, "untracked setup file\n")
	_, stderr, err := f.execute(append([]string{"task", "run", taskID}, options...)...)
	require.ErrorContains(f.t, err, "uncommitted changes", "task run; stderr: %s", stderr)
	view := inspectTaskRunWorkflow(f.t, f, taskID)
	require.NotNil(f.t, view.Context)
	checkout, err := repo.checkout(view.Context.Directory)
	require.NoError(f.t, err)
	checkout.remove(leftover)
	require.Equal(f.t, workflow.TaskRunActionStartReview, view.Next.Action)
	require.NotNil(f.t, view.Revision)
	require.Equal(f.t, checkout.head, view.Revision.Code.Commit)
	f.options.Dependencies.FinalizationGit = publicationPreviewFor(repo)
	return checkout
}

// reviewPublicationPreview supports reaching consent on the just-reviewed
// checkout. Delivery, recovery, and changed input are outside this fixture.
type reviewPublicationPreview struct {
	delivery.Git
	worktree worktreeFixtureGit
}

func publicationPreviewFor(repo *memoryWorktreeRepo) reviewPublicationPreview {
	return reviewPublicationPreview{worktree: worktreeFixtureGit{repo: repo}}
}

func (g reviewPublicationPreview) ObservePublicationInput(ctx context.Context, req gitmeta.PublicationInputRequest) (gitmeta.PublicationInputObservation, error) {
	identity := gitmeta.CheckoutIdentity{Commit: req.Reviewed.Commit, Ref: "refs/heads/" + req.Branch}
	if err := g.worktree.VerifyRevision(ctx, req.Directory, identity, req.Reviewed); err != nil {
		return gitmeta.PublicationInputObservation{}, err
	}
	return gitmeta.PublicationInputObservation{Revision: req.Reviewed, Relationship: "reviewed"}, nil
}

func (g reviewPublicationPreview) ObserveDestination(ctx context.Context, dir, branch string) (work.Destination, error) {
	return g.worktree.ObserveDestination(ctx, dir, branch)
}

func (f *taskWorkflowFixture) run(input string, args ...string) (string, string) {
	f.t.Helper()
	stdout, stderr, err := f.executeWithInput(input, args...)
	require.NoError(f.t, err, "command %v; stderr: %s", args, stderr)
	return stdout, stderr
}

func (f *taskWorkflowFixture) runError(input string, args ...string) (string, string, error) {
	f.t.Helper()
	return f.executeWithInput(input, args...)
}

func (f *taskWorkflowFixture) runWithWriters(input string, stdout, stderr io.Writer, args ...string) error {
	f.t.Helper()
	command := cli.NewRootCommandWithOptions(f.options)
	command.SetIn(strings.NewReader(input))
	command.SetOut(stdout)
	command.SetErr(stderr)
	command.SetArgs(args)
	return command.Execute()
}

func (f *taskWorkflowFixture) forceInteractiveReviewOutput(width int) {
	f.t.Helper()
	f.options.Dependencies.Terminal = cli.TerminalCapabilities{
		InputIsTerminal:  func(io.Reader) bool { return true },
		OutputIsTerminal: func(io.Writer) bool { return true },
		OutputWidth: func(io.Writer) (int, bool) {
			return width, true
		},
	}
}

func (f *taskWorkflowFixture) pipelines(name string, pipelines map[string][]map[string]any) {
	f.t.Helper()
	configured := map[string]any{}
	for key, steps := range pipelines {
		configured[key] = map[string]any{"steps": steps}
	}
	f.setConfig("reviews", map[string]any{"default_pipeline": name, "pipelines": configured})
}

func (f *taskWorkflowFixture) budget(attempts int) {
	f.t.Helper()
	if f.config["reviews"] == nil {
		f.pipelines("default", map[string][]map[string]any{"default": {{"kind": "manual", "name": "local-review"}}})
	}
	f.config["reviews"].(map[string]any)["max_autonomous_review_attempts"] = attempts
	f.saveConfig()
}

func loadLatestReview(t *testing.T, fixture interface {
	loadFinalTask(string) (taskstate.TaskState, taskmodel.Task)
}, taskID string) taskstate.ReviewAttempt {
	t.Helper()
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	require.True(t, ok)
	return latest
}
