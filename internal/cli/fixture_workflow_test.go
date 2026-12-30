//go:build workflow

package cli_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

const noExecutablePath = "/nonexistent"

type workflowFixture struct {
	t             *testing.T
	paths         state.Paths
	dataRoot      string
	options       cli.CommandOptions
	registryStore registry.Store
	config        map[string]any
}

func newCommandWorkflow(t *testing.T) *workflowFixture {
	t.Helper()
	root := commandWorkflowRoot(t)
	dataRoot := filepath.Join(root, "data")
	paths, err := state.NewMemoryPaths(filepath.Join(root, "config"), dataRoot)
	require.NoError(t, err, "create memory paths")
	fixture := &workflowFixture{
		t:        t,
		paths:    paths,
		dataRoot: dataRoot,
		options: cli.CommandOptions{
			Paths:                 &paths,
			Environment:           map[string]string{"PATH": noExecutablePath, "HOME": root + "/home"},
			AgentWorkingDirectory: root,
			TaskWorkingDirectory:  root,
		},
		registryStore: registry.NewStore(paths),
		config:        make(map[string]any),
	}
	fixture.options.Dependencies.Terminal = cli.TerminalCapabilities{
		InputIsTerminal:  func(io.Reader) bool { return false },
		OutputIsTerminal: func(io.Writer) bool { return false },
		OutputWidth:      func(io.Writer) (int, bool) { return 0, false },
		WatchWidth:       func() (int, bool) { return 0, false },
		FlushInput:       func(io.Reader) (bool, error) { return false, nil },
	}
	fixture.options.Dependencies.PRProvider = &memoryHostedPR{}
	fixture.options.Dependencies.RepositoryRegistrationGit = virtualGitRepositories(nil)
	fixture.options.Dependencies.CleanupGit = &memoryWorktreeRepo{}
	fixture.options.Dependencies.InspectWorktree = func(string) error { return fs.ErrNotExist }
	fixture.options.Dependencies.DoctorEffects.WorktreeExists = func(string) bool { return false }
	fixture.options.Dependencies.DoctorEffects.SameSession = func(left, right *taskstate.AgentSession) (bool, error) {
		if left == nil || right == nil {
			return false, nil
		}
		leftID, rightID := strings.TrimSpace(left.ID), strings.TrimSpace(right.ID)
		leftPath, rightPath := strings.TrimSpace(left.LogPath), strings.TrimSpace(right.LogPath)
		if leftID == "" || rightID == "" || leftPath == "" || rightPath == "" {
			return false, nil
		}
		return leftID == rightID && filepath.Clean(leftPath) == filepath.Clean(rightPath), nil
	}
	fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		return nil, fmt.Errorf("unexpected task backend for %s", source.Repository.ID)
	}
	fixture.options.Dependencies.ProcessProbe = func(int) (agentexec.ProcessLiveness, error) { return agentexec.ProcessAbsent, nil }
	fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "no supplied usage"}}
	}
	fixture.options.Dependencies.RandIntN = func(int) int { return 0 }
	return fixture
}

func commandWorkflowRoot(t *testing.T) string {
	return "/fixture/command-workflows/" + t.Name()
}

func (f *workflowFixture) execute(args ...string) (string, string, error) {
	f.t.Helper()
	return executeRootCommand(cli.NewRootCommandWithOptions(f.options), args...)
}

func (f *workflowFixture) executeContext(ctx context.Context, args ...string) (string, string, error) {
	f.t.Helper()
	var stdout, stderr bytes.Buffer
	command := cli.NewRootCommandWithOptions(f.options)
	command.SetIn(bytes.NewReader(nil))
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetArgs(args)
	err := command.ExecuteContext(ctx)
	return stdout.String(), stderr.String(), err
}

func (f *workflowFixture) mustExecute(args ...string) (string, string) {
	f.t.Helper()
	stdout, stderr, err := f.execute(args...)
	require.NoError(f.t, err, "command %v; stderr: %s", args, stderr)
	return stdout, stderr
}

func (f *workflowFixture) executeWithInput(input string, args ...string) (string, string, error) {
	f.t.Helper()
	var stdout, stderr bytes.Buffer
	command := cli.NewRootCommandWithOptions(f.options)
	command.SetIn(strings.NewReader(input))
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetArgs(args)
	err := command.Execute()
	return stdout.String(), stderr.String(), err
}

func (f *workflowFixture) loadFinalRegistry() registry.Registry {
	f.t.Helper()
	finalRegistry, err := f.registryStore.Load()
	require.NoError(f.t, err, "load final registry")
	return finalRegistry
}

func executeRootCommand(command *cobra.Command, args ...string) (string, string, error) {
	var stdout, stderr bytes.Buffer
	command.SetIn(bytes.NewReader(nil))
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetArgs(args)
	err := command.Execute()
	return stdout.String(), stderr.String(), err
}

func (f *workflowFixture) setConfig(section string, value any) {
	f.t.Helper()
	f.config[section] = value
	f.saveConfig()
}

func (f *workflowFixture) saveConfig() {
	f.t.Helper()
	require.NoError(f.t, state.SeedMemoryConfigYAML(f.paths, "config.yaml", f.config))
}

func (f *workflowFixture) withRegisteredRepos(repos ...registry.Repo) {
	f.t.Helper()
	require.NoError(f.t, f.registryStore.Save(registry.Registry{Repos: repos}))
}

func aRegisteredRepo(id string) registry.Repo {
	return registry.Repo{ID: id, Name: id, Path: "/fixture/repos/" + id, DefaultBranch: "main", BeadsMode: registry.BeadsModeLocal, BeadsPrefix: id}
}

// executeContended advances lock timeouts on a virtual clock.
func (f *workflowFixture) executeContended(args ...string) (stdout, stderr string, err error) {
	f.t.Helper()
	start := time.Now()
	synctest.Test(f.t, func(t *testing.T) {
		// Receipts written before contention must not predate real-time setup.
		time.Sleep(time.Until(start))
		stdout, stderr, err = f.execute(args...)
	})
	return stdout, stderr, err
}

func (f *workflowFixture) assertMutationLockHeld() {
	f.t.Helper()
	synctest.Test(f.t, func(t *testing.T) {
		err := state.WithGlobalMutationLock(f.paths, "competing mutation", func() error {
			t.Fatal("command did not hold the global lock")
			return nil
		})
		var locked *state.LockAcquisitionError
		require.ErrorAs(t, err, &locked)
		require.ErrorIs(t, err, fs.ErrExist)
	})
}

// holdMutationLock synchronizes a competing invocation without sleeps or subprocesses.
func holdMutationLock(t *testing.T, paths state.Paths) func() {
	t.Helper()
	acquired := make(chan error, 1)
	release := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		err := state.WithGlobalMutationLock(paths, "competing invocation", func() error {
			acquired <- nil
			<-release
			return nil
		})
		if err != nil {
			acquired <- err
		}
		finished <- err
	}()
	var once sync.Once
	unlock := func() { once.Do(func() { close(release); require.NoError(t, <-finished) }) }
	t.Cleanup(unlock)
	require.NoError(t, <-acquired)
	return unlock
}
