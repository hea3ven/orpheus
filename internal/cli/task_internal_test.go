package cli

import (
	"bytes"
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
	"os"
	"path/filepath"
	"strings"
	"testing"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/spf13/cobra"
)

func TestTaskEditRecognizesExplicitlyEmptyPlanningInput(t *testing.T) {
	t.Parallel()

	t.Run("flag", func(t *testing.T) {
		opts := buildTaskEditUpdateOptions("op-1", taskEditOptions{titleSet: true})
		if opts.Title == nil || *opts.Title != "" {
			t.Fatalf("title option = %#v, want explicit empty value", opts.Title)
		}
	})

	t.Run("file", func(t *testing.T) {
		path := filepath.Join(testutil.CanonicalTempDir(t), "acceptance.md")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		loaded, err := loadTaskEditFileInputs(taskEditOptions{acceptanceFile: path}, "op-1")
		if err != nil {
			t.Fatalf("loadTaskEditFileInputs() error = %v", err)
		}
		opts := buildTaskEditUpdateOptions("op-1", loaded)
		if opts.AcceptanceCriteria == nil || *opts.AcceptanceCriteria != "" {
			t.Fatalf("acceptance option = %#v, want explicit empty value", opts.AcceptanceCriteria)
		}
	})
}

func TestTaskSyncOutputPreservesCleanupRecoveryDetails(t *testing.T) {
	for _, cleanup := range []*finalization.WorktreeCleanupResult{
		{Outcome: finalization.WorktreeCleanupRemoved, Worktree: "/worktrees/op-1", Reason: "removed, but could not record local cleanup history: disk full"},
		{Outcome: finalization.WorktreeCleanupAlreadyAbsent, Worktree: "/worktrees/op-1", Reason: "could not record local cleanup history: disk full"},
		{Outcome: finalization.WorktreeCleanupUnsafe, Worktree: "/worktrees/op-1", Reason: "reload local task state after closure: state storage unavailable"},
	} {
		t.Run(string(cleanup.Outcome), func(t *testing.T) {
			var output bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetOut(&output)
			err := renderTaskRunAdvanceResult(cmd, "op-1", workflow.AdvanceResult{
				Finalization: &finalization.Outcome{
					Task:    taskmodel.Task{ID: "op-1"},
					PRURL:   "https://github.test/org/repo/pull/1",
					Cleanup: cleanup,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.String(), cleanup.Reason) {
				t.Fatalf("missing cleanup recovery reason: %s", output.String())
			}
			if cleanup.Outcome == finalization.WorktreeCleanupAlreadyAbsent && !strings.Contains(output.String(), "Worktree /worktrees/op-1 was already absent") {
				t.Fatalf("missing already-absent worktree outcome: %s", output.String())
			}
			if cleanup.Outcome == finalization.WorktreeCleanupUnsafe && !strings.Contains(output.String(), cleanup.Worktree) {
				t.Fatalf("missing retained worktree path: %s", output.String())
			}
		})
	}
}
