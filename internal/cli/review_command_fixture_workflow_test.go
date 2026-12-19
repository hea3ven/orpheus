//go:build integration

package cli_test

import (
	"fmt"

	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
)

type reviewCommandScript struct {
	checks     map[string][]checkResult
	checkCalls []string
}

type checkResult struct {
	code           int
	err            error
	stdout, stderr string
}

type checkExit int

func (e checkExit) Error() string { return fmt.Sprintf("exit status %d", e) }
func (e checkExit) ExitCode() int { return int(e) }

func (f *taskWorkflowFixture) withReviewCommands() *reviewCommandScript {
	f.t.Helper()
	script := &reviewCommandScript{checks: make(map[string][]checkResult)}
	f.options.Dependencies.ReviewEffects.RunCommand = script.runCheck

	f.t.Cleanup(func() {
		for name, outcomes := range script.checks {
			assert.Empty(f.t, outcomes, "unused check outcomes for %s", name)
		}
	})
	return script
}

func (f *reviewCommandScript) check(name string, outcomes ...checkResult) string {
	f.checks[name] = append(f.checks[name], outcomes...)
	return name
}
func (f *reviewCommandScript) runCheck(opts review.CommandOptions) (*int, error) {
	name := opts.Step.Command
	outcomes := f.checks[name]
	if len(outcomes) == 0 {
		return nil, fmt.Errorf("unexpected review command %q", name)
	}
	result := outcomes[0]
	f.checks[name] = outcomes[1:]
	f.checkCalls = append(f.checkCalls, name)
	if result.err != nil {
		return nil, result.err
	}
	if _, err := fmt.Fprint(opts.Stdout, result.stdout); err != nil {
		return nil, err
	}
	if _, err := fmt.Fprint(opts.Stderr, result.stderr); err != nil {
		return nil, err
	}
	if result.code != 0 {
		return &result.code, checkExit(result.code)
	}
	return &result.code, nil
}
