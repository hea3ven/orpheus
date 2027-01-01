//go:build workflow

package cli_test

import (
	"fmt"

	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

func (f *taskWorkflowFixture) queueRepair(repo *memoryWorktreeRepo, completion implementation.CompleteOptions, edit func(*memoryWorktree)) {
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &completion, editWorktree: editFixtureCheckout(repo, edit)})
}

func (f *taskWorkflowFixture) checkFixtureFile(repo *memoryWorktreeRepo, path, want string) {
	f.options.Dependencies.ReviewEffects.RunCommand = func(opts review.CommandOptions) (*int, error) {
		if opts.Step.Command != "candidate-check" {
			return nil, fmt.Errorf("unexpected candidate check %q", opts.Step.Command)
		}
		checkout, err := repo.checkout(opts.Workdir)
		if err != nil {
			return nil, err
		}
		if checkout.files[path] != want {
			return fixtureExitCode(7), checkExit(7)
		}
		return fixtureExitCode(0), nil
	}
}
