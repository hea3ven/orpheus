package progress_test

import (
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/workflow/progress"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOutcomeWithDurationRetainsZeroAndPositiveAndIgnoresNegative(t *testing.T) {
	zero := progress.Success("Passed").WithDuration(0)
	assert.True(t, zero.HasDuration)
	assert.Zero(t, zero.Duration)

	positive := progress.Success("Agent finished successfully").WithDuration(12 * time.Second)
	assert.True(t, positive.HasDuration)
	assert.Equal(t, 12*time.Second, positive.Duration)

	negative := progress.Success("Agent finished successfully").WithDuration(-time.Second)
	assert.False(t, negative.HasDuration)
	assert.Zero(t, negative.Duration)
}

func TestOutcomeWithDetailsCopiesUnderlyingSlice(t *testing.T) {
	base := progress.Warning("Retained worktree %s", "/wt/op-42")
	// Provide spare capacity so an uncopied append would overwrite sibling or base backing storage.
	base.Details = make([]progress.Field, 1, 2)
	base.Details[0] = progress.Fieldf("Reason", "%s", "Uncommitted changes")

	same := base.WithDetails()
	assert.Equal(t, base.Details, same.Details)

	branchA := base.WithDetails(progress.Fieldf("Retry with", "orpheus task run %s", "op-42"))
	branchB := base.WithDetails(progress.Fieldf("Next", "%s", "inspect checkout"))

	require.Len(t, branchA.Details, 2)
	require.Len(t, branchB.Details, 2)

	branchA.Details[0].Label = "MutatedReason"
	branchA.Details[1].Label = "MutatedRetry"

	assert.Len(t, base.Details, 1)
	assert.Equal(t, "Reason", base.Details[0].Label)
	assert.Equal(t, "Reason", branchB.Details[0].Label)
	assert.Equal(t, "Next", branchB.Details[1].Label)
}

func TestFieldWithDetailsCopiesUnderlyingSlice(t *testing.T) {
	base := progress.Fieldf("", "Commits not in the implementation history:")
	base.Details = make([]progress.Field, 1, 2)
	base.Details[0] = progress.Fieldf("", "%s", "abc1234 First commit")

	same := base.WithDetails()
	assert.Equal(t, base.Details, same.Details)

	branchA := base.WithDetails(progress.Fieldf("", "%s", "def5678 Second commit"))
	branchB := base.WithDetails(progress.Fieldf("", "%s", "9999999 Third commit"))

	require.Len(t, branchA.Details, 2)
	require.Len(t, branchB.Details, 2)

	branchA.Details[0].Format = "mutated"
	branchA.Details[1].Format = "mutated"

	assert.Len(t, base.Details, 1)
	assert.Equal(t, "%s", base.Details[0].Format)
	assert.Equal(t, "%s", branchB.Details[0].Format)
	assert.Equal(t, []any{"9999999 Third commit"}, branchB.Details[1].Args)
}
