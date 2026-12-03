// Package experimentcatalog defines the experiments available in Orpheus.
package experimentcatalog

import "github.com/hea3ven/orpheus/internal/experiments"

const (
	// AgentContext is the saved selection controlling agent context presentation.
	AgentContext = "agent_context"
	// Progressive selects compact context with focused reads instead of inline detail.
	Progressive = "progressive"
)

// Capture selects the registered experiments for a new workflow.
func Capture(lookup func(string) string) (map[string]string, error) {
	return experiments.Resolve(lookup, experiments.Definition{
		Name: AgentContext, Env: "ORPHEUS_EXPERIMENT_AGENT_CONTEXT",
		Variants: []string{"control", Progressive}, Default: "control",
	})
}
