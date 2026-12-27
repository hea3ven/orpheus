package cli

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/spf13/cobra"
)

type workflowOutputModeResult struct {
	stdout      io.Writer
	stderr      io.Writer
	interactive bool
	width       int
	widthFunc   func() (int, bool)
}

func workflowOutputMode(command *cobra.Command, logger *slog.Logger, terminal TerminalCapabilities) workflowOutputModeResult {
	terminal = terminal.withDefaults()
	stdout := command.OutOrStdout()
	stderr := command.ErrOrStderr()
	stdoutInteractive := terminal.OutputIsTerminal(stdout)
	stderrInteractive := terminal.OutputIsTerminal(stderr)
	interactiveOutput := stdoutInteractive && stderrInteractive
	outputWidth, _ := terminal.OutputWidth(stderr)
	if logger != nil {
		logger.DebugContext(command.Context(), "resolved workflow output mode",
			slog.Bool("interactive_output", interactiveOutput),
			slog.Int("output_width", outputWidth),
			slog.Bool("stdout_interactive", stdoutInteractive),
			slog.Bool("stderr_interactive", stderrInteractive),
		)
	}
	return workflowOutputModeResult{
		stdout:      stdout,
		stderr:      stderr,
		interactive: interactiveOutput,
		width:       outputWidth,
		widthFunc: func() (int, bool) {
			return terminal.OutputWidth(stderr)
		},
	}
}

func openProcessOutput(mode workflowOutputModeResult, diagnostics *terminalDiagnostics, rolling bool) phaseexec.ProcessOutput {
	output := phaseexec.ProcessOutput{Stdout: mode.stdout, Stderr: mode.stderr}
	if !mode.interactive {
		return output
	}
	var flushDiagnostics func()
	if diagnostics != nil {
		flushDiagnostics = diagnostics.deferWrites()
	}
	if !rolling {
		if flushDiagnostics != nil {
			output.Finish = func(phaseexec.OutputDisposition) {
				flushDiagnostics()
			}
		}
		return output
	}
	tail := newRollingTail(mode.stderr, mode.width, mode.widthFunc)
	stdout := newTailStreamWriter(tail, tailStreamStdout)
	stderr := newTailStreamWriter(tail, tailStreamStderr)
	var finishOnce sync.Once
	output.Stdout, output.Stderr = stdout, stderr
	output.Finish = func(disposition phaseexec.OutputDisposition) {
		finishOnce.Do(func() {
			stdout.flush()
			stderr.flush()
			finish := tailFinishClear
			switch disposition {
			case phaseexec.OutputTail:
				finish = tailFinishLive
			case phaseexec.OutputExpanded:
				finish = tailFinishExpanded
			}
			tail.finish(finish)
			if flushDiagnostics != nil {
				flushDiagnostics()
			}
		})
	}
	return output
}

func reviewOutputFactory(mode workflowOutputModeResult, diagnostics *terminalDiagnostics) func() phaseexec.ProcessOutput {
	return func() phaseexec.ProcessOutput {
		return openProcessOutput(mode, diagnostics, true)
	}
}

func reviewNoticeRenderer(command *cobra.Command, taskID string) func(review.Notice, review.Step) error {
	return func(notice review.Notice, step review.Step) error {
		output := command.ErrOrStderr()
		var err error
		switch notice {
		case review.NoticeManualPending:
			_, err = fmt.Fprintf(output, "Review for %s is waiting for manual step %q. Resume with `orpheus task run %s`.\n", taskID, step.Name, taskID)
		case review.NoticeBlocked:
			_, err = fmt.Fprintf(output, "Review blocked for %s by %s %q.\n", taskID, step.Kind, step.Name)
		case review.NoticeDecisionPaused:
			_, err = fmt.Fprintf(output, "Automated blocker decisions for %s are paused; resume with `orpheus task run %s`.\n", taskID, taskID)
		case review.NoticeDecisionInterrupted:
			_, err = fmt.Fprintf(output, "Automated blocker decisions for %s were interrupted; run `orpheus task run %s` to continue.\n", taskID, taskID)
		}
		return err
	}
}

func reportAmbiguousUsageCapture(output io.Writer, harness string, observation taskstate.RecordRunUsageOptions) {
	if output == nil || observation.UsageCapture.Status != taskstate.UsageCaptureAmbiguous {
		return
	}
	harness = strings.TrimSpace(harness)
	if harness == "" {
		harness = "agent"
	}
	reason := strings.TrimSpace(observation.UsageCapture.Reason)
	if reason == "" {
		reason = "multiple_matching_sessions"
	}
	count := observation.UsageCapture.CandidateCount
	if count < len(observation.Candidates) {
		count = len(observation.Candidates)
	}
	_, _ = fmt.Fprintf(
		output,
		"Warning: %s session attribution is ambiguous (%s, candidates=%d); leaving session unset.\n",
		harness,
		reason,
		count,
	)
	for _, candidate := range observation.Candidates {
		if detail := formatUsageCaptureCandidate(candidate); detail != "" {
			_, _ = fmt.Fprintf(output, "  candidate: %s\n", detail)
		}
	}
}

func formatUsageCaptureCandidate(candidate taskstate.UsageCaptureCandidate) string {
	parts := make([]string, 0, 7)
	if candidate.SessionID != "" {
		parts = append(parts, "id="+candidate.SessionID)
	}
	if candidate.SessionName != "" {
		parts = append(parts, "name="+candidate.SessionName)
	}
	if !candidate.StartedAt.IsZero() {
		parts = append(parts, "started="+candidate.StartedAt.UTC().Format(time.RFC3339), "offset="+formatUsageCandidateOffset(candidate.StartOffsetMillis))
	}
	if candidate.CWD != "" {
		parts = append(parts, "cwd="+candidate.CWD)
	}
	if candidate.Model != "" {
		parts = append(parts, "model="+candidate.Model)
	}
	if candidate.LogPath != "" {
		parts = append(parts, "log="+candidate.LogPath)
	}
	return strings.Join(parts, " ")
}

func formatUsageCandidateOffset(offsetMillis int64) string {
	if offsetMillis < 0 {
		offsetMillis = -offsetMillis
	}
	return (time.Duration(offsetMillis) * time.Millisecond).String()
}
