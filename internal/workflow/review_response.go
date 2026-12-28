package workflow

import (
	"context"
)

// inspectReviewResponse verifies that a pending review interaction is still
// active before committing an answer from an attached conversation.
func (s Controller) inspectReviewResponse(ctx context.Context, id InteractionID) error {
	base, err := s.resolveTask(ctx, id.Owner.TaskID, "task run", true)
	if err != nil {
		return err
	}
	runner := s.runner(base.RepoID(), base.TaskID())
	current, err := runner.Load(ctx)
	if err != nil {
		return err
	}
	view, err := interactionView(base.Task, current)
	if err != nil {
		return err
	}
	return validateInteractionID(view.Pending, id)
}
