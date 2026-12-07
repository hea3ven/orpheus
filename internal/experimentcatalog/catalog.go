// Package experimentcatalog defines the experiments available in Orpheus.
package experimentcatalog

import "github.com/hea3ven/orpheus/internal/experiments"

// definitions is the catalog of active workflow experiments.
var definitions []experiments.Definition

// Capture selects the registered experiments for a new workflow.
func Capture(lookup func(string) string) (map[string]string, error) {
	return experiments.Resolve(lookup, definitions...)
}
