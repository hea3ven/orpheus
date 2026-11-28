//go:build integration

package cli_test

import (
	"fmt"

	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
)

type reviewCommandScript struct {
	checks       map[string][]checkResult
	hunkCommands map[string][]hunkCommandResult
	checkCalls   []string
	hunkCalls    []string
}

type checkResult struct {
	code           int
	err            error
	stdout, stderr string
}

type hunkCommandResult struct {
	code           int
	err            error
	notes          []review.HunkNote
	stdout, stderr string
}
type checkExit int

func (e checkExit) Error() string { return fmt.Sprintf("exit status %d", e) }
func (e checkExit) ExitCode() int { return int(e) }

func (f *taskWorkflowFixture) withReviewCommands() *reviewCommandScript {
	f.t.Helper()
	script := &reviewCommandScript{checks: make(map[string][]checkResult), hunkCommands: make(map[string][]hunkCommandResult)}
	f.options.Dependencies.ReviewEffects.RunCommand = script.runCheck
	f.options.Dependencies.ReviewEffects.RunHunkCommand = script.runHunkCommand
	f.t.Cleanup(func() {
		for name, outcomes := range script.checks {
			assert.Empty(f.t, outcomes, "unused check outcomes for %s", name)
		}
		for name, outcomes := range script.hunkCommands {
			assert.Empty(f.t, outcomes, "unused Hunk command outcomes for %s", name)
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

func (f *reviewCommandScript) hunkCommand(name string, outcomes ...hunkCommandResult) string {
	f.hunkCommands[name] = append(f.hunkCommands[name], outcomes...)
	return name
}

func (f *reviewCommandScript) runHunkCommand(opts review.HunkCommandOptions) (*int, []review.HunkNote, error) {
	name := opts.Step.Command
	outcomes := f.hunkCommands[name]
	if len(outcomes) == 0 {
		return nil, nil, fmt.Errorf("unexpected Hunk review command %q", name)
	}
	result := outcomes[0]
	f.hunkCommands[name] = outcomes[1:]
	f.hunkCalls = append(f.hunkCalls, name)
	if result.err != nil {
		return nil, nil, result.err
	}
	if _, err := fmt.Fprint(opts.Stdout, result.stdout); err != nil {
		return nil, nil, err
	}
	if _, err := fmt.Fprint(opts.Stderr, result.stderr); err != nil {
		return nil, nil, err
	}
	if result.code != 0 {
		return &result.code, result.notes, checkExit(result.code)
	}
	return &result.code, result.notes, nil
}
