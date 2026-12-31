package task_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCrossRepositoryParentProjectionRejectsConflictingParents(t *testing.T) {
	metadata := task.Metadata{task.MetadataCrossRepositoryParent: " be-parent ", "other": "kept"}
	got, err := task.IncludeCrossRepositoryParent(task.RelationSummary{}, metadata)
	require.NoError(t, err)
	assert.Equal(t, "be-parent", got.ParentID)
	assert.Equal(t, "kept", metadata["other"])
	_, err = task.IncludeCrossRepositoryParent(task.RelationSummary{ParentID: "op-parent"}, metadata)
	require.ErrorContains(t, err, "conflicting")
}
