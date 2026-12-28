//go:build adapter

//nolint:testpackage // Exercises private CLI authoring file helpers directly.
package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractResolveCreateContentReadsFilesVerbatimAndReportsErrors(t *testing.T) {
	dir := testutil.CanonicalTempDir(t)
	path := filepath.Join(dir, "planning.md")
	require.NoError(t, os.WriteFile(path, []byte("# Description\n\nLong form.\n"), 0o644))

	got, err := resolveCreateContent("", path, "--description", "--description-file")
	require.NoError(t, err)
	assert.Equal(t, "# Description\n\nLong form.\n", got)

	got, err = resolveCreateContent(" inline text ", "", "--description", "--description-file")
	require.NoError(t, err)
	assert.Equal(t, " inline text ", got)

	_, err = resolveCreateContent("inline", path, "--description", "--description-file")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--description cannot be combined with --description-file")

	_, err = resolveCreateContent("", filepath.Join(dir, "missing.md"), "--description", "--description-file")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "read --description-file")
}

func TestIntegrationAdapterContractResolveTextReadsFilesVerbatimAndValidatesPresence(t *testing.T) {
	dir := testutil.CanonicalTempDir(t)
	path := filepath.Join(dir, "finding.md")
	emptyPath := filepath.Join(dir, "empty.md")
	require.NoError(t, os.WriteFile(path, []byte("Finding details.\nKeep spacing.\n"), 0o644))
	require.NoError(t, os.WriteFile(emptyPath, []byte(" \n\t"), 0o644))

	got, err := resolveText("description", "", path, os.ReadFile)
	require.NoError(t, err)
	assert.Equal(t, "Finding details.\nKeep spacing.\n", got)

	got, err = resolveText("description", " inline details ", "", os.ReadFile)
	require.NoError(t, err)
	assert.Equal(t, " inline details ", got)

	_, err = resolveText("description", "inline", path, os.ReadFile)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "use exactly one of --description or --description-file")

	_, err = resolveText("description", "", "", os.ReadFile)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "description is required")

	_, err = resolveText("description", "", emptyPath, os.ReadFile)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "description is required; file is empty")

	_, err = resolveText("description", "", filepath.Join(dir, "missing.md"), os.ReadFile)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "read description file")
}

func TestIntegrationAdapterContractTaskEditRecognizesExplicitlyEmptyPlanningInput(t *testing.T) {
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
