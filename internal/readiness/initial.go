package readiness

import (
	"fmt"
	"sort"
	"strings"

	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskbranch"
)

// InitialReadinessReason identifies why a task is or is not ready for initial dispatch.
type InitialReadinessReason string

const (
	// InitialReadinessReady means the open task satisfies all initial readiness checks.
	InitialReadinessReady InitialReadinessReason = "ready"
	// InitialReadinessRelationshipContextUnavailable means parent or dependency
	// relationship lookup failed and readiness cannot be confirmed.
	InitialReadinessRelationshipContextUnavailable InitialReadinessReason = "relationship_context_unavailable"
	// InitialReadinessParentEpicGate means the immediate parent epic does not permit work.
	InitialReadinessParentEpicGate InitialReadinessReason = "parent_epic_gate"
	// InitialReadinessMissingExternalRef means repository templates require an external reference.
	InitialReadinessMissingExternalRef InitialReadinessReason = "missing_external_ref"
	// InitialReadinessMissingDependencies means one or more declared dependencies are absent from the snapshot.
	InitialReadinessMissingDependencies InitialReadinessReason = "missing_dependencies"
	// InitialReadinessMissingDependencyDetails means blocker count exceeds declared dependency IDs.
	InitialReadinessMissingDependencyDetails InitialReadinessReason = "missing_dependency_details"
	// InitialReadinessBlockedByDependencies means one or more declared dependencies are not closed.
	InitialReadinessBlockedByDependencies InitialReadinessReason = "blocked_by_dependencies"
	// InitialReadinessTaskBlocked means the task itself is in blocked status.
	InitialReadinessTaskBlocked InitialReadinessReason = "task_blocked"
	// InitialReadinessStatusNotActionable means the task status is not locally actionable.
	InitialReadinessStatusNotActionable InitialReadinessReason = "status_not_actionable"
)

// InitialReadiness carries the semantic outcome of backend-neutral initial readiness evaluation.
type InitialReadiness struct {
	Reason                InitialReadinessReason
	RelationshipFailure   *task.RelationshipContextFailure
	ParentGate            ParentEpicGate
	MissingDependencyIDs  []string
	MissingBlockerCount   int
	BlockingDependencyIDs []string
	Status                task.Status
}

// Ready reports whether all initial readiness checks passed.
func (r InitialReadiness) Ready() bool {
	return r.Reason == InitialReadinessReady
}

// RequiresExternalRef reports whether repository title or branch templates
// require a non-empty task external reference.
func RequiresExternalRef(repo task.Repository) bool {
	return publication.RequiresExternalRef(repo.TitleTemplate) || taskbranch.RequiresExternalRef(repo.BranchTemplate)
}

// EvaluatePreconditions evaluates parent-epic and repository template
// preconditions shared across active and open tasks.
func EvaluatePreconditions(
	repo task.Repository,
	item task.Task,
	index map[string]task.Task,
	failures []task.RelationshipContextFailure,
) (InitialReadiness, bool) {
	if failure, ok := parentRelationshipFailure(item, failures); ok {
		copyOf := failure
		return InitialReadiness{
			Reason:              InitialReadinessRelationshipContextUnavailable,
			RelationshipFailure: &copyOf,
		}, true
	}
	if gate := EvaluateParentEpicGateFromIndex(item, index); gate.State != ParentEpicGateAllowed {
		return InitialReadiness{
			Reason:     InitialReadinessParentEpicGate,
			ParentGate: gate,
		}, true
	}
	if RequiresExternalRef(repo) && strings.TrimSpace(item.ExternalRef) == "" {
		return InitialReadiness{Reason: InitialReadinessMissingExternalRef}, true
	}
	return InitialReadiness{}, false
}

// EvaluateInitialReadiness evaluates whether a non-active task is ready for
// initial dispatch against repository templates, relationship context, and status.
func EvaluateInitialReadiness(
	repo task.Repository,
	item task.Task,
	index map[string]task.Task,
	failures []task.RelationshipContextFailure,
) InitialReadiness {
	if pre, blocked := EvaluatePreconditions(repo, item, index, failures); blocked {
		return pre
	}
	deps := normalizedDependencyIDs(item)
	if failure, ok := dependencyRelationshipFailure(deps, failures); ok {
		copyOf := failure
		return InitialReadiness{
			Reason:              InitialReadinessRelationshipContextUnavailable,
			RelationshipFailure: &copyOf,
		}
	}
	var missing []string
	var openDeps []string
	for _, id := range deps {
		dep, ok := index[id]
		if !ok {
			missing = append(missing, id)
		} else if dep.Status != task.StatusClosed {
			openDeps = append(openDeps, id)
		}
	}
	if len(missing) > 0 {
		return InitialReadiness{
			Reason:               InitialReadinessMissingDependencies,
			MissingDependencyIDs: missing,
		}
	}
	if item.Relations.BlockedByCount > len(deps) {
		return InitialReadiness{
			Reason:              InitialReadinessMissingDependencyDetails,
			MissingBlockerCount: item.Relations.BlockedByCount - len(deps),
		}
	}
	if len(openDeps) > 0 {
		return InitialReadiness{
			Reason:                InitialReadinessBlockedByDependencies,
			BlockingDependencyIDs: openDeps,
		}
	}
	switch item.Status {
	case task.StatusBlocked:
		return InitialReadiness{Reason: InitialReadinessTaskBlocked, Status: item.Status}
	case task.StatusOpen:
		return InitialReadiness{Reason: InitialReadinessReady, Status: item.Status}
	default:
		return InitialReadiness{Reason: InitialReadinessStatusNotActionable, Status: item.Status}
	}
}

// Detail returns an operator-facing explanation for a non-ready result.
func (r InitialReadiness) Detail(taskID string) string {
	switch r.Reason {
	case InitialReadinessReady:
		return ""
	case InitialReadinessRelationshipContextUnavailable:
		return unavailableRelationshipDetail(r.RelationshipFailure)
	case InitialReadinessParentEpicGate:
		return r.ParentGate.Detail()
	case InitialReadinessMissingExternalRef:
		return fmt.Sprintf("missing required external reference; set it with `orpheus task edit %s --external-ref <reference>`", taskID)
	case InitialReadinessMissingDependencies:
		return "missing dependency " + strings.Join(r.MissingDependencyIDs, ", ")
	case InitialReadinessMissingDependencyDetails:
		return fmt.Sprintf("dependency details missing for %d blocker(s)", r.MissingBlockerCount)
	case InitialReadinessBlockedByDependencies:
		return "blocked by " + strings.Join(r.BlockingDependencyIDs, ", ")
	case InitialReadinessTaskBlocked:
		return "task is blocked"
	case InitialReadinessStatusNotActionable:
		return fmt.Sprintf("status %s is not locally actionable", formatStatus(r.Status))
	default:
		return ""
	}
}

func parentRelationshipFailure(item task.Task, failures []task.RelationshipContextFailure) (task.RelationshipContextFailure, bool) {
	parentID := strings.TrimSpace(item.Relations.ParentID)
	for _, failure := range failures {
		refID := strings.TrimSpace(failure.ReferenceID)
		if refID == "" || (parentID != "" && refID == parentID) {
			return failure, true
		}
	}
	return task.RelationshipContextFailure{}, false
}

func dependencyRelationshipFailure(deps []string, failures []task.RelationshipContextFailure) (task.RelationshipContextFailure, bool) {
	depSet := make(map[string]struct{}, len(deps))
	for _, dep := range deps {
		depSet[dep] = struct{}{}
	}
	for _, failure := range failures {
		refID := strings.TrimSpace(failure.ReferenceID)
		if refID == "" {
			return failure, true
		}
		if _, exists := depSet[refID]; exists {
			return failure, true
		}
	}
	return task.RelationshipContextFailure{}, false
}

func normalizedDependencyIDs(item task.Task) []string {
	seen := make(map[string]struct{}, len(item.Relations.DependencyIDs))
	ids := make([]string, 0, len(item.Relations.DependencyIDs))
	for _, id := range item.Relations.DependencyIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func unavailableRelationshipDetail(failure *task.RelationshipContextFailure) string {
	refID := "unknown"
	repoID := ""
	if failure != nil {
		if id := strings.TrimSpace(failure.ReferenceID); id != "" {
			refID = id
		}
		repoID = strings.TrimSpace(failure.ReferenceRepository.ID)
	}
	detail := "relationship context unavailable for " + refID
	if repoID != "" {
		detail += " in repository " + repoID
	}
	return detail
}
