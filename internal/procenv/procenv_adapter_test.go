//go:build adapter

package procenv_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/procenv"
	"github.com/hea3ven/orpheus/internal/testguard"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractEnvironmentConversionPreservesIsolationAndPrecedence(t *testing.T) {
	t.Setenv("ORPHEUS_PROCENV_HOST", "host-value")
	t.Setenv("ORPHEUS_PROCENV_EQ", "left=right")

	snapshot := procenv.Snapshot()
	assert.Equal(t, "host-value", snapshot["ORPHEUS_PROCENV_HOST"])
	assert.Equal(t, "left=right", snapshot["ORPHEUS_PROCENV_EQ"])
	snapshot["ORPHEUS_PROCENV_HOST"] = "mutated"
	assert.Equal(t, "host-value", procenv.Snapshot()["ORPHEUS_PROCENV_HOST"], "mutating a snapshot must not affect future snapshots")

	assert.Nil(t, procenv.Entries(nil), "nil map must return nil so exec.Cmd inherits the process environment")
	emptyEntries := procenv.Entries(map[string]string{})
	require.NotNil(t, emptyEntries, "non-nil empty map must produce a non-nil empty slice for isolation")
	assert.Empty(t, emptyEntries)
	assert.Equal(t, []string{"ALPHA=1", "BETA=2"}, procenv.Entries(map[string]string{"BETA": "2", "ALPHA": "1"}))

	hostResolved := procenv.Resolve(nil)
	assert.Equal(t, "host-value", hostResolved["ORPHEUS_PROCENV_HOST"])

	isolated := procenv.Resolve(map[string]string{})
	assert.NotContains(t, isolated, "ORPHEUS_PROCENV_HOST")

	base := map[string]string{"SHARED": "base", "KEEP": "yes"}
	resolvedBase := procenv.Resolve(base)
	resolvedBase["SHARED"] = "mutated"
	resolvedBase["EXTRA"] = "mutated"
	assert.Equal(t, map[string]string{"SHARED": "base", "KEEP": "yes"}, base, "mutating resolved map must not alter caller input")

	firstOverride := map[string]string{"SHARED": "first", "ORDER": "first", "ADDED": "new"}
	secondOverride := map[string]string{"ORDER": "second"}
	merged := procenv.Merge(base, nil, firstOverride, secondOverride)
	assert.Equal(t, map[string]string{"SHARED": "first", "KEEP": "yes", "ORDER": "second", "ADDED": "new"}, merged)
	assert.NotContains(t, merged, "ORPHEUS_PROCENV_HOST")

	// Mutating the merged map must not alter caller-owned inputs.
	merged["SHARED"] = "mutated"
	merged["ORDER"] = "mutated"
	merged["EXTRA"] = "mutated"
	assert.Equal(t, map[string]string{"SHARED": "base", "KEEP": "yes"}, base)
	assert.Equal(t, map[string]string{"SHARED": "first", "ORDER": "first", "ADDED": "new"}, firstOverride)
	assert.Equal(t, map[string]string{"ORDER": "second"}, secondOverride)

	hostOverride := map[string]string{"ORPHEUS_PROCENV_HOST": "overridden"}
	hostMerged := procenv.Merge(nil, hostOverride)
	assert.Equal(t, "overridden", hostMerged["ORPHEUS_PROCENV_HOST"])
	assert.Equal(t, "left=right", hostMerged["ORPHEUS_PROCENV_EQ"])
	hostMerged["ORPHEUS_PROCENV_HOST"] = "mutated"
	assert.Equal(t, map[string]string{"ORPHEUS_PROCENV_HOST": "overridden"}, hostOverride)
}

func TestIntegrationAdapterContractLookPathRespectsScopedPathAndExplicitPaths(t *testing.T) {
	hostDir := testutil.CanonicalTempDir(t)
	hostBinary := filepath.Join(hostDir, "tool")
	require.NoError(t, testguard.WriteExecutable(hostBinary, []byte("#!/bin/sh\nexit 0\n")))
	t.Setenv("PATH", hostDir)

	// Place an adversarial executable in the working directory so empty PATH
	// segments would resolve to CWD if empty-segment skipping regressed.
	cwdDir := testutil.CanonicalTempDir(t)
	require.NoError(t, testguard.WriteExecutable(filepath.Join(cwdDir, "tool"), []byte("#!/bin/sh\nexit 0\n")))
	relBinDir := filepath.Join(cwdDir, "relbin")
	require.NoError(t, os.Mkdir(relBinDir, 0o755))
	relBinary := filepath.Join(relBinDir, "tool")
	require.NoError(t, testguard.WriteExecutable(relBinary, []byte("#!/bin/sh\nexit 0\n")))
	t.Chdir(cwdDir)

	// Nil environment falls back to the current process PATH.
	got, err := procenv.LookPath(nil, "tool")
	require.NoError(t, err)
	assert.Equal(t, hostBinary, got)

	missing, err := procenv.LookPath(nil, "missing-tool")
	assert.Empty(t, missing)
	require.ErrorIs(t, err, exec.ErrNotFound)

	// Scoped PATH preserves entry order and skips directories, non-executable files, and empty list entries.
	dirSkipped := testutil.CanonicalTempDir(t)
	require.NoError(t, os.Mkdir(filepath.Join(dirSkipped, "tool"), 0o755))
	fileNonExec := testutil.CanonicalTempDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(fileNonExec, "tool"), []byte("#!/bin/sh\n"), 0o644))
	scopedDir := testutil.CanonicalTempDir(t)
	scopedBinary := filepath.Join(scopedDir, "tool")
	require.NoError(t, testguard.WriteExecutable(scopedBinary, []byte("#!/bin/sh\nexit 0\n")))
	laterDir := testutil.CanonicalTempDir(t)
	require.NoError(t, testguard.WriteExecutable(filepath.Join(laterDir, "tool"), []byte("#!/bin/sh\nexit 0\n")))

	sep := string(os.PathListSeparator)
	scopedPath := dirSkipped + sep + sep + fileNonExec + sep + scopedDir + sep + laterDir
	got, err = procenv.LookPath(map[string]string{"PATH": scopedPath}, "tool")
	require.NoError(t, err)
	assert.Equal(t, scopedBinary, got)

	// Relative PATH entries resolve to a clean absolute executable path.
	got, err = procenv.LookPath(map[string]string{"PATH": "relbin"}, "tool")
	require.NoError(t, err)
	assert.Equal(t, relBinary, got)

	// Scoped miss, absent PATH, empty PATH, empty segments, directories, non-executables,
	// and empty command names must never fall back to host PATH or CWD.
	emptyDir := testutil.CanonicalTempDir(t)
	for _, tc := range []struct {
		name string
		env  map[string]string
		cmd  string
	}{
		{name: "scoped miss", env: map[string]string{"PATH": emptyDir}, cmd: "tool"},
		{name: "absent PATH", env: map[string]string{}, cmd: "tool"},
		{name: "empty PATH", env: map[string]string{"PATH": ""}, cmd: "tool"},
		{name: "empty PATH segments only", env: map[string]string{"PATH": sep}, cmd: "tool"},
		{name: "directory only", env: map[string]string{"PATH": dirSkipped}, cmd: "tool"},
		{name: "non-executable only", env: map[string]string{"PATH": fileNonExec}, cmd: "tool"},
		{name: "empty command name", env: map[string]string{"PATH": scopedDir}, cmd: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolved, lookupErr := procenv.LookPath(tc.env, tc.cmd)
			assert.Empty(t, resolved)
			require.ErrorIs(t, lookupErr, exec.ErrNotFound)
			var execErr *exec.Error
			require.ErrorAs(t, lookupErr, &execErr)
			assert.Equal(t, tc.cmd, execErr.Name)
		})
	}

	// Explicit absolute and relative paths bypass PATH lookup even without PATH.
	got, err = procenv.LookPath(map[string]string{}, scopedBinary)
	require.NoError(t, err)
	assert.Equal(t, scopedBinary, got)

	got, err = procenv.LookPath(map[string]string{}, filepath.Join(".", "scripts", "check.sh"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(".", "scripts", "check.sh"), got)
}
