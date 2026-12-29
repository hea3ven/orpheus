//go:build workflow

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowReviewPipelineReviewerPassesRedirectedOutputThroughCLI(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "impl", Reviewer: "reviewer"}, map[string]agent.Profile{
		"impl":     {Command: "impl"},
		"reviewer": {Command: "review-agent"},
	})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}}})
	fixture.agent.outcomes = []semanticAgentOutcome{{review: true, stdout: "attached stdout\n", stderr: "attached stderr\n"}}

	stdout, stderr := fixture.run("", "task", "run", taskID)

	is.Equal("attached stdout\n", stdout)
	is.Contains(stderr, "    ✓ Approved (")
	is.Contains(stderr, "attached stderr")
	is.NotContains(stderr, "\x1b[31mattached stderr")
	must.Len(fixture.agent.launches, 2)
	latest := loadLatestReview(t, fixture, taskID)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
}

func TestIntegrationWorkflowReviewPipelineNoninteractiveReviewerFinalizesOutputThroughCLI(t *testing.T) {
	for _, tc := range []struct {
		name           string
		findingType    taskstate.FindingType
		failure        bool
		noVerdict      bool
		failUsageWrite bool
	}{
		{name: "clean pass"},
		{name: "blocker expanded tail", findingType: taskstate.FindingTypeBlocking},
		{name: "failure expanded tail", failure: true},
		{name: "missing verdict expanded tail", noVerdict: true},
		{name: "usage write failure expanded tail", failUsageWrite: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := fixture.withCapturedImplementation()
			fixture.forceInteractiveReviewOutput(80)
			var builder strings.Builder
			for i := 1; i <= 35; i++ {
				fmt.Fprintf(&builder, "agent stdout %02d\n", i)
			}
			outcome := semanticAgentOutcome{stdout: builder.String(), noVerdict: tc.noVerdict}
			if tc.findingType != "" {
				outcome.findings = []taskstate.ReviewFinding{{Type: tc.findingType, Title: "Review finding", Description: "Keep this visible.", SuggestedAction: "Address the finding."}}
			}
			if tc.failure {
				outcome.err = errors.New("reviewer failed")
			}
			usageWriteErr := errors.New("reviewer usage write failed")
			if tc.failUsageWrite {
				outcome.verdict = "approve"
				fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
					return aCapturedPiUsage()
				}
				fixture.rejectWorkWrite(taskID, usageWriteErr, func(w *work.Workflow) bool {
					p, ok := w.LastPhase().(*work.ReviewPhase)
					if !ok || len(p.Steps) == 0 {
						return false
					}
					step, ok := p.Steps[0].(*work.AgentReviewStep)
					return ok && step.Execution.Usage != nil
				})
			}
			fixture.reviewers(outcome)
			if tc.findingType == taskstate.FindingTypeBlocking {
				fixture.repairExitsWithoutCompletion()
			}
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}}})
			var stdout bytes.Buffer
			stderr := newCLIVisualTerminal(80)
			verifyCalls := 0
			var visibleDuringVerify string
			baseCapture := fixture.options.Dependencies.ReviewEffects.CaptureCandidate
			fixture.options.Dependencies.ReviewEffects.CaptureCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate, logger *slog.Logger, attrs ...slog.Attr) (review.CandidateCheck, error) {
				check, err := baseCapture(ctx, dir, candidate, logger, attrs...)
				if err != nil {
					return nil, err
				}
				return func() error {
					verifyCalls++
					visibleDuringVerify = stderr.Visible()
					return check()
				}, nil
			}

			err := fixture.runWithWriters("q\n", &stdout, stderr, "task", "run", taskID)

			switch {
			case tc.failure:
				require.ErrorIs(t, err, outcome.err)
			case tc.noVerdict:
				require.ErrorContains(t, err, "did not complete with a usable verdict")
			case tc.failUsageWrite:
				require.ErrorIs(t, err, usageWriteErr)
			default:
				require.NoError(t, err)
			}
			assert.Equal(t, 1, verifyCalls, "agent review must verify the checkout once after execution")
			assert.Contains(t, visibleDuringVerify, "agent stdout 35", "rolling output must stay open until post-execution verification completes")
			assert.NotContains(t, visibleDuringVerify, "agent stdout 06", "rolling output must not expand before post-execution verification completes")
			assert.NotContains(t, stdout.String(), "agent stdout")
			visible := stderr.Visible()
			saved, _ := fixture.loadFinalTask(taskID)
			latest, ok := taskstate.LatestReview(saved)
			require.True(t, ok)
			reviewStep := saved.Work.ActiveWorkflow().Phases[latest.Address.Phase].(*work.ReviewPhase).Steps[0].(*work.AgentReviewStep)
			switch {
			case tc.failure:
				assert.Equal(t, taskstate.ReviewStatusFailed, latest.Status)
				assert.Contains(t, visible, "agent stdout 06")
				assert.Contains(t, visible, "agent stdout 35")
				assert.NotContains(t, visible, "agent stdout 05")
				failIdx := strings.Index(visible, "    ✗ Reviewer exited with error (")
				require.NotEqual(t, -1, failIdx)
				assert.Less(t, strings.Index(visible, "agent stdout 35"), failIdx, "reviewer failure outcome must follow expanded tail teardown")
				assert.Contains(t, visible, "      Retry with: orpheus task run "+taskID)
				assert.NotContains(t, visible, "✓ Approved")
			case tc.noVerdict:
				assert.Equal(t, taskstate.ReviewStatusFailed, latest.Status)
				assert.NotNil(t, reviewStep.CheckoutVerifiedAt)
				assert.Contains(t, visible, "agent stdout 06")
				assert.Contains(t, visible, "agent stdout 35")
				assert.NotContains(t, visible, "agent stdout 05")
				missingIdx := strings.Index(visible, "    ✗ Reviewer submitted no usable verdict (")
				require.NotEqual(t, -1, missingIdx)
				assert.Less(t, strings.Index(visible, "agent stdout 35"), missingIdx, "missing verdict outcome must follow expanded tail teardown")
				assert.Equal(t, 1, strings.Count(visible, "Reviewer submitted no usable verdict"))
				assert.Contains(t, visible, "      Retry with: orpheus task run "+taskID)
				assert.NotContains(t, visible, "✓ Approved")
				assert.NotContains(t, visible, "Reviewer verification failed", "missing verdict must not emit a fallback failure warning")
				assert.NotContains(t, visible, "    ! ", "missing verdict must not emit a secondary warning receipt")
			case tc.failUsageWrite:
				assert.NotNil(t, reviewStep.CheckoutVerifiedAt)
				assert.Contains(t, visible, "agent stdout 06")
				assert.Contains(t, visible, "agent stdout 35")
				assert.NotContains(t, visible, "agent stdout 05")
				usageErrIdx := strings.Index(visible, "    ! Reviewer usage not saved; review stopped (")
				require.NotEqual(t, -1, usageErrIdx)
				assert.Less(t, strings.Index(visible, "agent stdout 35"), usageErrIdx, "unsaved usage outcome must follow expanded tail teardown")
				assert.Equal(t, 1, strings.Count(visible, "Reviewer usage not saved; review stopped"))
				assert.Contains(t, visible, "      Retry with: orpheus task run "+taskID)
				assert.NotContains(t, visible, "✓ Approved")
				assert.NotContains(t, visible, "Captured agent usage")
			case tc.findingType == taskstate.FindingTypeBlocking:
				assert.Equal(t, taskstate.ReviewStatusBlocked, latest.Status)
				assert.NotNil(t, reviewStep.CheckoutVerifiedAt)
				assert.Contains(t, visible, "agent stdout 06")
				assert.Contains(t, visible, "agent stdout 35")
				assert.NotContains(t, visible, "agent stdout 05")
				sendBackIdx := strings.Index(visible, "    ↩ Sent back for changes (")
				threadsIdx := strings.Index(visible, "    Threads: 1 opened")
				require.NotEqual(t, -1, sendBackIdx)
				require.NotEqual(t, -1, threadsIdx)
				assert.Less(t, strings.Index(visible, "agent stdout 35"), sendBackIdx, "send-back verdict must follow expanded tail teardown")
				assert.Less(t, sendBackIdx, threadsIdx)
				assert.NotContains(t, visible, "    ✗ ", "a send-back must not be reported as a process failure")
			default:
				assert.Equal(t, taskstate.ReviewStatusPassed, latest.Status)
				assert.NotNil(t, reviewStep.CheckoutVerifiedAt)
				assert.NotContains(t, visible, "agent stdout")
				assert.Contains(t, visible, "    ✓ Approved (")
				assert.NotContains(t, visible, "    Threads:")
			}
			assert.Empty(t, stdout.String())
			if tc.failure || tc.noVerdict || tc.failUsageWrite || tc.findingType == taskstate.FindingTypeBlocking {
				state, item := fixture.loadFinalTask(taskID)
				assertTaskNotPublished(t, state, item)
			} else {
				assert.Contains(t, visible, "◆ PUBLICATION\n")
			}
		})
	}
}

func TestIntegrationWorkflowReviewPipelinePassingCheckClearsOnlyAnInteractiveTail(t *testing.T) {
	for _, redirected := range []bool{false, true} {
		t.Run(fmt.Sprintf("redirected stdout=%t", redirected), func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := fixture.withCapturedImplementation()
			fixture.forceInteractiveReviewOutput(80)
			var stdout bytes.Buffer
			stderr := newCLIVisualTerminal(80)
			fixture.options.Dependencies.Terminal.OutputIsTerminal = func(w io.Writer) bool { return w == stderr || (!redirected && w == &stdout) }
			check := fixture.withReviewCommands().check("check", checkResult{stdout: "passing stdout\n", stderr: "passing stderr\n"})
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "unit", "command": check}}})
			verifyCalls := 0
			var visibleDuringVerify string
			baseCapture := fixture.options.Dependencies.ReviewEffects.CaptureCandidate
			fixture.options.Dependencies.ReviewEffects.CaptureCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate, logger *slog.Logger, attrs ...slog.Attr) (review.CandidateCheck, error) {
				verify, err := baseCapture(ctx, dir, candidate, logger, attrs...)
				if err != nil {
					return nil, err
				}
				return func() error {
					verifyCalls++
					visibleDuringVerify = stderr.Visible()
					return verify()
				}, nil
			}

			err := fixture.runWithWriters("", &stdout, stderr, "task", "run", taskID)

			require.NoError(t, err)
			assert.Equal(t, 1, verifyCalls, "passing check must verify the checkout once after execution")
			if redirected {
				assert.Equal(t, "passing stdout\n", stdout.String())
				assert.Contains(t, stderr.Visible(), "passing stderr")
				assert.Contains(t, stderr.Visible(), "  ◇ 1/1 · unit · check\n")
				assert.NotContains(t, stdout.String(), "\x1b[")
				return
			}
			assert.Contains(t, visibleDuringVerify, "passing stdout", "rolling output must stay open until post-execution verification completes")
			assert.Empty(t, stdout.String())
			visible := stderr.Visible()
			assert.NotContains(t, visible, "passing stdout")
			assert.NotContains(t, visible, "passing stderr")
			assert.Contains(t, stderr.Raw(), "\x1b[31mpassing stderr\x1b[0m")
			stepIdx := strings.Index(visible, "  ◇ 1/1 · unit · check\n")
			passIdx := strings.Index(visible, "    ✓ Passed (")
			require.NotEqual(t, -1, stepIdx)
			require.NotEqual(t, -1, passIdx)
			assert.Less(t, stepIdx, passIdx)
		})
	}
}

func TestIntegrationWorkflowReviewPipelineUnsavedPassingCheckExpandsRollingTailThroughCLI(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	fixture.forceInteractiveReviewOutput(80)
	var builder strings.Builder
	for i := 1; i <= 35; i++ {
		fmt.Fprintf(&builder, "check stdout %02d\n", i)
	}
	check := fixture.withReviewCommands().check("check", checkResult{stdout: builder.String()})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "unit", "command": check}}})
	writeErr := errors.New("check result save failed")
	fixture.rejectWorkWrite(taskID, writeErr, func(w *work.Workflow) bool {
		p, ok := w.LastPhase().(*work.ReviewPhase)
		if !ok || len(p.Steps) == 0 {
			return false
		}
		step, ok := p.Steps[0].(*work.CheckStep)
		return ok && step.Result != nil
	})
	verifyCalls := 0
	baseCapture := fixture.options.Dependencies.ReviewEffects.CaptureCandidate
	fixture.options.Dependencies.ReviewEffects.CaptureCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate, logger *slog.Logger, attrs ...slog.Attr) (review.CandidateCheck, error) {
		verify, err := baseCapture(ctx, dir, candidate, logger, attrs...)
		if err != nil {
			return nil, err
		}
		return func() error {
			verifyCalls++
			return verify()
		}, nil
	}
	var stdout bytes.Buffer
	stderr := newCLIVisualTerminal(80)

	err := fixture.runWithWriters("", &stdout, stderr, "task", "run", taskID)

	require.ErrorIs(t, err, writeErr)
	assert.Zero(t, verifyCalls, "unsaved check result must not run post-execution checkout verification")
	assert.Empty(t, stdout.String())
	visible := stderr.Visible()
	assert.Contains(t, visible, "check stdout 06")
	assert.Contains(t, visible, "check stdout 35")
	assert.NotContains(t, visible, "check stdout 05")
	tailEndIdx := strings.Index(visible, "check stdout 35")
	unsavedIdx := strings.Index(visible, "    ! Check result not saved; outcome unknown (")
	require.NotEqual(t, -1, tailEndIdx)
	require.NotEqual(t, -1, unsavedIdx)
	assert.Less(t, tailEndIdx, unsavedIdx, "unsaved check outcome must follow expanded tail teardown")
	assert.Equal(t, 1, strings.Count(visible, "Check result not saved; outcome unknown"))
	assert.NotContains(t, visible, "✓ Passed")
	saved, item := fixture.loadFinalTask(taskID)
	assertTaskNotPublished(t, saved, item)
}

func TestIntegrationWorkflowReviewPipelineBlockedCheckExpandsRollingTailThroughCLI(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	fixture.forceInteractiveReviewOutput(80)
	var builder strings.Builder
	for i := 1; i <= 35; i++ {
		fmt.Fprintf(&builder, "blocked stdout %02d\n", i)
	}
	check := fixture.withReviewCommands().check("check", checkResult{code: 7, stdout: builder.String()})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "unit", "command": check}}})
	var stdout bytes.Buffer
	stderr := newCLIVisualTerminal(80)

	err := fixture.runWithWriters("", &stdout, stderr, "task", "run", taskID)

	must.NoError(err)
	is.NotContains(stdout.String(), "blocked stdout")
	visible := stderr.Visible()
	is.Contains(visible, "blocked stdout 06")
	is.Contains(visible, "blocked stdout 35")
	is.NotContains(visible, "blocked stdout 05")
	tailEndIdx := strings.Index(visible, "blocked stdout 35")
	failIdx := strings.Index(visible, "    ✗ Failed with exit code 7 (")
	promptIdx := strings.Index(visible, "Decision for finding 1")
	unavailableIdx := strings.Index(visible, "    ! Decision input unavailable\n      Resume with: orpheus task run "+taskID)
	must.NotEqual(-1, tailEndIdx)
	must.NotEqual(-1, failIdx)
	must.NotEqual(-1, promptIdx)
	must.NotEqual(-1, unavailableIdx)
	is.Less(tailEndIdx, failIdx, "failed check outcome must appear after rolling tail teardown")
	is.Less(failIdx, promptIdx, "failed check outcome must appear before disposition prompt")
	is.Less(promptIdx, unavailableIdx)
	is.NotContains(visible, "✓ Passed")
	latest := loadLatestReview(t, fixture, taskID)
	is.Equal(taskstate.ReviewStatusWaitingForAutomatedDecision, latest.Status)
	must.Len(latest.Findings, 1)
}

type cliVisualTerminal struct {
	raw   bytes.Buffer
	lines []string
	cells []int
	row   int
	width int
}

func newCLIVisualTerminal(width int) *cliVisualTerminal {
	return &cliVisualTerminal{lines: []string{""}, cells: []int{0}, width: width}
}

func (t *cliVisualTerminal) Write(p []byte) (int, error) {
	t.raw.Write(p)
	for index := 0; index < len(p); {
		if bytes.HasPrefix(p[index:], []byte("\x1b[1A")) {
			if t.row > 0 {
				t.row--
			}
			index += len("\x1b[1A")
			continue
		}
		if bytes.HasPrefix(p[index:], []byte("\x1b[2K")) {
			t.lines[t.row] = ""
			t.cells[t.row] = 0
			index += len("\x1b[2K")
			continue
		}
		if p[index] == '\x1b' {
			index += cliTestEscapeSequenceLen(p[index:])
			continue
		}
		switch p[index] {
		case '\r':
			t.lines[t.row] = ""
			t.cells[t.row] = 0
			index++
		case '\n':
			t.row++
			t.ensureRow()
			index++
		case '\t':
			spaces := 8 - t.cells[t.row]%8
			t.writeSpaces(spaces)
			index++
		default:
			r, size := utf8.DecodeRune(p[index:])
			t.writeRune(r)
			index += size
		}
	}
	return len(p), nil
}

func (t *cliVisualTerminal) Visible() string {
	last := len(t.lines)
	for last > 0 && t.lines[last-1] == "" {
		last--
	}
	return strings.Join(t.lines[:last], "\n")
}

func (t *cliVisualTerminal) Raw() string {
	return t.raw.String()
}

func (t *cliVisualTerminal) ensureRow() {
	for t.row >= len(t.lines) {
		t.lines = append(t.lines, "")
		t.cells = append(t.cells, 0)
	}
}

func (t *cliVisualTerminal) writeSpaces(count int) {
	for range count {
		t.writeRune(' ')
	}
}

func (t *cliVisualTerminal) writeRune(r rune) {
	width := cliTestRuneWidth(r)
	if width > 0 && t.width > 0 && t.cells[t.row]+width > t.width {
		t.row++
		t.ensureRow()
	}
	t.lines[t.row] += string(r)
	t.cells[t.row] += width
}

func cliTestEscapeSequenceLen(text []byte) int {
	if len(text) <= 1 {
		return 1
	}
	switch text[1] {
	case '[':
		for i := 2; i < len(text); i++ {
			if text[i] >= 0x40 && text[i] <= 0x7e {
				return i + 1
			}
		}
		return len(text)
	case ']':
		for i := 2; i < len(text); i++ {
			if text[i] == '\a' {
				return i + 1
			}
			if text[i] == '\x1b' && i+1 < len(text) && text[i+1] == '\\' {
				return i + 2
			}
		}
		return len(text)
	default:
		if text[1] >= 0x40 && text[1] <= 0x5f {
			return 2
		}
		return 1
	}
}

func cliTestRuneWidth(r rune) int {
	switch {
	case r < ' ' || r == '\x7f' || (r >= '\u0080' && r <= '\u009f'):
		return 0
	case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
		return 0
	case cliTestWideRune(r):
		return 2
	default:
		return 1
	}
}

func cliTestWideRune(r rune) bool {
	return (r >= 0x1100 && r <= 0x115f) ||
		r == 0x2329 ||
		r == 0x232a ||
		(r >= 0x2e80 && r <= 0xa4cf && r != 0x303f) ||
		(r >= 0xac00 && r <= 0xd7a3) ||
		(r >= 0xf900 && r <= 0xfaff) ||
		(r >= 0xfe10 && r <= 0xfe19) ||
		(r >= 0xfe30 && r <= 0xfe6f) ||
		(r >= 0xff00 && r <= 0xff60) ||
		(r >= 0xffe0 && r <= 0xffe6) ||
		(r >= 0x1f300 && r <= 0x1faff) ||
		(r >= 0x20000 && r <= 0x3fffd)
}
