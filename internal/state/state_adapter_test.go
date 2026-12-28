//go:build adapter

//nolint:testpackage // OS contracts exercise private state persistence boundaries.
package state

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type sampleState struct {
	Name   string            `yaml:"name"`
	Count  int               `yaml:"count"`
	Labels map[string]string `yaml:"labels"`
}

func TestIntegrationAdapterContractResolvePropagatesConfiguredAndFallbackRoots(t *testing.T) {
	for _, tt := range []struct {
		name                    string
		opts                    ResolveOptions
		config, data, stateRoot string
		wantError, stateError   string
	}{
		{name: "explicit XDG", opts: ResolveOptions{HomeDir: "/home/tester", Env: map[string]string{"XDG_CONFIG_HOME": "/fixture/xdg-config", "XDG_DATA_HOME": "/fixture/xdg-data", "XDG_STATE_HOME": "/fixture/xdg-state"}}, config: "/fixture/xdg-config", data: "/fixture/xdg-data", stateRoot: "/fixture/xdg-state/orpheus"},
		{name: "home fallback", opts: ResolveOptions{HomeDir: "/home/tester"}, config: "/home/tester/.config", data: "/home/tester/.local/share", stateRoot: "/home/tester/.local/state/orpheus"},
		{name: "XDG without home", opts: ResolveOptions{Env: map[string]string{"XDG_CONFIG_HOME": "/fixture/xdg-config", "XDG_DATA_HOME": "/fixture/xdg-data", "XDG_STATE_HOME": "/fixture/xdg-state"}}, config: "/fixture/xdg-config", data: "/fixture/xdg-data", stateRoot: "/fixture/xdg-state/orpheus"},
		{name: "relative XDG state leaves config and data unchanged", opts: ResolveOptions{HomeDir: "/home/tester", Env: map[string]string{"XDG_STATE_HOME": "relative"}}, config: "/home/tester/.config", data: "/home/tester/.local/share", stateError: "XDG_STATE_HOME must be an absolute path"},
		{name: "relative XDG config", opts: ResolveOptions{HomeDir: "/home/tester", Env: map[string]string{"XDG_CONFIG_HOME": "relative"}}, wantError: "XDG_CONFIG_HOME must be an absolute path"},
		{name: "relative XDG data", opts: ResolveOptions{HomeDir: "/home/tester", Env: map[string]string{"XDG_DATA_HOME": "relative"}}, wantError: "XDG_DATA_HOME must be an absolute path"},
		{name: "relative fallback", opts: ResolveOptions{HomeDir: "home/tester"}, wantError: "home directory must be an absolute path"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			paths, err := Resolve(tt.opts)
			if tt.wantError != "" {
				require.ErrorContains(t, err, tt.wantError)
				return
			}
			require.NoError(t, err)
			assertPropagatedRoots(t, paths, tt.config, tt.data)
			root, err := ResolveStateRoot(tt.opts)
			if tt.stateError != "" {
				require.ErrorContains(t, err, tt.stateError)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.stateRoot, root)
		})
	}
}

func TestIntegrationAdapterContractNewPathsRejectsRelativeRoots(t *testing.T) {
	_, configErr := NewPaths("relative-config", "/fixture/data")
	_, dataErr := NewPaths("/fixture/config", "relative-data")

	assert.Error(t, configErr)
	assert.Error(t, dataErr)
}

func TestIntegrationAdapterContractRelativePathHelpersRejectEscapes(t *testing.T) {
	paths := newTestPaths(t)

	tests := []string{
		filepath.Join("..", "outside.yaml"),
		filepath.Join("nested", "..", "..", "outside.yaml"),
		filepath.Join(string(os.PathSeparator), "tmp", "outside.yaml"),
	}

	for _, rel := range tests {
		t.Run(rel, func(t *testing.T) {
			var config sampleState
			if err := paths.ReadConfigYAML(rel, &config); err == nil {
				t.Fatal("config read succeeded, want path error")
			}
			if _, err := paths.DataPath(rel); err == nil {
				t.Fatal("data path succeeded, want error")
			}
			_, err := paths.EnsureDataDir(rel)
			assert.Error(t, err)
			assert.Error(t, paths.CheckDataTree(rel))
			assert.Error(t, paths.RemoveDataTree(rel))
		})
	}
	for _, rel := range []string{"", ".", "nested/.."} {
		assert.ErrorContains(t, paths.CheckDataTree(rel), "refusing to remove the Orpheus data root")
		assert.ErrorContains(t, paths.RemoveDataTree(rel), "refusing to remove the Orpheus data root")
	}
}

func TestIntegrationAdapterContractYAMLHelpersRoundTripConfigAndData(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	paths, err := NewPaths(filepath.Join(root, "config"), filepath.Join(root, "data"))
	require.NoError(t, err)
	want := sampleState{Name: "example", Count: 2, Labels: map[string]string{"role": "test"}}

	if err := writeConfigYAML(paths, filepath.Join("nested", "config.yaml"), want); err != nil {
		t.Fatalf("write config YAML: %v", err)
	}
	var gotConfig sampleState
	if err := paths.ReadConfigYAML(filepath.Join("nested", "config.yaml"), &gotConfig); err != nil {
		t.Fatalf("read config YAML: %v", err)
	}
	assertSampleState(t, gotConfig, want)

	if err := paths.WriteDataYAML(filepath.Join("runs", "run.yaml"), want); err != nil {
		t.Fatalf("write data YAML: %v", err)
	}
	var gotData sampleState
	if err := paths.ReadDataYAML(filepath.Join("runs", "run.yaml"), &gotData); err != nil {
		t.Fatalf("read data YAML: %v", err)
	}
	assertSampleState(t, gotData, want)
	dataPath, err := paths.DataPath(filepath.Join("runs", "run.yaml"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(root, "data", "runs", "run.yaml"), dataPath)
	_, err = os.Stat(dataPath)
	require.NoError(t, err)

	sessionDir, err := paths.EnsureDataDir(filepath.Join("repos", "alpha", "sessions", "op-1"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(root, "data", "repos", "alpha", "sessions", "op-1"), sessionDir)
	info, err := os.Stat(sessionDir)
	require.NoError(t, err)
	assert.True(t, info.IsDir())
	_, err = paths.EnsureDataDir(filepath.Join("runs", "run.yaml"))
	assert.Error(t, err, "regular file blocking directory creation must fail")
}

func TestIntegrationAdapterContractReadYAMLMissingFileIsActionable(t *testing.T) {
	paths := newTestPaths(t)

	var got sampleState
	err := paths.ReadConfigYAML("missing.yaml", &got)
	if err == nil {
		t.Fatal("read missing YAML succeeded, want error")
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("error does not wrap os.ErrNotExist: %v", err)
	}
	if !strings.Contains(err.Error(), "missing.yaml") || !strings.Contains(err.Error(), "file does not exist") {
		t.Fatalf("error is not actionable: %v", err)
	}
}

func TestIntegrationAdapterContractReadYAMLMalformedFileIsActionable(t *testing.T) {
	fixture := newTestPathsFixture(t)
	paths := fixture.paths
	path := filepath.Join(fixture.configRoot, "bad.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	for name, text := range map[string]string{
		"malformed first document":    "name: [unterminated\n",
		"second document":             "name: first\n---\nname: second\n",
		"malformed trailing document": "name: first\n---\nname: [unterminated\n",
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(path, []byte(text), 0o644))
			var got sampleState
			err := paths.ReadConfigYAML("bad.yaml", &got)
			require.Error(t, err, "ambiguous YAML must not silently select its first document")
			assert.ErrorContains(t, err, "parse")
			assert.ErrorContains(t, err, "bad.yaml")
		})
	}
}

func TestIntegrationAdapterContractWriteYAMLFailureLeavesExistingTargetIntact(t *testing.T) {
	fixture := newTestPathsFixture(t)
	paths := fixture.paths
	initial := sampleState{Name: "safe", Count: 1}
	if err := writeConfigYAML(paths, "config.yaml", initial); err != nil {
		t.Fatalf("write initial YAML: %v", err)
	}
	path := filepath.Join(fixture.configRoot, "config.yaml")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read before: %v", err)
	}

	err = writeConfigYAML(paths, "config.yaml", map[string]any{"bad": make(chan int)})
	if err == nil {
		t.Fatal("write unsupported YAML succeeded, want error")
	}
	if !strings.Contains(err.Error(), "encode config YAML") {
		t.Fatalf("error is not actionable: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if string(after) != string(before) {
		t.Fatalf("target changed after failed write:\nbefore:%s\nafter:%s", before, after)
	}
}

func TestIntegrationAdapterContractWithGlobalMutationLockReleasesAfterCallback(t *testing.T) {
	for _, callbackError := range []error{nil, errors.New("mutation failed")} {
		t.Run(fmt.Sprint(callbackError), func(t *testing.T) {
			paths := newTestPaths(t)
			lockPath, err := paths.DataPath(filepath.Join("locks", "mutation.lock"))
			require.NoError(t, err)
			called := false

			err = WithGlobalMutationLock(paths, "test mutation", func() error {
				called = true
				info, statErr := os.Stat(lockPath)
				require.NoError(t, statErr)
				mode := info.Mode().Perm()
				if mode&0o600 != 0o600 || mode&^os.FileMode(0o644) != 0 {
					t.Fatalf("lock permissions = %o", mode)
				}
				return callbackError
			})

			require.ErrorIs(t, err, callbackError)
			assert.True(t, called)
			_, statErr := os.Stat(lockPath)
			require.ErrorIs(t, statErr, os.ErrNotExist)
		})
	}
}

func TestIntegrationAdapterContractGlobalMutationLockTimesOutWithoutDisturbingOwner(t *testing.T) {
	paths := newTestPaths(t)
	lockPath, err := paths.DataPath("locks/mutation.lock")
	require.NoError(t, err)

	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		err := WithGlobalMutationLock(paths, "outer mutation", func() error {
			assert.Zero(t, time.Since(start), "uncontended acquisition must not wait")
			err := WithGlobalMutationLock(paths, "inner mutation", func() error {
				t.Fatal("contended mutation callback ran")
				return nil
			})
			var acquisitionErr *LockAcquisitionError
			require.ErrorAs(t, err, &acquisitionErr)
			assert.ErrorIs(t, err, os.ErrExist)
			assert.Equal(t, lockPath, acquisitionErr.Path)
			assert.ErrorContains(t, err, "failed to acquire lock for inner mutation: "+lockPath)
			assert.ErrorContains(t, err, "timed out after 3s")
			assert.Equal(t, 3*time.Second, time.Since(start))
			_, err = os.Stat(lockPath)
			return err
		})
		require.NoError(t, err)
	})
}

func TestIntegrationAdapterContractLockWaitRejectsAvailabilityAtExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		release, err := acquireWithRetry(t.Context(), "task edit", "task.lock", func() (func() error, error) {
			if time.Since(start) < 3*time.Second {
				return nil, errLockBusy
			}
			return func() error { return nil }, nil
		})

		require.ErrorIs(t, err, os.ErrExist)
		assert.Nil(t, release)
		assert.Equal(t, 3*time.Second, time.Since(start))
	})
}

type failingReleaseBackend struct{ backend }

func (b failingReleaseBackend) acquireLock(path string, dirMode, lockMode os.FileMode) (func() error, error) {
	release, err := b.backend.acquireLock(path, dirMode, lockMode)
	if err != nil {
		return nil, err
	}
	return func() error { return errors.Join(release(), errLockBusy) }, nil
}

func TestIntegrationAdapterContractGlobalMutationLockRetriesOnlyAcquisition(t *testing.T) {
	paths := newTestPaths(t)
	owner, err := paths.acquireGlobalMutationLock(t.Context(), "competing mutation")
	require.NoError(t, err)
	paths.backend = failingReleaseBackend{paths.backend}
	mutationErr := errors.New("mutation failed")

	synctest.Test(t, func(t *testing.T) {
		released := make(chan error, 1)
		time.AfterFunc(2*time.Second, func() { released <- owner.release() })
		calls := 0
		err := WithGlobalMutationLock(paths, "waiting mutation", func() error {
			calls++
			require.Equal(t, 1, calls, "a release error must not replay the mutation")
			return mutationErr
		})
		require.ErrorIs(t, err, mutationErr)
		require.ErrorIs(t, err, errLockBusy)
		require.NoError(t, <-released)
		assert.Equal(t, 1, calls)
	})
}

func TestIntegrationAdapterContractGlobalMutationLockDoesNotWaitOnDirectoryFailure(t *testing.T) {
	paths := newTestPaths(t)
	require.NoError(t, paths.WriteDataYAML("locks", "not a directory"))
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		err := WithGlobalMutationLock(paths, "test mutation", func() error {
			t.Fatal("mutation ran without a lock")
			return nil
		})
		require.ErrorContains(t, err, "create lock directory")
		assert.Zero(t, time.Since(start))
	})
}

func TestIntegrationAdapterContractProcessLockIsExclusivePerPathAndContentionIsCancellable(t *testing.T) {
	paths := newTestPaths(t)
	release, err := paths.AcquireProcessLock(t.Context(), "tasks/one.lock", "task run")
	require.NoError(t, err)

	synctest.Test(t, func(t *testing.T) {
		// Virtual time advances only once the contender blocks on the held lock.
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		_, err := paths.AcquireProcessLock(ctx, "tasks/one.lock", "task edit")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, time.Millisecond, time.Since(start), "the deadline must interrupt the retry wait")

		start = time.Now()
		_, err = paths.AcquireProcessLock(t.Context(), "tasks/one.lock", "task edit")
		require.ErrorIs(t, err, os.ErrExist)
		assert.Equal(t, 3*time.Second, time.Since(start))
	})
	other, err := paths.AcquireProcessLock(t.Context(), "tasks/two.lock", "task edit")
	require.NoError(t, err)
	require.NoError(t, other())
	require.NoError(t, release())
	next, err := paths.AcquireProcessLock(t.Context(), "tasks/one.lock", "task edit")
	require.NoError(t, err)
	require.NoError(t, next())
}

func TestIntegrationAdapterContractListDataFilesReturnsSortedDirectFiles(t *testing.T) {
	paths := newTestPaths(t)
	for _, rel := range []string{"inventory/z.yaml", "inventory/a.yaml", "inventory/nested.yaml/child.yaml"} {
		require.NoError(t, paths.WriteDataYAML(rel, sampleState{Name: rel}))
	}

	names, err := paths.ListDataFiles("inventory")

	require.NoError(t, err)
	assert.Equal(t, []string{"a.yaml", "z.yaml"}, names)
}

func TestIntegrationAdapterContractListDataFilesRejectsMissingDirectoriesAndPathTraversal(t *testing.T) {
	paths := newTestPaths(t)

	_, missingErr := paths.ListDataFiles("missing")
	_, escapeErr := paths.ListDataFiles("../escape")

	assert.ErrorIs(t, missingErr, os.ErrNotExist)
	assert.Error(t, escapeErr)
}

type testPathsFixture struct {
	paths      Paths
	configRoot string
}

func newTestPaths(t *testing.T) Paths {
	t.Helper()
	return newTestPathsFixture(t).paths
}

func newTestPathsFixture(t *testing.T) testPathsFixture {
	t.Helper()

	root := testutil.CanonicalTempDir(t)
	configRoot := filepath.Join(root, "config")
	paths, err := NewPaths(configRoot, filepath.Join(root, "data"))
	if err != nil {
		t.Fatalf("new paths: %v", err)
	}
	return testPathsFixture{paths: paths, configRoot: configRoot}
}

func assertPropagatedRoots(t *testing.T, paths Paths, wantConfig, wantData string) {
	t.Helper()

	environment := map[string]string{"PRESERVED": "value"}
	paths.PropagateEnvironment(environment)
	if got := environment["XDG_CONFIG_HOME"]; got != wantConfig {
		t.Fatalf("XDG_CONFIG_HOME = %q, want %q", got, wantConfig)
	}
	if got := environment["XDG_DATA_HOME"]; got != wantData {
		t.Fatalf("XDG_DATA_HOME = %q, want %q", got, wantData)
	}
	if got := environment["PRESERVED"]; got != "value" {
		t.Fatalf("unrelated environment = %q, want preserved value", got)
	}
}

func assertSampleState(t *testing.T, got, want sampleState) {
	t.Helper()
	if got.Name != want.Name || got.Count != want.Count || got.Labels["role"] != want.Labels["role"] {
		t.Fatalf("state = %#v, want %#v", got, want)
	}
}

func writeConfigYAML(paths Paths, rel string, value any) error {
	path, err := paths.ConfigPath(rel)
	if err != nil {
		return err
	}
	return writeYAML(paths.backend, "config", rel, path, value)
}
