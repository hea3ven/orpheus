package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/testutil"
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
