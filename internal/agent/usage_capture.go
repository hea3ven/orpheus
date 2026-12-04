package agent

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testguard"
)

const (
	// UsageCaptureReasonMeasuredCodexZero distinguishes an explicit native zero
	// from older fresh captures that could mistake absent counters for zero.
	UsageCaptureReasonMeasuredCodexZero = "matched_codex_session_measured_zero"

	// UsageCaptureReasonVerifiedCodexZeroDelta identifies equal resume totals
	// verified against the native counters at both launch boundaries.
	UsageCaptureReasonVerifiedCodexZeroDelta = "matched_resumed_codex_session_verified_zero"

	// UsageCaptureReasonMeasuredPiZero distinguishes measured tokens from old
	// Pi captures that could mistake a cost-only record for zero tokens.
	UsageCaptureReasonMeasuredPiZero = "matched_pi_session_measured_zero"
)

// UnverifiedZeroUsageReason identifies historical zeros that may represent
// missing counters. Reports leave them unknown without changing stored facts.
func UnverifiedZeroUsageReason(execution taskstate.AgentExecution) string {
	if execution.Usage == nil || execution.Usage.TotalTokens != 0 {
		return ""
	}
	capture := execution.UsageCapture
	measuredZero := capture.Status == taskstate.UsageCaptureCaptured && *execution.Usage == (taskstate.AgentUsage{})
	switch strings.TrimSpace(execution.Harness) {
	case codexHarness:
		if !measuredZero || (capture.Reason != UsageCaptureReasonMeasuredCodexZero && capture.Reason != UsageCaptureReasonVerifiedCodexZeroDelta) {
			return "stored_codex_zero_usage_unverified"
		}
	case piHarness:
		if !measuredZero || capture.Reason != UsageCaptureReasonMeasuredPiZero {
			return "stored_pi_zero_usage_unverified"
		}
	}
	return ""
}

// ReportableUsage returns measured usage, excluding unverified historical zeros.
func ReportableUsage(execution taskstate.AgentExecution) *taskstate.AgentUsage {
	if UnverifiedZeroUsageReason(execution) != "" {
		return nil
	}
	return execution.Usage
}

// UsageCaptureOptions describes a launched harness-backed process.
type UsageCaptureOptions struct {
	Harness       string
	Command       string
	Args          []string
	ExecutionDir  string
	ExecutionDirs []string
	SessionName   string
	StartedAt     time.Time
	// ObservedExitAt is zero when no direct child exit was observed.
	ObservedExitAt time.Time
	Env            map[string]string
	Logger         *slog.Logger
	Context        context.Context
	RepoID         string
	TaskID         string
	Attempt        int
	Launch         *taskstate.AgentLaunch
	ResumeBoundary *ResumedUsageBoundary
}

// ResumedUsageBoundary is a later Codex launch's immutable pre-launch usage
// snapshot. Delayed recovery uses it when the source session has been reused.
type ResumedUsageBoundary struct {
	Session   *taskstate.AgentSession
	Usage     *taskstate.AgentUsage
	StartedAt time.Time // Cutoff for native counter evidence supporting a zero delta.
}

// UsageCaptureEnvironment returns environment values needed to find supported harness session logs.
func UsageCaptureEnvironment() map[string]string {
	env := map[string]string{}
	for _, key := range []string{
		"CODEX_HOME",
		"HOME",
		"PI_CODING_AGENT_DIR",
		"PI_CODING_AGENT_SESSION_DIR",
	} {
		if value, ok := usageCaptureEnvironmentValue(key); ok {
			env[key] = value
		}
	}
	return env
}

func usageCaptureEnvironmentValue(key string) (string, bool) {
	if !testguard.IsTestProcess() || testguard.EnvironmentChanged(key) {
		return os.LookupEnv(key)
	}
	roots := testguard.IsolatedUsageRoots()
	switch key {
	case "CODEX_HOME":
		return roots.CodexHome, true
	case "HOME":
		return roots.Home, true
	case "PI_CODING_AGENT_DIR":
		return roots.PiDir, true
	case "PI_CODING_AGENT_SESSION_DIR":
		return roots.PiSessionDir, true
	default:
		return "", false
	}
}

// CaptureUsage correlates an Orpheus execution with harness-specific usage logs.
func CaptureUsage(opts UsageCaptureOptions) taskstate.RecordRunUsageOptions {
	ctx := opts.Context
	if ctx == nil {
		ctx = context.Background()
	}
	span := logging.Start(ctx, opts.Logger, "agent usage capture",
		usageCaptureStartAttrs(opts)...,
	)

	var result taskstate.RecordRunUsageOptions
	if opts.Launch != nil && opts.Launch.Mode == taskstate.AgentLaunchResumed {
		result = captureResumedUsage(opts)
		result = opts.withLaunchUsageCost(result)
		span.Finish(ctx, usageCaptureDiagnosticStatus(result), usageCaptureDiagnosticAttrs(result)...)
		return result
	}
	switch strings.TrimSpace(opts.Harness) {
	case codexHarness:
		result = CaptureCodexUsage(CodexUsageCaptureOptions{
			ExecutionDir:  opts.ExecutionDir,
			ExecutionDirs: opts.ExecutionDirs,
			StartedAt:     opts.StartedAt,
			Env:           opts.Env,
		})
	case piHarness:
		result = CapturePiUsage(PiUsageCaptureOptions{
			ExecutionDir:   opts.ExecutionDir,
			ExecutionDirs:  opts.ExecutionDirs,
			SessionName:    opts.SessionName,
			StartedAt:      opts.StartedAt,
			ObservedExitAt: opts.ObservedExitAt,
			Env:            opts.Env,
		})
	default:
		result = taskstate.RecordRunUsageOptions{
			UsageCapture: taskstate.AgentUsageCapture{
				Status: taskstate.UsageCaptureUnknown,
				Reason: "unsupported_harness:" + formatUsageCaptureHarness(opts.Harness),
			},
		}
	}

	result = opts.withLaunchUsageCost(result)
	span.Finish(ctx, usageCaptureDiagnosticStatus(result), usageCaptureDiagnosticAttrs(result)...)
	return result
}

func (opts UsageCaptureOptions) withLaunchUsageCost(result taskstate.RecordRunUsageOptions) taskstate.RecordRunUsageOptions {
	if strings.TrimSpace(opts.Harness) != codexHarness {
		return result
	}
	if astraModelUnverified(taskstate.AgentExecution{
		Harness: opts.Harness, Command: opts.Command, Args: opts.Args, Model: result.Model, Launch: opts.Launch,
	}) {
		// Fresh-session capture may already have estimated the observed model.
		// None of these costs are persisted yet.
		result.UsageCost = nil
		return result
	}
	return withCodexUsageCost(opts.Harness, opts.StartedAt, result)
}

func withCodexUsageCost(
	harness string,
	startedAt time.Time,
	result taskstate.RecordRunUsageOptions,
) taskstate.RecordRunUsageOptions {
	if strings.TrimSpace(harness) != codexHarness || result.Usage == nil || strings.TrimSpace(result.Model) == "" {
		return result
	}
	if cost, ok := EstimateCodexUsageCostAt(result.Model, *result.Usage, startedAt); ok {
		result.UsageCost = cost
	}
	return result
}

func usageCaptureStartAttrs(opts UsageCaptureOptions) []slog.Attr {
	attrs := []slog.Attr{
		slog.String("component", "agent"),
		slog.String("operation", "usage_capture"),
		slog.String("harness", formatUsageCaptureHarness(opts.Harness)),
		slog.Int("execution_dir_count", usageExecutionDirCount(opts)),
	}
	if repoID := strings.TrimSpace(opts.RepoID); repoID != "" {
		attrs = append(attrs, slog.String("repo_id", repoID))
	}
	if taskID := strings.TrimSpace(opts.TaskID); taskID != "" {
		attrs = append(attrs, slog.String("task_id", taskID))
	}
	if opts.Attempt > 0 {
		attrs = append(attrs, slog.Int("attempt", opts.Attempt))
	}
	return attrs
}

func usageExecutionDirCount(opts UsageCaptureOptions) int {
	if len(opts.ExecutionDirs) > 0 {
		return len(opts.ExecutionDirs)
	}
	if strings.TrimSpace(opts.ExecutionDir) != "" {
		return 1
	}
	return 0
}

func usageCaptureDiagnosticStatus(result taskstate.RecordRunUsageOptions) string {
	switch result.UsageCapture.Status {
	case taskstate.UsageCaptureCaptured:
		return logging.StatusSuccess
	case taskstate.UsageCaptureAmbiguous:
		return "ambiguous"
	default:
		return logging.StatusFailure
	}
}

func usageCaptureDiagnosticAttrs(result taskstate.RecordRunUsageOptions) []slog.Attr {
	attrs := []slog.Attr{
		slog.String("capture_status", string(result.UsageCapture.Status)),
		slog.Int("candidate_count", result.UsageCapture.CandidateCount),
		slog.Bool("matched_session", result.Session != nil),
		slog.Bool("captured_usage", result.Usage != nil),
	}
	if reason := usageCaptureDiagnosticReason(result.UsageCapture.Reason); reason != "" {
		attrs = append(attrs, slog.String("reason", reason))
	}
	return attrs
}

func usageCaptureDiagnosticReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ""
	}
	code, detail, ok := strings.Cut(reason, ":")
	if !ok || strings.TrimSpace(detail) == "" || !isUsageCaptureReasonCode(code) {
		return reason
	}
	if code == "unsupported_harness" {
		return reason
	}
	return code
}

func isUsageCaptureReasonCode(code string) bool {
	if code == "" {
		return false
	}
	for _, r := range code {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			continue
		}
		return false
	}
	return true
}

func formatUsageCaptureHarness(harness string) string {
	harness = strings.TrimSpace(harness)
	if harness == "" {
		return "unknown"
	}
	return harness
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
