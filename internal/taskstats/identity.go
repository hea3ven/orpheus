package taskstats

import (
	"slices"
	"strings"

	"github.com/hea3ven/orpheus/internal/taskstate"
)

// ModelIdentityKind classifies a task's implementer or reviewer model grouping.
type ModelIdentityKind string

const (
	ModelIdentityConcrete   ModelIdentityKind = "concrete"
	ModelIdentityMixed      ModelIdentityKind = "mixed"
	ModelIdentityUnknown    ModelIdentityKind = "unknown"
	ModelIdentityManual     ModelIdentityKind = "manual"
	ModelIdentityChecksOnly ModelIdentityKind = "checks-only"
	ModelIdentityUnreviewed ModelIdentityKind = "unreviewed"
)

// ModelIdentity is the structured grouping key for one task role.
type ModelIdentity struct {
	Kind     ModelIdentityKind
	Model    string
	Harness  string
	Thinking string
}

// ModelPair is the ordered tuple of implementer and reviewer identities.
type ModelPair struct {
	Implementer ModelIdentity
	Reviewer    ModelIdentity
}

// LegendEntry explains a compact effort suffix emitted in a model report.
type LegendEntry struct {
	Suffix      string
	Description string
}

// ModelIdentityFromExecution derives a structured identity from an execution.
// ObservedModel takes precedence over launch-selected Model.
func ModelIdentityFromExecution(exec taskstate.AgentExecution) ModelIdentity {
	model := strings.TrimSpace(exec.ObservedModel)
	if model == "" {
		model = strings.TrimSpace(exec.Model)
	}
	if model == "" {
		return ModelIdentity{Kind: ModelIdentityUnknown}
	}
	harness := strings.TrimSpace(exec.Harness)
	thinking := strings.TrimSpace(exec.Thinking)
	if harness != "" && thinking == "" {
		thinking = "default"
	}
	return ModelIdentity{
		Kind:     ModelIdentityConcrete,
		Model:    model,
		Harness:  harness,
		Thinking: thinking,
	}
}

// ExactDescription returns the full, unabbreviated selection description for --detail.
func (id ModelIdentity) ExactDescription() string {
	if id.Kind != ModelIdentityConcrete {
		return string(id.Kind)
	}
	parts := []string{id.Model}
	if id.Harness != "" {
		parts = append(parts, id.Harness)
	} else if id.Thinking != "" {
		parts = append(parts, "unknown harness")
	}
	if id.Thinking != "" {
		parts = append(parts, id.Thinking)
	}
	return strings.Join(parts, " · ")
}

func (id ModelIdentity) specialRank() int {
	switch id.Kind {
	case ModelIdentityConcrete:
		return 0
	case ModelIdentityManual:
		return 1
	case ModelIdentityChecksOnly:
		return 2
	case ModelIdentityUnreviewed:
		return 3
	case ModelIdentityMixed:
		return 4
	case ModelIdentityUnknown:
		return 5
	default:
		return 6
	}
}

// IdentityLabeler produces compact, unambiguous display labels across an entire
// selected range for a single role.
type IdentityLabeler struct {
	baseNames          map[string]string
	varyHarness        map[string]bool
	varyThinking       map[string]bool
	rawThinkingByModel map[string]bool
	usedLegend         map[string]string
}

// NewIdentityLabeler builds a role-scoped labeler from all identities observed
// across the entire selected range.
func NewIdentityLabeler(identities []ModelIdentity) *IdentityLabeler {
	harnessesByModel := map[string]map[string]struct{}{}
	thinkingsByModel := map[string]map[string]struct{}{}
	shortCounts := map[string]int{}
	models := map[string]struct{}{}

	for _, id := range identities {
		if id.Kind != ModelIdentityConcrete {
			continue
		}
		if _, seen := models[id.Model]; !seen {
			models[id.Model] = struct{}{}
			shortCounts[shortModelName(id.Model)]++
		}
		if harnessesByModel[id.Model] == nil {
			harnessesByModel[id.Model] = map[string]struct{}{}
		}
		harnessesByModel[id.Model][id.Harness] = struct{}{}
		if thinkingsByModel[id.Model] == nil {
			thinkingsByModel[id.Model] = map[string]struct{}{}
		}
		thinkingsByModel[id.Model][id.Thinking] = struct{}{}
	}

	labeler := &IdentityLabeler{
		baseNames:          make(map[string]string, len(models)),
		varyHarness:        make(map[string]bool, len(models)),
		varyThinking:       make(map[string]bool, len(models)),
		rawThinkingByModel: make(map[string]bool, len(models)),
		usedLegend:         map[string]string{},
	}

	for model := range models {
		short := shortModelName(model)
		if short != "" && shortCounts[short] == 1 && !isReservedIdentityLabel(short) {
			labeler.baseNames[model] = short
		} else {
			labeler.baseNames[model] = model
		}
		labeler.varyHarness[model] = len(harnessesByModel[model]) > 1
		labeler.varyThinking[model] = len(thinkingsByModel[model]) > 1
		if labeler.varyThinking[model] {
			labeler.rawThinkingByModel[model] = effortCodesCollide(thinkingsByModel[model])
		}
	}
	return labeler
}

// Label returns the compact display label for id, consistent across all periods.
func (l *IdentityLabeler) Label(id ModelIdentity) string {
	if id.Kind != ModelIdentityConcrete {
		return string(id.Kind)
	}
	label := l.baseNames[id.Model]
	if label == "" {
		label = id.Model
	}
	if l.varyHarness[id.Model] {
		harness := id.Harness
		if harness == "" {
			harness = "?"
		}
		label += "@" + harness
	}
	if l.varyThinking[id.Model] {
		code, desc := l.formatThinking(id.Model, id.Thinking)
		label += ":" + code
		if desc != "" {
			l.usedLegend[code] = desc
		}
	}
	return label
}

// Legend returns the ordered list of effort suffixes actually emitted by Label.
func (l *IdentityLabeler) Legend() []LegendEntry {
	if len(l.usedLegend) == 0 {
		return nil
	}
	order := []string{"l", "m", "h", "xh", "d", "?"}
	entries := make([]LegendEntry, 0, len(l.usedLegend))
	for _, code := range order {
		if desc, ok := l.usedLegend[code]; ok {
			entries = append(entries, LegendEntry{Suffix: code, Description: desc})
		}
	}
	return entries
}

func (l *IdentityLabeler) formatThinking(model string, thinking string) (code string, desc string) {
	if l.rawThinkingByModel[model] {
		raw := strings.TrimSpace(thinking)
		if raw == "" {
			return "?", "unknown"
		}
		return raw, ""
	}
	return effortSuffix(thinking)
}

func shortModelName(full string) string {
	idx := strings.LastIndex(full, "/")
	if idx < 0 || idx == len(full)-1 {
		return full
	}
	return full[idx+1:]
}

func isReservedIdentityLabel(label string) bool {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case string(ModelIdentityMixed),
		string(ModelIdentityUnknown),
		string(ModelIdentityManual),
		string(ModelIdentityChecksOnly),
		string(ModelIdentityUnreviewed):
		return true
	default:
		return false
	}
}

func effortSuffix(thinking string) (code string, desc string) {
	normalized := strings.ToLower(strings.TrimSpace(thinking))
	switch normalized {
	case "low":
		return "l", "low"
	case "medium":
		return "m", "medium"
	case "high":
		return "h", "high"
	case "xhigh", "extra_high", "extra-high", "extra high":
		return "xh", "extra high"
	case "default":
		return "d", "default"
	case "", "unknown":
		return "?", "unknown"
	default:
		return normalized, ""
	}
}

func effortCodesCollide(thinkings map[string]struct{}) bool {
	seen := make(map[string]struct{}, len(thinkings))
	for thinking := range thinkings {
		code, _ := effortSuffix(thinking)
		if _, exists := seen[code]; exists {
			return true
		}
		seen[code] = struct{}{}
	}
	return false
}

func mergeLegendEntries(groups ...[]LegendEntry) []LegendEntry {
	bySuffix := map[string]string{}
	for _, group := range groups {
		for _, entry := range group {
			bySuffix[entry.Suffix] = entry.Description
		}
	}
	if len(bySuffix) == 0 {
		return nil
	}
	order := []string{"l", "m", "h", "xh", "d", "?"}
	merged := make([]LegendEntry, 0, len(bySuffix))
	for _, code := range order {
		if desc, ok := bySuffix[code]; ok {
			merged = append(merged, LegendEntry{Suffix: code, Description: desc})
		}
	}
	// Preserve deterministic order if any unexpected suffix exists.
	var extra []string
	for code := range bySuffix {
		if !slices.Contains(order, code) {
			extra = append(extra, code)
		}
	}
	slices.Sort(extra)
	for _, code := range extra {
		merged = append(merged, LegendEntry{Suffix: code, Description: bySuffix[code]})
	}
	return merged
}
