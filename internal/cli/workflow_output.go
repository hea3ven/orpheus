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
	"github.com/spf13/cobra"
)

func taskProcessPresentation(
	command *cobra.Command,
	terminal TerminalCapabilities,
	logger *slog.Logger,
	diagnostics *terminalDiagnostics,
) phaseexec.ProcessPresentation {
	return phaseexec.ProcessPresentation{
		Stdout: command.OutOrStdout(),
		Stderr: command.ErrOrStderr(),
		OpenOutput: func(interactive bool) phaseexec.ProcessOutput {
			mode := workflowOutputMode(command, logger, terminal)
			return openProcessOutput(mode, diagnostics, !interactive)
		},
		ReportAmbiguousUsage: func(harness string, usage taskstate.RecordRunUsageOptions) {
			reportAmbiguousUsageCapture(command.ErrOrStderr(), harness, usage)
		},
	}
}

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
