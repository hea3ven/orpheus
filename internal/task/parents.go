package task

import (
	"context"
	"fmt"
	"strings"
)

// MetadataCrossRepositoryParent stores a parent on the child in its owning source.
const MetadataCrossRepositoryParent = "orpheus.cross_repository_parent"

// CrossRepositoryParent returns the source-owned remote parent identifier.
func CrossRepositoryParent(metadata Metadata) string {
	return strings.TrimSpace(metadata[MetadataCrossRepositoryParent])
}

// IncludeCrossRepositoryParent rejects conflicting native and metadata parents.
func IncludeCrossRepositoryParent(relations RelationSummary, metadata Metadata) (RelationSummary, error) {
	parent := CrossRepositoryParent(metadata)
	if parent != "" {
		if relations.ParentID != "" && relations.ParentID != parent {
			return RelationSummary{}, fmt.Errorf("conflicting native and cross-repository parents %s and %s", relations.ParentID, parent)
		}
		relations.ParentID = parent
	}
	return relations, nil
}

func validateEligibleParent(parent Task, id string) error {
	if parent.IssueType != IssueTypeEpic {
		return fmt.Errorf("parent %q must be an epic", id)
	}
	if parent.Status != StatusOpen && parent.Status != StatusInProgress {
		return fmt.Errorf("parent epic %q is %s; expected open or in_progress", id, parent.Status)
	}
	return nil
}

func validateParentChange(ctx context.Context, reader RelationshipReader, itemID, parentID string) error {
	parent, err := reader.Get(ctx, parentID)
	if err != nil {
		return err
	}
	if err := validateEligibleParent(parent, parentID); err != nil {
		return err
	}
	visited := make(map[string]bool)
	for id := parentID; id != ""; {
		if id == itemID || visited[id] {
			return fmt.Errorf("setting parent %q would create a parent-child cycle", parentID)
		}
		visited[id] = true
		id = parent.Relations.ParentID
		if id != "" {
			parent, err = reader.Get(ctx, id)
			if err != nil {
				return err
			}
		}
	}
	return nil
}
