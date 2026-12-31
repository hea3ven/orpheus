package task_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCrossRepositoryMetadataEditsAreIdempotentAndPreserveOtherKeys(t *testing.T) {
	metadata := task.Metadata{"other": "value"}
	for range 2 {
		var err error
		metadata, err = task.EditCrossRepositoryBlocks(metadata, []string{"be-2", " be-1 ", "be-1"}, nil)
		require.NoError(t, err)
	}
	ids, err := task.CrossRepositoryBlocks(metadata)
	require.NoError(t, err)
	assert.Equal(t, []string{"be-1", "be-2"}, ids)
	for range 2 {
		metadata, err = task.EditCrossRepositoryBlocks(metadata, nil, []string{"be-1", "absent"})
		require.NoError(t, err)
	}
	ids, err = task.CrossRepositoryBlocks(metadata)
	require.NoError(t, err)
	assert.Equal(t, []string{"be-2"}, ids)
	assert.Equal(t, "value", metadata["other"])
	_, err = task.CrossRepositoryBlocks(task.Metadata{task.MetadataCrossRepositoryBlocks: "invalid"})
	require.Error(t, err)
}
