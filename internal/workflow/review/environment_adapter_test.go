//go:build adapter

//nolint:testpackage // Exercises private review-command process adapter directly.
package review

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/testguard"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractReviewCommandUsesScopedEnvironment(t *testing.T) {
	t.Setenv("ORPHEUS_HOST_LEAK", "leaked")

	hostDir := testutil.CanonicalTempDir(t)
	require.NoError(t, testguard.WriteExecutable(
		filepath.Join(hostDir, "review-check"),
		[]byte("#!/bin/sh\nprintf 'host:%s/%s/%s' \"$INVOCATION_SCOPE\" \"$STEP_SCOPE\" \"${ORPHEUS_HOST_LEAK-unset}\"\n"),
	))
	t.Setenv("PATH", hostDir)

	scopedDir := testutil.CanonicalTempDir(t)
	scopedBinary := filepath.Join(scopedDir, "review-check")
	require.NoError(t, testguard.WriteExecutable(
		scopedBinary,
		[]byte("#!/bin/sh\nprintf 'scoped:%s/%s/%s' \"$INVOCATION_SCOPE\" \"$STEP_SCOPE\" \"${ORPHEUS_HOST_LEAK-unset}\"\n"),
	))

	var output bytes.Buffer
	exitCode, err := runStepCommandWithOutput(pipelineRunOptions{
		Context:      context.Background(),
		Workdir:      testutil.CanonicalTempDir(t),
		Environment:  map[string]string{"PATH": scopedDir, "INVOCATION_SCOPE": "isolated", "STEP_SCOPE": "stale"},
		Presentation: Presentation{Stdout: io.Discard, Stderr: io.Discard},
	}, Step{Command: "review-check"}, map[string]string{"STEP_SCOPE": "step"}, &output, io.Discard)
	require.NoError(t, err)
	require.NotNil(t, exitCode)
	assert.Equal(t, 0, *exitCode)
	assert.Equal(t, "scoped:isolated/step/unset", output.String())

	// Nil environment inherits host PATH and applies step overrides.
	output.Reset()
	exitCode, err = runStepCommandWithOutput(pipelineRunOptions{
		Context:      context.Background(),
		Workdir:      testutil.CanonicalTempDir(t),
		Presentation: Presentation{Stdout: io.Discard, Stderr: io.Discard},
	}, Step{Command: "review-check"}, map[string]string{"INVOCATION_SCOPE": "host", "STEP_SCOPE": "step"}, &output, io.Discard)
	require.NoError(t, err)
	require.NotNil(t, exitCode)
	assert.Equal(t, 0, *exitCode)
	assert.Equal(t, "host:host/step/leaked", output.String())

	// Explicit executable path runs even when PATH is absent.
	output.Reset()
	exitCode, err = runStepCommandWithOutput(pipelineRunOptions{
		Context:      context.Background(),
		Workdir:      testutil.CanonicalTempDir(t),
		Environment:  map[string]string{"INVOCATION_SCOPE": "direct"},
		Presentation: Presentation{Stdout: io.Discard, Stderr: io.Discard},
	}, Step{Command: scopedBinary}, map[string]string{"STEP_SCOPE": "step"}, &output, io.Discard)
	require.NoError(t, err)
	require.NotNil(t, exitCode)
	assert.Equal(t, 0, *exitCode)
	assert.Equal(t, "scoped:direct/step/unset", output.String())

	// Scoped miss, absent PATH, and empty PATH must not fall back to host PATH.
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
			code, runErr := runStepCommandWithOutput(pipelineRunOptions{
				Context:      context.Background(),
				Workdir:      testutil.CanonicalTempDir(t),
				Environment:  tc.env,
				Presentation: Presentation{Stdout: io.Discard, Stderr: io.Discard},
			}, Step{Command: "review-check"}, map[string]string{"STEP_SCOPE": "step"}, io.Discard, io.Discard)
			assert.Nil(t, code)
			require.ErrorIs(t, runErr, exec.ErrNotFound)
		})
	}
}
