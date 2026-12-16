package work_test

import (
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/require"
)

func TestPublicationAuthorizationIsBoundToExactIntentAndOwnerAcrossRetryAndReset(t *testing.T) {
	s := repairHistory(t)
	p := s.Workflows[0].Phases[9].(*work.PublicationPhase)
	ref := work.PublicationRef{Phase: 9}
	require.Nil(t, p.Consent)
	require.NoError(t, s.AuthorizePublication(0, ref, at(100), "Explicitly authorize R3 update"))
	require.Equal(t, at(100), p.Consent.GrantedAt)
	require.Equal(t, "Explicitly authorize R3 update", p.Consent.Evidence)
	first := *p.Consent
	require.NoError(t, s.AuthorizePublication(0, ref, at(101), "Repeated request"))
	require.Equal(t, first, *p.Consent, "unchanged retry retains the first exact-plan grant")
	p.Delivery = updateDelivery()
	require.NoError(t, s.Validate(), "a verified recovered/imported PR needs no invented Operation")
	s.Workflows[0].Publication.CommitBody = "Different publication body"
	require.ErrorContains(t, s.Validate(), "exact intent and owner")
	require.Error(t, s.AuthorizePublication(0, ref, at(103), "Cannot silently replace old intent"))

	copied := repairHistory(t)
	other := repairHistory(t)
	copied.Workflows = append(copied.Workflows, other.Workflows[0])
	require.ErrorContains(t, copied.Validate(), "exact intent and owner", "identical indexes/content in another workflow cannot inherit consent")
	fresh := repairHistory(t)
	require.Error(t, fresh.AuthorizePublication(-1, ref, at(100), "Negative workflow is not workflow zero"))
	require.Error(t, fresh.AuthorizePublication(0, work.PublicationRef{Phase: 5}, at(100), "Historical publication"))
	require.Error(t, fresh.AuthorizePublication(0, ref, at(80), "Too early"))
	require.Nil(t, fresh.Workflows[0].Phases[9].(*work.PublicationPhase).Consent)

	t.Run("owned finding must be waived at the grant", func(t *testing.T) {
		state := blockingReviewerState(t)
		w := &state.Workflows[0]
		publication := &work.PublicationPhase{Review: work.ReviewRef{Phase: 2}, Target: &work.PullRequestTarget{}}
		w.Phases = append(w.Phases, publication)
		finding, err := w.Finding(localFindingRef(t))
		require.NoError(t, err)
		finding.Dispositions = append(finding.Dispositions,
			&work.WaivedFinding{Waiver: work.Waiver{Reason: "Earlier exception", At: at(30)}},
			&work.RepairRequired{At: at(35)},
			&work.WaivedFinding{Waiver: work.Waiver{Reason: "Operator accepts the unresolved issue", At: at(50)}})
		testutil.SeedPublicationInputs(&state)
		require.NoError(t, state.Validate())
		outcome, err := w.ReviewOutcome(work.ReviewRef{Phase: 2})
		require.NoError(t, err)
		require.Equal(t, work.ReviewPassedWithWaivers, outcome)

		err = state.AuthorizePublication(0, work.PublicationRef{Phase: 3}, at(45), "Grant before the required exception")
		require.Error(t, err, "the passing reviewer process cannot borrow a future finding waiver")
		require.Nil(t, publication.Consent, "a premature grant must not mint consent")
		require.Len(t, finding.Dispositions, 4)
		require.NoError(t, state.AuthorizePublication(0, work.PublicationRef{Phase: 3}, at(50), "Grant after accepting the issue"))
		grant := *publication.Consent
		finding.Dispositions = append(finding.Dispositions, &work.DismissedFinding{Waiver: work.Waiver{Reason: "Later evidence supports dismissal", At: at(60)}})
		require.NoError(t, state.Validate(), "later finding decisions must not reinterpret an established grant")
		require.Equal(t, grant, *publication.Consent)
	})

	t.Run("capped override and its suffix check must precede the grant", func(t *testing.T) {
		state := continuedCappedReviewState(t)
		w := state.ActiveWorkflow()
		r := w.Phases[2].(*work.ReviewPhase)
		contract := &w.ReviewContracts[r.Contract]
		contract.Slots = append(contract.Slots, work.ReviewSlot{Kind: work.ReviewCheck, ConfigKey: "final-check"})

		outcome, err := w.ReviewOutcome(work.ReviewRef{Phase: 2})
		require.NoError(t, err)
		require.Equal(t, work.ReviewPending, outcome, "Continue leaves the unrun suffix outstanding")

		r.Steps = append(r.Steps, &work.CheckStep{Slot: 4, Result: &work.CheckResult{ExitCode: exitValue(0), FinishedAt: at(25)}})
		publication := &work.PublicationPhase{Review: work.ReviewRef{Phase: 2}, Target: &work.PullRequestTarget{}}
		w.Phases = append(w.Phases, publication)
		testutil.SeedPublicationInputs(&state)

		ref := work.PublicationRef{Phase: 3}
		require.ErrorContains(t, state.AuthorizePublication(0, ref, at(23), "Premature grant"), "must follow completed review at grant time")
		require.Nil(t, publication.Consent)
		require.ErrorContains(t, state.AuthorizePublication(0, ref, at(24), "Grant before final check"), "must follow completed review at grant time")
		require.Nil(t, publication.Consent, "manual Continue cannot borrow a later suffix result")
		require.NoError(t, state.AuthorizePublication(0, ref, at(25), "Grant after final check"))
		require.Equal(t, at(25), publication.Consent.GrantedAt)
	})
}

func TestPublicationRequiresConsentAndIndependentMatchingRemoteEvidence(t *testing.T) {
	cases := []struct {
		name   string
		change func(*work.State, *work.PublicationPhase)
		want   string
	}{
		{"no consent", func(_ *work.State, p *work.PublicationPhase) { p.Consent = nil }, "explicit exact-plan consent"},
		{"unbound grant", func(_ *work.State, p *work.PublicationPhase) { p.Consent.IntentDigest = [32]byte{} }, "exact intent and owner"},
		{"changed draft mode under grant", func(_ *work.State, p *work.PublicationPhase) { p.Target.(*work.PullRequestTarget).Draft = true }, "exact intent and owner"},
		{"changed selected input under grant", func(_ *work.State, p *work.PublicationPhase) {
			p.Input.Code.Commit = "operator-changed"
			p.Input.Provenance = work.InputOperator
			p.Comparison.Relationship = "amended or rewritten history"
		}, "exact intent and owner"},
		{"forged reviewed provenance", func(_ *work.State, p *work.PublicationPhase) { p.Input.Code.Commit = "operator-changed" }, "cannot claim review approval"},
		{"retargeted publication branch", func(_ *work.State, p *work.PublicationPhase) { p.Destination.Branch = "other" }, "cannot be retargeted"},
		{"changed reviewed scope", func(s *work.State, _ *work.PublicationPhase) {
			s.Workflows[0].Phases[8].(*work.ReviewPhase).Scope.Requirements = "Changed requirements"
		}, "exact intent and owner"},
		{"changed reviewed destination context", func(s *work.State, _ *work.PublicationPhase) {
			s.Workflows[0].Phases[8].(*work.ReviewPhase).Scope.Destination.Commit = "changed-review-context"
		}, "exact intent and owner"},
		{"changed review pipeline source under grant", func(s *work.State, _ *work.PublicationPhase) {
			s.Workflows[0].ReviewContracts[0].BuiltinManual = true
		}, "exact intent and owner"},
		{"changed assessment requirement under grant", func(s *work.State, _ *work.PublicationPhase) {
			s.Workflows[0].ReviewContracts[0].Slots[2].RepairAssessment = true
		}, "exact intent and owner"},
		{"changed inherited baseline", func(s *work.State, _ *work.PublicationPhase) {
			s.Workflows[0].Phases[0].(*work.PreparationPhase).Context.Baseline.Commit = "different-baseline"
		}, "exact intent and owner"},
		{"failed latest reviewer", func(s *work.State, _ *work.PublicationPhase) {
			*s.Workflows[0].Phases[8].(*work.ReviewPhase).Steps[2].(*work.AgentReviewStep).Execution.Process.(*work.ExitedProcess).Code = 1
		}, "passed exact review"},
		{"packaging changed tree without recording changes", func(_ *work.State, p *work.PublicationPhase) {
			p.Operation = &work.PublicationOperation{StartedAt: at(101), Ref: "refs/orpheus/public", Public: &work.CodeIdentity{Commit: "P2", Tree: "unreviewed-tree"}}
		}, "packaging changes"},
		{"packaging intent without result", func(_ *work.State, p *work.PublicationPhase) {
			p.Operation = &work.PublicationOperation{StartedAt: at(101), Ref: "refs/orpheus/public"}
		}, "packaged PR delivery"},
		{"invalid native PR", func(_ *work.State, p *work.PublicationPhase) {
			p.Delivery.(*work.PullRequestDelivery).PullRequest.URL = "invalid-native-url"
		}, "native HTTP(S) URL"},
		{"private ref release without delivery", func(_ *work.State, p *work.PublicationPhase) {
			p.Delivery = nil
			at := at(102)
			p.PrivateRefsReleasedAt = &at
		}, "release requires observed PR delivery"},
		{"private ref release before delivery", func(_ *work.State, p *work.PublicationPhase) { at := at(100); p.PrivateRefsReleasedAt = &at }, "released before delivery"},

		{"receipt without observation time", func(_ *work.State, p *work.PublicationPhase) {
			p.Delivery.(*work.PullRequestDelivery).ObservedAt = time.Time{}
		}, "remote delivery requires observation time"},
		{"wrong delivery flow", func(_ *work.State, p *work.PublicationPhase) {
			p.Delivery = &work.DirectDelivery{ObservedAt: at(101)}
		}, "planned flow"},
		{"known merged PR", func(s *work.State, _ *work.PublicationPhase) {
			s.Workflows[0].Phases = append(s.Workflows[0].Phases,
				&work.ExternalReviewPhase{Publication: work.PublicationRef{Phase: 9}, Outcome: &work.PROutcome{State: work.PRMerged, ObservedAt: at(110)}},
				&work.FinalizationPhase{},
				&work.ExternalReviewPhase{Publication: work.PublicationRef{Phase: 9}})
		}, "requires reconciliation"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := repairHistory(t)
			require.NoError(t, s.AuthorizePublication(0, work.PublicationRef{Phase: 9}, at(100), "Operator authorizes update"))
			p := s.Workflows[0].Phases[9].(*work.PublicationPhase)
			p.Delivery = updateDelivery()
			tc.change(&s, p)
			require.ErrorContains(t, s.Validate(), tc.want)
		})
	}
}

func TestFinalizationRequiresMergeConfirmationAndPreservesSeparatelyRetryableCleanup(t *testing.T) {
	s := deliveredHistory(t)
	w := &s.Workflows[0]
	external := &work.ExternalReviewPhase{Publication: work.PublicationRef{Phase: 5}, Outcome: &work.PROutcome{State: work.PRMerged, ObservedAt: at(110)}}
	w.Phases = append(w.Phases, external, &work.FinalizationPhase{})
	require.ErrorContains(t, s.Validate(), "superseded", "finalization must address the current published PR stage")
	external.Publication.Phase = 9
	external.Outcome = nil
	require.ErrorContains(t, s.Validate(), "requires recorded merge outcome")
	external.Outcome = &work.PROutcome{State: work.PRClosedUnmerged, ObservedAt: at(110)}
	require.ErrorContains(t, s.Validate(), "requires recorded merge outcome")
	external.Outcome.State = work.PRMerged
	external.Outcome.ObservedAt = at(100)
	require.ErrorContains(t, s.Validate(), "PR outcome predates delivery")
	external.Outcome.ObservedAt = at(110)
	w.Phases = append(w.Phases[:11], &work.ExternalReviewPhase{Publication: work.PublicationRef{Phase: 9}}, &work.FinalizationPhase{})
	require.ErrorContains(t, s.Validate(), "requires recorded merge outcome", "an earlier merge does not replace the predecessor")
	w.Phases = append(w.Phases[:11], &work.FinalizationPhase{})
	require.NoError(t, s.Validate(), "the current provider confirms merge without supplying head or merge-commit metadata")
	f := w.Phases[11].(*work.FinalizationPhase)
	intent := at(119)
	f.ClosureIntentAt = &intent
	f.Closure = &work.TaskClosure{At: at(120), Reason: "pr_merged"}
	f.ClosureIntentAt = nil
	require.ErrorContains(t, s.Validate(), "requires recorded intent")
	f.ClosureIntentAt = &intent
	f.Cleanup = []work.CleanupObservation{&work.WorktreeRetained{At: at(121), Reason: "Uncommitted work remains", Evidence: "Non-forced cleanup refused"}}
	require.NoError(t, s.Validate())
	require.Nil(t, s.ActiveWorkflow(), "closure, not a second status flag, ends active work")
	f.Cleanup = append(f.Cleanup, &work.WorktreeRemoved{At: at(118), Evidence: "Removed"})
	require.ErrorContains(t, s.Validate(), "cleanup observation requires time after closure")
	f.Cleanup[1].(*work.WorktreeRemoved).At = at(122)
	require.NoError(t, s.Validate())
	external.Outcome = nil
	require.ErrorContains(t, s.Validate(), "requires recorded merge outcome", "recorded closure cannot replace the prerequisite")
}

func TestDirectFinalizationNeedsObservedDestinationPushNotJustLocalMerge(t *testing.T) {
	s := reviewingState(t)
	p := &work.PublicationPhase{Review: work.ReviewRef{Phase: 2}, Target: &work.DirectMergeTarget{}}
	s.Workflows[0].Phases = append(s.Workflows[0].Phases, p)
	testutil.SeedPublicationInputs(&s)
	require.NoError(t, s.AuthorizePublication(0, work.PublicationRef{Phase: 3}, at(30), "Authorize destination delivery"))
	s.Workflows[0].Phases = append(s.Workflows[0].Phases, &work.FinalizationPhase{})
	require.ErrorContains(t, s.Validate(), "observed destination push")
	p.Delivery = &work.DirectDelivery{ObservedAt: at(31)}
	require.ErrorContains(t, s.Validate(), "recorded integration")
	testutil.SeedDirectCheckpoints(p, "P3", "M3")
	receipt := p.Delivery
	p.Delivery = nil
	require.ErrorContains(t, s.Validate(), "observed destination push", "the local integration result is not delivery")
	p.Delivery = receipt
	require.NoError(t, s.Validate(), "direct publication reaches finalization without an external-review phase")
	intent := at(39)
	s.Workflows[0].Phases[4].(*work.FinalizationPhase).ClosureIntentAt = &intent
	s.Workflows[0].Phases[4].(*work.FinalizationPhase).Closure = &work.TaskClosure{At: at(40), Reason: "destination_published"}
	require.NoError(t, s.Validate())
	p.Integration.Result.Tree = "different-tree"
	require.ErrorContains(t, s.Validate(), "preserves authorized sync result")
}

func updateDelivery() *work.PullRequestDelivery {
	return &work.PullRequestDelivery{PullRequest: nativePR(), ObservedAt: at(101)}
}
func deliveredHistory(t *testing.T) work.State {
	t.Helper()
	s := repairHistory(t)
	require.NoError(t, s.AuthorizePublication(0, work.PublicationRef{Phase: 9}, at(100), "Operator authorizes update"))
	p := s.Workflows[0].Phases[9].(*work.PublicationPhase)
	p.Operation = &work.PublicationOperation{StartedAt: at(100), Ref: "refs/orpheus/public", Public: &work.CodeIdentity{Commit: "P2", Tree: p.Input.Code.Tree}}
	p.Delivery = updateDelivery()
	return s
}
