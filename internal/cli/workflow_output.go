package cli

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/spf13/cobra"
)

func reviewOutputFactory(mode taskReviewOutputModeResult, diagnostics *terminalDiagnostics) func() review.StepOutput {
	return func() review.StepOutput {
		output := review.StepOutput{Stdout: mode.stdout, Stderr: mode.stderr}
		if !mode.interactive {
			return output
		}
		tail := newRollingTail(mode.stderr, mode.width, mode.widthFunc)
		stdout := newTailStreamWriter(tail, tailStreamStdout)
		stderr := newTailStreamWriter(tail, tailStreamStderr)
		var flushDiagnostics func()
		if diagnostics != nil {
			flushDiagnostics = diagnostics.deferWrites()
		}
		output.Stdout, output.Stderr = stdout, stderr
		output.Finish = func(disposition review.OutputDisposition) {
			stdout.flush()
			stderr.flush()
			finish := tailFinishClear
			switch disposition {
			case review.OutputTail:
				finish = tailFinishLive
			case review.OutputExpanded:
				finish = tailFinishExpanded
			}
			tail.finish(finish)
			if flushDiagnostics != nil {
				flushDiagnostics()
			}
		}
		return output
	}
}

func renderManualReceipt(output io.Writer, receipt review.ManualReceipt) error {
	decision := "Approve"
	if receipt.Decision == review.ManualRequestChanges {
		decision = "Send back"
	}
	ids := func(values []string) string {
		if len(values) == 0 {
			return "none"
		}
		return strings.Join(values, ", ")
	}
	if receipt.Route != "" {
		_, err := fmt.Fprintf(output, "Repair limit · %s · %s: %s. Skipped: %s. No approval. Next: %s.\n", receipt.Identity, receipt.Step, receipt.Route, ids(receipt.Skipped), receipt.Next)
		return err
	}
	_, err := fmt.Fprintf(output, "Submitted manual review %q: %s. Opened: %s; updated: %s; %d replies, %d status changes. %s · %d open · %d skipped. Next: %s.\n", receipt.Step, decision, ids(receipt.Openings), ids(receipt.Updated), receipt.Replies, receipt.StatusChanges, receipt.Identity, receipt.Open, len(receipt.Skipped), receipt.Next)
	return err
}

func reviewNoticeRenderer(command *cobra.Command, taskID string) func(review.Notice, review.Step) error {
	return func(notice review.Notice, step review.Step) error {
		output := command.ErrOrStderr()
		var err error
		switch notice {
		case review.NoticeLimitPending:
			_, err = fmt.Fprintf(output, "Repair limit at %q is unanswered. Resume with `orpheus task run %s`.\n", step.Name, taskID)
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
