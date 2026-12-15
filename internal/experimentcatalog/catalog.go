// Package experimentcatalog defines the experiments available in Orpheus.
package experimentcatalog

import "github.com/hea3ven/orpheus/internal/experiments"

const (
	reviewScope = "review_scope"
	incremental = "incremental"
)

// definitions is the catalog of active workflow experiments.
var definitions = []experiments.Definition{
	{Name: reviewScope, Env: "ORPHEUS_EXPERIMENT_REVIEW_SCOPE", Variants: []string{"full", incremental}, Default: "full"},
}

// IncrementalReview reports whether the workflow opted into incremental reviewer guidance.
func IncrementalReview(selections map[string]string) bool {
	return selections[reviewScope] == incremental
}

// Capture selects the registered experiments for a new workflow.
func Capture(lookup func(string) string) (map[string]string, error) {
	return experiments.Resolve(lookup, definitions...)
}
