package review

import (
	"errors"

	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// Presentation supplies frontend-owned process presentation and operator
// decision prompts for Task Review without exposing execution, pipeline, or
// continuation state.
type Presentation struct {
	phaseexec.ProcessPresentation

	PromptPriorFindings     func(taskID string, blockers []FreshReviewBlocker) ([]FreshReviewBlockerDisposition, error)
	PromptManualStep        func(ManualStepPrompt) (ManualResult, error)
	PromptAutomatedBlockers func(taskID string, review AutomatedBlockerReview) ([]AutomatedBlockerDecision, error)
	PromptCheckoutRecovery  func(taskID string, failure CheckoutFailure) (bool, error)
}

// ErrPresentationUnavailable leaves unanswered decisions available for another frontend.
var ErrPresentationUnavailable = errors.New("workflow presentation unavailable")
