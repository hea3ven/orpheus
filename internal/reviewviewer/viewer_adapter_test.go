//go:build adapter

//nolint:testpackage // Exercises private viewer and Hunk session adapters directly.
package reviewviewer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/testguard"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractHunkNotesUseScopedEnvironment(t *testing.T) {
	t.Parallel()

	binDir := testutil.CanonicalTempDir(t)
	binary := filepath.Join(binDir, "hunk")
	script := `#!/bin/sh
[ "$HUNK_SCOPE" = isolated ] || exit 17
if [ "$1" = session ] && [ "$2" = list ] && [ "$3" = --json ]; then
  printf '{"sessions":[{"sessionId":"session-1","pid":4242}]}\n'
  exit 0
fi
if [ "$1" = session ] && [ "$2" = comment ] && [ "$3" = list ] && [ "$4" = session-1 ]; then
  printf '{"comments":[]}\n'
  exit 0
fi
exit 19
`
	if err := testguard.WriteExecutable(binary, []byte(script)); err != nil {
		t.Fatalf("write hunk: %v", err)
	}
	workdir := testutil.CanonicalTempDir(t)
	env := map[string]string{"PATH": binDir, "HUNK_SCOPE": "isolated"}
	sessionID, err := findHunkSession(context.Background(), workdir, env, 4242)
	if err != nil {
		t.Fatalf("find hunk session: %v", err)
	}
	if sessionID != "session-1" {
		t.Fatalf("sessionID = %q, want session-1", sessionID)
	}
	comments, err := captureHunkUserNotes(context.Background(), workdir, env, sessionID)
	if err != nil {
		t.Fatalf("capture hunk notes: %v", err)
	}
	if len(comments) != 0 {
		t.Fatalf("comments = %#v, want empty", comments)
	}
}

func TestIntegrationAdapterContractViewersReceiveLiteralHistoricalFileAndAttachedInput(t *testing.T) {
	bin := testutil.CanonicalTempDir(t)
	workdir := testutil.CanonicalTempDir(t)
	for _, viewer := range []string{"git", "hunk"} {
		t.Run(viewer, func(t *testing.T) {
			invokedPath := filepath.Join(workdir, "invoked-"+viewer)
			// A session query would leave a trace: read-only evidence must not
			// even ask Hunk for user notes.
			script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = session ]; then : > queried; exit 1; fi
: > %s
read -r answer
printf '%%s\n' "$answer" "$GIT_LITERAL_PATHSPECS" "$LESS" "$@"
`, shellQuoteViewerAdapter(invokedPath))
			require.NoError(t, testguard.WriteExecutable(filepath.Join(bin, viewer), []byte(script)))
			callerEnv := map[string]string{"PATH": bin}
			opts := Options{Workdir: workdir, Environment: callerEnv, Stderr: io.Discard}
			for _, empty := range []Request{
				{Context: t.Context(), Viewer: viewer, From: "", To: "retained"},
				{Context: t.Context(), Viewer: viewer, From: "older", To: ""},
			} {
				_, err := Open(opts, empty)
				require.ErrorContains(t, err, "viewer requires both retained commits")
			}
			assert.NoFileExists(t, invokedPath, "empty endpoints must be refused before launching viewer")

			var out bytes.Buffer
			opts.Stderr = &out
			notes, err := Open(opts, Request{
				Context: t.Context(), Viewer: viewer, From: "older", To: "retained", Path: "[file] with spaces", ReadOnly: true, Stdin: strings.NewReader("attached\n"),
			})
			require.NoError(t, err)
			assert.Empty(t, notes)
			if viewer == "git" {
				assert.Equal(t, "attached\n1\nR\n--paginate\ndiff\n--no-renames\n--no-ext-diff\n--no-textconv\nolder\nretained\n--\n[file] with spaces\n", out.String())
			} else {
				assert.Equal(t, "attached\n1\n\ndiff\nolder\nretained\n--\n[file] with spaces\n", out.String())
			}
			assert.NoFileExists(t, filepath.Join(workdir, "queried"))
			assert.Equal(t, map[string]string{"PATH": bin}, callerEnv, "viewer launch must not mutate caller environment map")
		})
	}
}

func TestIntegrationAdapterContractHunkViewerCapturesNotesAfterCommandExit(t *testing.T) {
	t.Run("bound-to-launched-session-when-other-window-stays-open", func(t *testing.T) {
		workdir := testutil.CanonicalTempDir(t)
		controlDir := testutil.CanonicalTempDir(t)
		binDir := testutil.CanonicalTempDir(t)
		pidPath := filepath.Join(controlDir, "viewer.pid")
		capturedPath := filepath.Join(controlDir, "captured")
		exitedPath := filepath.Join(controlDir, "exited")

		installBoundHunkStandIn(t, binDir, workdir, pidPath, capturedPath, exitedPath, false)
		viewer := writeViewerAdapterScript(t, workdir, "hunk-viewer", fmt.Sprintf(`#!/bin/sh
printf '%%s' "$$" > %s
i=0
while [ ! -f %s ] && [ "$i" -lt 200 ]; do
  i=$((i + 1))
  sleep 0.01
done
[ -f %s ] || exit 70
: > %s
`, shellQuoteViewerAdapter(pidPath), shellQuoteViewerAdapter(capturedPath), shellQuoteViewerAdapter(capturedPath), shellQuoteViewerAdapter(exitedPath)))

		exitCode, notes, err := runViewer(context.Background(), Options{
			Workdir:     workdir,
			Environment: map[string]string{"PATH": binDir + string(os.PathListSeparator) + os.Getenv("PATH")},
			Stderr:      io.Discard,
		}, viewer, nil, nil, true)

		require.NoError(t, err)
		require.NotNil(t, exitCode)
		assert.Equal(t, 0, *exitCode)
		require.Len(t, notes, 1)
		assert.Equal(t, "user:launched", notes[0].NoteID)
		assert.Equal(t, "launched viewer note", notes[0].Body)
	})

	t.Run("late-note-on-launched-session-after-exit", func(t *testing.T) {
		workdir := testutil.CanonicalTempDir(t)
		controlDir := testutil.CanonicalTempDir(t)
		binDir := testutil.CanonicalTempDir(t)
		pidPath := filepath.Join(controlDir, "viewer.pid")
		capturedPath := filepath.Join(controlDir, "captured")
		exitedPath := filepath.Join(controlDir, "exited")

		installBoundHunkStandIn(t, binDir, workdir, pidPath, capturedPath, exitedPath, true)
		viewer := writeViewerAdapterScript(t, workdir, "hunk-viewer", fmt.Sprintf(`#!/bin/sh
printf '%%s' "$$" > %s
i=0
while [ ! -f %s ] && [ "$i" -lt 200 ]; do
  i=$((i + 1))
  sleep 0.01
done
[ -f %s ] || exit 70
: > %s
`, shellQuoteViewerAdapter(pidPath), shellQuoteViewerAdapter(capturedPath), shellQuoteViewerAdapter(capturedPath), shellQuoteViewerAdapter(exitedPath)))

		exitCode, notes, err := runViewer(context.Background(), Options{
			Workdir:     workdir,
			Environment: map[string]string{"PATH": binDir + string(os.PathListSeparator) + os.Getenv("PATH")},
			Stderr:      io.Discard,
		}, viewer, nil, nil, true)

		require.NoError(t, err)
		require.NotNil(t, exitCode)
		assert.Equal(t, 0, *exitCode)
		require.Len(t, notes, 1)
		assert.Equal(t, "user:late", notes[0].NoteID)
		assert.Equal(t, "late note", notes[0].Body)
	})

	t.Run("unidentified-session-skips-unrelated-window", func(t *testing.T) {
		workdir := testutil.CanonicalTempDir(t)
		binDir := testutil.CanonicalTempDir(t)
		script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "session" ] && [ "$2" = "list" ] && [ "$3" = "--json" ]; then
  printf '{"sessions":[{"sessionId":"other-window","pid":999999,"repoRoot":%q}]}\n'
  exit 0
fi
if [ "$1" = "session" ] && [ "$2" = "comment" ] && [ "$3" = "list" ]; then
  printf '{"comments":[{"noteId":"user:other","source":"user","filePath":"other.go","body":"unrelated window note"}]}\n'
  exit 0
fi
exit 65
`, workdir)
		require.NoError(t, testguard.WriteExecutable(filepath.Join(binDir, "hunk"), []byte(script)))
		viewer := writeViewerAdapterScript(t, workdir, "unregistered-viewer", "#!/bin/sh\nexit 0\n")

		exitCode, notes, err := runViewer(context.Background(), Options{
			Workdir:     workdir,
			Environment: map[string]string{"PATH": binDir + string(os.PathListSeparator) + os.Getenv("PATH")},
			Stderr:      io.Discard,
		}, viewer, nil, nil, true)

		require.ErrorIs(t, err, ErrHunkSessionUnidentified)
		require.NotNil(t, exitCode)
		assert.Equal(t, 0, *exitCode)
		assert.Empty(t, notes)
	})
}

func installBoundHunkStandIn(t *testing.T, binDir, workdir, pidPath, capturedPath, exitedPath string, keepAfterExit bool) {
	t.Helper()

	launchedNote := `{"comments":[{"noteId":"user:launched","source":"user","filePath":"launched.go","newRange":[10,10],"body":"launched viewer note"}]}`
	lateNote := `{"comments":[{"noteId":"user:late","source":"user","filePath":"late.go","newRange":[42,42],"body":"late note"}]}`
	otherNote := `{"comments":[{"noteId":"user:other","source":"user","filePath":"other.go","newRange":[1,1],"body":"unrelated window note"}]}`
	afterExitBranch := "exit 1"
	if keepAfterExit {
		afterExitBranch = fmt.Sprintf("printf '%%s\\n' %s; exit 0", shellQuoteViewerAdapter(lateNote))
	}
	script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "session" ] && [ "$2" = "list" ] && [ "$3" = "--json" ]; then
  if [ -f %s ] && [ ! -f %s ]; then
    pid=$(cat %s)
    printf '{"sessions":[{"sessionId":"other-window","pid":999999,"repoRoot":%q},{"sessionId":"launched-session","pid":%%s,"repoRoot":%q}]}\n' "$pid"
  else
    printf '{"sessions":[{"sessionId":"other-window","pid":999999,"repoRoot":%q}]}\n'
  fi
  exit 0
fi
if [ "$1" = "session" ] && [ "$2" = "comment" ] && [ "$3" = "list" ]; then
  if [ "$4" = "--repo" ]; then
    printf '%%s\n' %s
    exit 0
  fi
  if [ "$4" = "launched-session" ]; then
    if [ -f %s ]; then
      %s
    fi
    : > %s
    printf '%%s\n' %s
    exit 0
  fi
  if [ "$4" = "other-window" ]; then
    printf '%%s\n' %s
    exit 0
  fi
fi
printf 'unexpected fake hunk call: %%s\n' "$*" >&2
exit 65
`,
		shellQuoteViewerAdapter(pidPath),
		shellQuoteViewerAdapter(exitedPath),
		shellQuoteViewerAdapter(pidPath),
		workdir,
		workdir,
		workdir,
		shellQuoteViewerAdapter(otherNote),
		shellQuoteViewerAdapter(exitedPath),
		afterExitBranch,
		shellQuoteViewerAdapter(capturedPath),
		shellQuoteViewerAdapter(launchedNote),
		shellQuoteViewerAdapter(otherNote),
	)
	require.NoError(t, testguard.WriteExecutable(filepath.Join(binDir, "hunk"), []byte(script)))
}

func mustReadViewerAdapterFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func writeViewerAdapterScript(t *testing.T, dir string, name string, content string) string {
	t.Helper()

	path := filepath.Join(dir, name+".sh")
	if err := testguard.WriteExecutable(path, []byte(content)); err != nil {
		t.Fatalf("write script: %v", err)
	}
	return path
}

func shellQuoteViewerAdapter(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func TestIntegrationAdapterContractHunkViewerHandlesMissingSessionAndExitFailure(t *testing.T) {
	for _, code := range []int{0, 7} {
		t.Run(fmt.Sprintf("exit-%d", code), func(t *testing.T) {
			workdir := testutil.CanonicalTempDir(t)
			binDir := testutil.CanonicalTempDir(t)
			pollLog := filepath.Join(binDir, "polls")
			hunk := fmt.Sprintf(`#!/bin/sh
[ "$*" = "session list --json" ] || exit 65
[ "$PWD" = "%s" ] || exit 66
[ "$INVOCATION_SCOPE" = isolated ] || exit 67
printf 'poll\n' >> %s
printf 'no active session\n' >&2
exit 1
`, workdir, shellQuoteViewerAdapter(pollLog))
			if err := testguard.WriteExecutable(filepath.Join(binDir, "hunk"), []byte(hunk)); err != nil {
				t.Fatal(err)
			}
			manual := writeViewerAdapterScript(t, binDir, "manual", fmt.Sprintf(`#!/bin/sh
printf '%%s/%%s/%%s/%%s' "$PWD" "$1" "$INVOCATION_SCOPE" "$STEP_SCOPE"
printf 'manual stderr\n' >&2
exit %d
`, code))
			var stderr bytes.Buffer
			gotCode, notes, err := runViewer(t.Context(), Options{
				Workdir:     workdir,
				Environment: map[string]string{"PATH": binDir, "INVOCATION_SCOPE": "isolated", "STEP_SCOPE": "step"},
				Stderr:      &stderr,
			}, manual, []string{"argument with spaces"}, nil, true)
			require.NotNil(t, gotCode)
			assert.Equal(t, code, *gotCode)
			if code == 0 {
				require.ErrorIs(t, err, ErrHunkSessionUnidentified)
			} else {
				var exitErr *exec.ExitError
				require.ErrorAs(t, err, &exitErr)
				assert.Equal(t, code, exitErr.ExitCode())
			}
			assert.Empty(t, notes, "missing session must not produce notes")
			assert.Equal(t, workdir+"/argument with spaces/isolated/stepmanual stderr\n", stderr.String())
			assert.GreaterOrEqual(t, strings.Count(string(mustReadViewerAdapterFile(t, pollLog)), "poll\n"), 2, "initial and post-exit capture")
		})
	}
}

func TestIntegrationAdapterContractViewerCancellationStopsAndReapsRunningChild(t *testing.T) {
	cases := []struct {
		name      string
		viewer    string
		withPager bool
		stubborn  bool
	}{
		{name: "git-with-pager", viewer: "git", withPager: true},
		{name: "git-with-stubborn-pager", viewer: "git", withPager: true, stubborn: true},
		{name: "hunk", viewer: "hunk"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.stubborn {
				prev := viewerCancelWaitDelay
				viewerCancelWaitDelay = 100 * time.Millisecond
				t.Cleanup(func() { viewerCancelWaitDelay = prev })
			}
			binDir := testutil.CanonicalTempDir(t)
			workdir := testutil.CanonicalTempDir(t)
			pidPath := filepath.Join(workdir, "viewer.pid")
			pagerPIDPath := filepath.Join(workdir, "pager.pid")
			readyPath := filepath.Join(workdir, "ready")

			var script string
			if tc.withPager {
				pagerTrap := ""
				if tc.stubborn {
					pagerTrap = "trap '' TERM\n"
				}
				pagerPath := writeViewerAdapterScript(t, workdir, "pager", fmt.Sprintf(`#!/bin/sh
%sprintf '%%s' "$$" > %s
: > %s
while :; do sleep 0.05; done
`, pagerTrap, shellQuoteViewerAdapter(pagerPIDPath), shellQuoteViewerAdapter(readyPath)))
				// Match real git --paginate: start a separate pager child (which keeps default
				// SIGTERM unless stubborn) and catch SIGTERM in git while waiting for the pager.
				script = fmt.Sprintf(`#!/bin/sh
printf '%%s' "$$" > %s
%s &
pager=$!
trap ':' TERM
while kill -0 "$pager" 2>/dev/null; do
  wait "$pager"
done
`, shellQuoteViewerAdapter(pidPath), shellQuoteViewerAdapter(pagerPath))
			} else {
				script = fmt.Sprintf(`#!/bin/sh
if [ "$1" = "session" ]; then
  printf '{"sessions":[]}\n'
  exit 0
fi
printf '%%s' "$$" > %s
: > %s
while :; do sleep 0.05; done
`, shellQuoteViewerAdapter(pidPath), shellQuoteViewerAdapter(readyPath))
			}
			require.NoError(t, testguard.WriteExecutable(filepath.Join(binDir, tc.viewer), []byte(script)))

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := Open(Options{
					Workdir:     workdir,
					Environment: map[string]string{"PATH": binDir + string(os.PathListSeparator) + os.Getenv("PATH")},
					Stderr:      io.Discard,
				}, Request{
					Context: ctx,
					Viewer:  tc.viewer,
					From:    "base",
					To:      "rev1",
				})
				done <- err
			}()

			require.Eventually(t, func() bool {
				_, err := os.Stat(readyPath)
				return err == nil
			}, 2*time.Second, 5*time.Millisecond, "viewer did not start")

			viewerPID, err := strconv.Atoi(strings.TrimSpace(string(mustReadViewerAdapterFile(t, pidPath))))
			require.NoError(t, err)
			require.Positive(t, viewerPID)
			var pagerPID int
			if tc.withPager {
				pagerPID, err = strconv.Atoi(strings.TrimSpace(string(mustReadViewerAdapterFile(t, pagerPIDPath))))
				require.NoError(t, err)
				require.Positive(t, pagerPID)
				require.NotEqual(t, viewerPID, pagerPID, "pager must be a separate process from git")
			}

			cancel()
			select {
			case err := <-done:
				require.Error(t, err)
			case <-time.After(3 * time.Second):
				t.Fatal("Open did not return after context cancellation")
			}

			liveness, probeErr := agentexec.ProbePID(viewerPID)
			require.NoError(t, probeErr)
			assert.Equal(t, agentexec.ProcessAbsent, liveness, "canceled viewer child must be stopped and reaped")
			if tc.withPager {
				pagerState, pagerErr := agentexec.ProbePID(pagerPID)
				require.NoError(t, pagerErr)
				assert.Equal(t, agentexec.ProcessAbsent, pagerState, "canceled viewer pager must not remain alive")
			}
		})
	}
}

func TestIntegrationAdapterContractRunHunkBackedManualCommandCanceledBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	exitCode, notes, err := runViewer(ctx, Options{
		Workdir: testutil.CanonicalTempDir(t),
		Stderr:  io.Discard,
	}, "sh", []string{"-c", "true"}, nil, true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("runViewer error = %v, want context canceled", err)
	}
	if exitCode != nil {
		t.Fatalf("exit code = %v, want nil", *exitCode)
	}
	if notes != nil {
		t.Fatalf("notes = %#v, want nil", notes)
	}
}

func TestIntegrationAdapterContractViewerScopedLookupAndIsolation(t *testing.T) {
	hostDir := testutil.CanonicalTempDir(t)
	scopedDir := testutil.CanonicalTempDir(t)
	workdir := testutil.CanonicalTempDir(t)
	for _, binary := range []string{"git", "hunk"} {
		hostScript := "#!/bin/sh\nprintf 'host:%s/%s/%s' \"$LESS\" \"$GIT_LITERAL_PATHSPECS\" \"${ORPHEUS_HOST_LEAK-unset}\"\n"
		scopedScript := "#!/bin/sh\nprintf 'scoped:%s/%s/%s' \"$LESS\" \"$GIT_LITERAL_PATHSPECS\" \"${ORPHEUS_HOST_LEAK-unset}\"\n"
		require.NoError(t, testguard.WriteExecutable(filepath.Join(hostDir, binary), []byte(hostScript)))
		require.NoError(t, testguard.WriteExecutable(filepath.Join(scopedDir, binary), []byte(scopedScript)))
	}
	t.Setenv("PATH", hostDir)
	t.Setenv("ORPHEUS_HOST_LEAK", "leaked")

	// Nil environment inherits host PATH and applies git viewer overrides.
	var out bytes.Buffer
	_, err := Open(Options{Workdir: workdir, Stderr: &out}, Request{
		Context: t.Context(), Viewer: "git", From: "base", To: "rev", ReadOnly: true,
	})
	require.NoError(t, err)
	assert.Equal(t, "host:R/1/leaked", out.String())

	// Scoped environment resolves the scoped binary rather than host PATH and isolates host variables.
	out.Reset()
	_, err = Open(Options{Workdir: workdir, Environment: map[string]string{"PATH": scopedDir}, Stderr: &out}, Request{
		Context: t.Context(), Viewer: "git", From: "base", To: "rev", ReadOnly: true,
	})
	require.NoError(t, err)
	assert.Equal(t, "scoped:R/1/unset", out.String())

	// Scoped miss, absent PATH, and empty PATH must never fall back to host PATH.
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
			for _, viewer := range []string{"git", "hunk"} {
				_, openErr := Open(Options{Workdir: workdir, Environment: tc.env, Stderr: io.Discard}, Request{
					Context: t.Context(), Viewer: viewer, From: "base", To: "rev", ReadOnly: false,
				})
				require.ErrorIs(t, openErr, exec.ErrNotFound)
			}
			_, sessionErr := findHunkSession(t.Context(), workdir, tc.env, 4242)
			require.ErrorIs(t, sessionErr, exec.ErrNotFound)
			_, notesErr := captureHunkUserNotes(t.Context(), workdir, tc.env, "session-1")
			require.ErrorIs(t, notesErr, exec.ErrNotFound)
		})
	}
}
