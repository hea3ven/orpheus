//go:build adapter

package beads_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/tasksource/beads"
	"github.com/hea3ven/orpheus/internal/testguard"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractCommandRunnerSanitizesBeadsEnvironment(t *testing.T) {
	t.Setenv("BEADS_DIR", "/fixture/host-beads")
	t.Setenv("BD_DISABLE_METRICS", "host-metrics")
	t.Setenv("ORPHEUS_HOST_LEAK", "leaked")

	hostDir := testutil.CanonicalTempDir(t)
	hostBin := filepath.Join(hostDir, "bd")
	require.NoError(t, testguard.WriteExecutable(hostBin, []byte("#!/bin/sh\nprintf 'BIN=host\\n'\nprintf 'BEADS_DIR=%s\\n' \"${BEADS_DIR-unset}\"\nprintf 'BD_NON_INTERACTIVE=%s\\n' \"${BD_NON_INTERACTIVE-unset}\"\nprintf 'BD_DISABLE_METRICS=%s\\n' \"${BD_DISABLE_METRICS-unset}\"\nprintf 'ORPHEUS_HOST_LEAK=%s\\n' \"${ORPHEUS_HOST_LEAK-unset}\"\n")))
	t.Setenv("PATH", hostDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	scopedDir := testutil.CanonicalTempDir(t)
	scopedBin := filepath.Join(scopedDir, "bd")
	require.NoError(t, testguard.WriteExecutable(scopedBin, []byte("#!/bin/sh\nprintf 'BIN=scoped\\n'\nprintf 'BEADS_DIR=%s\\n' \"${BEADS_DIR-unset}\"\nprintf 'BD_NON_INTERACTIVE=%s\\n' \"${BD_NON_INTERACTIVE-unset}\"\nprintf 'BD_DISABLE_METRICS=%s\\n' \"${BD_DISABLE_METRICS-unset}\"\nprintf 'ORPHEUS_HOST_LEAK=%s\\n' \"${ORPHEUS_HOST_LEAK-unset}\"\n")))

	for _, tc := range []struct {
		name     string
		runner   beads.CommandRunner
		wantBin  string
		metrics  string
		hostLeak string
	}{
		{
			name:     "explicit scoped path",
			runner:   beads.CommandRunner{Environment: map[string]string{"BEADS_DIR": "/fixture/wrong", "PATH": scopedDir}},
			wantBin:  "scoped",
			metrics:  "unset",
			hostLeak: "unset",
		},
		{
			name:     "isolated fixture",
			runner:   isolatedBeadsRunner(t, scopedBin),
			wantBin:  "scoped",
			metrics:  "1",
			hostLeak: "unset",
		},
		{
			name:     "explicit binary without PATH",
			runner:   beads.CommandRunner{Binary: scopedBin, Environment: map[string]string{}},
			wantBin:  "scoped",
			metrics:  "unset",
			hostLeak: "unset",
		},
		{
			name:     "nil environment inherits host PATH and sanitizes",
			runner:   beads.CommandRunner{},
			wantBin:  "host",
			metrics:  "host-metrics",
			hostLeak: "leaked",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := tc.runner.Run(testutil.CanonicalTempDir(t), "context")
			if err != nil {
				t.Fatalf("run fake bd: %v", err)
			}
			if !strings.Contains(result.Stdout, "BIN="+tc.wantBin+"\n") {
				t.Fatalf("stdout = %q, want BIN=%s", result.Stdout, tc.wantBin)
			}
			if strings.Contains(result.Stdout, "BEADS_DIR=/fixture/wrong") || !strings.Contains(result.Stdout, "BEADS_DIR=unset") {
				t.Fatalf("stdout = %q, want sanitized BEADS_DIR", result.Stdout)
			}
			if !strings.Contains(result.Stdout, "BD_NON_INTERACTIVE=1") {
				t.Fatalf("stdout = %q, want BD_NON_INTERACTIVE=1", result.Stdout)
			}
			if !strings.Contains(result.Stdout, "BD_DISABLE_METRICS="+tc.metrics+"\n") {
				t.Fatalf("stdout = %q, want BD_DISABLE_METRICS=%s", result.Stdout, tc.metrics)
			}
			if !strings.Contains(result.Stdout, "ORPHEUS_HOST_LEAK="+tc.hostLeak+"\n") {
				t.Fatalf("stdout = %q, want ORPHEUS_HOST_LEAK=%s", result.Stdout, tc.hostLeak)
			}
		})
	}
}

func TestIntegrationAdapterContractCommandRunnerMissingExecutableDoesNotFallBackToHostPath(t *testing.T) {
	hostDir := testutil.CanonicalTempDir(t)
	require.NoError(t, testguard.WriteExecutable(filepath.Join(hostDir, "bd"), []byte("#!/bin/sh\nexit 0\n")))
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
			runner := beads.CommandRunner{Environment: tc.env}
			_, err := runner.Run(testutil.CanonicalTempDir(t), "context")
			require.ErrorIs(t, err, exec.ErrNotFound)

			root := newRootWithBeadsDir(t)
			_, inspectErr := beads.InspectLocalWithRunner(root, runner)
			require.ErrorIs(t, inspectErr, exec.ErrNotFound)
			assert.ErrorContains(t, inspectErr, "bd executable not found; install Beads or ensure bd is on PATH")
		})
	}
}
