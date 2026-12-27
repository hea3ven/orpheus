package cli

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
	"github.com/mattn/go-runewidth"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testSGRPattern = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func stripSGR(text string) string {
	return testSGRPattern.ReplaceAllString(text, "")
}

func newTestProgressCommand(errOut io.Writer) *cobra.Command {
	command := &cobra.Command{}
	command.SetOut(new(bytes.Buffer))
	command.SetErr(errOut)
	return command
}

func TestProgressRendererFormatsPlainAndStyledTranscriptWithIdenticalWording(t *testing.T) {
	renderSample := func(isTTY, noColor bool) string {
		var stderr bytes.Buffer
		command := newTestProgressCommand(&stderr)
		terminal := TerminalCapabilities{
			OutputIsTerminal: func(io.Writer) bool { return isTTY },
			OutputWidth:      func(io.Writer) (int, bool) { return 0, false },
		}
		r := newProgressRenderer(command, terminal, noColor, slog.New(slog.NewTextHandler(io.Discard, nil)))

		require.NoError(t, r.Task(progress.Task{ID: "op-42", Title: "Retain review notes"}))
		require.NoError(t, r.Phase(progress.Phase{Kind: progress.PhasePreparation}))
		r.Outcome(progress.Success("Created branch %s", "orpheus/op-42"))
		r.Outcome(progress.Success("Marked task in progress"))

		require.NoError(t, r.Phase(progress.Phase{Kind: progress.PhaseReview, Resumed: true}))
		require.NoError(t, r.Context(
			progress.Fieldf("Pipeline", "%s", "standard"),
			progress.Fieldf("Full task", "base → R%d (%s)", 2, "8ab49d2"),
			progress.Disclosure("Destination changed since review: %s → %s", "0bd328a", "7de41b2"),
		))
		require.NoError(t, r.Step(progress.Step{Name: "unit", Kind: work.ReviewCheck, Position: 1, Total: 3, Attempt: 2}))
		r.Outcome(progress.Success("Passed").WithDuration(12 * time.Second))

		require.NoError(t, r.Step(progress.Step{Name: "architecture", Kind: work.ReviewAgent, Position: 2, Total: 3, Reviewer: "scout"}))
		r.Outcome(progress.SendBack("Sent back for changes").WithDuration(2*time.Minute + 34*time.Second))
		r.Outcome(progress.Info("Threads: %d opened", 2))
		r.Outcome(progress.Failure("Failed with exit code %d", 1).WithDuration(0))
		r.Outcome(progress.Paused("Review paused"))
		r.Outcome(progress.Warning("Autonomous repair limit reached").AtPhaseLevel())
		r.Outcome(progress.Warning("Selected manual review").AtPhaseLevel())

		require.NoError(t, r.Phase(progress.Phase{Kind: progress.PhaseFinalization, Resumed: true}))
		require.NoError(t, r.Context(progress.Fieldf("", "Task already closed")))
		r.Outcome(progress.Warning("Retained worktree %s", "/wt/op-42").WithDetails(
			progress.Fieldf("Reason", "%s", "Uncommitted changes"),
			progress.Fieldf("Retry with", "orpheus task run %s", "op-42"),
		))

		require.NoError(t, r.Task(progress.Task{ID: "op-43", Title: "Next batch task"}))
		require.NoError(t, r.Phase(progress.Phase{Kind: progress.PhaseExternalReview, Resumed: true}))
		r.Outcome(progress.Success("Pushed %s to %s (100%%)", "main", "origin"))
		return stderr.String()
	}

	plain := renderSample(false, false)
	noColorStyled := renderSample(true, true)
	styled := renderSample(true, false)

	expectedPlain := strings.Join([]string{
		"op-42  Retain review notes",
		"",
		"◆ PREPARATION",
		"  ✓ Created branch orpheus/op-42",
		"  ✓ Marked task in progress",
		"",
		"◆ REVIEW · resumed",
		"  Pipeline: standard",
		"  Full task: base → R2 (8ab49d2)",
		"  ! Destination changed since review: 0bd328a → 7de41b2",
		"",
		"  ◇ 1/3 · unit · check · attempt 2",
		"    ✓ Passed (12s)",
		"",
		"  ◇ 2/3 · architecture · agent review · scout",
		"    ↩ Sent back for changes (2m 34s)",
		"    Threads: 2 opened",
		"    ✗ Failed with exit code 1 (<1s)",
		"    ⏸ Review paused",
		"",
		"  ! Autonomous repair limit reached",
		"  ! Selected manual review",
		"",
		"◆ FINALIZATION · resumed",
		"  Task already closed",
		"",
		"  ! Retained worktree /wt/op-42",
		"    Reason: Uncommitted changes",
		"    Retry with: orpheus task run op-42",
		"",
		"op-43  Next batch task",
		"",
		"◆ EXTERNAL REVIEW · resumed",
		"  ✓ Pushed main to origin (100%)",
		"",
	}, "\n")

	assert.Equal(t, expectedPlain, plain)
	assert.Equal(t, expectedPlain, noColorStyled, "NO_COLOR must disable ANSI escapes")
	assert.NotContains(t, plain, "\x1b")
	assert.Contains(t, styled, "\x1b[")
	assert.Equal(t, plain, stripSGR(styled), "styled and plain wording must be identical")

	// Verify deferred parameter emphasis highlights dynamic arguments, not the whole sentence.
	assert.Contains(t, styled, "Pushed \x1b[1mmain\x1b[0m to \x1b[1morigin\x1b[0m (100%)")
	assert.Contains(t, styled, "\x1b[32m✓ \x1b[0m")
	assert.Contains(t, styled, "\x1b[31m✗ \x1b[0m")
	assert.Contains(t, styled, "\x1b[33m! \x1b[0m")
	assert.Contains(t, styled, "\x1b[33m↩ \x1b[0m")
	assert.Contains(t, styled, "\x1b[33m⏸ \x1b[0m")
	assert.Contains(t, styled, "\x1b[2m (12s)\x1b[0m")
}

func TestProgressRendererFormatsDurationsSanitizesAndWrapsVisibleWidth(t *testing.T) {
	for _, tc := range []struct {
		duration time.Duration
		want     string
	}{
		{0, "(<1s)"},
		{999 * time.Millisecond, "(<1s)"},
		{time.Second, "(1s)"},
		{12 * time.Second, "(12s)"},
		{time.Minute, "(1m 00s)"},
		{2*time.Minute + 34*time.Second, "(2m 34s)"},
		{time.Hour + 3*time.Minute + 12*time.Second, "(1h 03m 12s)"},
	} {
		assert.Equal(t, tc.want, formatProgressDuration(tc.duration))
	}

	// Sanitization strips injected ANSI and control characters and expands tabs.
	var sanitizedOut bytes.Buffer
	plainRenderer := newProgressRenderer(
		newTestProgressCommand(&sanitizedOut),
		TerminalCapabilities{
			OutputIsTerminal: func(io.Writer) bool { return false },
			OutputWidth:      func(io.Writer) (int, bool) { return 0, false },
		},
		false,
		nil,
	)
	require.NoError(t, plainRenderer.Task(progress.Task{
		ID:    "op-1\x1b[31m\nfake",
		Title: "Fix \x1b[32mcolor\x1b[0m\tbug\r\x07\n◆ SPOOF",
	}))
	plainRenderer.Outcome(progress.Success("Pushed %s", "\x1b]0;title\aorigin/main\x00"))
	got := sanitizedOut.String()
	assert.NotContains(t, got, "\x1b")
	assert.NotContains(t, got, "\r")
	assert.NotContains(t, got, "\x07")
	assert.NotContains(t, got, "\x00")
	assert.Contains(t, got, "op-1 fake  Fix color")
	assert.Contains(t, got, "\n  ◆ SPOOF\n", "embedded newlines in titles stay indented")
	assert.Contains(t, got, "  ✓ Pushed origin/main\n")

	// Wrapping preserves every identifier rune and wraps by display cells excluding SGR escapes.
	for _, width := range []int{18, 32} {
		for _, styledMode := range []bool{false, true} {
			var out bytes.Buffer
			r := newProgressRenderer(
				newTestProgressCommand(&out),
				TerminalCapabilities{
					OutputIsTerminal: func(io.Writer) bool { return styledMode },
					OutputWidth:      func(io.Writer) (int, bool) { return width, true },
				},
				false,
				nil,
			)
			token := "/fixture/界界/long-token-without-spaces/e\u0301/retained-identity"
			require.NoError(t, r.Context(progress.Fieldf("Worktree", "%s", token)))
			lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
			var reconstructed strings.Builder
			for idx, rawLine := range lines {
				visible := stripSGR(rawLine)
				assert.LessOrEqual(t, runewidth.StringWidth(visible), width, "line %q exceeded width %d", visible, width)
				if width == 18 && idx == 0 {
					assert.Equal(t, "  Worktree:", visible)
					continue
				}
				if idx == 0 {
					reconstructed.WriteString(strings.TrimPrefix(visible, "  Worktree: "))
				} else {
					reconstructed.WriteString(strings.TrimPrefix(visible, "    "))
				}
			}
			assert.Equal(t, token, reconstructed.String(), "wrapping must preserve complete identifiers")
		}
	}

	// Nested context details stay indented at column 4 across wrapped lines on narrow terminals.
	var detailOut bytes.Buffer
	detailRenderer := newProgressRenderer(
		newTestProgressCommand(&detailOut),
		TerminalCapabilities{
			OutputIsTerminal: func(io.Writer) bool { return false },
			OutputWidth:      func(io.Writer) (int, bool) { return 24, true },
		},
		false,
		nil,
	)
	commitSummary := "4c0b445 Update operator behavior beyond narrow width"
	require.NoError(t, detailRenderer.Context(
		progress.Fieldf("", "Added commits:").WithDetails(progress.Fieldf("", "%s", commitSummary)),
	))
	detailLines := strings.Split(strings.TrimSuffix(detailOut.String(), "\n"), "\n")
	require.Greater(t, len(detailLines), 2, "expected nested detail to wrap on width 24")
	assert.Equal(t, "  Added commits:", detailLines[0])
	var wrappedDetail strings.Builder
	for _, line := range detailLines[1:] {
		assert.True(t, strings.HasPrefix(line, "    "), "wrapped nested detail line %q must keep 4-space indent", line)
		assert.LessOrEqual(t, runewidth.StringWidth(line), 24)
		wrappedDetail.WriteString(strings.TrimPrefix(line, "    "))
	}
	assert.Equal(t, commitSummary, wrappedDetail.String())
}

func TestProgressRendererPropagatesHeaderAndContextErrorsAndContinuesAfterOutcomeWriteError(t *testing.T) {
	writeErr := errors.New("broken pipe")
	terminal := TerminalCapabilities{
		OutputIsTerminal: func(io.Writer) bool { return false },
		OutputWidth:      func(io.Writer) (int, bool) { return 0, false },
	}

	for _, tc := range []struct {
		name   string
		logger *slog.Logger
	}{
		{name: "with logger", logger: slog.New(slog.NewTextHandler(io.Discard, nil))},
		{name: "nil logger", logger: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writer := &switchableWriter{err: writeErr}
			r := newProgressRenderer(newTestProgressCommand(writer), terminal, false, tc.logger)

			assert.ErrorIs(t, r.Task(progress.Task{ID: "op-42", Title: "Test"}), writeErr)
			assert.ErrorIs(t, r.Phase(progress.Phase{Kind: progress.PhaseReview}), writeErr)
			assert.ErrorIs(t, r.Step(progress.Step{Name: "unit", Kind: work.ReviewCheck, Position: 1, Total: 1}), writeErr)
			assert.ErrorIs(t, r.Context(progress.Fieldf("Pipeline", "%s", "standard")), writeErr)
			assert.ErrorIs(t, r.Context(progress.Disclosure("Packaging changed tree")), writeErr)

			// Outcome write failure does not panic or advance spacing state.
			r.Outcome(progress.Success("Created PR %s", "https://example.test/pr/42"))
			assert.Empty(t, writer.buf.String())

			// Once output recovers, subsequent blocks render cleanly with intact spacing state.
			writer.err = nil
			require.NoError(t, r.Phase(progress.Phase{Kind: progress.PhasePublication}))
			require.NoError(t, r.Context(progress.Fieldf("Destination", "%s", "origin/main")))

			// A failed outcome write after context does not clear the context->outcome blank-line separator.
			writer.err = writeErr
			r.Outcome(progress.Success("Pushed %s", "orpheus/op-42"))

			writer.err = nil
			r.Outcome(progress.Success("Linked PR to task"))
			assert.Equal(t, strings.Join([]string{
				"◆ PUBLICATION",
				"  Destination: origin/main",
				"",
				"  ✓ Linked PR to task",
				"",
			}, "\n"), writer.buf.String())

			// A failed phase-level write after a step preserves step indentation state.
			writer.buf.Reset()
			require.NoError(t, r.Phase(progress.Phase{Kind: progress.PhaseReview}))
			require.NoError(t, r.Step(progress.Step{Name: "unit", Kind: work.ReviewCheck, Position: 1, Total: 1}))
			r.Outcome(progress.Failure("Failed with exit code %d", 1))
			writer.err = writeErr
			r.Outcome(progress.Success("%s passed review with waivers", "R1").AtPhaseLevel())
			assert.ErrorIs(t, r.Context(progress.Disclosure("Review checkout violation").AtPhaseLevel()), writeErr)

			writer.err = nil
			// A step-level outcome only keeps 4-space indentation when inStep stayed true.
			r.Outcome(progress.Failure("Kept as blocker"))
			// A phase-level outcome directly after a step outcome only gets a blank line when inStep is true.
			r.Outcome(progress.Warning("Autonomous repair limit reached").AtPhaseLevel())
			// Clearing inStep on success keeps subsequent phase-level outcomes contiguous at 2-space indent.
			r.Outcome(progress.Warning("Selected manual review").AtPhaseLevel())

			// A successful variadic Context call respects PhaseLevel on non-first fields and clears inStep.
			require.NoError(t, r.Step(progress.Step{Name: "audit", Kind: work.ReviewAgent, Position: 2, Total: 2}))
			require.NoError(t, r.Context(
				progress.Fieldf("Failed check", "%s", "audit"),
				progress.Disclosure("Review checkout violation").AtPhaseLevel(),
			))
			r.Outcome(progress.Warning("Checkout left untouched"))
			assert.Equal(t, strings.Join([]string{
				"",
				"◆ REVIEW",
				"  ◇ 1/1 · unit · check",
				"    ✗ Failed with exit code 1",
				"    ✗ Kept as blocker",
				"",
				"  ! Autonomous repair limit reached",
				"  ! Selected manual review",
				"",
				"  ◇ 2/2 · audit · agent review",
				"    Failed check: audit",
				"",
				"  ! Review checkout violation",
				"",
				"  ! Checkout left untouched",
				"",
			}, "\n"), writer.buf.String())
		})
	}
}

type switchableWriter struct {
	buf bytes.Buffer
	err error
}

func (w *switchableWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	return w.buf.Write(p)
}
