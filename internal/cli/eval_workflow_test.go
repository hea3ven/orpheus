//go:build integration

package cli_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/revieweval"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowEvalReviewContextSkipsNormalInvocationState(t *testing.T) {
	for _, test := range []struct {
		name            string
		relativeRoot    bool
		configDirectory bool
	}{
		{name: "invalid XDG root", relativeRoot: true},
		{name: "malformed global config"},
		{name: "unreadable global config", configDirectory: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newCommandWorkflow(t)
			switch {
			case test.relativeRoot:
				f.options.Paths = nil
				f.options.Environment["XDG_CONFIG_HOME"] = "relative"
			case test.configDirectory:
				require.NoError(t, state.SetMemoryConfigReadError(f.paths, func(string) error { return os.ErrPermission }))
			default:
				f.setConfig("agents", "invalid configuration shape")
			}

			stdout, stderr, err := f.execute("eval", "review-context", "--repetitions", "0")
			require.ErrorContains(t, err, "repetitions must be positive, got 0")
			require.NotContains(t, err.Error(), "XDG_CONFIG_HOME must be an absolute path")
			require.Empty(t, stdout)
			require.Empty(t, stderr)
		})
	}
}

func TestIntegrationWorkflowEvalReviewContextReportsUnknownExecutionWhenEnvironmentFails(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	f := newCommandWorkflow(t)
	launcher := &recordingEvalLauncher{}
	provisionErr := errors.New("provision Codex auth/config: CODEX_HOME must be absolute")
	var observed []revieweval.Environment

	effects := revieweval.Effects{
		CreateRoot:      func() (string, error) { return f.dataRoot + "/eval", nil },
		RemoveRoot:      func(string) error { return nil },
		OpenRunState:    func(config, data, _ string) (state.Paths, error) { return state.NewMemoryPaths(config, data) },
		PrepareFixture:  prepareEvalWorkflowFixture,
		InitializeBeads: func(string, string) error { return nil },
		SeedRepo:        func(context.Context, string, string) error { return nil },
		ProvisionTask:   func(context.Context, string, string) (string, error) { return "op-eval", nil },
		RunEnvironment: func(env revieweval.Environment, _ func() error) error {
			observed = append(observed, env)
			is.Equal(revieweval.HarnessCodex, env.Harness)
			is.Equal(revieweval.ScenarioGeneral, env.Scenario)
			return provisionErr
		},
		AgentLauncher: launcher,
	}

	f.options.Dependencies.EvaluationEffects = effects
	stdout, stderr, err := f.execute(
		"eval", "review-context",
		"--harness", "codex",
		"--procedure", "standard,exhaustive",
		"--scenario", "general",
		"--repetitions", "1",
		"--codex-model", "test-codex",
		"--pi-model", "test-pi",
	)
	must.NoError(err, "stderr: %s", stderr)
	is.Empty(launcher.launches())

	var report revieweval.Report
	must.NoError(json.Unmarshal([]byte(stdout), &report))
	must.Len(report.Runs, 2)
	must.Len(observed, 2)
	for i, procedure := range []string{"standard", "exhaustive"} {
		run, env := report.Runs[i], observed[i]
		is.Equal(procedure, env.Procedure)
		is.Equal(procedure, run.Procedure)
		is.Contains(run.OperationalErr, "provision Codex auth/config")
		is.Contains(run.OperationalErr, "CODEX_HOME must be absolute")
		assertNoExecutionUsageAndCost(t, run)
		is.Equal(env.RepoPath, run.RepoPath)
		is.Equal(filepath.Join(env.ConfigBase, state.AppName), run.ConfigRoot)
		is.Equal(filepath.Join(env.DataBase, state.AppName), run.DataRoot)
	}

	var exported struct {
		Runs              []map[string]any
		Aggregates        []map[string]any
		PiAcceptanceCheck map[string]any `json:"pi_acceptance_check"`
	}
	must.NoError(json.Unmarshal([]byte(stdout), &exported))
	must.Len(exported.Runs, 2)
	must.Len(exported.Aggregates, 2, "procedures must not collapse into one aggregate")
	is.Equal("standard", exported.Runs[0]["review_procedure"])
	is.Equal("exhaustive", exported.Runs[1]["review_procedure"])
	is.ElementsMatch([]any{"standard", "exhaustive"}, []any{exported.Aggregates[0]["review_procedure"], exported.Aggregates[1]["review_procedure"]})
	for _, row := range append(exported.Runs, exported.Aggregates...) {
		is.NotContains(row, "context_variant")
	}
	is.Contains(exported.PiAcceptanceCheck, "exhaustive_recall_not_below_standard_general")
	is.Contains(exported.PiAcceptanceCheck, "exhaustive_recall_not_below_standard_architecture")
}

func TestIntegrationWorkflowEvalReviewContextRunsPipelineWithSafeBoundaries(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	f := newCommandWorkflow(t)
	launcher := &recordingEvalLauncher{}
	var operations []string
	var stored state.Paths

	effects := revieweval.Effects{
		CreateRoot: func() (string, error) { return f.dataRoot + "/eval", nil },
		RemoveRoot: func(string) error { return nil },
		OpenRunState: func(config, data, _ string) (state.Paths, error) {
			var err error
			stored, err = state.NewMemoryPaths(config, data)
			return stored, err
		},
		PrepareFixture: prepareEvalWorkflowFixture,
		InitializeBeads: func(repoPath string, prefix string) error {
			is.Equal("op", prefix)
			is.Contains(filepath.ToSlash(repoPath), "/codex-exhaustive-architecture-01/repo")
			operations = append(operations, "initialize")
			return nil
		},
		SeedRepo: func(_ context.Context, repoPath string, scenario string) error {
			is.Equal(revieweval.ScenarioArchitecture, scenario)
			is.Contains(filepath.ToSlash(repoPath), "/codex-exhaustive-architecture-01/repo")
			operations = append(operations, "seed-repo")
			return nil
		},
		ProvisionTask: func(_ context.Context, repoPath string, scenario string) (string, error) {
			is.Equal(revieweval.ScenarioArchitecture, scenario)
			is.Contains(filepath.ToSlash(repoPath), "/codex-exhaustive-architecture-01/repo")
			operations = append(operations, "seed-task")
			return "op-eval", nil
		},
		RunEnvironment: func(_ revieweval.Environment, run func() error) error {
			return run()
		},
		ReviewEffects: review.Effects{
			CaptureCandidate: func(context.Context, string, review.CommittedCandidate, *slog.Logger, ...slog.Attr) (review.CandidateCheck, error) {
				return func() error { return nil }, nil
			},
			CaptureUsage: func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				must.Equal(map[string]string{"CODEX_HOME": f.dataRoot + "/eval-codex"}, opts.Env)
				return taskstate.RecordRunUsageOptions{
					Usage: &taskstate.AgentUsage{InputTokens: 10, CachedInputTokens: 2, OutputTokens: 4, TotalTokens: 14},
					UsageCost: &taskstate.AgentUsageCost{
						Kind:           "reported",
						Currency:       "USD",
						AmountMicroUSD: 123,
						Source:         "eval fixture",
					},
					UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "fixture usage"},
					Model:        "fixture-codex",
				}
			},
		},
		AgentLauncher:   launcher,
		UsageCaptureEnv: map[string]string{"CODEX_HOME": f.dataRoot + "/eval-codex"},
	}
	f.options.Dependencies.EvaluationEffects = effects
	stdout, stderr, err := f.execute(
		"eval", "review-context",
		"--harness", "codex",
		"--procedure", "exhaustive",
		"--scenario", "architecture",
		"--repetitions", "1",
		"--codex-model", "fixture-codex",
		"--pi-model", "fixture-pi",
		"--thinking", "low",
		"--keep-workdirs",
	)
	must.NoError(err, "stderr: %s", stderr)

	is.Equal([]string{"initialize", "seed-repo", "seed-task"}, operations)
	is.Contains(stderr, "running codex/exhaustive/architecture repetition 1")
	must.Len(launcher.launches(), 1)
	launch := launcher.launches()[0]
	is.Equal("codex", launch.command.Harness)
	is.Contains(launch.command.Args, "fixture-codex")
	is.Contains(launch.command.Args, "model_reasoning_effort=low")
	is.Contains(filepath.ToSlash(launch.options.Dir), "/codex-exhaustive-architecture-01/repo")
	prompt := envValue(launch.options.Env, "ORPHEUS_AGENT_PROMPT")
	is.NotEmpty(prompt)
	is.Equal(prompt, launch.command.Args[len(launch.command.Args)-1])
	is.Contains(prompt, "Reviewing op-eval Review order architecture boundaries - ")
	is.Contains(prompt, "Review from an architecture perspective.")
	is.Equal("review", envValue(launch.options.Env, "ORPHEUS_AGENT_PURPOSE"))
	is.Equal("ai-review", envValue(launch.options.Env, "ORPHEUS_REVIEW_STEP"))

	var report revieweval.Report
	must.NoError(json.Unmarshal([]byte(stdout), &report))
	must.Len(report.Runs, 1)
	run := report.Runs[0]
	is.Equal(revieweval.HarnessCodex, run.Harness)
	is.Equal("fixture-codex", run.Model)
	is.Equal(revieweval.ProcedureExhaustive, run.Procedure)
	is.Equal(revieweval.ScenarioArchitecture, run.Scenario)
	is.Equal("passed", run.ReviewStatus)
	execution := loadEvalReviewExecution(t, stored, "op-eval")
	is.Equal("Reviewing op-eval Review order architecture boundaries", execution.SessionName)
	is.Equal(launch.command.Args, execution.Args)
	is.Equal(run.RepoPath, launch.options.Dir)
	promptArg := execution.Args[len(execution.Args)-1]
	is.NotRegexp(`(?m)^ - `, promptArg)
	is.Contains(promptArg, execution.SessionName+" - ")
	is.Equal(promptArg, envValue(launch.options.Env, "ORPHEUS_AGENT_PROMPT"))
	is.Empty(run.OperationalErr)
	is.Equal([]string{"domain-imports-http", "api-bypasses-service-store", "global-shared-store"}, run.MissedSeededIDs)
	is.False(run.CompleteSession)
	is.True(run.Usage.Available)
	is.Equal(14, run.Usage.Tokens["total_tokens"])
	is.True(run.Cost.Known)
	is.Equal(int64(123), run.Cost.AmountMicroUSD)
	is.Equal("eval fixture", run.Cost.Source)
	is.True(report.IsolatedRootKept)
	is.Equal(f.dataRoot+"/eval", report.IsolatedRoot)
}

func loadEvalReviewExecution(t *testing.T, paths state.Paths, taskID string) taskstate.AgentExecution {
	t.Helper()
	loaded, err := taskstate.NewStore(paths).Load("review-eval", taskID)
	require.NoError(t, err)
	latest, ok := taskstate.LatestReview(loaded)
	require.True(t, ok)
	for index := len(latest.Steps) - 1; index >= 0; index-- {
		if latest.Steps[index].Execution != nil {
			return *latest.Steps[index].Execution
		}
	}
	require.FailNow(t, "review execution was not persisted")
	return taskstate.AgentExecution{}
}

func assertNoExecutionUsageAndCost(t *testing.T, result revieweval.RunResult) {
	t.Helper()
	assert.False(t, result.Usage.Available)
	assert.Equal(t, "agent_execution_not_recorded", result.Usage.UnknownReason)
	assert.Equal(t, "unknown", result.Usage.CaptureStatus)
	assert.Contains(t, result.Usage.CaptureReason, "not recorded")
	assert.False(t, result.Cost.Known)
	assert.Equal(t, "agent_execution_not_recorded", result.Cost.UnknownReason)
}

type recordingEvalLauncher struct {
	mu       sync.Mutex
	recorded []evalLaunch
}

type evalLaunch struct {
	command agentexec.Command
	options agentexec.LaunchOptions
}

func (l *recordingEvalLauncher) Run(ctx context.Context, command agentexec.Command, opts agentexec.LaunchOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if opts.OnStart != nil {
		if err := opts.OnStart(4343); err != nil {
			return fmt.Errorf("record child pid: %w", err)
		}
	}
	l.mu.Lock()
	l.recorded = append(l.recorded, evalLaunch{command: command, options: opts})
	l.mu.Unlock()
	if opts.OnExit != nil {
		opts.OnExit(agentexec.ProcessExit{PID: 4343, Code: 0, At: time.Now().UTC()})
	}
	return nil
}

func (l *recordingEvalLauncher) launches() []evalLaunch {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]evalLaunch{}, l.recorded...)
}

func envValue(entries []string, key string) string {
	prefix := key + "="
	for _, entry := range entries {
		if strings.HasPrefix(entry, prefix) {
			return strings.TrimPrefix(entry, prefix)
		}
	}
	return ""
}

func prepareEvalWorkflowFixture(_ context.Context, paths state.Paths, repoPath, taskID string) (work.ReviewScope, error) {
	snapshot := testutil.ReviewableWork("review-eval", taskID, repoPath, "orpheus/"+taskID)
	_, err := workstate.NewStore(paths).Save(snapshot, 0)
	return work.ReviewScope{Requirements: "Explicit synthetic evaluator requirements", Output: work.OutputRef{Phase: 1}, Destination: &work.Destination{Remote: ".", Branch: "main", Commit: "initial-commit"}}, err
}
