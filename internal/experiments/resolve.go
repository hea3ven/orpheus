// Package experiments resolves code-owned experiment definitions from supplied inputs.
package experiments

import (
	"fmt"
	"slices"
	"strings"
)

// Definition names one experiment, its environment input, and its allowed choices.
// Control optionally names the baseline arm for comparisons; an empty Control
// does not fall back to Default.
type Definition struct {
	Name     string
	Env      string
	Variants []string
	Default  string
	Control  string
}

// Resolve captures all named selections or returns an error without partial results.
// With no definitions it returns nil. The lookup returns an empty string for an unset value.
func Resolve(lookup func(string) string, definitions ...Definition) (map[string]string, error) {
	if len(definitions) == 0 {
		return nil, nil
	}
	selected := make(map[string]string, len(definitions))
	for _, definition := range definitions {
		if _, exists := selected[definition.Name]; exists {
			return nil, fmt.Errorf("duplicate experiment definition %q", definition.Name)
		}
		if definition.Default == "" || !slices.Contains(definition.Variants, definition.Default) {
			return nil, fmt.Errorf("invalid default %q for experiment %s", definition.Default, definition.Name)
		}
		if definition.Control != "" && !slices.Contains(definition.Variants, definition.Control) {
			return nil, fmt.Errorf("invalid control %q for experiment %s", definition.Control, definition.Name)
		}
		choice := lookup(definition.Env)
		if choice == "" {
			choice = definition.Default
		}
		if !slices.Contains(definition.Variants, choice) {
			return nil, fmt.Errorf("invalid %s=%q for experiment %s; expected one of: %s", definition.Env, choice, definition.Name, strings.Join(definition.Variants, ", "))
		}
		selected[definition.Name] = choice
	}
	return selected, nil
}
