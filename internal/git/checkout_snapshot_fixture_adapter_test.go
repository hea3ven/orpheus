//go:build integration

package git_test

import "testing"

func captureRepoRootCheckout(t *testing.T, repo string) map[string]string {
	t.Helper()
	return map[string]string{
		"head":     runGit(t, repo, "rev-parse", "HEAD"),
		"branch":   runGit(t, repo, "branch", "--show-current"),
		"status":   runGit(t, repo, "status", "--porcelain=v1"),
		"staged":   runGit(t, repo, "diff", "--cached", "--binary"),
		"unstaged": runGit(t, repo, "diff", "--binary"),
		"refs":     runGit(t, repo, "show-ref"),
		"reflog":   runGit(t, repo, "reflog", "--all"),
		"stashes":  runGit(t, repo, "stash", "list"),
	}
}
