package git_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
)

type failingGitRunner struct{ err error }

func (r failingGitRunner) Run(context.Context, gitmeta.Command) (gitmeta.CommandResult, error) {
	return gitmeta.CommandResult{}, r.err
}

func TestInjectedCommandRunnerPreservesExitStatusAndErrorCause(t *testing.T) {
	for _, withCause := range []bool{false, true} {
		t.Run(fmt.Sprintf("cause=%t", withCause), func(t *testing.T) {
			var cause error
			wantMessage := "git command exited with status 17"
			if withCause {
				cause = errors.New("runner failure")
				wantMessage = cause.Error()
			}
			commandErr := gitmeta.CommandExitError{Code: 17, Err: cause}
			if commandErr.Error() != wantMessage {
				t.Fatalf("exit message = %q, want %q", commandErr.Error(), wantMessage)
			}
			runner := failingGitRunner{err: commandErr}

			_, err := (gitmeta.Commands{}).HeadCommit(gitmeta.ContextWithRunner(context.Background(), runner), "/fixture/repo")

			var exitError gitmeta.CommandExitError
			if !errors.As(err, &exitError) || exitError.ExitCode() != 17 || withCause && !errors.Is(err, cause) {
				t.Fatalf("HEAD error = %v, want original exit status and cause", err)
			}

		})
	}
}
