package task

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// RelationshipReader resolves parents, direct children, and blocking
// dependencies across all registered sources. Ownership remains authoritative
// in each referenced item's registered repository; no reverse index or proxy
// task is maintained, and reads never fall back across sources.
type RelationshipReader struct {
	Sources []RepositorySource
	Factory func(RepositorySource) (Getter, error)
}

// Get reads a related item through its registered owner.
func (r RelationshipReader) Get(ctx context.Context, id string) (Task, error) {
	resolved, err := ResolveTaskSource(r.Sources, id)
	if err != nil {
		return Task{}, err
	}
	return r.readResolved(ctx, resolved, "relationship")
}

// Dependency reads a blocking dependency through its registered owner.
// Source-supplied related items may be reused only for local references.
func (r RelationshipReader) Dependency(ctx context.Context, item Task, id string) (Task, error) {
	owner, err := ResolveTaskSource(r.Sources, item.ID)
	if err != nil {
		return Task{}, err
	}
	reference, err := ResolveTaskSource(r.Sources, id)
	if err != nil {
		return Task{}, err
	}
	if owner.Source.Repository.ID == reference.Source.Repository.ID {
		for _, related := range item.RelatedItems {
			if related.ID == reference.TaskID {
				return related.Clone(), nil
			}
		}
	}
	return r.readResolved(ctx, reference, "blocking dependency")
}

// Children returns all direct children, including closed children. A failed
// inventory or a missing declared child is an error, never an empty result.
func (r RelationshipReader) Children(ctx context.Context, parent Task) ([]Task, error) {
	children := make(map[string]Task)
	for _, source := range r.Sources {
		backend, err := r.Factory(source)
		if err != nil {
			return nil, fmt.Errorf("direct children incomplete for %s in repository %s: %w", parent.ID, source.Repository.ID, err)
		}
		listed, err := listChildren(ctx, backend, parent.ID)
		if err != nil {
			return nil, fmt.Errorf("direct children incomplete for %s in repository %s: %w", parent.ID, source.Repository.ID, err)
		}
		for _, child := range listed {
			owner, err := ResolveTaskSource(r.Sources, child.ID)
			if err != nil {
				return nil, err
			}
			if owner.Source.Repository.ID != source.Repository.ID {
				return nil, fmt.Errorf("child %s has inconsistent repository ownership", child.ID)
			}
			children[child.ID] = child.Clone()
		}
	}
	for _, id := range parent.Relations.ChildIDs {
		if _, ok := children[id]; ok {
			continue
		}
		child, err := r.Get(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("direct children incomplete for %s: %w", parent.ID, err)
		}
		if child.Relations.ParentID != parent.ID {
			return nil, fmt.Errorf("direct children incomplete for %s: child %s has a different parent", parent.ID, id)
		}
		children[id] = child
	}
	if parent.Relations.ChildCount > len(children) {
		return nil, fmt.Errorf("direct children incomplete for %s: source reports %d but only %d could be inspected", parent.ID, parent.Relations.ChildCount, len(children))
	}
	result := make([]Task, 0, len(children))
	for _, child := range children {
		result = append(result, child)
	}
	slices.SortFunc(result, func(a, b Task) int { return strings.Compare(a.ID, b.ID) })
	return result, nil
}

func (r RelationshipReader) readResolved(ctx context.Context, resolved ResolvedTaskSource, relation string) (Task, error) {
	backend, err := r.Factory(resolved.Source)
	if err != nil {
		return Task{}, fmt.Errorf("prepare %s %s in repository %s: %w", relation, resolved.TaskID, resolved.Source.Repository.ID, err)
	}
	item, err := backend.Get(ctx, resolved.TaskID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return Task{}, fmt.Errorf("%s %q was not found in repository %s", relation, resolved.TaskID, resolved.Source.Repository.ID)
		}
		return Task{}, updateFailure{
			message: fmt.Sprintf("cannot inspect %s %q in repository %s", relation, resolved.TaskID, resolved.Source.Repository.ID),
			cause:   err,
		}
	}
	return item, nil
}

func listChildren(ctx context.Context, backend Getter, parentID string) ([]Task, error) {
	if lister, ok := backend.(FilteredLister); ok {
		return lister.ListFiltered(ctx, ListFilter{ParentID: parentID})
	}
	lister, ok := backend.(Lister)
	if !ok {
		return nil, fmt.Errorf("task source does not support direct-child inventory")
	}
	listed, err := lister.List(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(listed, func(item Task) bool { return item.Relations.ParentID != parentID }), nil
}
