//go:build adapter

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractCurrentInvocationResolvesRepairAndReviewSelectors(t *testing.T) {
	lookup := func(task string) ([]byte, error) {
		require.Equal(t, "demo-42", task)
		return []byte(`{"phase":"implementation","phase_number":4,"phase_attempt":2}`), nil
	}
	t.Setenv("ORPHEUS_AGENT_PURPOSE", "implementation")
	t.Setenv("ORPHEUS_PHASE", "3")
	repair, err := currentInvocation("demo-42", lookup)
	require.NoError(t, err)
	require.Equal(t, selector{purpose: "implementation", attempt: "2"}, repair)

	t.Setenv("ORPHEUS_AGENT_PURPOSE", "review")
	t.Setenv("ORPHEUS_PHASE", "6")
	t.Setenv("ORPHEUS_REVIEW_ATTEMPT", "3")
	t.Setenv("ORPHEUS_REVIEW_STEP", "API-Review")
	t.Setenv("ORPHEUS_STEP_INDEX", "1")
	review, err := currentInvocation("demo-42", lookup)
	require.NoError(t, err)
	require.Equal(t, selector{purpose: "review", attempt: "3", step: "API-Review"}, review)
}

func TestIntegrationAdapterContractFileActionsCreateAppendAndDeleteOnlyInsideCheckout(t *testing.T) {
	dir := testutil.CanonicalTempDir(t)
	checkout := filepath.Join(dir, "checkout")
	require.NoError(t, os.Mkdir(checkout, 0o700))
	require.NoError(t, os.Symlink("..", filepath.Join(checkout, "outside")))
	original := filepath.Join(dir, "notes.md")
	require.NoError(t, os.WriteFile(original, []byte("original"), 0o600))
	root, err := os.OpenRoot(checkout)
	require.NoError(t, err)
	defer func() { require.NoError(t, root.Close()) }()

	notes := filepath.Join(checkout, "notes.md")
	add := action{"add-file", "notes.md"}
	require.NoError(t, add.changeFile(root, "demo-1"))
	data, err := os.ReadFile(notes)
	require.NoError(t, err)
	require.Equal(t, "- Simulated implementation for demo-1\n", string(data))

	require.ErrorIs(t, add.changeFile(root, "demo-2"), os.ErrExist)
	edit := action{"edit-file", "notes.md"}
	require.NoError(t, edit.changeFile(root, "demo-2"))
	data, err = os.ReadFile(notes)
	require.NoError(t, err)
	require.Equal(t, "- Simulated implementation for demo-1\n- Simulated implementation for demo-2\n", string(data))

	remove := action{"delete-file", "notes.md"}
	require.NoError(t, remove.changeFile(root, "demo-2"))
	require.NoFileExists(t, notes)

	for _, a := range []action{{"add-file", "outside/new"}, {"edit-file", "outside/notes.md"}, {"delete-file", "outside/notes.md"}} {
		require.Error(t, a.changeFile(root, "demo-1"), a.name)
	}
	require.NoFileExists(t, filepath.Join(dir, "new"))
	data, err = os.ReadFile(original)
	require.NoError(t, err)
	require.Equal(t, "original", string(data))
}
