//go:build adapter

package agentexec_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/testguard"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractAttachedLauncherForwardsWorkingDirectoryArgumentsAndStreams(t *testing.T) {
	hostDir := testutil.CanonicalTempDir(t)
	require.NoError(t, testguard.WriteExecutable(filepath.Join(hostDir, "probe"), []byte("#!/bin/sh\nprintf 'host-probe'\nexit 0\n")))
	t.Setenv("PATH", hostDir)
	t.Setenv("ORPHEUS_HOST_LEAK", "leaked")

	workdir := testutil.CanonicalTempDir(t)
	marker := filepath.Join(testutil.CanonicalTempDir(t), "invocation")
	binDir := testutil.CanonicalTempDir(t)
	probe := filepath.Join(binDir, "probe")
	if err := testguard.WriteExecutable(probe, []byte("#!/bin/sh\nprintf 'stdout:%s/%s/%s' \"$INVOCATION_SCOPE\" \"$AGENT_VALUE\" \"${ORPHEUS_HOST_LEAK-unset}\"\nprintf 'stderr:%s' \"$AGENT_VALUE\" >&2\nprintf '%s|%s|%s' \"$PWD\" \"$2\" \"$3\" > \"$1\"\nexit 7\n")); err != nil {
		t.Fatalf("write probe: %v", err)
	}
	stdout := new(bytes.Buffer)
	stderr := new(bytes.Buffer)
	var exits []agentexec.ProcessExit
	var outputAtExit string
	before := time.Now().UTC()

	err := (agentexec.AttachedLauncher{Environment: map[string]string{
		"PATH":             binDir,
		"INVOCATION_SCOPE": "isolated",
		"AGENT_VALUE":      "stale",
	}}).Run(
		context.Background(),
		agentexec.Command{Name: "probe", Command: "probe", Args: []string{marker, "first", "second"}},
		agentexec.LaunchOptions{
			Dir: workdir, Env: map[string]string{"AGENT_VALUE": "forwarded"}, Stdout: stdout, Stderr: stderr,
			OnExit: func(exit agentexec.ProcessExit) {
				exits = append(exits, exit)
				outputAtExit = stdout.String() + "|" + stderr.String()
			},
		},
	)

	if err == nil || !strings.Contains(err.Error(), "exit status 7") {
		t.Fatalf("Run() error = %v, want exit status 7", err)
	}
	require.Len(t, exits, 1)
	assert.Positive(t, exits[0].PID)
	assert.Equal(t, 7, exits[0].Code)
	assert.False(t, exits[0].At.Before(before))
	assert.False(t, exits[0].At.After(time.Now().UTC()))
	assert.Equal(t, "stdout:isolated/forwarded/unset|stderr:forwarded", outputAtExit, "exit must be observed after output has drained")
	if stdout.String() != "stdout:isolated/forwarded/unset" || stderr.String() != "stderr:forwarded" {
		t.Fatalf("streams = %q/%q, want forwarded output", stdout, stderr)
	}
	content, readErr := os.ReadFile(marker)
	if readErr != nil {
		t.Fatalf("read invocation marker: %v", readErr)
	}
	if got, want := string(content), workdir+"|first|second"; got != want {
		t.Fatalf("invocation = %q, want %q", got, want)
	}
}

func TestIntegrationAdapterContractAttachedLauncherRunsExplicitExecutableWithoutPath(t *testing.T) {
	t.Setenv("ORPHEUS_HOST_LEAK", "leaked")
	workdir := testutil.CanonicalTempDir(t)
	probe := filepath.Join(workdir, "explicit-agent")
	require.NoError(t, testguard.WriteExecutable(probe, []byte("#!/bin/sh\nprintf '%s/%s' \"$AGENT_VALUE\" \"${ORPHEUS_HOST_LEAK-unset}\"\n")))
	var stdout bytes.Buffer

	err := (agentexec.AttachedLauncher{Environment: map[string]string{}}).Run(
		context.Background(),
		agentexec.Command{Name: "explicit", Command: probe},
		agentexec.LaunchOptions{
			Dir:    workdir,
			Env:    map[string]string{"AGENT_VALUE": "direct"},
			Stdout: &stdout,
		},
	)

	require.NoError(t, err)
	assert.Equal(t, "direct/unset", stdout.String())
}

func TestIntegrationAdapterContractAttachedLauncherMissingExecutableDoesNotReportProcessStarted(t *testing.T) {
	hostDir := testutil.CanonicalTempDir(t)
	hostProbe := filepath.Join(hostDir, "missing-agent")
	require.NoError(t, testguard.WriteExecutable(hostProbe, []byte("#!/bin/sh\nexit 0\n")))
	t.Setenv("PATH", hostDir)

	emptyDir := testutil.CanonicalTempDir(t)
	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{name: "scoped PATH miss", env: map[string]string{"PATH": emptyDir}},
		{name: "absent PATH", env: map[string]string{}},
		{name: "empty PATH", env: map[string]string{"PATH": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started, exited := false, false
			launcher := agentexec.AttachedLauncher{Environment: tc.env}

			err := launcher.Run(context.Background(), agentexec.Command{Name: "missing", Command: "missing-agent"}, agentexec.LaunchOptions{
				Dir:     testutil.CanonicalTempDir(t),
				OnStart: func(int) error { started = true; return nil },
				OnExit:  func(agentexec.ProcessExit) { exited = true },
			})

			var startError *agentexec.StartError
			require.ErrorAs(t, err, &startError)
			require.ErrorIs(t, err, exec.ErrNotFound)
			assert.ErrorContains(t, err, `executable "missing-agent" not found; check the agent profile command or PATH`)
			assert.False(t, started)
			assert.False(t, exited, "a start failure has no process exit to observe")
		})
	}
}
