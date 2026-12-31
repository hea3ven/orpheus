// Package agentexec runs resolved agent commands through a shared process boundary.
package agentexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/procenv"
	"github.com/hea3ven/orpheus/internal/testguard"
)

// Command is a resolved direct process invocation.
type Command struct {
	Name    string
	Harness string
	Command string
	Args    []string
}

// LaunchOptions controls one attached agent process invocation.
type LaunchOptions struct {
	Dir    string
	Env    map[string]string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer

	// OnStart receives the direct child PID immediately after it starts. Returning
	// an error stops the child before Run returns, so callers never knowingly
	// continue an untracked attached execution.
	OnStart func(pid int) error

	// OnExit receives the observed direct-child exit after Wait has reaped it
	// and finished copying its output, including when OnStart failed. It is not
	// called for a start failure or an unobserved exit. It must not authorize
	// workflow progression independently of the execution owner's other facts.
	OnExit func(ProcessExit)
}

// ProcessExit is an observed OS result, not an aggregate launcher status. Code
// is -1 when the child was terminated by a signal rather than an exit code.
// At is the observation time after Wait, not a harness-provided timestamp.
type ProcessExit struct {
	PID  int
	Code int
	At   time.Time
}

// Launcher runs a resolved agent command. Implementations must call OnStart
// once after startup and wait for process cleanup before returning. They call
// OnExit once when that wait establishes the direct child's result. Failures
// before startup must not call either callback.
type Launcher interface {
	Run(ctx context.Context, command Command, opts LaunchOptions) error
}

// StartError wraps a failure that happened before the agent process started.
type StartError struct {
	Name string
	Err  error
}

// Error returns a human-readable start failure.
func (e *StartError) Error() string {
	if e == nil {
		return "run agent: start process"
	}
	return fmt.Sprintf("run agent %q: start process: %v", e.Name, e.Err)
}

// Unwrap returns the underlying process-start error.
func (e *StartError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// IsStartError reports whether err indicates the agent process did not start.
func IsStartError(err error) bool {
	var startErr *StartError
	return errors.As(err, &startErr)
}

// AttachedLauncher runs an agent as a direct child process attached to the supplied stdio.
type AttachedLauncher struct {
	// Environment is the complete inherited environment for launched agents.
	// Nil uses the current process environment.
	Environment map[string]string
}

// Run executes command directly with no implicit shell parsing.
func (l AttachedLauncher) Run(ctx context.Context, command Command, opts LaunchOptions) error {
	if strings.TrimSpace(command.Command) == "" {
		return &StartError{Name: command.Name, Err: errors.New("command is required")}
	}
	if strings.TrimSpace(opts.Dir) == "" {
		return &StartError{Name: command.Name, Err: errors.New("execution directory is required")}
	}
	if err := ctx.Err(); err != nil {
		return &StartError{Name: command.Name, Err: err}
	}
	environment := procenv.Merge(l.Environment, opts.Env)
	if err := requireTestFakeAgent(command, environment); err != nil {
		return &StartError{Name: command.Name, Err: err}
	}
	resolved, err := procenv.LookPath(environment, command.Command)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return &StartError{Name: command.Name, Err: fmt.Errorf(
				"executable %q not found; check the agent profile command or PATH: %w",
				command.Command,
				err,
			)}
		}
		return &StartError{Name: command.Name, Err: err}
	}

	process := exec.CommandContext(ctx, resolved, command.Args...)
	process.Dir = opts.Dir
	process.Env = procenv.Entries(environment)
	process.Stdin = opts.Stdin
	process.Stdout = opts.Stdout
	process.Stderr = opts.Stderr

	if err := process.Start(); err != nil {
		return &StartError{Name: command.Name, Err: err}
	}
	if opts.OnStart != nil {
		if err := opts.OnStart(process.Process.Pid); err != nil {
			_ = process.Process.Kill()
			waitErr := waitForAgent(process, opts.OnExit)
			return errors.Join(fmt.Errorf("record started agent %q: %w", command.Name, err), waitErr)
		}
	}
	if err := waitForAgent(process, opts.OnExit); err != nil {
		return fmt.Errorf("run agent %q: %w", command.Name, err)
	}
	return nil
}

func waitForAgent(process *exec.Cmd, observe func(ProcessExit)) error {
	err := process.Wait()
	if process.ProcessState != nil && observe != nil {
		observe(ProcessExit{PID: process.Process.Pid, Code: process.ProcessState.ExitCode(), At: time.Now().UTC()})
	}
	return err
}

func requireTestFakeAgent(command Command, environment map[string]string) error {
	if !testguard.IsTestProcess() || !guardedHarnessCommand(command) {
		return nil
	}

	expected := environment[testguard.FakeAgentEnvKey(command.Command)]
	if expected == "" {
		expected = testguard.FakeAgentPath(command.Command)
	}
	if expected == "" {
		return fmt.Errorf(
			"test safety gate blocked supported agent executable %q; register an explicit fake",
			command.Command,
		)
	}
	resolved, err := procenv.LookPath(environment, command.Command)
	if err != nil {
		return fmt.Errorf("test safety gate resolve registered fake %q: %w", command.Command, err)
	}
	if _, err := os.Stat(resolved); err != nil {
		return fmt.Errorf("test safety gate resolve registered fake %q: %w", command.Command, err)
	}
	if !sameExecutable(expected, resolved) {
		return fmt.Errorf(
			"test safety gate blocked supported agent executable %q; resolved %q instead of registered fake %q",
			command.Command,
			resolved,
			expected,
		)
	}
	return nil
}

func guardedHarnessCommand(command Command) bool {
	return strings.TrimSpace(command.Harness) != "" || testguard.IsGuardedAgentCommand(command.Command)
}

func sameExecutable(first string, second string) bool {
	first, err := filepath.EvalSymlinks(first)
	if err != nil {
		return false
	}
	second, err = filepath.EvalSymlinks(second)
	if err != nil {
		return false
	}
	return filepath.Clean(first) == filepath.Clean(second)
}
