//go:build workflow

package cli_test

import (
	"io/fs"
	"maps"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/preparation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunRefusesForeignOrDivergentCheckoutWithoutMutation(t *testing.T) {
	for _, scenario := range []struct {
		name, want string
		repoRoot   bool
	}{
		{name: "missing origin", want: "requires an origin remote"},
		{name: "wrong branch", want: "is on branch"},
		{name: "foreign repository", want: "points at Git common dir"},
		{name: "divergent worktree", want: "refusing to reuse divergent branch"},
		{name: "divergent local branch", want: "refusing to reuse divergent branch"},
		{name: "divergent remote branch", want: "refusing to reuse divergent branch"},
		{name: "repo-root divergent local branch", want: "refusing to reuse divergent branch", repoRoot: true},
		{name: "repo-root divergent remote branch", want: "refusing to reuse divergent branch", repoRoot: true},
		{name: "repo-root unrelated checkout", want: "repo root is on unrelated branch", repoRoot: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id := f.withOpenTask()
			f.configureImplementer("recorder", agent.Profile{Command: "unused-agent"})
			repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			branch, dir := f.expectedTarget(id)
			root := repo.worktrees[repo.root]
			var existing *memoryWorktree
			switch scenario.name {
			case "missing origin":
				delete(repo.remotes, "origin")
			case "wrong branch":
				addOperatorWorktree(t, repo, dir, "operator/other")
				existing = repo.worktrees[dir]
			case "foreign repository":
				addOperatorWorktree(t, repo, dir, branch)
				repo.commonDirs = map[string]string{dir: "/fixture/other/.git"}
				existing = repo.worktrees[dir]
			case "repo-root unrelated checkout":
				require.NoError(t, repo.CreateBranch(t.Context(), repo.root, "operator/other", "refs/heads/main"))
				require.NoError(t, repo.CheckoutBranch(t.Context(), repo.root, "operator/other"))
			default:
				addOperatorWorktree(t, repo, dir, branch)
				other := repo.worktrees[dir]
				other.write("operator.txt", "unrelated history\n")
				tip := f.commitOperatorChanges(other, "Existing operator work")
				switch scenario.name {
				case "divergent worktree":
					existing = other
				case "divergent remote branch", "repo-root divergent remote branch":
					repo.originHeads[branch] = tip
					delete(repo.refs, "refs/heads/"+branch)
					fallthrough
				default:
					delete(repo.worktrees, dir)
				}
			}
			if existing != nil {
				existing.write("draft.txt", "staged draft\n")
				existing.stageWorkingFiles()
				existing.write("draft.txt", "unstaged draft\n")
				existing.write("untracked.txt", "keep this\n")
			}
			rootBefore := snapshotFixtureCheckout(root)
			existingBefore := snapshotFixtureCheckout(existing)
			localRefs := fixtureLocalBranches(repo.refs)
			if scenario.repoRoot {
				f.mustExecute("task", "start", "--repo-root", id)
			}
			_, item := f.loadFinalTask(id)

			_, _, err := f.execute("task", "run", id)

			require.ErrorContains(t, err, scenario.want)
			after, afterItem := f.loadFinalTask(id)
			assert.Empty(t, after.Runs)
			assert.Empty(t, after.Events)
			require.NotNil(t, after.Work)
			require.NotNil(t, after.Work.ActiveWorkflow())
			assert.Nil(t, after.Work.ActiveWorkflow().Context())
			assert.Equal(t, item, afterItem)
			assert.Empty(t, f.agent.launches)
			assert.Equal(t, rootBefore, snapshotFixtureCheckout(root))
			assert.Equal(t, existingBefore, snapshotFixtureCheckout(repo.worktrees[dir]))
			assert.Equal(t, localRefs, fixtureLocalBranches(repo.refs), "fetch may update remote-tracking refs, not local branches")

			if scenario.name == "wrong branch" || scenario.name == "foreign repository" {
				f.mustExecute("task", "config", id, "--repo-root")
				f.withAgentExitingWithoutCompletion(1)
				f.mustExecute("task", "run", id)

				recovered, recoveredItem := f.loadFinalTask(id)
				assertPersistedTaskTarget(t, recovered, recoveredItem, branch, repo.root)
				require.Len(t, recovered.Runs, 1)
				assert.Equal(t, taskstate.RunStatusSucceeded, recovered.Runs[0].Status)
				assert.Equal(t, repo.root, f.onlyAgentLaunch().dir)
				assert.Equal(t, existingBefore, snapshotFixtureCheckout(repo.worktrees[dir]), "unrelated checkout remains untouched after switching to repo-root")
			}
		})
	}
}

func addOperatorWorktree(t *testing.T, repo *memoryWorktreeRepo, dir, branch string) {
	t.Helper()
	require.NoError(t, repo.CreateBranch(t.Context(), repo.root, branch, "refs/heads/main"))
	require.NoError(t, repo.AddWorktree(t.Context(), repo.root, dir, branch))
}

type fixtureCheckoutSnapshot struct {
	branch, head string
	files, index map[string]string
}

func snapshotFixtureCheckout(checkout *memoryWorktree) *fixtureCheckoutSnapshot {
	if checkout == nil {
		return nil
	}
	return &fixtureCheckoutSnapshot{branch: checkout.branch, head: checkout.head, files: maps.Clone(checkout.files), index: maps.Clone(checkout.index)}
}

func TestIntegrationWorkflowTaskConfigRepoRootChecksPreparedBaselineDetachedAndFilePaths(t *testing.T) {
	for _, tc := range []struct {
		name      string
		setup     func(t *testing.T, repo *memoryWorktreeRepo, id, branch, dir string)
		wantError string
	}{
		{
			name: "retained baseline alone blocks switching work directory mode",
			setup: func(t *testing.T, repo *memoryWorktreeRepo, id, _, _ string) {
				ref := preparation.BaselineRef("alpha", id, 0)
				require.NoError(t, repo.CreateRef(t.Context(), repo.root, ref, repo.originHeads["main"]))
			},
			wantError: "has prepared a checkout",
		},
		{
			name: "detached worktree at deterministic path does not block switching",
			setup: func(t *testing.T, repo *memoryWorktreeRepo, _, branch, dir string) {
				addOperatorWorktree(t, repo, dir, branch)
				repo.worktrees[dir].branch = ""
			},
		},
		{
			name: "ordinary file at deterministic path does not block switching",
			setup: func(_ *testing.T, repo *memoryWorktreeRepo, _, _, dir string) {
				repo.pathModes = map[string]fs.FileMode{dir: 0}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id := f.withOpenTask()
			repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			f.mustExecute("task", "start", id)
			before, _ := f.loadFinalTask(id)
			branch, dir := f.expectedTarget(id)
			tc.setup(t, repo, id, branch, dir)

			_, _, err := f.execute("task", "config", id, "--repo-root")
			after, _ := f.loadFinalTask(id)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				assert.Equal(t, before, after)
				assert.NotEqual(t, work.WorkDirectoryRepoRoot, after.Work.ActiveWorkflow().Config.EffectiveWorkDirectory())
				return
			}
			require.NoError(t, err)
			assert.Equal(t, work.WorkDirectoryRepoRoot, after.Work.ActiveWorkflow().Config.WorkDirectory)
			assert.Equal(t, work.WorkDirectoryRepoRoot, after.Work.ActiveWorkflow().Config.EffectiveWorkDirectory())
		})
	}
}

func fixtureLocalBranches(refs map[string]string) map[string]string {
	local := map[string]string{}
	for ref, commit := range refs {
		if strings.HasPrefix(ref, "refs/heads/") {
			local[ref] = commit
		}
	}
	return local
}
