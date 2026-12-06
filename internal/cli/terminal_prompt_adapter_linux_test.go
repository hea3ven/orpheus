//go:build integration

//nolint:testpackage // Exercises the private prompt boundary without running a workflow.
package cli

import (
	"bytes"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestIntegrationAdapterContractPublicationPromptsDiscardTerminalTypeahead(t *testing.T) {
	master, terminal := openPromptPTY(t)
	fd := int(terminal.Fd())
	settings, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	require.NoError(t, err)
	// Let one read fetch multiple lines so the retry must discard read-ahead.
	settings.Lflag &^= unix.ICANON | unix.ECHO
	settings.Cc[unix.VMIN], settings.Cc[unix.VTIME] = 1, 0
	require.NoError(t, unix.IoctlSetTermios(fd, unix.TCSETS, settings))
	require.NoError(t, terminal.SetReadDeadline(time.Now().Add(5*time.Second)))
	queue := func(input string) {
		_, err := master.WriteString(input)
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			pending, err := unix.IoctlGetInt(fd, unix.TIOCINQ)
			return err == nil && pending >= len(input)
		}, time.Second, time.Millisecond, "input %q never reached the terminal queue", input)
	}
	command := &cobra.Command{}
	answers := []string{"invalid\n\n", "i\n\n", "direct-merge\n"}
	var prompts []string
	command.SetErr(promptTestWriter(func(p []byte) (int, error) {
		require.NotEmpty(t, answers, "unexpected prompt: %s", p)
		prompts = append(prompts, string(p))
		queue(answers[0])
		answers = answers[1:]
		return len(p), nil
	}))

	queue("\n")
	view := workflow.View{Publication: &workflow.PublicationView{
		Flow:  string(publication.IntegrationFlowPullRequest),
		Input: work.PublicationInput{Provenance: work.InputReviewed},
	}}
	answer, err := promptPublicationResponse(command, newPromptInput(terminal, TerminalCapabilities{}), view)

	require.NoError(t, err)
	require.Equal(t, delivery.FlowAnswer{Flow: publication.IntegrationFlowDirectMerge}, answer)
	require.Len(t, prompts, 3)
	require.Contains(t, prompts[0], "Publication decision")
	require.Contains(t, prompts[1], "Publication decision")
	require.Contains(t, prompts[2], "Flow [")
}

func TestIntegrationAdapterContractPublicationPromptReportsUnavailableTerminal(t *testing.T) {
	_, terminal := openPromptPTY(t)
	require.NoError(t, terminal.Close())
	var output bytes.Buffer
	command := &cobra.Command{}
	command.SetErr(&output)
	view := workflow.View{Publication: &workflow.PublicationView{Flow: string(publication.IntegrationFlowPullRequest)}}

	answer, err := promptPublicationResponse(command, newPromptInput(terminal, TerminalCapabilities{}), view)

	require.ErrorContains(t, err, "clear terminal input before prompt")
	require.Nil(t, answer)
	require.Empty(t, output.String())
}

func openPromptPTY(t *testing.T) (master, terminal *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, master.Close()) })
	fd := int(master.Fd())
	require.NoError(t, unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0))
	number, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	require.NoError(t, err)
	terminal, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = terminal.Close() }) // The failure case closes the terminal before prompting.
	return master, terminal
}

type promptTestWriter func([]byte) (int, error)

func (w promptTestWriter) Write(p []byte) (int, error) { return w(p) }
