package agent

import (
	"errors"
	"fmt"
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
		snapshot, err := inspectResumeSource(inspect, harness, run.Execution, opts.ExecutionDir, opts.Env)
		if err != nil {
			if latestFailure == "" {
				latestFailure = fmt.Sprintf("run attempt %d cannot be resumed: %v", run.Attempt, err)
			}
			continue
		}
		resumed, err := resumedCommand(opts.Command, snapshot.Session)
		if err != nil {
			fresh.FallbackReason = fmt.Sprintf("run attempt %d cannot be resumed safely: %v", run.Attempt, err)
			return opts.Command, fresh
		}
		return resumed, &taskstate.AgentLaunch{
			Mode:             taskstate.AgentLaunchResumed,
			SourceRunAttempt: run.Attempt,
			SourceExecution:  &run.Address,
			SourceSession:    cloneAgentSession(&snapshot.Session),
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

func inspectResumeSource(
	inspect ResumeSessionInspector,
	harness string,
	source taskstate.AgentExecution,
	dir string,
	env map[string]string,
) (ResumeSessionSnapshot, error) {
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
		if duration, observed := source.ObservedDuration(); observed && !snapshot.StartedAt.IsZero() &&
			(snapshot.StartedAt.Before(source.StartedAt.Add(-piStartClockSkew)) || snapshot.StartedAt.After(source.StartedAt.Add(duration))) {
			return ResumeSessionSnapshot{}, errors.New("session starts outside its source execution")
		}
	}
	return snapshot, nil
}

// ResumeSessionSnapshot describes one validated session eligible for resumption.
type ResumeSessionSnapshot struct {
	Session    taskstate.AgentSession
	StartedAt  time.Time // Native session start, not the current repair launch.
	LaunchName string    // Initial native name, when the harness records it.
	Model      string
}

// ResumeSessionInspector validates one recorded session for a proposed execution directory.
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
		parsed, err := readPiSession(session.LogPath, executionWindow{}, false, openPiLog)
		if err != nil {
			return ResumeSessionSnapshot{}, fmt.Errorf("parse Pi session log: %w", err)
		}
		if parsed.recordErr != nil {
			return ResumeSessionSnapshot{}, fmt.Errorf("parse Pi session log: %w", parsed.recordErr)
		}
		if err := validateResumeSessionIdentity(session, parsed.id, parsed.cwd, executionDir); err != nil {
			return ResumeSessionSnapshot{}, err
		}
		return ResumeSessionSnapshot{
			Session:    session,
			StartedAt:  parsed.startedAt,
			LaunchName: parsed.name,
			Model:      parsed.model,
		}, nil
	case codexHarness:
		if err := validateCodexResumeLogRoot(session.LogPath, env); err != nil {
			return ResumeSessionSnapshot{}, err
		}
		header, err := readCodexSessionHeader(session.LogPath, openPiLog)
		if err != nil {
			return ResumeSessionSnapshot{}, fmt.Errorf("parse Codex session log: %w", err)
		}
		if err := validateResumeSessionIdentity(session, header.id, header.cwd, executionDir); err != nil {
			return ResumeSessionSnapshot{}, err
		}
		return ResumeSessionSnapshot{
			Session:   session,
			StartedAt: header.startedAt,
			Model:     header.model,
		}, nil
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

func validateCodexResumeLogRoot(logPath string, env map[string]string) error {
	root, err := codexRoot(env)
	if err != nil {
		return fmt.Errorf("resolve active Codex home: %w", err)
	}
	sessionsRoot := filepath.Join(root, "sessions")
	canonicalRoot, err := filepath.EvalSymlinks(sessionsRoot)
	if err != nil {
		return fmt.Errorf("active Codex sessions root %q is unavailable: %w", sessionsRoot, err)
	}
	rootInfo, err := os.Stat(canonicalRoot)
	if err != nil {
		return fmt.Errorf("inspect active Codex sessions root %q: %w", sessionsRoot, err)
	}
	if !rootInfo.IsDir() {
		return fmt.Errorf("active Codex sessions root %q is not a directory", sessionsRoot)
	}
	canonicalLog, err := filepath.EvalSymlinks(logPath)
	if err != nil {
		return fmt.Errorf("resolve canonical Codex session log %q: %w", logPath, err)
	}
	relative, err := filepath.Rel(canonicalRoot, canonicalLog)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return fmt.Errorf(
			"session log %q is not discoverable under active Codex sessions root %q; check CODEX_HOME",
			logPath,
			sessionsRoot,
		)
	}
	return nil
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
	expected := cleanExecutionDir(executionDir)
	actual := cleanExecutionDir(parsedCWD)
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

func cloneAgentSession(session *taskstate.AgentSession) *taskstate.AgentSession {
	if session == nil {
		return nil
	}
	cloned := *session
	return &cloned
}
