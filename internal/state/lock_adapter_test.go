//go:build integration

package state_test

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractProcessLockSurvivesContentionButNotOwnerDeath(t *testing.T) {
	const env = "ORPHEUS_TEST_LOCK_ROOT"
	root := os.Getenv(env)
	child := root != ""
	if !child {
		root = testutil.CanonicalTempDir(t)
	}
	paths, err := state.NewPaths(filepath.Join(root, "config"), filepath.Join(root, "data"))
	require.NoError(t, err)
	const lock = "locks/tasks/repo/task.lock"
	if child {
		release, err := paths.WaitForProcessLock(lock)
		require.NoError(t, err)
		defer func() { require.NoError(t, release()) }()
		_, err = os.Stdout.WriteString("ready")
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = []string{env + "=" + root}
	input, err := cmd.StdinPipe()
	require.NoError(t, err)
	defer func() { _ = input.Close() }()
	output, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	ready := make([]byte, 5)
	_, err = io.ReadFull(output, ready)
	require.NoError(t, err)
	require.Equal(t, "ready", string(ready))
	synctest.Test(t, func(t *testing.T) {
		_, err := paths.AcquireProcessLock(t.Context(), lock, "competing edit")
		require.ErrorIs(t, err, os.ErrExist)
	})
	require.NoError(t, cmd.Process.Kill())
	require.Error(t, cmd.Wait())
	release, err := paths.AcquireProcessLock(ctx, lock, "edit after exit")
	require.NoError(t, err)
	require.NoError(t, release())
}
