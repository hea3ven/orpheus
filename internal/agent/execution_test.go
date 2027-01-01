package agent_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExecuteRejectsUnstartedExecutionWithoutSessionDiscovery(t *testing.T) {
	unclassifiedErr := errors.New("launcher aborted before startup")
	for _, tt := range []struct {
		name      string
		launchErr error
		wantErr   error
	}{
		{name: "unclassified failure before startup", launchErr: unclassifiedErr, wantErr: unclassifiedErr},
		{name: "launcher omitted startup notification"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var launches, captures int
			launcher := executionLauncherFunc(func(context.Context, agentexec.Command, agentexec.LaunchOptions) error {
				launches++
				return tt.launchErr
			})

			result := agent.Execute(context.Background(), launcher, agent.ExecutionOptions{
				CaptureUsage: func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
					captures++
					return executionCapturedUsage()
				},
			})

			assert.False(t, result.Started)
			assert.Nil(t, result.Exit, "unstarted executions cannot manufacture a process exit")
			require.Error(t, result.Err)
			if tt.wantErr != nil {
				assert.ErrorIs(t, result.Err, tt.wantErr)
			}
			assert.Nil(t, result.Usage.Session)
			assert.Nil(t, result.Usage.Usage)
			assert.Nil(t, result.Usage.UsageCost)
			assert.Equal(t, taskstate.UsageCaptureUnknown, result.Usage.UsageCapture.Status)
			assert.NotEmpty(t, result.Usage.UsageCapture.Reason)
			assert.Zero(t, captures)
			assert.Equal(t, 1, launches)
		})
	}
}

func TestExecuteRetainsUnknownUsageWithoutSupportedCapture(t *testing.T) {
	for _, tt := range []struct {
		harness string
		capture func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions
		reason  string
	}{
		{capture: agent.CaptureUsage, reason: "unsupported_harness:unknown"},
		{harness: " local ", capture: agent.CaptureUsage, reason: "unsupported_harness:local"},
		{harness: "pi", reason: "usage_capture_not_configured"},
	} {
		t.Run(tt.reason, func(t *testing.T) {
			launcher := executionLauncherFunc(func(_ context.Context, _ agentexec.Command, opts agentexec.LaunchOptions) error {
				if err := opts.OnStart(4321); err != nil {
					return err
				}
				opts.OnExit(agentexec.ProcessExit{PID: 4321, Code: 0, At: time.Now().UTC()})
				return nil
			})
			result := agent.Execute(context.Background(), launcher, agent.ExecutionOptions{
				Command:      agentexec.Command{Harness: tt.harness},
				Launch:       agentexec.LaunchOptions{Dir: "/fixture/worktree"},
				CaptureUsage: tt.capture,
			})
			require.NoError(t, result.Err)
			assert.True(t, result.Started)
			assert.Nil(t, result.Usage.Session)
			assert.Nil(t, result.Usage.Usage)
			assert.Nil(t, result.Usage.UsageCost)
			assert.Equal(t, taskstate.UsageCaptureUnknown, result.Usage.UsageCapture.Status)
			assert.Equal(t, tt.reason, result.Usage.UsageCapture.Reason)
		})
	}
}

func TestExecuteRequiresAnObservedExitFromItsOwnChild(t *testing.T) {
	for _, scenario := range []string{"missing exit", "wrong child", "missing time", "exit before start", "invalid code", "duplicate exit", "nonzero without error", "signal without error"} {
		t.Run(scenario, func(t *testing.T) {
			launches, captures := 0, 0
			launcher := executionLauncherFunc(func(_ context.Context, _ agentexec.Command, opts agentexec.LaunchOptions) error {
				launches++
				require.NoError(t, opts.OnStart(4321))
				exit := agentexec.ProcessExit{PID: 4321, Code: 0, At: time.Now().UTC()}
				switch scenario {
				case "missing exit":
					return nil
				case "wrong child":
					exit.PID = 9999
				case "missing time":
					exit.At = time.Time{}
				case "exit before start":
					exit.At = time.Unix(1, 0).UTC()
				case "invalid code":
					exit.Code = -2
				case "nonzero without error":
					exit.Code = 7
				case "signal without error":
					exit.Code = -1
				}
				opts.OnExit(exit)
				if scenario == "duplicate exit" {
					opts.OnExit(exit)
				}
				return nil
			})

			result := agent.Execute(context.Background(), launcher, agent.ExecutionOptions{
				CaptureUsage: func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
					captures++
					if scenario != "nonzero without error" && scenario != "signal without error" {
						assert.True(t, opts.ObservedExitAt.IsZero(), "unverified launcher evidence is not a usage boundary")
					}
					return executionCapturedUsage()
				},
			})

			require.Error(t, result.Err, "nil launcher error alone must never imply successful process exit")
			assert.True(t, result.Started)
			if scenario == "nonzero without error" || scenario == "signal without error" {
				require.NotNil(t, result.Exit, "an actual unsuccessful exit is still retained evidence")
				assert.NotZero(t, result.Exit.Code)
			} else {
				assert.Nil(t, result.Exit, "unverified exit must not become capture authority")
			}
			assert.Equal(t, 1, launches, "usage capture must never rerun an agent")
			assert.Equal(t, 1, captures, "uncertain process outcomes do not erase usage")
			assert.Equal(t, 18, result.Usage.Usage.TotalTokens)
		})
	}
}

func TestExecuteAccountsUsageAfterCleanupDespiteFailureOrCancellation(t *testing.T) {
	runtimeErr := errors.New("agent exited with status 1")
	for _, tc := range []struct {
		name           string
		exitCode       int
		launchErr      error
		cancelCtx      bool
		expireDeadline bool
	}{
		{name: "clean exit", exitCode: 0},
		{name: "runtime failure", exitCode: 1, launchErr: runtimeErr},
		{name: "canceled", exitCode: -1, launchErr: context.Canceled, cancelCtx: true},
		{name: "deadline exceeded", exitCode: -1, launchErr: context.DeadlineExceeded, expireDeadline: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runCase := func(t *testing.T) {
				t.Helper()
				var ctx context.Context
				var cancel context.CancelFunc
				if tc.expireDeadline {
					ctx, cancel = context.WithTimeout(t.Context(), time.Second)
				} else {
					ctx, cancel = context.WithCancel(t.Context())
				}
				defer cancel()

				var launches, captures int
				var launcherReturned bool
				var observedExit agentexec.ProcessExit
				command := agentexec.Command{
					Name:    "test-agent",
					Harness: "pi",
					Command: "pi",
					Args:    []string{"--model", "gpt-5", "prompt"},
				}
				launcher := executionLauncherFunc(func(runCtx context.Context, _ agentexec.Command, opts agentexec.LaunchOptions) error {
					launches++
					defer func() { launcherReturned = true }()
					require.NoError(t, opts.OnStart(4321))
					if tc.cancelCtx {
						cancel()
					} else if tc.expireDeadline {
						<-runCtx.Done()
					}
					observedExit = agentexec.ProcessExit{PID: 4321, Code: tc.exitCode, At: time.Now().UTC()}
					opts.OnExit(observedExit)
					return tc.launchErr
				})

				result := agent.Execute(ctx, launcher, agent.ExecutionOptions{
					Command: command,
					Launch:  agentexec.LaunchOptions{Dir: "/fixture/worktree"},
					CaptureUsage: func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
						captures++
						assert.True(t, launcherReturned, "usage capture must wait for launcher cleanup")
						assert.NoError(t, opts.Context.Err(), "cancellation must not prevent usage accounting")
						assert.Equal(t, observedExit.At, opts.ObservedExitAt)
						assert.Equal(t, command.Harness, opts.Harness)
						assert.Equal(t, command.Command, opts.Command)
						assert.Equal(t, command.Args, opts.Args)
						assert.Equal(t, "/fixture/worktree", opts.ExecutionDir)
						return executionCapturedUsage()
					},
				})

				assert.Equal(t, 1, launches, "usage capture must never rerun an agent")
				assert.Equal(t, 1, captures)
				assert.True(t, result.Started)
				require.NotNil(t, result.Exit)
				assert.Equal(t, observedExit, *result.Exit)
				if tc.launchErr != nil {
					require.ErrorIs(t, result.Err, tc.launchErr)
				} else {
					require.NoError(t, result.Err)
				}
				assert.Equal(t, executionCapturedUsage(), result.Usage)
			}
			if tc.expireDeadline {
				synctest.Test(t, runCase)
			} else {
				runCase(t)
			}
		})
	}
}

func executionCapturedUsage() taskstate.RecordRunUsageOptions {
	return taskstate.RecordRunUsageOptions{
		Session:      &taskstate.AgentSession{ID: "session-1"},
		Usage:        &taskstate.AgentUsage{InputTokens: 11, OutputTokens: 7, TotalTokens: 18},
		UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched session", CandidateCount: 1},
	}
}

type executionLauncherFunc func(context.Context, agentexec.Command, agentexec.LaunchOptions) error

func (f executionLauncherFunc) Run(ctx context.Context, command agentexec.Command, opts agentexec.LaunchOptions) error {
	return f(ctx, command, opts)
}
