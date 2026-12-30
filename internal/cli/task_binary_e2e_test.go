//go:build adapter

//nolint:testpackage // Compiled CLI scenario requires internal invocation fixtures.
package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationBinaryE2EReviewerWritesThreadAndVerdictThroughRecursiveCLI(t *testing.T) {
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)
	sourceRoot, err := filepath.Abs(filepath.Join("..", ".."))
	must.NoError(err)
	orpheusBin := buildOrpheusTestBinary(t, sourceRoot)
	root := newTestState(t)
	paths := currentTestPaths(t)
	store := registry.NewStore(paths)

	repoPath := newTestRepoWithLocalOriginAt(t, root, filepath.Join("repos", "alpha"))
	must.NoError(store.Save(registry.Registry{Repos: []registry.Repo{{
		ID:            "alpha",
		Name:          "Alpha Repo",
		Path:          repoPath,
		DefaultBranch: "main",
		BeadsMode:     registry.BeadsModeLocal,
		BeadsPrefix:   "op",
	}}}))

	implementer := writeReviewScript(t, fmt.Sprintf(`#!/bin/sh
printf 'reviewed\n' > reviewed.txt
%s agent done --commit-subject "Implementation" --commit-body "Implemented." --pr-description "Implemented details." --technical-explanation "Implemented the review fixture."
`, shellQuote(orpheusBin)))
	bodyFile := filepath.Join(root, "comment.md")
	must.NoError(os.WriteFile(bodyFile, []byte("Consider extracting the helper.\n\nKeep existing callers."), 0o600))
	reviewer := writeReviewScript(t, fmt.Sprintf(`#!/bin/sh
%s agent thread open --body-file %s || exit $?
%s agent review verdict approve || exit $?
exit 9
`, shellQuote(orpheusBin), shellQuote(bodyFile), shellQuote(orpheusBin)))
	must.NoError(testutil.WriteConfigYAML(paths, agent.ConfigFile, map[string]any{
		"agents": map[string]any{
			"defaults": map[string]any{
				"implementer": "implementer",
				"reviewer":    "reviewer",
			},
			"profiles": map[string]any{
				"implementer": map[string]any{"command": implementer},
				"reviewer": map[string]any{
					"command": reviewer,
				},
			},
		},
		"reviews": map[string]any{
			"default_pipeline": "standard",
			"pipelines": map[string]any{
				"standard": map[string]any{
					"steps": []map[string]any{{"kind": "agent_review", "name": "ai-review"}},
				},
			},
		},
	}))

	must.NoError(runFixtureCommand(repoPath, "git", "checkout", "-b", "orpheus/op-main"))
	taskJSON := repoRootReadyTaskJSON("op-main", repoPath)
	withFakeBDCommandResponses(t, []fakeBDCommandResponse{
		{dir: repoPath, args: "--json --readonly --sandbox show --id op-main --include-dependents", stdout: taskJSON},
		{dir: repoPath, args: "--json --readonly --sandbox list --all --limit 0", stdout: taskJSON},
		{dir: repoPath, args: "--json --sandbox close op-main", stdout: "{}"},
	})

	// Stop at the provider boundary after the recursive reviewer has finished.
	withFakeGHPRResponses(t, fakeGHPRResponses{listExit: 1})
	_, _, err = executeCommandWithReaderAndError(t, []string{"task", "run", "op-main"}, strings.NewReader(""))
	must.ErrorContains(err, "find GitHub PR")
	state, err := taskstate.NewStore(paths).Load("alpha", "op-main")
	must.NoError(err)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	must.Len(latest.Steps, 1)
	is.Equal(work.VerdictApprove, latest.Steps[0].Verdict.Decision)
	is.Equal(9, *latest.Steps[0].Execution.Process.(*work.ExitedProcess).Code)
	threads := state.Work.ActiveWorkflow().Threads
	must.Len(threads, 1)
	is.Equal("Consider extracting the helper.\n\nKeep existing callers.", threads[0].Comments[0].Body)
	is.IsType(&work.PublicationPhase{}, state.Work.ActiveWorkflow().LastPhase())
	is.True(state.Work.ActiveWorkflow().PublicationLocked())
}
func buildOrpheusTestBinary(t *testing.T, sourceRoot string) string {
	t.Helper()

	binPath := filepath.Join(testutil.CanonicalTempDir(t), "orpheus")
	command := exec.Command("go", "build", "-o", binPath, "./cmd/orpheus")
	command.Dir = sourceRoot
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("build orpheus test binary: %v\n%s", err, output)
	}
	return binPath
}
