package task

import (
	"encoding/json"
	"fmt"
	"slices"
)

// MetadataCrossRepositoryBlocks stores outgoing cross-repository references in
// the consuming task source. Native edges remain repository-local.
const MetadataCrossRepositoryBlocks = "orpheus.cross_repository_blocks"

func crossRepositoryIDs(sources []RepositorySource, source RepositorySource, ids []string) ([]string, error) {
	var result []string
	for _, id := range ids {
		resolved, err := ResolveTaskSource(sources, id)
		if err != nil {
			return nil, err
		}
		if resolved.Source.Repository.ID != source.Repository.ID {
			result = append(result, id)
		}
	}
	return result, nil
}

// CrossRepositoryBlocks decodes source-owned relationship metadata. Malformed
// metadata is a read failure, never an empty dependency set.
func CrossRepositoryBlocks(metadata Metadata) ([]string, error) {
	raw, ok := metadata[MetadataCrossRepositoryBlocks]
	if !ok {
		return nil, nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil, fmt.Errorf("decode cross-repository dependencies: %w", err)
	}
	return normalizeIDs(ids), nil
}

// EditCrossRepositoryBlocks preserves unrelated metadata and makes edits
// idempotent. Callers persist the returned metadata through their task source.
func EditCrossRepositoryBlocks(metadata Metadata, add, remove []string) (Metadata, error) {
	ids, err := CrossRepositoryBlocks(metadata)
	if err != nil {
		return nil, err
	}
	ids = normalizeIDs(append(ids, add...))
	ids = slices.DeleteFunc(ids, func(id string) bool { return slices.Contains(remove, id) })
	slices.Sort(ids)
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	result := make(Metadata, len(metadata)+1)
	for key, value := range metadata {
		result[key] = value
	}
	result[MetadataCrossRepositoryBlocks] = string(raw)
	return result, nil
}

// LocalBlockingIDs excludes explicitly cross-repository references from native
// source operations, including removals whose owner is no longer registered.
func LocalBlockingIDs(ids, remote []string) []string {
	var local []string
	for _, id := range ids {
		if !slices.Contains(remote, id) {
			local = append(local, id)
		}
	}
	return local
}
