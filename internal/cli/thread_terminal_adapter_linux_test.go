//go:build integration

//nolint:testpackage // Exercises the full-screen terminal boundary without a workflow controller.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agentexec"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/reviewviewer"
	"github.com/hea3ven/orpheus/internal/testguard"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestIntegrationAdapterContractThreadBrowserRestoresTerminalAfterStartupError(t *testing.T) {
	_, terminal := openPromptPTY(t)
	fd := terminal.Fd()
	before, err := unix.IoctlGetTermios(int(fd), unix.TCGETS)
	require.NoError(t, err)
	require.NotZero(t, before.Lflag&unix.ICANON)

	command := &cobra.Command{}
	command.SetIn(terminal)
	// Let Bubble Tea recognize the TTY, then fail its initial size read.
	// That read happens after stdin entered raw mode but before shutdown is wired.
	var checkedOutput, sawRawInput bool
	command.SetErr(browserStartupOutput{File: terminal, descriptor: func() uintptr {
		if !checkedOutput {
			checkedOutput = true
			return fd
		}
		settings, err := unix.IoctlGetTermios(int(fd), unix.TCGETS)
		sawRawInput = err == nil && settings.Lflag&unix.ICANON == 0
		return ^uintptr(0)
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	command.SetContext(ctx)

	result, err := runThreadBrowser(command, newPromptInput(terminal, TerminalCapabilities{}), review.ManualStepPrompt{Revisions: []review.Revision{{Number: 1, Commit: "one"}}}, TerminalCapabilities{OutputIsTerminal: func(io.Writer) bool { return true }}.withDefaults(), true)
	require.ErrorContains(t, err, "getting terminal size")
	require.True(t, sawRawInput, "startup error must occur after raw mode is enabled")
	require.Nil(t, result.Submission)
	after, err := unix.IoctlGetTermios(int(fd), unix.TCGETS)
	require.NoError(t, err)
	require.Equal(t, before, after, "a startup failure must restore the terminal")
}

type browserStartupOutput struct {
	*os.File
	descriptor func() uintptr
}

func (o browserStartupOutput) Fd() uintptr { return o.descriptor() }

func TestIntegrationAdapterContractThreadBrowserRestoresTerminalAfterPasteAndDecision(t *testing.T) {
	const finish = "n\x1b[200~Paragraph one\n\nParagraph two\x1b[201~\x13\x1b[27uf"
	const choices = "a Approve   b Send back"
	for _, tc := range []struct {
		name, keys string
		failOn     string
		approve    bool
		color      bool
	}{
		{name: "finish", keys: finish, approve: true},
		{name: "color finish", keys: finish, approve: true, color: true},
		{name: "cancel", keys: "n\x1b[200~Draft that must not submit\x1b[201~\x13\x03"},
		{name: "Finish output fails before answer", keys: finish, failOn: choices},
		{name: "shutdown output fails after answer", keys: finish, failOn: "\x1b[?2004l", approve: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TERM", "xterm-256color")
			t.Setenv("CLICOLOR_FORCE", "1")
			master, terminal := openPromptPTY(t)
			fd := int(terminal.Fd())
			before, err := unix.IoctlGetTermios(fd, unix.TCGETS)
			require.NoError(t, err)
			command := &cobra.Command{}
			command.SetIn(terminal)
			output := new(synchronizedBuffer)
			writeErr := errors.New("browser output unavailable")
			command.SetErr(promptTestWriter(func(p []byte) (int, error) {
				if tc.failOn != "" && strings.Contains(string(p), tc.failOn) {
					return 0, writeErr
				}
				return output.Write(p)
			}))
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			command.SetContext(ctx)
			type outcome struct {
				result review.ManualResult
				err    error
			}
			done := make(chan outcome, 1)
			env := map[string]string{"NO_COLOR": ""}
			if tc.color {
				env = map[string]string{}
			}
			frontend := &taskReviewLifecycleFrontend{
				terminal: TerminalCapabilities{OutputIsTerminal: func(io.Writer) bool { return true }}.withDefaults(),
				noColor:  (&invocationDependencies{environment: env}).noColor(),
				command:  command,
				reader:   newPromptInput(terminal, TerminalCapabilities{}),
			}
			presentation, err := frontend.PipelinePresentation(workflow.ReviewAttemptContext{})
			require.NoError(t, err)
			go func() {
				result, err := presentation.PromptManualStep(review.ManualStepPrompt{Revisions: []review.Revision{{Number: 1, Commit: "one"}}})
				done <- outcome{result, err}
			}()
			require.Eventually(t, func() bool {
				settings, err := unix.IoctlGetTermios(fd, unix.TCGETS)
				return err == nil && settings.Lflag&unix.ICANON == 0
			}, time.Second, time.Millisecond, "browser did not enter raw mode")
			require.Eventually(t, func() bool {
				return strings.Contains(output.String(), "Manual review")
			}, time.Second, time.Millisecond, "terminal did not show the timeline")
			_, err = master.WriteString(tc.keys)
			require.NoError(t, err)
			if tc.approve {
				require.Eventually(t, func() bool {
					return strings.Contains(output.String(), choices)
				}, time.Second, time.Millisecond, "terminal did not show Finish choices")
				_, err = master.WriteString("a")
				require.NoError(t, err)
			}
			select {
			case got := <-done:
				if tc.failOn != "" {
					require.ErrorIs(t, got.err, writeErr)
				} else {
					require.NoError(t, got.err)
				}
				if tc.approve && tc.failOn == "" {
					require.NotNil(t, got.result.Submission)
					require.Equal(t, review.ManualApprove, got.result.Submission.Decision)
					require.Equal(t, [][]string{{"Paragraph one\n\nParagraph two"}}, got.result.Submission.Threads.Openings)
				} else {
					require.Nil(t, got.result.Submission)
				}
			case <-ctx.Done():
				t.Fatal("thread browser did not quit after input")
			}
			after, err := unix.IoctlGetTermios(fd, unix.TCGETS)
			require.NoError(t, err)
			require.Equal(t, before, after, "subsequent prompts must receive restored terminal settings")
			if tc.failOn == "" {
				require.Contains(t, output.String(), "\x1b[?1049h")
				require.Contains(t, output.String(), "\x1b[?1049l")
				require.NotContains(t, output.String(), "draft edits discarded")
				if tc.color {
					require.Contains(t, output.String(), "\x1b[36m")
				} else {
					require.NotContains(t, output.String(), "\x1b[36m")
				}
			}
		})
	}
}

type ptyViewerHelperResult struct {
	Canceled  bool   `json:"canceled"`
	Err       string `json:"err"`
	Submitted bool   `json:"submitted"`
	Route     string `json:"route"`
}

func TestIntegrationAdapterContractThreadBrowserRestoresTerminalAcrossViewerInterrupt(t *testing.T) {
	switch os.Getenv("ORPHEUS_PTY_VIEWER_ROLE") {
	case "git":
		runPTYViewerGitHelper(t)
		return
	case "pager":
		runPTYViewerPagerHelper(t)
		return
	case "browser":
		runPTYViewerBrowserHelper(t)
		return
	}

	for _, mode := range []string{"sigint", "ctrl-z", "sigterm"} {
		t.Run(mode, func(t *testing.T) {
			master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
			require.NoError(t, err)
			require.NoError(t, unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0))
			number, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
			require.NoError(t, err)
			slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|unix.O_NOCTTY, 0)
			require.NoError(t, err)

			ptyOut := new(synchronizedBuffer)
			drainDone := make(chan struct{})
			go func() {
				defer close(drainDone)
				_, _ = io.Copy(ptyOut, master)
			}()
			t.Cleanup(func() {
				_ = slave.Close()
				_ = master.Close()
				<-drainDone
			})

			slaveFD := int(slave.Fd())
			require.NoError(t, unix.IoctlSetWinsize(slaveFD, unix.TIOCSWINSZ, &unix.Winsize{Row: 24, Col: 80}))
			before, err := unix.IoctlGetTermios(slaveFD, unix.TCGETS)
			require.NoError(t, err)
			require.NotZero(t, before.Lflag&unix.ICANON)
			require.NotZero(t, before.Lflag&unix.ECHO)
			require.NotZero(t, before.Lflag&unix.ISIG)

			dir := testutil.CanonicalTempDir(t)
			binDir := filepath.Join(dir, "bin")
			require.NoError(t, os.MkdirAll(binDir, 0o755))
			pidPath := filepath.Join(dir, "viewer.pid")
			pagerPIDPath := filepath.Join(dir, "pager.pid")
			readyPath := filepath.Join(dir, "viewer.ready")
			eventPath := filepath.Join(dir, "viewer.event")
			resultPath := filepath.Join(dir, "browser.result")

			// Launch the Go "git" helper role via exec so the direct viewer child PID
			// is the Go helper itself (which traps INT/TERM and spawns a separate pager
			// child sharing the controlling PTY and foreground process group).
			gitScript := fmt.Sprintf(`#!/bin/sh
exec env ORPHEUS_PTY_VIEWER_ROLE=git %q -test.run='^TestIntegrationAdapterContractThreadBrowserRestoresTerminalAcrossViewerInterrupt$'
`, os.Args[0])
			require.NoError(t, testguard.WriteExecutable(filepath.Join(binDir, "git"), []byte(gitScript)))

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			helper := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestIntegrationAdapterContractThreadBrowserRestoresTerminalAcrossViewerInterrupt$")
			helper.Stdin = slave
			helper.Stderr = slave
			var helperStdout bytes.Buffer
			helper.Stdout = &helperStdout
			helper.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
			helper.Env = append(os.Environ(),
				"ORPHEUS_PTY_VIEWER_ROLE=browser",
				"ORPHEUS_PTY_VIEWER_MODE="+mode,
				"ORPHEUS_PTY_VIEWER_BIN_DIR="+binDir,
				"ORPHEUS_PTY_VIEWER_WORKDIR="+dir,
				"ORPHEUS_PTY_VIEWER_PID_FILE="+pidPath,
				"ORPHEUS_PTY_PAGER_PID_FILE="+pagerPIDPath,
				"ORPHEUS_PTY_VIEWER_READY_FILE="+readyPath,
				"ORPHEUS_PTY_VIEWER_EVENT_FILE="+eventPath,
				"ORPHEUS_PTY_VIEWER_RESULT_FILE="+resultPath,
			)
			require.NoError(t, helper.Start())

			require.Eventually(t, func() bool {
				return strings.Contains(ptyOut.String(), "Manual review")
			}, 3*time.Second, 5*time.Millisecond, "browser did not render timeline")
			_, err = master.WriteString("1")
			require.NoError(t, err)
			require.Eventually(t, func() bool {
				return strings.Contains(ptyOut.String(), "Open full diff")
			}, 3*time.Second, 5*time.Millisecond, "browser did not open full-task comparison")
			_, err = master.WriteString("d")
			require.NoError(t, err)

			require.Eventually(t, func() bool {
				_, statErr := os.Stat(readyPath)
				return statErr == nil
			}, 3*time.Second, 5*time.Millisecond, "external viewer pager did not start")

			viewerPID, err := strconv.Atoi(strings.TrimSpace(string(mustReadFile(t, pidPath))))
			require.NoError(t, err)
			require.Positive(t, viewerPID)
			pagerPID, err := strconv.Atoi(strings.TrimSpace(string(mustReadFile(t, pagerPIDPath))))
			require.NoError(t, err)
			require.Positive(t, pagerPID)
			require.NotEqual(t, viewerPID, pagerPID, "pager must be a separate child of git")

			viewerTermios, err := unix.IoctlGetTermios(slaveFD, unix.TCGETS)
			require.NoError(t, err)
			assert.Zero(t, viewerTermios.Lflag&unix.ICANON, "pager must change terminal settings")
			assert.Zero(t, viewerTermios.Lflag&unix.ECHO, "pager must disable echo")
			switch mode {
			case "sigint":
				assert.NotZero(t, viewerTermios.Lflag&unix.ISIG, "git-pager mode keeps ISIG enabled")
				_, err = master.WriteString("\x03")
				require.NoError(t, err)
				require.Eventually(t, func() bool {
					data, readErr := os.ReadFile(eventPath)
					return readErr == nil && strings.Contains(string(data), "sigint")
				}, 3*time.Second, 5*time.Millisecond, "pager did not receive foreground SIGINT")

				liveness, probeErr := agentexec.ProbePID(helper.Process.Pid)
				require.NoError(t, probeErr)
				assert.Equal(t, agentexec.ProcessLive, liveness, "Orpheus must stay alive while pager handles foreground SIGINT")

				_, err = master.WriteString("q")
				require.NoError(t, err)
				require.Eventually(t, func() bool {
					vState, vErr := agentexec.ProbePID(viewerPID)
					pState, pErr := agentexec.ProbePID(pagerPID)
					return vErr == nil && pErr == nil && vState == agentexec.ProcessAbsent && pState == agentexec.ProcessAbsent
				}, 3*time.Second, 5*time.Millisecond, "viewer and pager did not exit after receiving q")
				require.Eventually(t, func() bool {
					current, ioctlErr := unix.IoctlGetTermios(slaveFD, unix.TCGETS)
					return ioctlErr == nil && current.Lflag&unix.ICANON == 0 && current.Lflag&unix.ISIG == 0
				}, 3*time.Second, 5*time.Millisecond, "browser did not return to raw mode after viewer exit")

				_, err = master.WriteString("\x03")
				require.NoError(t, err)
			case "ctrl-z":
				assert.NotZero(t, viewerTermios.Lflag&unix.ISIG, "git-pager mode keeps ISIG enabled")
				fgBefore, fgErr := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPGRP)
				require.NoError(t, fgErr)
				assert.Equal(t, viewerPID, fgBefore, "viewer process group must own the foreground TTY before Ctrl+Z")
				_, err = master.WriteString("\x1a")
				require.NoError(t, err)
				require.Eventually(t, func() bool {
					vState, vErr := agentexec.ProbePID(viewerPID)
					pState, pErr := agentexec.ProbePID(pagerPID)
					return vErr == nil && pErr == nil && vState == agentexec.ProcessAbsent && pState == agentexec.ProcessAbsent
				}, 3*time.Second, 5*time.Millisecond, "stopped viewer and pager must be cleaned up after Ctrl+Z")
				require.Eventually(t, func() bool {
					fg, fgErr := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPGRP)
					return fgErr == nil && fg == helper.Process.Pid
				}, 3*time.Second, 5*time.Millisecond, "browser did not reclaim foreground TTY group after Ctrl+Z")
				require.Eventually(t, func() bool {
					return strings.Contains(ptyOut.String(), "viewer suspended")
				}, 3*time.Second, 5*time.Millisecond, "browser did not report viewer suspension")
				require.Eventually(t, func() bool {
					current, ioctlErr := unix.IoctlGetTermios(slaveFD, unix.TCGETS)
					return ioctlErr == nil && current.Lflag&unix.ICANON == 0 && current.Lflag&unix.ISIG == 0
				}, 3*time.Second, 5*time.Millisecond, "browser did not return to raw mode after Ctrl+Z recovery")

				_, err = master.WriteString("\x03")
				require.NoError(t, err)
			default:
				assert.Zero(t, viewerTermios.Lflag&unix.ISIG, "raw-mode pager disables ISIG")
				require.NoError(t, syscall.Kill(helper.Process.Pid, syscall.SIGTERM))
			}

			require.NoError(t, helper.Wait(), "helper stdout:\n%s\npty output:\n%s", helperStdout.String(), ptyOut.String())

			viewerState, err := agentexec.ProbePID(viewerPID)
			require.NoError(t, err)
			assert.Equal(t, agentexec.ProcessAbsent, viewerState, "git viewer process must not outlive Orpheus")
			pagerState, err := agentexec.ProbePID(pagerPID)
			require.NoError(t, err)
			assert.Equal(t, agentexec.ProcessAbsent, pagerState, "pager child process must not outlive Orpheus")

			resultBytes := mustReadFile(t, resultPath)
			var res ptyViewerHelperResult
			require.NoError(t, json.Unmarshal(resultBytes, &res))
			assert.False(t, res.Submitted, "interrupted review must leave decision unanswered")
			assert.Empty(t, res.Route)
			if mode == "sigterm" {
				assert.True(t, res.Canceled, "SIGTERM during viewer must cancel review cleanly: %+v", res)
			} else {
				assert.False(t, res.Canceled, "handling SIGINT inside pager and pausing cleanly must not error: %+v", res)
				assert.Empty(t, res.Err)
			}

			after, err := unix.IoctlGetTermios(slaveFD, unix.TCGETS)
			require.NoError(t, err)
			assert.Equal(t, before, after, "terminal settings must be restored after viewer exit or cancellation")
		})
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return data
}

func runPTYViewerBrowserHelper(t *testing.T) {
	t.Helper()
	cmd := &cobra.Command{}
	cmd.SetIn(os.Stdin)
	cmd.SetErr(os.Stderr)
	cmd.SetContext(context.Background())

	env := prependPathEnv(os.Environ(), os.Getenv("ORPHEUS_PTY_VIEWER_BIN_DIR"))
	workdir := os.Getenv("ORPHEUS_PTY_VIEWER_WORKDIR")
	prompt := review.ManualStepPrompt{
		Viewer:    "git",
		Baseline:  "base",
		Revisions: []review.Revision{{Number: 1, Commit: "one"}},
		Files: func(review.Comparison) ([]gitmeta.DiffFile, error) {
			return []gitmeta.DiffFile{{Path: "app.go", Added: 1}}, nil
		},
		ViewDiff: func(ctx context.Context, c review.Comparison, path string, input io.Reader) ([]reviewviewer.Note, error) {
			return reviewviewer.Open(reviewviewer.Options{
				Workdir:     workdir,
				Environment: env,
				Stderr:      os.Stderr,
			}, reviewviewer.Request{
				Context: ctx,
				Viewer:  "git",
				From:    c.From,
				To:      c.To,
				Path:    path,
				Stdin:   input,
			})
		},
	}

	result, err := runThreadBrowser(cmd, newPromptInput(os.Stdin, TerminalCapabilities{}), prompt, TerminalCapabilities{OutputIsTerminal: func(io.Writer) bool { return true }}.withDefaults(), true)
	res := ptyViewerHelperResult{
		Canceled:  errors.Is(err, context.Canceled),
		Submitted: result.Submission != nil,
		Route:     string(result.Route),
	}
	if err != nil {
		res.Err = err.Error()
	}
	data, marshalErr := json.Marshal(res)
	require.NoError(t, marshalErr)
	require.NoError(t, os.WriteFile(os.Getenv("ORPHEUS_PTY_VIEWER_RESULT_FILE"), data, 0o600))
}

func prependPathEnv(base []string, dir string) []string {
	result := make([]string, 0, len(base)+1)
	replaced := false
	for _, entry := range base {
		if value, ok := strings.CutPrefix(entry, "PATH="); ok {
			result = append(result, "PATH="+dir+string(os.PathListSeparator)+value)
			replaced = true
			continue
		}
		result = append(result, entry)
	}
	if !replaced {
		result = append(result, "PATH="+dir)
	}
	return result
}

func runPTYViewerGitHelper(t *testing.T) {
	t.Helper()
	require.NoError(t, os.WriteFile(os.Getenv("ORPHEUS_PTY_VIEWER_PID_FILE"), []byte(strconv.Itoa(os.Getpid())), 0o600))

	// Match git --paginate: catch INT and TERM while waiting for the pager child.
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	pager := exec.Command(os.Args[0], "-test.run=^TestIntegrationAdapterContractThreadBrowserRestoresTerminalAcrossViewerInterrupt$")
	pager.Env = append(os.Environ(), "ORPHEUS_PTY_VIEWER_ROLE=pager")
	pager.Stdin = os.Stdin
	pager.Stdout = io.Discard
	pager.Stderr = os.Stderr
	_ = pager.Run()
}

func runPTYViewerPagerHelper(t *testing.T) {
	t.Helper()
	require.NoError(t, os.WriteFile(os.Getenv("ORPHEUS_PTY_PAGER_PID_FILE"), []byte(strconv.Itoa(os.Getpid())), 0o600))

	fd := int(os.Stdin.Fd())
	settings, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	require.NoError(t, err)
	settings.Lflag &^= unix.ICANON | unix.ECHO
	settings.Cc[unix.VMIN], settings.Cc[unix.VTIME] = 1, 0
	mode := os.Getenv("ORPHEUS_PTY_VIEWER_MODE")
	if mode == "sigint" || mode == "ctrl-z" {
		settings.Lflag |= unix.ISIG
	} else {
		settings.Lflag &^= unix.ISIG
	}
	require.NoError(t, unix.IoctlSetTermios(fd, unix.TCSETS, settings))

	if mode == "sigint" {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT)
		defer signal.Stop(sigCh)
		require.NoError(t, os.WriteFile(os.Getenv("ORPHEUS_PTY_VIEWER_READY_FILE"), []byte("ready"), 0o600))
		select {
		case <-sigCh:
			require.NoError(t, os.WriteFile(os.Getenv("ORPHEUS_PTY_VIEWER_EVENT_FILE"), []byte("sigint\n"), 0o600))
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for SIGINT")
		}
		buf := make([]byte, 1)
		_, readErr := os.Stdin.Read(buf)
		require.NoError(t, readErr)
		require.Equal(t, byte('q'), buf[0])
		return
	}

	require.NoError(t, os.WriteFile(os.Getenv("ORPHEUS_PTY_VIEWER_READY_FILE"), []byte("ready"), 0o600))
	select {}
}
