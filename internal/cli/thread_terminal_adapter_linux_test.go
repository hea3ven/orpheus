//go:build integration

//nolint:testpackage // Exercises the inline terminal boundary without a workflow controller.
package cli

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/spf13/cobra"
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

	result, err := runThreadBrowser(command, newPromptInput(terminal, TerminalCapabilities{}), review.ManualStepPrompt{}, TerminalCapabilities{}.withDefaults(), true)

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
	}{
		{name: "finish", keys: finish, approve: true},
		{name: "cancel", keys: "n\x1b[200~Draft that must not submit\x1b[201~\x13\x03"},
		{name: "Finish output fails before answer", keys: finish, failOn: choices},
		{name: "shutdown output fails after answer", keys: finish, failOn: "\x1b[?2004l", approve: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			master, terminal := openPromptPTY(t)
			fd := int(terminal.Fd())
			before, err := unix.IoctlGetTermios(fd, unix.TCGETS)
			require.NoError(t, err)
			command := &cobra.Command{}
			command.SetIn(terminal)
			output := new(synchronizedBuffer) // Redirected stderr: writable, but not a TTY.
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
			go func() {
				result, err := runThreadBrowser(command, newPromptInput(terminal, TerminalCapabilities{}), review.ManualStepPrompt{}, TerminalCapabilities{}.withDefaults(), true)
				done <- outcome{result, err}
			}()
			require.Eventually(t, func() bool {
				settings, err := unix.IoctlGetTermios(fd, unix.TCGETS)
				return err == nil && settings.Lflag&unix.ICANON == 0
			}, time.Second, time.Millisecond, "browser did not enter raw mode")
			require.Eventually(t, func() bool {
				return strings.Contains(output.String(), "Review threads")
			}, time.Second, time.Millisecond, "redirected stderr did not show the thread index")
			_, err = master.WriteString(tc.keys)
			require.NoError(t, err)
			if tc.approve {
				require.Eventually(t, func() bool {
					return strings.Contains(output.String(), choices)
				}, time.Second, time.Millisecond, "redirected stderr did not show Finish choices")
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
		})
	}
}
