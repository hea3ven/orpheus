package work

import "time"

// CheckoutFailureKind distinguishes an observed checkout difference from an
// unsuccessful Git inspection.
type CheckoutFailureKind string

const (
	// CheckoutFailureViolation means Git observed a branch, commit, or
	// working-tree difference from the admitted review revision.
	CheckoutFailureViolation CheckoutFailureKind = "violation"
	// CheckoutFailureInspection means Git inspection failed or timed out, so
	// Orpheus could not establish whether the checkout changed.
	CheckoutFailureInspection CheckoutFailureKind = "inspection_failure"
)

// Valid reports whether k is a supported checkout failure kind.
func (k CheckoutFailureKind) Valid() bool {
	return k == CheckoutFailureViolation || k == CheckoutFailureInspection
}

// ReviewAdmissionFailure records a failed checkout admission before a review
// step executes.
type ReviewAdmissionFailure struct {
	At     time.Time
	Reason string
}

// CheckoutRestorationFailure records a failed or incomplete explicit rollback
// attempt during checkout recovery.
type CheckoutRestorationFailure struct {
	At     time.Time
	Reason string
}

// CheckoutRecovery retains an unresolved restoration choice after a checkout
// violation or unsuccessful checkout verification. Restoring never removes the
// independently retained step failure.
type CheckoutRecovery struct {
	At         time.Time
	Kind       CheckoutFailureKind
	Reason     string
	RestoredAt *time.Time
	Failures   []CheckoutRestorationFailure
}

// ReadOnlyFailure is an actual failed Git-visible checkout verification for a
// review step. It does not rewrite a child's observed exit or fabricate a
// reviewer finding.
type ReadOnlyFailure struct {
	At     time.Time
	Kind   CheckoutFailureKind
	Reason string
}

func readOnlyFailures(step ReviewStep) []ReadOnlyFailure {
	switch step := step.(type) {
	case *CheckStep:
		if step != nil {
			return step.ReadOnlyFailures
		}
	case *AgentReviewStep:
		if step != nil {
			return step.ReadOnlyFailures
		}
	case *ManualReviewStep:
		if step != nil {
			return step.ReadOnlyFailures
		}
	}
	return nil
}

func (v *validator) readOnlyFailures(step ReviewStep, enteredAt time.Time) {
	previous := enteredAt
	for _, failure := range readOnlyFailures(step) {
		v.check(failure.Kind.Valid(), "read-only verification failure requires a valid failure kind")
		v.text(failure.Reason, "read-only verification failure")
		v.check(!failure.At.IsZero() && !failure.At.Before(previous), "read-only verification failure requires ordered observation time after review entry")
		previous = failure.At
	}
}
