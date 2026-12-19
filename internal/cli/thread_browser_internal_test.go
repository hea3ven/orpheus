package cli

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/reviewviewer"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRedirectedReviewDoesNotReadAnswersOrEmitScreenControls(t *testing.T) {
	input := strings.NewReader("fa")
	var output strings.Builder
	cmd := &cobra.Command{}
	cmd.SetErr(&output)
	terminal := TerminalCapabilities{OutputIsTerminal: func(io.Writer) bool { return false }}
	result, err := runThreadBrowser(cmd, newPromptInput(input, terminal), review.ManualStepPrompt{}, terminal, false)
	require.ErrorIs(t, err, review.ErrInteractionRequired)
	assert.Nil(t, result.Submission)
	assert.Empty(t, result.Route)
	assert.Empty(t, output.String())
	assert.Equal(t, 2, input.Len())
}

func TestBrowserInputDoesNotReadAfterClose(t *testing.T) {
	t.Run("stream", func(t *testing.T) {
		prompt := newPromptInput(strings.NewReader("abc"), TerminalCapabilities{})
		reader, closeInput := browserInput(prompt)
		buf := make([]byte, 1)
		n, err := reader.Read(buf)
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		assert.Equal(t, "a", string(buf))

		closeInput()
		n, err = reader.Read(buf)
		assert.Zero(t, n)
		require.ErrorIs(t, err, io.EOF)
		next, err := prompt.buffered.ReadByte()
		require.NoError(t, err)
		assert.Equal(t, byte('b'), next, "closed browser reader must leave unread bytes for subsequent readers")
	})

	t.Run("terminal", func(t *testing.T) {
		underlying := &stubBrowserTerminalFile{Reader: strings.NewReader("xy")}
		reader, closeInput := browserInput(newPromptInput(underlying, TerminalCapabilities{}))
		buf := make([]byte, 1)
		n, err := reader.Read(buf)
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		assert.Equal(t, "x", string(buf))

		closeInput()
		n, err = reader.Read(buf)
		assert.Zero(t, n)
		require.ErrorIs(t, err, io.EOF)
		assert.Equal(t, 1, underlying.Len(), "closed terminal reader must not steal bytes from viewer or next program")
	})
}

type stubBrowserTerminalFile struct {
	*strings.Reader
}

func (*stubBrowserTerminalFile) Write(p []byte) (int, error) { return len(p), nil }
func (*stubBrowserTerminalFile) Close() error                { return nil }
func (*stubBrowserTerminalFile) Fd() uintptr                 { return 0 }
func (*stubBrowserTerminalFile) Name() string                { return "/dev/tty" }

func TestThreadBrowserSelectedCommentQuoteAndDraftControls(t *testing.T) {
	const opening = "First comment wraps across lines.\n\nLast source line."
	m := newThreadBrowser(review.ManualStepPrompt{Revisions: []review.Revision{{Number: 1, Commit: "aaa"}, {Number: 2, Commit: "bbb"}}, Threads: []taskstate.ThreadView{{
		ThreadSummary: taskstate.ThreadSummary{ID: "T-01", Status: "open"},
		OpenedBy:      taskstate.ThreadAuthor{Role: "reviewer", Step: "correctness", Pass: 1}, Revision: "reviewed-commit",
		Comments: []taskstate.ThreadComment{
			{Author: taskstate.ThreadAuthor{Role: "reviewer", Step: "correctness", Pass: 1}, Body: opening},
			{Author: taskstate.ThreadAuthor{Role: "implementer", Pass: 1, ImplementationAttempt: 2}, Body: "Most recent reply"},
		},
	}}}, false)
	m.Update(tea.WindowSizeMsg{Width: 32, Height: 20})
	browserKeys(m, tea.KeyDown, tea.KeyDown, tea.KeyRight)
	assert.Contains(t, m.View().Content, "Last source line.")
	assert.Contains(t, m.View().Content, "preparing R2")
	browserKeys(m, tea.KeyDown, 'q')
	assert.Equal(t, "implementer wrote:\n> Most recent reply\n\n", m.editor.Value())
	browserControl(m, 'g')
	browserKeys(m, tea.KeyUp, 'q')
	assert.Equal(t, "agent / correctness wrote:\n> First comment wraps across lines.\n> \n> Last source line.\n\n", m.editor.Value())
	m.Update(tea.PasteMsg{Content: "My reply.\n\n```go\nf()\n```"})
	browserControl(m, 's')
	browserKeys(m, 's', 's', 's')
	browserKeys(m, 'e')
	m.editor.SetValue("   \n")
	browserControl(m, 's')
	assert.Contains(t, m.View().Content, "cannot be blank")
	browserControl(m, 'g')
	browserKeys(m, tea.KeyLeft, 'f', 'a')
	assert.Equal(t, review.ManualApprove, m.decision)
	edits := m.edits()
	require.Len(t, edits.Updates, 1)
	assert.Equal(t, "T-01", edits.Updates[0].ID)
	assert.Equal(t, new(true), edits.Updates[0].Resolved)
	assert.Equal(t, []string{"agent / correctness wrote:\n> First comment wraps across lines.\n> \n> Last source line.\n\nMy reply.\n\n```go\nf()\n```"}, edits.Updates[0].Replies)
}

func TestThreadBrowserImportsOnlySuccessfulFileViewAndKeepsSelection(t *testing.T) {
	p := review.ManualStepPrompt{Viewer: "hunk", Baseline: "base", Revisions: []review.Revision{{Number: 1, Commit: "one"}, {Number: 2, Commit: "two"}}}
	p.Files = func(c review.Comparison) ([]gitmeta.DiffFile, error) {
		return []gitmeta.DiffFile{{Path: "app.go", Added: 4}}, nil
	}
	calls := 0
	p.ViewDiff = func(_ context.Context, c review.Comparison, path string, _ io.Reader) ([]reviewviewer.Note, error) {
		assert.Equal(t, "base", c.From)
		assert.Equal(t, "one", c.To)
		assert.Equal(t, "app.go", path)
		calls++
		switch calls {
		case 1:
			return nil, errors.New("viewer unavailable")
		case 2:
			return nil, reviewviewer.ErrHunkSessionUnidentified
		default:
			return []reviewviewer.Note{{Body: "Keep this", OldRange: []int{3, 5}, NewRange: []int{4}}, {Body: "Remove me", FilePath: "README.md"}}, nil
		}
	}
	m := newThreadBrowser(p, false)
	browserKeys(m, tea.KeyDown, tea.KeyDown, tea.KeyRight)
	assert.Nil(t, m.viewer, "revision opens before its diff")
	// R1 has one range, so reach its file list via the incremental row.
	browserKeys(m, tea.KeyRight, tea.KeyDown, tea.KeyRight)
	require.NotNil(t, m.viewer)
	m.showViewer(t.Context(), nil)
	assert.Contains(t, m.View().Content, "viewer unavailable")
	assert.Empty(t, m.edits().Openings)
	browserKeys(m, tea.KeyRight)
	require.NotNil(t, m.viewer)
	m.showViewer(t.Context(), nil)
	assert.Contains(t, m.View().Content, "could not identify the launched Hunk session")
	assert.NotContains(t, m.View().Content, "viewer failed")
	assert.Empty(t, m.edits().Openings)
	browserKeys(m, tea.KeyRight)
	m.showViewer(t.Context(), nil)
	assert.Contains(t, m.View().Content, "› +4 −0  app.go")
	require.Len(t, m.edits().Openings, 2)
	assert.Contains(t, m.edits().Openings[0][0], "app.go (old lines 3-5; new line 4)")
	assert.Contains(t, m.edits().Openings[0][0], "base → one")
	browserKeys(m, tea.KeyLeft, tea.KeyLeft, tea.KeyHome, tea.KeyDown, tea.KeyRight, 'x', tea.KeyLeft)
	require.Len(t, m.edits().Openings, 2)
	browserKeys(m, 'x', 'x', tea.KeyHome, tea.KeyDown, tea.KeyRight, 'e')
	m.editor.SetValue("Edited note")
	browserKeys(m, tea.KeyLeft, 's')
	browserControl(m, 's')
	browserKeys(m, tea.KeyLeft, 'p', tea.KeyLeft, 'f')
	assert.Contains(t, m.View().Content, "R2 (two)")
	browserKeys(m, 'a')
	assert.Equal(t, review.ManualApprove, m.decision)
	assert.Equal(t, [][]string{{"Edited notse"}}, m.edits().Openings)
}

func TestThreadBrowserReadOnlyLimitNeedsExplicitConfirmation(t *testing.T) {
	p := review.ManualStepPrompt{
		Revisions: []review.Revision{{Number: 1, Commit: "one"}},
		Routes: []review.RouteOption{
			{Route: work.LimitRepair, Label: "Repair", Next: "Repair unavailable: alias quick missing", Unavailable: "alias quick missing"},
			{Route: work.LimitManual, Label: "Manual", Next: "inspect", Skipped: []string{"quality", "tests"}},
		},
	}
	p.Files = func(review.Comparison) ([]gitmeta.DiffFile, error) { return []gitmeta.DiffFile{{Path: "file"}}, nil }
	p.ViewDiff = func(context.Context, review.Comparison, string, io.Reader) ([]reviewviewer.Note, error) {
		return []reviewviewer.Note{{Body: "Do not import"}}, nil
	}
	m := newThreadBrowser(p, false)
	assert.Contains(t, m.View().Content, "Unavailable: alias quick missing")
	browserKeys(m, 'd')
	require.NotNil(t, m.viewer)
	m.showViewer(t.Context(), nil)
	browserKeys(m, 'v', 'n', 'f', 'a', tea.KeyLeft, '1')
	assert.Contains(t, m.View().Content, "Repair (unavailable)")
	assert.Contains(t, m.View().Content, "alias quick missing")
	assert.NotContains(t, m.View().Content, "y confirm route")
	browserKeys(m, 'y', tea.KeyLeft, '2')
	assert.Contains(t, m.View().Content, "Skipped: quality, tests")
	browserKeys(m, tea.KeyRight, tea.KeyLeft, '1', tea.KeyLeft)
	m.Update(tea.PasteMsg{Content: "2y"})
	assert.Empty(t, m.route)
	assert.Empty(t, m.decision)
	assert.Zero(t, m.drafts())
	browserKeys(m, '2', 'y')
	assert.Equal(t, work.LimitManual, m.route)
	p.Routes = nil
	p.CheckFollowUp = true
	m = newThreadBrowser(p, false)
	browserKeys(m, 'f', 'a')
	assert.Empty(t, m.decision)
	assert.NotContains(t, m.View().Content, "a Approve")
	browserKeys(m, 'b')
	assert.Equal(t, review.ManualRequestChanges, m.decision)
}

func browserKeys(m *threadBrowser, keys ...rune) {
	for _, key := range keys {
		data := tea.Key{Code: key}
		if key >= 'a' && key <= 'z' {
			data.Text = string(key)
		}
		m.Update(tea.KeyPressMsg(data))
	}
}

func browserControl(m *threadBrowser, key rune) {
	m.Update(tea.KeyPressMsg(tea.Key{Code: key, Mod: tea.ModCtrl}))
}
