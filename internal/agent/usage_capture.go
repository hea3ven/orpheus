package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/pathutil"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testguard"
	"github.com/hea3ven/orpheus/internal/work"
)

// UsageCaptureOptions describes a launched harness-backed process for live
// capture or delayed doctor recovery.
type UsageCaptureOptions struct {
	Harness       string
	Model         string
	Command       string
	Args          []string
	ExecutionDir  string
	ExecutionDirs []string
	SessionName   string
	// SessionPath bypasses directory discovery when the session log path is
	// already known (for example, a resumed execution or a stored session).
	SessionPath string
	StartedAt   time.Time
	// ObservedExitAt is zero when no direct child exit was observed.
	ObservedExitAt time.Time
	// UpperBoundAt is an optional exclusive cutoff (such as a later resume's
	// StartedAt) used when ObservedExitAt is unavailable on a shared session.
	UpperBoundAt time.Time
	Env          map[string]string
	Logger       *slog.Logger
	Context      context.Context
	RepoID       string
	TaskID       string
	Attempt      int
	Launch       *taskstate.AgentLaunch
	// ForRecalculation requires stronger evidence than initial capture before
	// replacing recorded usage, including consistent subagent attribution.
	ForRecalculation bool
}

// UsageCollector correlates executions with harness session logs and caches
// read-only header indexes across a batch (such as one doctor invocation).
type UsageCollector struct {
	antigravity antigravitySessionDiscovery
	codex       codexHeaderCache
	pi          piSessionDiscovery
}

// NewUsageCollector constructs a collector with lazy per-harness header caches.
func NewUsageCollector() *UsageCollector {
	return &UsageCollector{}
}

// CaptureUsage correlates one Orpheus execution with harness session logs.
func CaptureUsage(opts UsageCaptureOptions) taskstate.RecordRunUsageOptions {
	return NewUsageCollector().Capture(opts)
}

// Capture correlates one execution using the collector's cached header indexes.
func (c *UsageCollector) Capture(opts UsageCaptureOptions) taskstate.RecordRunUsageOptions {
	if c == nil {
		c = NewUsageCollector()
	}
	ctx := opts.Context
	if ctx == nil {
		ctx = context.Background()
	}
	span := logging.Start(ctx, opts.Logger, "agent usage capture",
		usageCaptureStartAttrs(opts)...,
	)

	harness := strings.ToLower(strings.TrimSpace(opts.Harness))
	var obs harnessObservation
	switch harness {
	case codexHarness:
		obs = c.captureCodex(opts)
	case piHarness:
		obs = c.capturePi(opts)
	case antigravityHarness:
		obs = c.captureAntigravity(opts)
	default:
		obs = harnessObservation{
			status: taskstate.UsageCaptureUnknown,
			reason: "unsupported_harness:" + formatUsageCaptureHarness(opts.Harness),
		}
	}

	result := taskstate.RecordRunUsageOptions{
		Session:    obs.session,
		Model:      obs.model,
		Timing:     obs.timing,
		Usage:      obs.usage,
		UsageCost:  obs.harnessCost,
		Candidates: obs.candidates,
		UsageCapture: taskstate.AgentUsageCapture{
			Status:         obs.status,
			Reason:         obs.reason,
			CandidateCount: obs.candidateCount,
		},
	}

	if (harness == codexHarness || harness == antigravityHarness) && result.UsageCost == nil && len(obs.apiTurns) > 0 {
		result.UsageCost, result.UsageCostUnknownReason = estimateTurnsCost(opts.StartedAt, firstNonEmptyString(obs.model, opts.Model), obs.apiTurns, true)
	}
	if harness == piHarness && result.UsageCapture.Status == taskstate.UsageCaptureCaptured && result.UsageCost == nil {
		result.UsageCostUnknownReason = UsageCostUnknownPiReportedCostMissing
	}

	span.Finish(ctx, usageCaptureDiagnosticStatus(result), usageCaptureDiagnosticAttrs(result)...)
	return result
}

type harnessObservation struct {
	session        *taskstate.AgentSession
	model          string
	timing         *work.ExecutionTiming
	usage          *taskstate.AgentUsage
	apiTurns       []apiTurnUsage
	harnessCost    *taskstate.AgentUsageCost
	status         taskstate.UsageCaptureStatus
	reason         string
	candidateCount int
	candidates     []taskstate.UsageCaptureCandidate
}

// SupportedUsageHarness reports whether Orpheus captures telemetry for harness.
func SupportedUsageHarness(harness string) bool {
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case codexHarness, piHarness, antigravityHarness:
		return true
	default:
		return false
	}
}

// NeedsTimingRecovery identifies missing measurements only for harnesses
// whose logs can provide an execution breakdown.
func NeedsTimingRecovery(execution taskstate.AgentExecution) bool {
	harness := strings.ToLower(strings.TrimSpace(execution.Harness))
	return execution.Timing == nil && (harness == piHarness || harness == codexHarness)
}

// NeedsUsageRecovery reports whether a recorded execution has a recoverable
// telemetry gap (missing session, timing, token usage, or cost).
func NeedsUsageRecovery(execution taskstate.AgentExecution) bool {
	harness := strings.ToLower(strings.TrimSpace(execution.Harness))
	if !SupportedUsageHarness(harness) {
		return false
	}
	if NeedsTimingRecovery(execution) {
		return true
	}
	if execution.Usage == nil || execution.Session == nil {
		return true
	}
	if strings.TrimSpace(execution.Session.ID) == "" && strings.TrimSpace(execution.Session.LogPath) == "" {
		return true
	}
	if execution.UsageCapture.Status != taskstate.UsageCaptureCaptured {
		return true
	}
	return NeedsCostRecovery(execution)
}

// NeedsCostRecovery leaves measured zero API usage complete without a price.
func NeedsCostRecovery(execution taskstate.AgentExecution) bool {
	return execution.UsageCost == nil && execution.Usage != nil &&
		(strings.EqualFold(strings.TrimSpace(execution.Harness), piHarness) || HasBillableUsage(*execution.Usage))
}

// UsageCaptureEnvironment returns environment values needed to find supported harness session logs.
func UsageCaptureEnvironment() map[string]string {
	env := map[string]string{}
	for _, key := range []string{
		"ANTIGRAVITY_CLI_DIR",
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

// CodexUsageCaptureEnvironment returns environment values needed to find Codex session logs.
func CodexUsageCaptureEnvironment() map[string]string {
	env := map[string]string{}
	for _, key := range []string{"CODEX_HOME", "HOME"} {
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
	case "ANTIGRAVITY_CLI_DIR":
		return roots.AntigravityDir, true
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

func (opts UsageCaptureOptions) isResumed() bool {
	return opts.Launch != nil && opts.Launch.Mode == taskstate.AgentLaunchResumed
}

func (opts UsageCaptureOptions) effectiveSessionPath() string {
	if path := strings.TrimSpace(opts.SessionPath); path != "" {
		return path
	}
	if opts.isResumed() && opts.Launch.SourceSession != nil {
		return strings.TrimSpace(opts.Launch.SourceSession.LogPath)
	}
	return ""
}

func (opts UsageCaptureOptions) cleanDirs() []string {
	dirs := make([]string, 0, len(opts.ExecutionDirs)+1)
	dirs = appendCleanDir(dirs, opts.ExecutionDir)
	for _, dir := range opts.ExecutionDirs {
		dirs = appendCleanDir(dirs, dir)
	}
	return dirs
}

func appendCleanDir(dirs []string, dir string) []string {
	cleaned := cleanExecutionDir(dir)
	if cleaned == "" {
		return dirs
	}
	for _, existing := range dirs {
		if existing == cleaned {
			return dirs
		}
	}
	return append(dirs, cleaned)
}

func cleanExecutionDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	if filepath.IsAbs(dir) {
		if canonicalDir, err := pathutil.CanonicalAbs(dir); err == nil {
			return canonicalDir
		}
	}
	return filepath.Clean(dir)
}

func cwdMatchesAny(cwd string, dirs []string) bool {
	if len(dirs) == 0 {
		return true
	}
	cleanCWD := cleanExecutionDir(cwd)
	if cleanCWD == "" {
		return false
	}
	for _, dir := range dirs {
		if cleanCWD == dir {
			return true
		}
	}
	return false
}

// Only an incomplete JSON value suggests an interrupted write. A complete
// value that failed to decode into the harness schema is still unreadable.
func truncatedJSONRecord(line []byte) bool {
	var raw json.RawMessage
	return errors.Is(json.NewDecoder(bytes.NewReader(line)).Decode(&raw), io.ErrUnexpectedEOF)
}

// executionWindow defines the time interval attributed to one execution.
// exitAt is inclusive when observed; upperBound is exclusive when set.
type executionWindow struct {
	start      time.Time
	exitAt     time.Time
	upperBound time.Time
}

func newExecutionWindow(opts UsageCaptureOptions) executionWindow {
	return executionWindow{
		start:      opts.StartedAt,
		exitAt:     opts.ObservedExitAt,
		upperBound: opts.UpperBoundAt,
	}
}

// Undated usage cannot be assigned across a resume or an execution cutoff.
func (w executionWindow) unplacedUsage(at time.Time, resumed bool) bool {
	return at.IsZero() && (resumed || !w.upperCutoff().IsZero())
}

func (w executionWindow) beforeCutoff(at time.Time) bool {
	return (w.exitAt.IsZero() || !at.After(w.exitAt)) &&
		(w.upperBound.IsZero() || at.Before(w.upperBound))
}

func (w executionWindow) upperCutoff() time.Time {
	switch {
	case !w.exitAt.IsZero() && !w.upperBound.IsZero():
		if w.exitAt.Before(w.upperBound) {
			return w.exitAt
		}
		return w.upperBound
	case !w.exitAt.IsZero():
		return w.exitAt
	default:
		return w.upperBound
	}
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
