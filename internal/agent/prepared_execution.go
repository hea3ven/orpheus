package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
)

// PreparedExecution keeps a selected command and session unchanged between
// workflow reservation and launch. It owns no durable state.
type PreparedExecution struct {
	command     CommandSnapshot
	launch      *taskstate.AgentLaunch
	purpose     taskstate.AgentExecutionPurpose
	sessionName string
	sessionPath string
	environment map[string]string
}

// ImplementationPreparation supplies operator selection and, for a repair only,
// the implementation history from which a compatible session may be selected.
type ImplementationPreparation struct {
	Paths                state.Paths
	RepoID               string
	TaskID               string
	Profile              string
	Interactive          bool
	SessionName          string
	Workdir              string
	RepairHistory        *taskstate.TaskState
	UsageEnvironment     map[string]string
	InspectResumeSession ResumeSessionInspector
}

// PrepareImplementation selects an implementer and optionally a repair session.
// Ordinary implementation never resumes an earlier effort.
func PrepareImplementation(config Config, opts ImplementationPreparation) (PreparedExecution, error) {
	command, err := config.ResolveImplementerCommand(opts.Profile, CommandOptions{SessionName: opts.SessionName, Interactive: opts.Interactive})
	if err != nil {
		return PreparedExecution{}, fmt.Errorf("resolve agent profile: %w", err)
	}
	var launch *taskstate.AgentLaunch
	if opts.RepairHistory != nil {
		command, launch = PrepareFollowUpResume(FollowUpResumeOptions{
			Command: command, State: *opts.RepairHistory, ExecutionDir: opts.Workdir, Env: opts.UsageEnvironment,
			InspectSession: opts.InspectResumeSession,
		})
	}
	var sessionPath string
	if launch == nil || launch.Mode != taskstate.AgentLaunchResumed {
		command, sessionPath, err = prepareFreshPiSession(opts.Paths, opts.RepoID, opts.TaskID, command)
		if err != nil {
			return PreparedExecution{}, err
		}
	}
	return PreparedExecution{
		command: command, launch: launch, purpose: taskstate.AgentExecutionPurposeImplementation,
		sessionName: opts.SessionName, sessionPath: sessionPath,
		environment: map[string]string{"ORPHEUS_AGENT_PURPOSE": "implementation"},
	}, nil
}

// ReviewPreparation identifies a configured review-agent step, not its durable
// attempt address, which the workflow supplies after recording the step.
type ReviewPreparation struct {
	Paths       state.Paths
	RepoID      string
	TaskID      string
	Profile     string
	SessionName string
	Attempt     int
	Step        string
}

// PrepareReview selects a reviewer without resuming an implementation session.
func PrepareReview(config Config, opts ReviewPreparation) (PreparedExecution, error) {
	command, err := config.ResolveReviewerCommand(opts.Profile, opts.SessionName)
	if err != nil {
		return PreparedExecution{}, err
	}
	command, sessionPath, err := prepareFreshPiSession(opts.Paths, opts.RepoID, opts.TaskID, command)
	if err != nil {
		return PreparedExecution{}, err
	}
	return PreparedExecution{
		command: command, purpose: taskstate.AgentExecutionPurposeReview,
		sessionName: opts.SessionName, sessionPath: sessionPath,
		environment: map[string]string{"ORPHEUS_AGENT_PURPOSE": "review", "ORPHEUS_REVIEW_ATTEMPT": strconv.Itoa(opts.Attempt), "ORPHEUS_REVIEW_STEP": opts.Step},
	}, nil
}

// ConflictResolutionPreparation identifies the repository, task, and conflicted
// files for one fresh sync-conflict resolution launch.
type ConflictResolutionPreparation struct {
	Paths  state.Paths
	RepoID string
	TaskID string
	Files  []string
}

// PrepareConflictResolution selects the conflict-specific profile, falling back
// to the implementer default. Conflict resolution always starts a fresh session.
func PrepareConflictResolution(config Config, opts ConflictResolutionPreparation) (PreparedExecution, error) {
	sessionName := "sync-conflict"
	if id := strings.TrimSpace(opts.TaskID); id != "" {
		sessionName += "-" + id
	}
	command, err := config.ResolveSyncConflictResolverCommand(sessionName)
	if err != nil {
		return PreparedExecution{}, fmt.Errorf("resolve conflict agent profile: %w", err)
	}
	command, sessionPath, err := prepareFreshPiSession(opts.Paths, opts.RepoID, opts.TaskID, command)
	if err != nil {
		return PreparedExecution{}, err
	}
	return PreparedExecution{
		command: command, purpose: taskstate.AgentExecutionPurposeSyncConflictResolution,
		sessionName: sessionName, sessionPath: sessionPath,
		environment: map[string]string{"ORPHEUS_AGENT_PURPOSE": "conflict_resolution", envConflictFiles: encodeConflictFiles(opts.Files)},
	}, nil
}

// Execution returns the selected facts for the workflow to record before launch.
// The workflow assigns the attempt address, start time and supervisor identity.
func (p PreparedExecution) Execution() taskstate.AgentExecution {
	selection := p.command.AgentSelection()
	execution := taskstate.AgentExecution{
		Purpose: p.purpose, Status: taskstate.RunStatusRunning, Interactive: p.command.Interactive,
		Agent: p.command.AgentName, Profile: p.command.AgentName,
		Harness: selection.Harness, Model: selection.Model, Thinking: selection.Thinking,
		Command: p.command.Command, Args: append([]string{}, p.command.Args...),
		SessionName: p.sessionName, Launch: clonePreparedLaunch(p.launch),
	}
	if p.sessionPath != "" {
		execution.Session = &taskstate.AgentSession{LogPath: p.sessionPath}
	}
	return execution
}

// PreparedRunOptions binds a prepared selection to its recorded owner and the
// caller's process effects. Command, prompt and session selection stay private.
type PreparedRunOptions struct {
	Execution taskstate.AgentExecution
	Workdir   string
	Branch    string
	// Environment carries invocation-scoped overrides such as XDG roots.
	Environment      map[string]string
	Stdin            io.Reader
	Stdout           io.Writer
	Stderr           io.Writer
	RecordChildPID   func(int) error
	UsageEnvironment map[string]string
	CaptureUsage     func(UsageCaptureOptions) taskstate.RecordRunUsageOptions
	Logger           *slog.Logger
	Attempt          int
}

// Run assembles and executes the frozen selection. It does not reload profiles,
// select another session, persist observations or decide workflow success.
func (p PreparedExecution) Run(ctx context.Context, launcher agentexec.Launcher, opts PreparedRunOptions) ExecutionResult {
	if p.purpose == "" {
		return ExecutionResult{Err: errors.New("prepared agent execution is required")}
	}
	owner := opts.Execution.Address
	environment := []string{
		"ORPHEUS_REPO_ID=" + owner.RepositoryID,
		"ORPHEUS_TASK_ID=" + owner.TaskID,
		"ORPHEUS_WORKTREE=" + opts.Workdir,
		"ORPHEUS_BRANCH=" + opts.Branch,
		"ORPHEUS_AGENT_PROMPT=" + p.command.Prompt,
	}
	environment = append(environment, environmentEntries(p.environment)...)
	environment = append(environment, OwnerEnvironment(owner)...)
	environment = append(environment, environmentEntries(opts.Environment)...)
	var stdin io.Reader
	if p.command.Interactive {
		stdin = opts.Stdin
	} else if p.purpose == taskstate.AgentExecutionPurposeSyncConflictResolution {
		stdin = strings.NewReader("")
	}
	return Execute(ctx, launcher, ExecutionOptions{
		Command: p.command.ExecCommand(),
		Launch: agentexec.LaunchOptions{
			Dir: opts.Workdir, Env: environment, Stdin: stdin, Stdout: opts.Stdout, Stderr: opts.Stderr,
			OnStart: opts.RecordChildPID,
		},
		Usage: UsageCaptureOptions{
			Model: p.command.Model, SessionName: p.sessionName, SessionPath: p.sessionPath, StartedAt: opts.Execution.StartedAt,
			Env: opts.UsageEnvironment, Launch: clonePreparedLaunch(p.launch),
			Logger: opts.Logger, RepoID: owner.RepositoryID, TaskID: owner.TaskID, Attempt: opts.Attempt,
		},
		CaptureUsage: opts.CaptureUsage,
	})
}

func environmentEntries(values map[string]string) []string {
	entries := make([]string, 0, len(values))
	for key, value := range values {
		entries = append(entries, key+"="+value)
	}
	slices.Sort(entries)
	return entries
}

func prepareFreshPiSession(paths state.Paths, repoID, taskID string, command CommandSnapshot) (CommandSnapshot, string, error) {
	if !strings.EqualFold(strings.TrimSpace(command.Harness), piHarness) {
		return command, "", nil
	}
	relDir, err := piSessionRelativeDir(repoID, taskID)
	if err != nil {
		return CommandSnapshot{}, "", err
	}
	dir, err := paths.EnsureDataDir(relDir)
	if err != nil {
		return CommandSnapshot{}, "", fmt.Errorf("prepare Pi session directory: %w", err)
	}
	filename, err := freshPiSessionFilename(time.Now().UTC())
	if err != nil {
		return CommandSnapshot{}, "", fmt.Errorf("allocate Pi session filename: %w", err)
	}
	sessionPath := filepath.Join(dir, filename)
	command.Args = withFreshPiSessionArgs(command.Args, sessionPath)
	return command, sessionPath, nil
}

func piSessionRelativeDir(repoID, taskID string) (string, error) {
	for _, field := range []struct {
		label string
		value string
	}{
		{label: "repository", value: repoID},
		{label: "task", value: taskID},
	} {
		if field.value == "" || field.value != strings.TrimSpace(field.value) ||
			field.value == "." || field.value == ".." ||
			strings.ContainsAny(field.value, "/\\\x00") || filepath.VolumeName(field.value) != "" {
			return "", fmt.Errorf("allocate Pi session path: invalid %s identity %q", field.label, field.value)
		}
	}
	return filepath.Join("repos", repoID, "sessions", taskID), nil
}

func freshPiSessionFilename(now time.Time) (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	prefix := strings.ReplaceAll(now.UTC().Format("2006-01-02T15-04-05.000Z"), ".", "-")
	return prefix + "_" + hex.EncodeToString(random[:]) + ".jsonl", nil
}

func withFreshPiSessionArgs(fresh []string, sessionPath string) []string {
	args := make([]string, 0, len(fresh)+2)
	index := 0
	if len(fresh) > 0 && fresh[0] == "--print" {
		args = append(args, fresh[0])
		index = 1
	}
	args = append(args, "--session", sessionPath)
	args = append(args, fresh[index:]...)
	return args
}

func clonePreparedLaunch(launch *taskstate.AgentLaunch) *taskstate.AgentLaunch {
	if launch == nil {
		return nil
	}
	cloned := *launch
	cloned.SourceSession = cloneAgentSession(launch.SourceSession)
	if launch.SourceExecution != nil {
		source := *launch.SourceExecution
		if source.Step != nil {
			step := *source.Step
			source.Step = &step
		}
		if source.BranchSync != nil {
			sync := *source.BranchSync
			source.BranchSync = &sync
		}
		cloned.SourceExecution = &source
	}
	return &cloned
}
