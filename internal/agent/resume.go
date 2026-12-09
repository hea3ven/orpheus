package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
)

// FollowUpResumeOptions describes a resolved review-follow-up command and the
// completed implementation history that may supply a compatible session.
type FollowUpResumeOptions struct {
	Command      CommandSnapshot
	State        taskstate.TaskState
	ExecutionDir string
	Env          map[string]string
	// InspectSession overrides the native inspection of each candidate session.
	InspectSession ResumeSessionInspector
}

// PrepareFollowUpResume returns either an exact-session resume command or the
// original fresh command with persisted provenance explaining the fallback.
func PrepareFollowUpResume(opts FollowUpResumeOptions) (CommandSnapshot, *taskstate.AgentLaunch) {
	fresh := &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchFresh}
	harness := strings.ToLower(strings.TrimSpace(opts.Command.Harness))
	if reason := unsupportedResumeReason(harness); reason != "" {
		fresh.FallbackReason = reason
		return opts.Command, fresh
	}

	inspect := opts.InspectSession
	if inspect == nil {
		inspect = inspectResumeSession
	}
	latestFailure := ""
	for index := len(opts.State.Runs) - 1; index >= 0; index-- {
		run := opts.State.Runs[index]
		if run.Address.Workflow != opts.State.CurrentWorkflow {
			continue
		}
		if run.Status != taskstate.RunStatusSucceeded || run.Completion == nil ||
			run.Execution.Purpose != taskstate.AgentExecutionPurposeImplementation {
			continue
		}
		if strings.TrimSpace(run.Execution.Profile) != strings.TrimSpace(opts.Command.AgentName) ||
			strings.ToLower(strings.TrimSpace(run.Execution.Harness)) != harness {
			continue
		}
		baseline, err := inspectResumeSource(inspect, harness, run.Execution, opts.ExecutionDir, opts.Env)
		if err != nil {
			if latestFailure == "" {
				latestFailure = fmt.Sprintf("run attempt %d cannot be resumed: %v", run.Attempt, err)
			}
			continue
		}
		resumed, err := resumedCommand(opts.Command, baseline.Session)
		if err != nil {
			fresh.FallbackReason = fmt.Sprintf("run attempt %d cannot be resumed safely: %v", run.Attempt, err)
			return opts.Command, fresh
		}
		return resumed, &taskstate.AgentLaunch{
			Mode:             taskstate.AgentLaunchResumed,
			SourceRunAttempt: run.Attempt,
			SourceExecution:  &run.Address,
			SourceSession:    cloneAgentSession(&baseline.Session),
			UsageBaseline:    cloneAgentUsage(baseline.Usage),
			CostBaseline:     cloneInt64(baseline.CostMicroUSD),
		}
	}

	switch {
	case latestFailure != "":
		fresh.FallbackReason = latestFailure
	default:
		fresh.FallbackReason = fmt.Sprintf(
			"no successful completed implementation session matches profile %q and harness %q",
			strings.TrimSpace(opts.Command.AgentName),
			harness,
		)
	}
	return opts.Command, fresh
}

func unsupportedResumeReason(harness string) string {
	if harness == "" {
		return fmt.Sprintf(
			"selected profile is a raw command; only structured %s profiles support session resumption",
			formatResumableHarnesses(),
		)
	}
	desc, ok := lookupHarnessDescriptor(harness)
	if !ok {
		return fmt.Sprintf(
			"selected profile uses unsupported harness %q; only structured %s profiles support session resumption",
			harness,
			formatResumableHarnesses(),
		)
	}
	if !desc.supportsResume {
		return fmt.Sprintf(
			"selected profile uses structured harness %q, which does not support session resumption",
			desc.name,
		)
	}
	return ""
}

func inspectResumeSource(inspect ResumeSessionInspector, harness string, source taskstate.AgentExecution, dir string, env map[string]string) (ResumeSessionSnapshot, error) {
	if harness == piHarness && source.HasAmbiguousFreshSession() {
		return ResumeSessionSnapshot{}, errors.New("ambiguous Pi session attribution")
	}
	snapshot, err := inspect(harness, source.Session, dir, env)
	if err != nil {
		return ResumeSessionSnapshot{}, err
	}
	if harness == piHarness && (source.Launch == nil || source.Launch.Mode == taskstate.AgentLaunchFresh) {
		if !piLaunchNameMatches(source.SessionName, snapshot.LaunchName) {
			return ResumeSessionSnapshot{}, errors.New("session name does not match its source launch")
		}
		if duration, observed := source.ObservedDuration(); observed &&
			(snapshot.StartedAt.Before(source.StartedAt) || snapshot.StartedAt.After(source.StartedAt.Add(duration))) {
			return ResumeSessionSnapshot{}, errors.New("session starts outside its source execution")
		}
	}
	return snapshot, nil
}

// ResumeSessionSnapshot describes one validated session and its cumulative telemetry.
type ResumeSessionSnapshot struct {
	Session       taskstate.AgentSession
	StartedAt     time.Time // Native session start, not the current repair launch.
	LaunchName    string    // Initial native name, when the harness records it.
	Usage         *taskstate.AgentUsage
	CostMicroUSD  *int64
	Model         string
	turnModel     string
	modelConflict bool
}

// ResumeSessionInspector observes one recorded session for a proposed execution directory.
// It does not select an attempt or construct a resume command.
type ResumeSessionInspector func(harness string, recorded *taskstate.AgentSession, executionDir string, env map[string]string) (ResumeSessionSnapshot, error)

func inspectResumeSession(
	harness string,
	recorded *taskstate.AgentSession,
	executionDir string,
	env map[string]string,
) (ResumeSessionSnapshot, error) {
	session, err := resumeSessionFile(recorded)
	if err != nil {
		return ResumeSessionSnapshot{}, err
	}
	switch harness {
	case piHarness:
		parsed, err := readPiResumeSession(session, piUsageWindow{}, []string{executionDir})
		if err != nil {
			return ResumeSessionSnapshot{}, err
		}
		return ResumeSessionSnapshot{
			Session: session, StartedAt: parsed.startedAt, LaunchName: parsed.name,
			Model: parsed.model, Usage: parsed.totals.usage, CostMicroUSD: parsed.totals.costMicroUSD(),
		}, nil
	case codexHarness:
		return inspectCodexResumeSession(session, executionDir, env)
	default:
		return ResumeSessionSnapshot{}, fmt.Errorf("unsupported structured harness %q", harness)
	}
}

func resumeSessionFile(recorded *taskstate.AgentSession) (taskstate.AgentSession, error) {
	if recorded == nil {
		return taskstate.AgentSession{}, errors.New("session telemetry is missing or ambiguous")
	}
	session := taskstate.AgentSession{
		ID:      strings.TrimSpace(recorded.ID),
		LogPath: strings.TrimSpace(recorded.LogPath),
	}
	if session.ID == "" || session.LogPath == "" {
		return taskstate.AgentSession{}, errors.New("session telemetry must include both id and log path")
	}
	if !filepath.IsAbs(session.LogPath) {
		return taskstate.AgentSession{}, fmt.Errorf("session log path %q is not absolute", session.LogPath)
	}
	info, err := os.Stat(session.LogPath)
	if err != nil {
		return taskstate.AgentSession{}, fmt.Errorf("session log %q is unavailable: %w", session.LogPath, err)
	}
	if !info.Mode().IsRegular() {
		return taskstate.AgentSession{}, fmt.Errorf("session log %q is not a regular file", session.LogPath)
	}
	return session, nil
}

func inspectCodexResumeSession(
	session taskstate.AgentSession,
	executionDir string,
	env map[string]string,
	checkpoints ...*codexCounterCheckpoint,
) (ResumeSessionSnapshot, error) {
	if err := validateCodexResumeLogRoot(session.LogPath, env); err != nil {
		return ResumeSessionSnapshot{}, err
	}
	parsed, err := parseCodexSession(session.LogPath, checkpoints...)
	if err != nil {
		return ResumeSessionSnapshot{}, fmt.Errorf("parse Codex session log: %w", err)
	}
	if err := validateResumeSessionIdentity(session, parsed.id, parsed.cwd, executionDir); err != nil {
		return ResumeSessionSnapshot{}, err
	}
	if err := validateUniqueCodexResumeSessionID(session, env); err != nil {
		return ResumeSessionSnapshot{}, err
	}
	return ResumeSessionSnapshot{
		Session:       session,
		Usage:         cloneAgentUsage(parsed.usage),
		Model:         parsed.model,
		turnModel:     parsed.turnModel,
		modelConflict: parsed.modelConflictWith(""),
	}, nil
}

func validateCodexResumeLogRoot(logPath string, env map[string]string) error {
	_, _, err := canonicalCodexResumePaths(logPath, env)
	return err
}

func canonicalCodexResumePaths(logPath string, env map[string]string) (string, string, error) {
	root, err := codexRoot(env)
	if err != nil {
		return "", "", fmt.Errorf("resolve active Codex home: %w", err)
	}
	sessionsRoot := filepath.Join(root, "sessions")
	canonicalRoot, err := filepath.EvalSymlinks(sessionsRoot)
	if err != nil {
		return "", "", fmt.Errorf("active Codex sessions root %q is unavailable: %w", sessionsRoot, err)
	}
	rootInfo, err := os.Stat(canonicalRoot)
	if err != nil {
		return "", "", fmt.Errorf("inspect active Codex sessions root %q: %w", sessionsRoot, err)
	}
	if !rootInfo.IsDir() {
		return "", "", fmt.Errorf("active Codex sessions root %q is not a directory", sessionsRoot)
	}
	canonicalLog, err := filepath.EvalSymlinks(logPath)
	if err != nil {
		return "", "", fmt.Errorf("resolve canonical Codex session log %q: %w", logPath, err)
	}
	relative, err := filepath.Rel(canonicalRoot, canonicalLog)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", "", fmt.Errorf(
			"session log %q is not discoverable under active Codex sessions root %q; check CODEX_HOME",
			logPath,
			sessionsRoot,
		)
	}
	return canonicalRoot, canonicalLog, nil
}

func validateUniqueCodexResumeSessionID(recorded taskstate.AgentSession, env map[string]string) error {
	canonicalRoot, canonicalRecorded, err := canonicalCodexResumePaths(recorded.LogPath, env)
	if err != nil {
		return err
	}

	matchingLogs := make(map[string]string)
	err = filepath.WalkDir(canonicalRoot, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || filepath.Ext(path) != ".jsonl" {
			return nil
		}
		candidateID := ""
		if candidate, parseErr := parseCodexSession(path); parseErr == nil {
			candidateID = strings.TrimSpace(candidate.id)
		}
		if candidateID != recorded.ID {
			return nil
		}
		canonicalCandidate, canonicalErr := filepath.EvalSymlinks(path)
		if canonicalErr != nil {
			return canonicalErr
		}
		matchingLogs[canonicalCandidate] = path
		return nil
	})
	if err != nil {
		return fmt.Errorf("inspect Codex session id %q under %q: %w", recorded.ID, canonicalRoot, err)
	}
	if _, ok := matchingLogs[canonicalRecorded]; !ok {
		return fmt.Errorf(
			"codex session id %q does not resolve to recorded log %q under active sessions root %q",
			recorded.ID,
			recorded.LogPath,
			canonicalRoot,
		)
	}
	if len(matchingLogs) == 1 {
		return nil
	}
	for canonicalPath, path := range matchingLogs {
		if canonicalPath != canonicalRecorded {
			return fmt.Errorf(
				"codex session id is ambiguous: id %q resolves to recorded log %q and conflicting log %q under active sessions root %q",
				recorded.ID,
				recorded.LogPath,
				path,
				canonicalRoot,
			)
		}
	}
	return fmt.Errorf("codex session id %q is ambiguous under active sessions root %q", recorded.ID, canonicalRoot)
}

func validateResumeSessionIdentity(
	recorded taskstate.AgentSession,
	parsedID string,
	parsedCWD string,
	executionDir string,
) error {
	if strings.TrimSpace(parsedID) == "" || strings.TrimSpace(parsedID) != recorded.ID {
		return fmt.Errorf("session id mismatch: recorded %q, log contains %q", recorded.ID, strings.TrimSpace(parsedID))
	}
	expected := cleanPiExecutionDir(executionDir)
	actual := cleanPiExecutionDir(parsedCWD)
	if expected == "" || actual == "" || actual != expected {
		return fmt.Errorf("session working directory mismatch: expected %q, log contains %q", expected, actual)
	}
	return nil
}

func resumedCommand(command CommandSnapshot, session taskstate.AgentSession) (CommandSnapshot, error) {
	result := command
	var args []string
	var err error
	switch strings.ToLower(strings.TrimSpace(command.Harness)) {
	case piHarness:
		args, err = resumedPiArgs(command.Args, session.LogPath)
	case codexHarness:
		args, err = resumedCodexArgs(command.Args, session.ID)
	default:
		err = fmt.Errorf("unsupported structured harness %q", command.Harness)
	}
	if err != nil {
		return CommandSnapshot{}, err
	}
	result.Args = args
	return result, nil
}

func resumedPiArgs(fresh []string, sessionPath string) ([]string, error) {
	if len(fresh) == 0 {
		return nil, errors.New("Pi command has no bootstrap prompt") //nolint:staticcheck // Pi is a product name.
	}
	args := make([]string, 0, len(fresh)+2)
	index := 0
	if fresh[0] == "--print" {
		args = append(args, fresh[0])
		index++
	}
	args = append(args, "--session", sessionPath)
	for index < len(fresh) {
		if fresh[index] == "--name" {
			if index+1 >= len(fresh) {
				return nil, errors.New("Pi command has an incomplete --name option") //nolint:staticcheck // Pi is a product name.
			}
			index += 2
			continue
		}
		args = append(args, fresh[index])
		index++
	}
	return args, nil
}

func resumedCodexArgs(fresh []string, sessionID string) ([]string, error) {
	if len(fresh) == 0 {
		return nil, errors.New("Codex command has no bootstrap prompt") //nolint:staticcheck // Codex is a product name.
	}
	promptIndex := len(fresh) - 1
	nonInteractive := fresh[0] == "exec"
	optionStart := 0
	args := make([]string, 0, len(fresh)+2)
	if nonInteractive {
		args = append(args, "exec", "resume")
		optionStart = 1
	} else {
		args = append(args, "resume")
	}
	args = append(args, fresh[optionStart:promptIndex]...)
	args = append(args, sessionID, fresh[promptIndex])
	return args, nil
}

func captureResumedUsage(opts UsageCaptureOptions) taskstate.RecordRunUsageOptions {
	launch := opts.Launch
	if launch == nil || launch.Mode != taskstate.AgentLaunchResumed || launch.SourceSession == nil {
		return unknownUsage("invalid_resumed_launch_provenance", 0)
	}
	switch strings.ToLower(strings.TrimSpace(opts.Harness)) {
	case piHarness:
		return captureResumedPiUsage(opts)
	case codexHarness:
		return captureResumedCodexUsage(opts)
	default:
		return unknownUsage("unsupported_harness:"+formatUsageCaptureHarness(opts.Harness), 0)
	}
}

func captureResumedCodexUsage(opts UsageCaptureOptions) taskstate.RecordRunUsageOptions {
	launch := opts.Launch
	if launch.UsageBaseline == nil {
		result := taskstate.RecordRunUsageOptions{Session: cloneAgentSession(launch.SourceSession)}
		return unknownResumedCapture(result, "resumed_session_usage_baseline_unavailable")
	}
	checkpoints := codexResumeCheckpoints(opts)
	snapshot, err := inspectResumedCodexUsage(opts, checkpoints...)
	if err != nil {
		result := unknownUsage("read_resumed_session_failed: "+err.Error(), 0)
		result.Session = cloneAgentSession(launch.SourceSession)
		return result
	}
	result := taskstate.RecordRunUsageOptions{
		Session: cloneAgentSession(&snapshot.Session),
		Model:   snapshot.Model,
	}
	afterUsage, boundaryErr := resumedCodexUsageEnd(launch.SourceSession, snapshot.Usage, opts.ResumeBoundary)
	if boundaryErr != nil {
		return unknownResumedCapture(result, "resumed_session_upper_boundary_invalid: "+boundaryErr.Error())
	}
	if afterUsage == nil {
		reason := "resumed_session_usage_unavailable"
		if opts.ResumeBoundary != nil {
			reason = "resumed_session_usage_upper_boundary_unavailable"
		}
		return unknownResumedCapture(result, reason)
	}
	unchanged := afterUsage.TotalTokens == launch.UsageBaseline.TotalTokens
	for _, checkpoint := range checkpoints {
		if !checkpoint.verified(unchanged) {
			reason := "resumed_session_zero_boundary_unverified"
			if checkpoint.want.TotalTokens > 0 && !unchanged {
				reason = "resumed_session_usage_boundary_unverified"
			}
			return unknownResumedCapture(result, reason)
		}
	}
	var delta taskstate.AgentUsage
	reason := "matched_resumed_codex_session"
	if unchanged {
		// Equal totals with verified boundaries mean zero. Newly reported
		// components are detail, not billable increments.
		if opts.ResumeBoundary == nil {
			return unknownResumedCapture(result, "resumed_session_has_no_incremental_usage")
		}
		reason = UsageCaptureReasonVerifiedCodexZeroDelta
	} else {
		var ok bool
		delta, ok = subtractCodexCheckpointUsage(*afterUsage, checkpoints)
		if !ok {
			return unknownResumedCapture(result, "resumed_session_usage_regressed")
		}
	}
	selected, _ := recordedCodexModel(taskstate.AgentExecution{Harness: opts.Harness, Command: opts.Command, Args: opts.Args})
	result.Usage = &delta
	result.UsageCapture = taskstate.AgentUsageCapture{
		Status:         taskstate.UsageCaptureCaptured,
		Reason:         reason,
		CandidateCount: 1,
		ModelConflict:  snapshot.modelConflict || (selected != "" && snapshot.turnModel != "" && selected != snapshot.turnModel),
	}
	return result
}

// subtractCodexCheckpointUsage applies observed uncertainty to temporary
// endpoint values without changing the saved launch snapshots.
func subtractCodexCheckpointUsage(after taskstate.AgentUsage, checkpoints []*codexCounterCheckpoint) (taskstate.AgentUsage, bool) {
	lower := checkpoints[0]
	before := *lower.want
	before.CachedInputUnverified = before.CachedInputUnverified || lower.minimum.cacheConflict
	if len(checkpoints) > 1 {
		after.CachedInputUnverified = after.CachedInputUnverified || checkpoints[1].minimum.cacheConflict
	}
	return subtractAgentUsage(after, before)
}

// Check saved endpoints at their cutoffs, including earlier evidence that
// they cannot account for. Equal endpoints also need interval verification.
func codexResumeCheckpoints(opts UsageCaptureOptions) []*codexCounterCheckpoint {
	before := opts.Launch.UsageBaseline
	boundary := opts.ResumeBoundary
	lower := &codexCounterCheckpoint{before: opts.StartedAt, want: before}
	checkpoints := []*codexCounterCheckpoint{lower}
	if boundary != nil && boundary.Usage != nil {
		upper := &codexCounterCheckpoint{before: boundary.StartedAt, want: boundary.Usage}
		if before.TotalTokens == boundary.Usage.TotalTokens {
			upper.from = lower
		}
		checkpoints = append(checkpoints, upper)
	}
	return checkpoints
}

// Older readers could synthesize totals from just one parent, even in place
// of an explicit zero. A lone parent equal to the total needs native proof.
func needsNativeCodexTotal(usage taskstate.AgentUsage) bool {
	return usage.TotalTokens == 0 ||
		(usage.OutputTokens == 0 && usage.InputTokens == usage.TotalTokens) ||
		(usage.InputTokens == 0 && usage.OutputTokens == usage.TotalTokens)
}

func unknownResumedCapture(
	result taskstate.RecordRunUsageOptions,
	reason string,
) taskstate.RecordRunUsageOptions {
	result.UsageCapture = taskstate.AgentUsageCapture{
		Status:         taskstate.UsageCaptureUnknown,
		Reason:         reason,
		CandidateCount: 1,
	}
	return result
}

func resumedCodexUsageEnd(
	sourceSession *taskstate.AgentSession,
	current *taskstate.AgentUsage,
	boundary *ResumedUsageBoundary,
) (*taskstate.AgentUsage, error) {
	if boundary == nil {
		return current, nil
	}
	matching, err := SameCanonicalSession(sourceSession, boundary.Session)
	if err != nil {
		return nil, err
	}
	if !matching {
		return nil, errors.New("boundary does not identify the resumed source session")
	}
	return boundary.Usage, nil
}

// SameCanonicalSession reports whether two persisted session records identify
// the same session ID and filesystem object.
func SameCanonicalSession(left, right *taskstate.AgentSession) (bool, error) {
	if left == nil || right == nil {
		return false, nil
	}
	leftID := strings.TrimSpace(left.ID)
	rightID := strings.TrimSpace(right.ID)
	if leftID == "" || rightID == "" {
		return false, errors.New("session id is missing")
	}
	if leftID != rightID {
		return false, nil
	}
	leftPath := strings.TrimSpace(left.LogPath)
	rightPath := strings.TrimSpace(right.LogPath)
	if leftPath == "" || rightPath == "" {
		return false, errors.New("session log path is missing")
	}
	canonicalLeft, err := filepath.EvalSymlinks(leftPath)
	if err != nil {
		return false, fmt.Errorf("resolve source session log %q: %w", leftPath, err)
	}
	canonicalRight, err := filepath.EvalSymlinks(rightPath)
	if err != nil {
		return false, fmt.Errorf("resolve boundary session log %q: %w", rightPath, err)
	}
	return filepath.Clean(canonicalLeft) == filepath.Clean(canonicalRight), nil
}

func inspectResumedCodexUsage(
	opts UsageCaptureOptions,
	checkpoints ...*codexCounterCheckpoint,
) (ResumeSessionSnapshot, error) {
	dirs := usageExecutionDirs(opts)
	if len(dirs) == 0 {
		return ResumeSessionSnapshot{}, errors.New("execution directory is missing")
	}
	session, err := resumeSessionFile(opts.Launch.SourceSession)
	if err != nil {
		return ResumeSessionSnapshot{}, err
	}
	var latestErr error
	for _, dir := range dirs {
		snapshot, err := inspectCodexResumeSession(session, dir, opts.Env, checkpoints...)
		if err == nil {
			return snapshot, nil
		}
		latestErr = err
	}
	return ResumeSessionSnapshot{}, latestErr
}

func usageExecutionDirs(opts UsageCaptureOptions) []string {
	if strings.TrimSpace(opts.ExecutionDir) == "" {
		return opts.ExecutionDirs
	}
	return append([]string{opts.ExecutionDir}, opts.ExecutionDirs...)
}

func subtractAgentUsage(after taskstate.AgentUsage, before taskstate.AgentUsage) (taskstate.AgentUsage, bool) {
	endInput, endOutput, endKnown := codexResumeParents(after)
	startInput, startOutput, startKnown := codexResumeParents(before)
	if after.TotalTokens < before.TotalTokens {
		return taskstate.AgentUsage{}, false
	}
	totalDelta := after.TotalTokens - before.TotalTokens
	if !endKnown || !startKnown {
		// Without a parent split at both boundaries, only the total delta is
		// attributable. Do not copy source tokens into billable classes.
		return taskstate.AgentUsage{TotalTokens: totalDelta, CachedInputUnverified: true}, true
	}
	if endInput < startInput || endOutput < startOutput {
		return taskstate.AgentUsage{}, false
	}
	inputDelta, outputDelta := endInput-startInput, endOutput-startOutput
	// Reasoning is included in output. Only subtract the detail when both
	// endpoints establish it; a zero-filled field can mean omission.
	var reasoningDelta int
	if (startOutput == 0 || before.ReasoningOutputTokens > 0 || before.ReasoningOutputMeasuredZero) &&
		(endOutput == 0 || after.ReasoningOutputTokens > 0 || after.ReasoningOutputMeasuredZero) {
		reasoningDelta = after.ReasoningOutputTokens - before.ReasoningOutputTokens
		if reasoningDelta < 0 || reasoningDelta > outputDelta {
			return taskstate.AgentUsage{}, false
		}
	}
	cachedDelta := after.CachedInputTokens - before.CachedInputTokens
	endCacheKnown := codexResumeCacheKnown(after, endInput)
	cacheKnown := endCacheKnown && codexResumeCacheKnown(before, startInput)
	if cacheKnown && (cachedDelta < 0 || cachedDelta > inputDelta) {
		// A disputed cache split does not invalidate measured parent deltas.
		cachedDelta, cacheKnown = 0, false
	} else if !cacheKnown {
		cachedDelta = 0
		// A final input count entirely in one class fixes the incremental
		// split even if the source omitted its cache count.
		switch {
		case inputDelta == 0, endCacheKnown && after.CachedInputTokens == 0:
			cacheKnown = true
		case endCacheKnown && after.CachedInputTokens == endInput:
			cachedDelta, cacheKnown = inputDelta, true
		}
	}
	return taskstate.AgentUsage{
		InputTokens:           inputDelta,
		CachedInputTokens:     cachedDelta,
		OutputTokens:          outputDelta,
		ReasoningOutputTokens: reasoningDelta,
		TotalTokens:           totalDelta,
		CachedInputUnverified: !cacheKnown,
	}, true
}

// A measured total and one known parent suffice; keep the stored endpoint as reported.
func codexResumeParents(usage taskstate.AgentUsage) (input, output int, known bool) {
	input, output, total := usage.InputTokens, usage.OutputTokens, usage.TotalTokens
	if input < 0 || output < 0 || input > total || output > total-input {
		return 0, 0, false
	}
	switch {
	case input == 0 && output > 0:
		input = total - output
	case output == 0 && input > 0:
		output = total - input
	}
	return input, output, output == total-input
}

func codexResumeCacheKnown(usage taskstate.AgentUsage, input int) bool {
	return !usage.CachedInputUnverified && (input == 0 || usage.CachedInputTokens > 0 || usage.CachedInputMeasuredZero)
}

func cloneAgentSession(session *taskstate.AgentSession) *taskstate.AgentSession {
	if session == nil {
		return nil
	}
	cloned := *session
	return &cloned
}

func cloneAgentUsage(usage *taskstate.AgentUsage) *taskstate.AgentUsage {
	if usage == nil {
		return nil
	}
	cloned := *usage
	return &cloned
}

func cloneInt64(value *int64) *int64 {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}
