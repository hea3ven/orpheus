// Package experimentcatalog defines the experiments available in Orpheus.
package experimentcatalog

import (
	"slices"

	"github.com/hea3ven/orpheus/internal/experiments"
)

const (
	reviewScope = "review_scope"
	incremental = "incremental"
)

// definitions is the catalog of active workflow experiments.
var definitions = []experiments.Definition{
	{Name: reviewScope, Env: "ORPHEUS_EXPERIMENT_REVIEW_SCOPE", Variants: []string{"full", incremental}, Control: "full"},
}

// IncrementalReview reports whether the workflow uses incremental reviewer guidance.
func IncrementalReview(selections map[string]string) bool {
	return selections[reviewScope] == incremental
}

// Capture selects the registered experiments for a new workflow.
// Unset or empty environment values are assigned uniformly at random via intn (defaulting to rand.IntN).
func Capture(lookup func(string) string, intn func(int) int) (map[string]string, error) {
	return experiments.Resolve(lookup, intn, definitions...)
}

// Control returns the explicitly configured control arm for a registered experiment.
// It returns ("", false) when the experiment is not registered or has no explicit control.
func Control(name string) (string, bool) {
	for _, definition := range definitions {
		if definition.Name == name {
			return definition.Control, definition.Control != ""
		}
	}
	return "", false
}

// Names returns the registered experiment names in catalog order.
func Names() []string {
	names := make([]string, len(definitions))
	for i, definition := range definitions {
		names[i] = definition.Name
	}
	return names
}

// Variants returns a copy of the allowed variant names for a registered experiment.
func Variants(name string) []string {
	for _, definition := range definitions {
		if definition.Name == name {
			return slices.Clone(definition.Variants)
		}
	}
	return nil
}
