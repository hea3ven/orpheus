// Package git executes semantic Git commands and interprets their results.
package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"

	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/pathutil"
	"github.com/hea3ven/orpheus/internal/procenv"
)

// Commands executes semantic Git commands using the configured environment and
// context diagnostics.
type Commands struct {
	// Environment is the process environment supplied to Git. Nil inherits the
	// host process environment; non-nil isolates both executable lookup and
	// child variables from the host.
	Environment map[string]string
}

type loggerContextKey struct{}

// gitCommand describes one Git subprocess invocation.
type gitCommand struct {
	directory   string
	args        []string
	input       string
	environment map[string]string
}

// commandResult contains the captured output from one Git command.
type commandResult struct {
	stdout string
	stderr string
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

var (
	// ErrNotRepository indicates the supplied path is not inside a Git worktree.
	ErrNotRepository = errors.New("not a git worktree")

	// ErrNoRemote indicates the repository has no configured Git remotes.
	ErrNoRemote = errors.New("no git remotes configured")

	// ErrMergeConflict indicates a default-branch merge into a task branch conflicts.
	ErrMergeConflict = errors.New("task branch merge conflict")
)

// Remote describes one configured Git remote URL.
type Remote struct {
	Name string
	URL  string
}

func (c Commands) RepositoryRoot(ctx context.Context, inputPath string) (string, error) {
	if strings.TrimSpace(inputPath) == "" {
		return "", fmt.Errorf("inspect git repository: %w: path is required", ErrNotRepository)
	}

	output, err := c.runGitContextLogger(ctx, loggerFromContext(ctx), inputPath, "rev_parse_root", "rev-parse", "--show-toplevel")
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

func (c Commands) Remotes(ctx context.Context, root string) ([]Remote, error) {
	output, err := c.runGitContextLogger(ctx, loggerFromContext(ctx), root, "list_remotes", "config", "--get-regexp", `^remote\..*\.url$`)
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

func (c Commands) OriginHEADBranch(ctx context.Context, root string) (string, error) {
	output, err := c.runGitContextLogger(ctx, loggerFromContext(ctx), root, "origin_head", "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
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

func (c Commands) runGitContext(ctx context.Context, dir string, args ...string) (string, error) {
	return c.runGitContextLogger(ctx, loggerFromContext(ctx), dir, gitOperationName(args), args...)
}

func (c Commands) runGitContextLogger(ctx context.Context, logger *slog.Logger, dir string, operation string, args ...string) (string, error) {
	return c.runCommand(ctx, logger, operation, gitCommand{directory: dir, args: args})
}

func (c Commands) runCommand(ctx context.Context, logger *slog.Logger, operation string, command gitCommand) (string, error) {
	result, err := c.runCommandResult(ctx, logger, operation, command)
	return combineCommandOutput(result), err
}

func (c Commands) runCommandResult(ctx context.Context, logger *slog.Logger, operation string, command gitCommand) (commandResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	span := logging.Start(ctx, logger, "git command",
		slog.String("component", "git"),
		slog.String("operation", operation),
		slog.String("cwd", command.directory),
	)
	result, err := c.execCommand(ctx, command)
	finishAttrs := gitExitAttrs(err)
	if err != nil && expectedGitAbsence(operation, combineCommandOutput(result), err) {
		span.Finish(ctx, logging.StatusExpectedAbsence, finishAttrs...)
	} else {
		span.FinishError(ctx, err, finishAttrs...)
	}
	return result, err
}

func (c Commands) commandEnvironment(overrides map[string]string) map[string]string {
	if len(overrides) == 0 {
		return c.Environment
	}
	return procenv.Merge(c.Environment, overrides)
}

func (c Commands) execCommand(ctx context.Context, command gitCommand) (commandResult, error) {
	env := c.commandEnvironment(command.environment)
	binary, err := procenv.LookPath(env, "git")
	if err != nil {
		return commandResult{}, err
	}
	process := exec.CommandContext(ctx, binary, command.args...)
	process.Dir = command.directory
	process.Env = procenv.Entries(env)
	process.Stdin = strings.NewReader(command.input)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	process.Stdout = &stdout
	process.Stderr = &stderr
	err = process.Run()
	return commandResult{stdout: stdout.String(), stderr: stderr.String()}, err
}

func combineCommandOutput(result commandResult) string {
	output := result.stdout
	if result.stderr != "" {
		if output != "" && !strings.HasSuffix(output, "\n") {
			output += "\n"
		}
		output += result.stderr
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
