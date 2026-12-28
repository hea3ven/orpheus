//go:build adapter

package agent_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractLoadConfigReadsAndValidatesDiskFile(t *testing.T) {
	t.Run("missing file reports setup guidance", func(t *testing.T) {
		is := assert.New(t)
		paths := newAgentTestPaths(t)

		_, err := agent.LoadConfig(paths)

		require.Error(t, err)
		is.ErrorIs(err, os.ErrNotExist)
		for _, want := range []string{"config.yaml", "agents.defaults", "agents.profiles"} {
			is.Contains(err.Error(), want)
		}
	})

	t.Run("reads and decodes YAML config from disk", func(t *testing.T) {
		is := assert.New(t)
		must := require.New(t)
		paths := newAgentTestPaths(t)

		must.NoError(testutil.WriteConfigYAML(paths, agent.ConfigFile, map[string]any{
			"agents": map[string]any{
				"defaults": map[string]any{
					"implementer": "pi-raw",
					"reviewer":    "agy-reviewer",
				},
				"profiles": map[string]any{
					"pi-raw": map[string]any{
						"command": "pi",
						"args":    []string{"--model", "test-model", "{{prompt}}", "literal"},
					},
					"agy-reviewer": map[string]any{
						"harness":       "antigravity",
						"model":         "gemini-2.5-pro",
						"thinking":      "high",
						"prompt_append": "Focus on correctness.",
					},
				},
			},
		}))

		config, err := agent.LoadConfig(paths)
		must.NoError(err)

		impl, err := config.ResolveImplementerCommand("", agent.CommandOptions{})
		must.NoError(err)
		is.Equal("pi-raw", impl.AgentName)
		is.Equal("pi", impl.Command)
		is.Equal([]string{"--model", "test-model", agent.RenderBootstrapPrompt(), "literal"}, impl.Args)
		is.False(impl.Interactive)

		reviewer, err := config.ResolveReviewerCommand("", "Reviewing op-1")
		must.NoError(err)
		is.Equal("agy-reviewer", reviewer.AgentName)
		is.Equal("agy", reviewer.Command)
		is.Equal("antigravity", reviewer.Harness)
		is.Equal("gemini-2.5-pro", reviewer.Model)
		is.Equal("high", reviewer.Thinking)
		is.Contains(reviewer.Prompt, "\nSupplemental instructions:\nFocus on correctness.")
	})

	t.Run("wraps validation failure with config file context", func(t *testing.T) {
		paths := newAgentTestPaths(t)
		require.NoError(t, testutil.WriteConfigYAML(paths, agent.ConfigFile, map[string]any{
			"agents": map[string]any{
				"profiles": map[string]any{
					"pi": map[string]any{"command": "pi"},
				},
			},
		}))

		_, err := agent.LoadConfig(paths)

		require.ErrorContains(t, err, "load agent profiles from config.yaml")
		require.ErrorContains(t, err, "agents.defaults.implementer is required")
	})
}

func newAgentTestPaths(t *testing.T) state.Paths {
	t.Helper()

	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(
		filepath.Join(root, "config", state.AppName),
		filepath.Join(root, "data", state.AppName),
	)
	if err != nil {
		t.Fatalf("new paths: %v", err)
	}
	return paths
}
