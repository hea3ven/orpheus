package agent_test

import (
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveStructuredCommandsFormatsHarnessFlagsAndPromptAppend(t *testing.T) {
	t.Run("codex interactive implementer and non-interactive reviewer", func(t *testing.T) {
		is := assert.New(t)
		must := require.New(t)
		config := agent.Config{
			Defaults: agent.AgentDefaults{Implementer: "codex-implementer", Reviewer: "codex-reviewer"},
			Agents: map[string]agent.Profile{
				"codex-implementer": {Harness: "codex", Model: "gpt-5.4", Thinking: "high"},
				"codex-reviewer":    {Harness: "codex", Model: "gpt-5.4-mini"},
			},
		}

		impl, err := config.ResolveImplementerCommand("", agent.CommandOptions{
			Interactive: true,
			SessionName: "(op-1) Implement task",
		})
		must.NoError(err)
		is.Equal("codex-implementer", impl.AgentName)
		is.Equal("codex", impl.Command)
		is.Equal("codex", impl.Harness)
		is.Equal("gpt-5.4", impl.Model)
		is.True(impl.Interactive)
		is.Equal([]string{
			"--model",
			"gpt-5.4",
			"--dangerously-bypass-approvals-and-sandbox",
			"-c",
			"model_reasoning_effort=high",
			"(op-1) Implement task - " + agent.RenderBootstrapPrompt(),
		}, impl.Args)

		reviewer, err := config.ResolveReviewerCommand("", "Reviewing op-1 Implement task")
		must.NoError(err)
		is.Equal("codex-reviewer", reviewer.AgentName)
		is.Equal("codex", reviewer.Command)
		is.Equal("codex", reviewer.Harness)
		is.Equal("gpt-5.4-mini", reviewer.Model)
		is.False(reviewer.Interactive)
		is.Equal([]string{
			"exec",
			"--model",
			"gpt-5.4-mini",
			"--dangerously-bypass-approvals-and-sandbox",
			"Reviewing op-1 Implement task - " + agent.RenderBootstrapPrompt(),
		}, reviewer.Args)
	})

	t.Run("pi interactive implementer and non-interactive reviewer", func(t *testing.T) {
		is := assert.New(t)
		must := require.New(t)
		config := agent.Config{
			Defaults: agent.AgentDefaults{Implementer: "pi-implementer", Reviewer: "pi-reviewer"},
			Agents: map[string]agent.Profile{
				"pi-implementer": {Harness: "pi", Model: "openai-codex/gpt-5.5", Thinking: "high"},
				"pi-reviewer":    {Harness: "pi", Model: "openai-codex/gpt-5.4-mini"},
			},
		}

		impl, err := config.ResolveImplementerCommand("", agent.CommandOptions{
			Interactive: true,
			SessionName: "(op-1) Implement task",
		})
		must.NoError(err)
		is.Equal("pi-implementer", impl.AgentName)
		is.Equal("pi", impl.Command)
		is.Equal("pi", impl.Harness)
		is.Equal("openai-codex/gpt-5.5", impl.Model)
		is.True(impl.Interactive)
		is.Equal([]string{
			"--model",
			"openai-codex/gpt-5.5",
			"--thinking",
			"high",
			"--name",
			"(op-1) Implement task",
			agent.RenderBootstrapPrompt(),
		}, impl.Args)

		reviewer, err := config.ResolveReviewerCommand("", "Reviewing op-1 Implement task")
		must.NoError(err)
		is.Equal("pi-reviewer", reviewer.AgentName)
		is.Equal("pi", reviewer.Command)
		is.Equal("pi", reviewer.Harness)
		is.Equal("openai-codex/gpt-5.4-mini", reviewer.Model)
		is.False(reviewer.Interactive)
		is.Equal([]string{
			"--print",
			"--model",
			"openai-codex/gpt-5.4-mini",
			"--name",
			"Reviewing op-1 Implement task",
			agent.RenderBootstrapPrompt(),
		}, reviewer.Args)
	})

	t.Run("antigravity interactive implementer and non-interactive reviewer", func(t *testing.T) {
		is := assert.New(t)
		must := require.New(t)
		config := agent.Config{
			Defaults: agent.AgentDefaults{Implementer: "agy-implementer", Reviewer: "agy-reviewer"},
			Agents: map[string]agent.Profile{
				"agy-implementer": {Harness: "antigravity", Model: "gemini-2.5-pro", Thinking: "high"},
				"agy-reviewer":    {Harness: "antigravity", Model: "gemini-2.5-flash"},
			},
		}

		impl, err := config.ResolveImplementerCommand("", agent.CommandOptions{
			Interactive: true,
			SessionName: "(op-1) Implement task",
		})
		must.NoError(err)
		is.Equal("agy-implementer", impl.AgentName)
		is.Equal("agy", impl.Command)
		is.Equal("antigravity", impl.Harness)
		is.Equal("gemini-2.5-pro", impl.Model)
		is.Equal("high", impl.Thinking)
		is.True(impl.Interactive)
		is.Equal([]string{
			"--model",
			"gemini-2.5-pro",
			"--dangerously-skip-permissions",
			"--effort",
			"high",
			"--prompt-interactive",
			"(op-1) Implement task - " + agent.RenderBootstrapPrompt(),
		}, impl.Args)

		reviewer, err := config.ResolveReviewerCommand("", "Reviewing op-1 Implement task")
		must.NoError(err)
		is.Equal("agy-reviewer", reviewer.AgentName)
		is.Equal("agy", reviewer.Command)
		is.Equal("antigravity", reviewer.Harness)
		is.Equal("gemini-2.5-flash", reviewer.Model)
		is.Equal("default", reviewer.Thinking)
		is.False(reviewer.Interactive)
		is.Equal([]string{
			"--model",
			"gemini-2.5-flash",
			"--dangerously-skip-permissions",
			"--print",
			"Reviewing op-1 Implement task - " + agent.RenderBootstrapPrompt(),
		}, reviewer.Args)
	})

	t.Run("appends non-blank supplemental instructions after bootstrap across harnesses", func(t *testing.T) {
		for _, tc := range []struct {
			name, harness, model, append string
			interactive                  bool
		}{
			{"codex custom", "codex", "gpt-5.4", "Focus on architecture boundaries.", true},
			{"pi custom", "pi", "openai-codex/gpt-5.4-mini", "Review module boundaries.\nCall out dependency direction risks.\n", false},
			{"pi blank", "pi", "openai-codex/gpt-5.5", " \n\t ", true},
			{"antigravity custom", "antigravity", "gemini-2.5-pro", "Focus on architecture boundaries.", false},
			{"antigravity blank", "antigravity", "gemini-2.5-pro", " \n\t ", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				config := agent.Config{
					Defaults: agent.AgentDefaults{Implementer: "configured"},
					Agents: map[string]agent.Profile{
						"configured": {Harness: tc.harness, Model: tc.model, PromptAppend: tc.append},
					},
				}

				snapshot, err := config.ResolveImplementerCommand("", agent.CommandOptions{SessionName: "Architecture task", Interactive: tc.interactive})

				require.NoError(t, err)
				require.NotEmpty(t, snapshot.Args)
				prompt := snapshot.Args[len(snapshot.Args)-1]
				assert.Equal(t, snapshot.Prompt, prompt)
				assert.Equal(t, tc.harness, snapshot.Harness)
				assert.Equal(t, tc.model, snapshot.Model)
				assert.Contains(t, snapshot.Args, tc.model)
				assert.Contains(t, prompt, "Run `orpheus agent context` now")
				assert.Equal(t, 1, strings.Count(prompt, "Run `orpheus agent context` now"))
				marker := strings.TrimSpace(tc.append)
				if marker == "" {
					assert.NotContains(t, prompt, "Supplemental instructions:")
					assert.True(t, strings.HasSuffix(prompt, agent.RenderBootstrapPrompt()))
				} else {
					assert.Equal(t, 1, strings.Count(prompt, marker))
					assert.Contains(t, prompt, "\nSupplemental instructions:\n"+marker)
					assert.Less(t, strings.Index(prompt, "Run `orpheus agent context` now"), strings.Index(prompt, marker))
				}
				switch tc.harness {
				case "pi":
					assert.Contains(t, snapshot.Args, "--name")
					assert.Contains(t, snapshot.Args, "Architecture task")
					if tc.interactive {
						assert.NotContains(t, snapshot.Args, "--print")
					} else {
						assert.Contains(t, snapshot.Args, "--print")
					}
				case "antigravity":
					assert.True(t, strings.HasPrefix(prompt, "Architecture task - "))
					require.GreaterOrEqual(t, len(snapshot.Args), 2)
					modeArg := snapshot.Args[len(snapshot.Args)-2]
					if tc.interactive {
						assert.Equal(t, "--prompt-interactive", modeArg)
						assert.NotContains(t, snapshot.Args, "--print")
					} else {
						assert.Equal(t, "--print", modeArg)
						assert.NotContains(t, snapshot.Args, "--prompt-interactive")
					}
				default:
					assert.True(t, strings.HasPrefix(prompt, "Architecture task - "))
				}
			})
		}
	})

	t.Run("raw codex profile stays generic and implementer override trims whitespace", func(t *testing.T) {
		is := assert.New(t)
		must := require.New(t)
		config := agent.Config{
			Defaults: agent.AgentDefaults{Implementer: "codex"},
			Agents: map[string]agent.Profile{
				"codex": {Command: "codex", Args: []string{"exec", "--model", "gpt-5.1", "{{prompt}}"}},
				"other": {Command: "other"},
			},
		}

		raw, err := config.ResolveImplementerCommand("", agent.CommandOptions{})
		must.NoError(err)
		is.Equal("codex", raw.AgentName)
		is.Equal("codex", raw.Command)
		is.Equal([]string{"exec", "--model", "gpt-5.1", agent.RenderBootstrapPrompt()}, raw.Args)
		is.Empty(raw.Harness)
		is.Empty(raw.Model)

		for _, override := range []string{"other", " other "} {
			selected, err := config.ResolveImplementerCommand(override, agent.CommandOptions{})
			must.NoError(err)
			is.Equal("other", selected.AgentName)
			is.Equal("other", selected.Command)
		}
	})
}

func TestResolveCommandInterpolatesBootstrapPromptAndSessionName(t *testing.T) {
	is := assert.New(t)
	config := agent.Config{
		Defaults: agent.AgentDefaults{Implementer: "pi"},
		Agents: map[string]agent.Profile{
			"pi": {
				Command: "pi-{{session_name}}",
				Args: []string{
					"--name",
					"{{session_name}}",
					"--prompt",
					"{{session_name}} - {{prompt}}",
				},
			},
		},
	}

	snapshot, err := config.ResolveImplementerCommand("", agent.CommandOptions{
		SessionName: "(op-1) Implement task",
	})

	require.NoError(t, err)
	is.Equal("pi-(op-1) Implement task", snapshot.Command)
	is.Equal([]string{
		"--name",
		"(op-1) Implement task",
		"--prompt",
		"(op-1) Implement task - " + agent.RenderBootstrapPrompt(),
	}, snapshot.Args)
}

func TestResolveReviewerCommandUsesReviewerDefaultOrOverride(t *testing.T) {
	is := assert.New(t)
	config := agent.Config{
		Defaults: agent.AgentDefaults{Implementer: "impl", Reviewer: "reviewer"},
		Agents: map[string]agent.Profile{
			"impl":     {Command: "impl-agent"},
			"reviewer": {Command: "review-agent", Args: []string{"{{session_name}}", "{{prompt}}"}},
			"custom":   {Command: "custom-review"},
		},
	}

	snapshot, err := config.ResolveReviewerCommand("", "Reviewing op-1 Review task")

	require.NoError(t, err)
	is.Equal("reviewer", snapshot.AgentName)
	is.Equal("review-agent", snapshot.Command)
	is.Equal([]string{"Reviewing op-1 Review task", agent.RenderBootstrapPrompt()}, snapshot.Args)

	override, err := config.ResolveReviewerCommand("custom", "")
	require.NoError(t, err)
	is.Equal("custom", override.AgentName)
	is.Equal("custom-review", override.Command)
}

func TestResolveReviewerCommandRequiresReviewerDefaultWithoutOverride(t *testing.T) {
	config := agent.Config{
		Defaults: agent.AgentDefaults{Implementer: "impl"},
		Agents: map[string]agent.Profile{
			"impl": {Command: "impl-agent"},
		},
	}

	_, err := config.ResolveReviewerCommand("", "")

	if assert.Error(t, err) {
		assert.Contains(t, err.Error(), "agents.defaults.reviewer is required")
	}
}

func TestResolveSyncConflictResolverCommandPrecedence(t *testing.T) {
	for _, tc := range []struct{ name, dedicated, wantName, wantCommand string }{
		{"dedicated", "sync-resolver", "sync-resolver", "resolver-agent"},
		{"implementer fallback", "", "impl", "impl-agent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := agent.Config{
				Defaults: agent.AgentDefaults{Implementer: "impl", SyncConflictResolver: tc.dedicated},
				Agents: map[string]agent.Profile{
					"impl":          {Command: "impl-agent", Args: []string{"{{session_name}}", "{{prompt}}"}},
					"sync-resolver": {Command: "resolver-agent", Args: []string{"{{session_name}}", "{{prompt}}"}},
				},
			}

			snapshot, err := config.ResolveSyncConflictResolverCommand("sync-conflict-op-1")

			require.NoError(t, err)
			assert.Equal(t, tc.wantName, snapshot.AgentName)
			assert.Equal(t, tc.wantCommand, snapshot.Command)
			assert.Equal(t, []string{"sync-conflict-op-1", agent.RenderBootstrapPrompt()}, snapshot.Args)
		})
	}
}

func TestConfigValidationErrorsAreActionable(t *testing.T) {
	tests := []struct {
		name   string
		config agent.Config
		want   string
	}{
		{
			name:   "missing implementer default",
			config: agent.Config{Agents: map[string]agent.Profile{"pi": {Command: "pi"}}},
			want:   "agents.defaults.implementer is required",
		},
		{
			name:   "missing agents",
			config: agent.Config{Defaults: agent.AgentDefaults{Implementer: "pi"}},
			want:   "agents must define at least one",
		},
		{
			name: "unknown implementer default",
			config: agent.Config{
				Defaults: agent.AgentDefaults{Implementer: "missing"},
				Agents:   map[string]agent.Profile{"pi": {Command: "pi"}},
			},
			want: `agents.defaults.implementer "missing" does not match`,
		},
		{
			name: "unknown sync conflict resolver default",
			config: agent.Config{
				Defaults: agent.AgentDefaults{Implementer: "pi", SyncConflictResolver: "missing"},
				Agents:   map[string]agent.Profile{"pi": {Command: "pi"}},
			},
			want: `agents.defaults.sync_conflict_resolver "missing" does not match`,
		},
		{
			name: "missing command",
			config: agent.Config{
				Defaults: agent.AgentDefaults{Implementer: "pi"},
				Agents:   map[string]agent.Profile{"pi": {}},
			},
			want: "agents.profiles.pi.command is required",
		},
		{
			name: "structured codex missing model",
			config: agent.Config{
				Defaults: agent.AgentDefaults{Implementer: "codex"},
				Agents:   map[string]agent.Profile{"codex": {Harness: "codex"}},
			},
			want: "agents.profiles.codex.model is required for harness: codex",
		},
		{
			name: "structured codex mixed with raw command",
			config: agent.Config{
				Defaults: agent.AgentDefaults{Implementer: "codex"},
				Agents:   map[string]agent.Profile{"codex": {Harness: "codex", Model: "gpt-5.4", Command: "codex"}},
			},
			want: "mixes structured Codex configuration with raw command/args",
		},
		{
			name: "structured pi missing model",
			config: agent.Config{
				Defaults: agent.AgentDefaults{Implementer: "pi"},
				Agents:   map[string]agent.Profile{"pi": {Harness: "pi"}},
			},
			want: "agents.profiles.pi.model is required for harness: pi",
		},
		{
			name: "structured pi mixed with raw command",
			config: agent.Config{
				Defaults: agent.AgentDefaults{Implementer: "pi"},
				Agents:   map[string]agent.Profile{"pi": {Harness: "pi", Model: "openai-codex/gpt-5.5", Command: "pi"}},
			},
			want: "mixes structured Pi configuration with raw command/args",
		},
		{
			name: "structured antigravity missing model",
			config: agent.Config{
				Defaults: agent.AgentDefaults{Implementer: "agy"},
				Agents:   map[string]agent.Profile{"agy": {Harness: "antigravity"}},
			},
			want: "agents.profiles.agy.model is required for harness: antigravity",
		},
		{
			name: "structured antigravity mixed with raw command",
			config: agent.Config{
				Defaults: agent.AgentDefaults{Implementer: "agy"},
				Agents:   map[string]agent.Profile{"agy": {Harness: "antigravity", Model: "gemini-2.5-pro", Command: "agy"}},
			},
			want: "mixes structured Antigravity configuration with raw command/args",
		},
		{
			name: "structured antigravity mixed with raw args",
			config: agent.Config{
				Defaults: agent.AgentDefaults{Implementer: "agy"},
				Agents:   map[string]agent.Profile{"agy": {Harness: "antigravity", Model: "gemini-2.5-pro", Args: []string{"--print"}}},
			},
			want: "mixes structured Antigravity configuration with raw command/args",
		},
		{
			name: "unsupported harness",
			config: agent.Config{
				Defaults: agent.AgentDefaults{Implementer: "other"},
				Agents:   map[string]agent.Profile{"other": {Harness: "unknown-cli", Model: "some-model"}},
			},
			want: `agents.profiles.other.harness "unknown-cli" is not supported; supported harnesses: codex, pi, antigravity`,
		},
		{
			name: "raw command cannot set model",
			config: agent.Config{
				Defaults: agent.AgentDefaults{Implementer: "custom"},
				Agents:   map[string]agent.Profile{"custom": {Command: "custom-agent", Model: "gpt-5.4"}},
			},
			want: "model requires structured harness: codex, pi, antigravity",
		},
		{
			name: "raw command cannot set thinking",
			config: agent.Config{
				Defaults: agent.AgentDefaults{Implementer: "custom"},
				Agents:   map[string]agent.Profile{"custom": {Command: "custom-agent", Thinking: "high"}},
			},
			want: "thinking requires structured harness: codex, pi, antigravity",
		},
		{
			name: "raw command cannot set prompt append",
			config: agent.Config{
				Defaults: agent.AgentDefaults{Implementer: "custom"},
				Agents:   map[string]agent.Profile{"custom": {Command: "custom-agent", PromptAppend: "Review architecture."}},
			},
			want: "prompt_append requires structured harness: codex, pi, antigravity",
		},
		{
			name: "unsupported interpolation",
			config: agent.Config{
				Defaults: agent.AgentDefaults{Implementer: "pi"},
				Agents:   map[string]agent.Profile{"pi": {Command: "pi", Args: []string{"{{task_id}}"}}},
			},
			want: "supported interpolation tokens: {{prompt}}, {{session_name}}",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := tt.config.ResolveImplementerProfile("")

			if assert.Error(t, err) && !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want substring %q", err, tt.want)
			}
		})
	}
}
