package cli

import (
	"bytes"
	"testing"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReviewShowRejectsInvalidScopes(t *testing.T) {
	for _, args := range [][]string{nil, {"op-1", "0"}, {"op-1", "one"}, {"op-1", "1", "1"}} {
		_, err := parseReviewShowScope(args)
		assert.Error(t, err, "scope %q", args)
	}
}

func TestTaskShowReviewRejectsUnknownAttempt(t *testing.T) {
	state := taskstate.TaskState{Reviews: []taskstate.ReviewAttempt{{Attempt: 2}}}
	var output bytes.Buffer
	err := renderTaskShowReview(&output, "alpha", task.Task{ID: "op-1", Status: task.StatusInProgress}, state, reviewShowScope{reviewAttempt: 1})
	require.ErrorContains(t, err, "review attempt 1 was not found for task op-1")
	assert.Empty(t, output.String())
}
