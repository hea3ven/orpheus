// Package git inspects local repositories and prepares deterministic task worktrees.
package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/pathutil"
)

type loggerContextKey struct{}
type commandRunnerContextKey struct{}

// Command describes one Git subprocess invocation.
type Command struct {
	Directory string
	Args      []string
	Input     string
	// Environment overrides individual variables without discarding the runner's
	// configured environment. Nil preserves the runner's ordinary inheritance.
	Environment map[string]string
}

// CommandResult contains the captured output from one Git command.
type CommandResult struct {
	Stdout string
	Stderr string
}

// CommandRunner executes Git commands. Production uses the local Git binary;
// tests can inject a recording runner to exercise orchestration decisions.
type CommandRunner interface {
	Run(context.Context, Command) (CommandResult, error)
}

// CommandExitError supplies a Git command exit code to injected runners.
type CommandExitError struct {
	Code int
	Err  error
}

func (err CommandExitError) Error() string {
	if err.Err != nil {
		return err.Err.Error()
	}
	return fmt.Sprintf("git command exited with status %d", err.Code)
}

func (err CommandExitError) Unwrap() error {
	return err.Err
}

// ExitCode returns the command exit code.
func (err CommandExitError) ExitCode() int {
	return err.Code
}

// ContextWithRunner returns a child context that runs Git commands through runner.
func ContextWithRunner(ctx context.Context, runner CommandRunner) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if runner == nil {
		return ctx
	}
	return context.WithValue(ctx, commandRunnerContextKey{}, runner)
}

// ContextWithLogger returns a child context that enables safe Git command diagnostics.
func ContextWithLogger(ctx context.Context, logger *slog.Logger) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if logger == nil {
		return ctx
	}
	return context.WithValue(ctx, loggerContextKey{}, logger)
}

func loggerFromContext(ctx context.Context) *slog.Logger {
	if ctx == nil {
		return nil
	}
	logger, _ := ctx.Value(loggerContextKey{}).(*slog.Logger)
	return logger
}

func runnerFromContext(ctx context.Context) CommandRunner {
	if ctx == nil {
		return nil
	}
	runner, _ := ctx.Value(commandRunnerContextKey{}).(CommandRunner)
	return runner
}

var (
	// ErrNotRepository indicates the supplied path is not inside a Git worktree.
	ErrNotRepository = errors.New("not a git worktree")

	// ErrNoRemote indicates the repository has no configured Git remotes.
	ErrNoRemote = errors.New("no git remotes configured")

	// ErrNoDefaultBranch indicates no local default-branch candidate was found.
	ErrNoDefaultBranch = errors.New("no git default branch candidate found")

	// ErrMergeConflict indicates a default-branch merge into a task branch conflicts.
	ErrMergeConflict = errors.New("task branch merge conflict")
)

// DefaultBranchSource describes the local metadata used to select a default branch candidate.
type DefaultBranchSource string

const (
	// DefaultBranchSourceOriginHEAD means refs/remotes/origin/HEAD selected the branch.
	DefaultBranchSourceOriginHEAD DefaultBranchSource = "origin/HEAD"

	// DefaultBranchSourceCurrentBranch means the current local branch was used as a fallback.
	DefaultBranchSourceCurrentBranch DefaultBranchSource = "current branch"
)

// Remote describes one configured Git remote URL.
type Remote struct {
	Name string
	URL  string
}

// Inspection is the result of local-only Git repository inspection.
type Inspection struct {
	Root string // Canonical absolute worktree root.

	Remotes             []Remote
	RemoteCandidate     string
	RemoteCandidateName string
	RemoteErr           error

	DefaultBranchCandidate string
	DefaultBranchSource    DefaultBranchSource
	DefaultBranchErr       error
	CurrentBranch          string
}

// Inspect discovers local Git repository metadata for a path inside a worktree.
//
// Inspect only reads local Git metadata. It does not fetch, contact remotes,
// create branches, create worktrees, or mutate the repository.
func Inspect(inputPath string) (Inspection, error) {
	return InspectWithLogger(context.Background(), inputPath, nil)
}

// InspectWithLogger discovers local Git repository metadata and emits safe diagnostics.
func InspectWithLogger(ctx context.Context, inputPath string, logger *slog.Logger) (Inspection, error) {
	return InspectWithCommands(ctx, inputPath, nativeInspectionCommands{logger: logger})
}

// InspectionCommands reads Git facts without selecting registration defaults.
type InspectionCommands interface {
	// WorktreeRoot returns the canonical absolute root containing path.
	WorktreeRoot(ctx context.Context, path string) (string, error)
	Remotes(ctx context.Context, root string) ([]Remote, error)
	CurrentBranch(ctx context.Context, root string) (string, error)
	OriginHEADBranch(ctx context.Context, root string) (string, error)
}

// InspectWithCommands selects repository defaults from the supplied Git observations.
func InspectWithCommands(ctx context.Context, inputPath string, commands InspectionCommands) (Inspection, error) {
	root, err := commands.WorktreeRoot(ctx, inputPath)
	if err != nil {
		return Inspection{}, err
	}

	inspection := Inspection{Root: root}

	remotes, err := commands.Remotes(ctx, root)
	switch {
	case err != nil:
		inspection.RemoteErr = err
	case len(remotes) == 0:
		inspection.RemoteErr = ErrNoRemote
	default:
		inspection.Remotes = remotes
		candidate := chooseRemoteCandidate(remotes)
		inspection.RemoteCandidate = candidate.URL
		inspection.RemoteCandidateName = candidate.Name
	}

	currentBranch, currentBranchErr := commands.CurrentBranch(ctx, root)
	if currentBranchErr == nil {
		inspection.CurrentBranch = currentBranch
	}

	originHEAD, originErr := commands.OriginHEADBranch(ctx, root)
	branch, source, err := chooseDefaultBranch(currentBranch, currentBranchErr, originHEAD, originErr)
	if err != nil {
		inspection.DefaultBranchErr = err
	} else {
		inspection.DefaultBranchCandidate = branch
		inspection.DefaultBranchSource = source
	}

	return inspection, nil
}

type nativeInspectionCommands struct{ logger *slog.Logger }

func (c nativeInspectionCommands) WorktreeRoot(ctx context.Context, inputPath string) (string, error) {
	if strings.TrimSpace(inputPath) == "" {
		return "", fmt.Errorf("inspect git repository: %w: path is required", ErrNotRepository)
	}

	output, err := runGitContextLogger(ctx, c.logger, inputPath, "rev_parse_root", "rev-parse", "--show-toplevel")
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "", fmt.Errorf("inspect git repository at %q: run git rev-parse: %w", inputPath, err)
		}

		message := strings.TrimSpace(output)
		if message == "" {
			message = err.Error()
		}
		return "", fmt.Errorf("inspect git repository at %q: %w: %s", inputPath, ErrNotRepository, message)
	}

	root := strings.TrimSpace(output)
	if root == "" {
		return "", fmt.Errorf("inspect git repository at %q: %w: git returned an empty repository root", inputPath, ErrNotRepository)
	}

	canonicalRoot, err := pathutil.CanonicalAbs(root)
	if err != nil {
		return "", fmt.Errorf("normalize git repository root %q: %w", root, err)
	}
	return canonicalRoot, nil
}

func (c nativeInspectionCommands) Remotes(ctx context.Context, root string) ([]Remote, error) {
	output, err := runGitContextLogger(ctx, c.logger, root, "list_remotes", "config", "--get-regexp", `^remote\..*\.url$`)
	if err != nil {
		if strings.TrimSpace(output) == "" {
			return nil, ErrNoRemote
		}
		return nil, fmt.Errorf("read git remotes: %w: %s", err, strings.TrimSpace(output))
	}

	var remotes []Remote
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		key, value, ok := strings.Cut(line, " ")
		if !ok {
			return nil, fmt.Errorf("read git remotes: parse git config line %q", line)
		}

		name, ok := remoteNameFromConfigKey(key)
		if !ok {
			continue
		}

		url := strings.TrimSpace(value)
		if url == "" {
			continue
		}
		remotes = append(remotes, Remote{Name: name, URL: url})
	}

	return remotes, nil
}

func remoteNameFromConfigKey(key string) (string, bool) {
	const prefix = "remote."
	const suffix = ".url"
	if !strings.HasPrefix(key, prefix) || !strings.HasSuffix(key, suffix) {
		return "", false
	}

	name := strings.TrimSuffix(strings.TrimPrefix(key, prefix), suffix)
	if name == "" {
		return "", false
	}
	return name, true
}

func chooseRemoteCandidate(remotes []Remote) Remote {
	for _, remote := range remotes {
		if remote.Name == "origin" {
			return remote
		}
	}
	return remotes[0]
}

func chooseDefaultBranch(current string, currentErr error, originHEAD string, originErr error) (string, DefaultBranchSource, error) {
	if originErr == nil && originHEAD != "" {
		return originHEAD, DefaultBranchSourceOriginHEAD, nil
	}

	if currentErr == nil && current != "" {
		return current, DefaultBranchSourceCurrentBranch, nil
	}

	if currentErr != nil {
		return "", "", fmt.Errorf("%w: origin/HEAD is missing and current branch could not be read: %w", ErrNoDefaultBranch, currentErr)
	}
	return "", "", fmt.Errorf("%w: origin/HEAD is missing and current branch is empty", ErrNoDefaultBranch)
}

func (c nativeInspectionCommands) OriginHEADBranch(ctx context.Context, root string) (string, error) {
	output, err := runGitContextLogger(ctx, c.logger, root, "origin_head", "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	if err != nil {
		return "", fmt.Errorf("read origin/HEAD: %w", err)
	}

	branch := strings.TrimSpace(output)
	if branch == "" {
		return "", errors.New("read origin/HEAD: git returned an empty symbolic ref")
	}

	const prefix = "origin/"
	branch = strings.TrimPrefix(branch, prefix)
	if branch == "" {
		return "", errors.New("read origin/HEAD: symbolic ref does not name a branch")
	}
	return branch, nil
}

func (c nativeInspectionCommands) CurrentBranch(ctx context.Context, root string) (string, error) {
	output, err := runGitContextLogger(ctx, c.logger, root, "current_branch", "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return "", fmt.Errorf("read current branch: %w", err)
	}

	branch := strings.TrimSpace(output)
	if branch == "" {
		return "", errors.New("read current branch: git returned an empty branch")
	}
	return branch, nil
}

func runGitContext(ctx context.Context, dir string, args ...string) (string, error) {
	return runGitContextLogger(ctx, loggerFromContext(ctx), dir, gitOperationName(args), args...)
}

func runGitContextLogger(ctx context.Context, logger *slog.Logger, dir string, operation string, args ...string) (string, error) {
	return runGitCommand(ctx, logger, dir, operation, "", args...)
}

func runGitCommand(ctx context.Context, logger *slog.Logger, dir string, operation string, input string, args ...string) (string, error) {
	return runCommand(ctx, logger, operation, Command{Directory: dir, Args: append([]string(nil), args...), Input: input})
}

func runCommand(ctx context.Context, logger *slog.Logger, operation string, command Command) (string, error) {
	span := logging.Start(ctx, logger, "git command",
		slog.String("component", "git"),
		slog.String("operation", operation),
		slog.String("cwd", command.Directory),
	)
	runner := runnerFromContext(ctx)
	if runner == nil {
		runner = systemCommandRunner{}
	}
	result, err := runner.Run(ctx, command)
	output := combineCommandOutput(result)
	finishAttrs := gitExitAttrs(err)
	if err != nil && expectedGitAbsence(operation, output, err) {
		span.Finish(ctx, logging.StatusExpectedAbsence, finishAttrs...)
	} else {
		span.FinishError(ctx, err, finishAttrs...)
	}
	return output, err
}

// NewCommandRunner constructs the concrete Git process adapter. A nil environment
// inherits the caller's environment; an explicit one isolates tooling checkouts.
func NewCommandRunner(environment []string) CommandRunner {
	return systemCommandRunner{environment: slices.Clone(environment)}
}

type systemCommandRunner struct{ environment []string }

func (runner systemCommandRunner) Run(ctx context.Context, command Command) (CommandResult, error) {
	process := exec.CommandContext(ctx, "git", command.Args...)
	process.Dir = command.Directory
	process.Env = runner.environment
	if len(command.Environment) > 0 {
		base := runner.environment
		if base == nil {
			base = os.Environ()
		}
		process.Env = slices.Clone(base)
		for key, value := range command.Environment {
			process.Env = slices.DeleteFunc(process.Env, func(entry string) bool {
				return strings.HasPrefix(entry, key+"=")
			})
			process.Env = append(process.Env, key+"="+value)
		}
	}
	process.Stdin = strings.NewReader(command.Input)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	process.Stdout = &stdout
	process.Stderr = &stderr
	err := process.Run()
	return CommandResult{Stdout: stdout.String(), Stderr: stderr.String()}, err
}

func combineCommandOutput(result CommandResult) string {
	output := result.Stdout
	if result.Stderr != "" {
		if output != "" && !strings.HasSuffix(output, "\n") {
			output += "\n"
		}
		output += result.Stderr
	}
	return output
}

var gitOperationNames = map[string]string{
	"add":              "stage_all",
	"branch":           "create_branch",
	"check-ref-format": "validate_ref",
	"checkout":         "checkout",
	"clean":            "clean_untracked",
	"commit":           "commit",
	"config":           "config",
	"fetch":            "fetch",
	"ls-files":         "list_untracked",
	"ls-remote":        "ls_remote",
	"merge-base":       "merge_base",
	"merge-tree":       "merge_tree",
	"push":             "push",
	"remote":           "remote",
	"reset":            "reset_index",
	"restore":          "restore_tracked",
	"rev-parse":        "rev_parse",
	"show-ref":         "show_ref",
	"status":           "status",
	"symbolic-ref":     "current_branch",
	"worktree":         "worktree",
}

func gitOperationName(args []string) string {
	if len(args) == 0 {
		return "git"
	}
	if args[0] == "diff" {
		return gitDiffOperationName(args)
	}
	if args[0] == "merge" {
		return gitMergeOperationName(args)
	}
	if name, ok := gitOperationNames[args[0]]; ok {
		return name
	}
	return args[0]
}

func gitDiffOperationName(args []string) string {
	if len(args) > 1 && args[1] == "--cached" {
		return "diff_cached"
	}
	return "diff"
}

func gitMergeOperationName(args []string) string {
	if len(args) > 1 && args[1] == "--abort" {
		return "merge_abort"
	}
	return "merge"
}

func gitExitAttrs(err error) []slog.Attr {
	if exitCode, ok := logging.ExitCode(err); ok {
		return []slog.Attr{slog.Int("exit_code", exitCode)}
	}
	return nil
}

func expectedGitAbsence(operation string, output string, err error) bool {
	exitCode, hasExitCode := logging.ExitCode(err)
	switch operation {
	case "list_remotes":
		return hasExitCode && exitCode == 1 && strings.TrimSpace(output) == ""
	case "origin_head":
		return hasExitCode && exitCode == 1
	case "current_branch":
		return hasExitCode && exitCode == 1 && strings.TrimSpace(output) == ""
	default:
		return false
	}
}
