package work_test

import (
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/require"
)

func TestPublicationLocksContentAtEntryAndDerivesPredecessorReview(t *testing.T) {
	s := reviewingState(t)
	w := &s.Workflows[0]
	require.False(t, w.PublicationLocked(), "publication content stays editable until Publication starts")

	pub := &work.PublicationPhase{Target: &work.PullRequestTarget{}}
	w.Phases = append(w.Phases, pub)
	testutil.SeedPublicationInputs(&s)
	require.True(t, w.PublicationLocked(), "publication content locks as soon as Publication starts")
	require.NoError(t, s.Validate())

	reviewRef, reviewPhase, err := w.PublicationReview(3)
	require.NoError(t, err)
	require.Equal(t, work.ReviewRef{Phase: 2}, reviewRef)
	require.Same(t, w.Phases[2], reviewPhase)

	pub.Delivery = updateDelivery()
	require.NoError(t, s.Validate(), "a verified PR delivery without packaging needs no invented Packaging record")

	t.Run("owned finding must be waived for publication", func(t *testing.T) {
		state := blockingReviewerState(t)
		w := &state.Workflows[0]
		publication := &work.PublicationPhase{Target: &work.PullRequestTarget{}}
		w.Phases = append(w.Phases, publication)
		testutil.SeedPublicationInputs(&state)
		require.ErrorContains(t, state.Validate(), "passed review")

		finding, err := w.Finding(localFindingRef(t))
		require.NoError(t, err)
		finding.Dispositions = append(finding.Dispositions,
			&work.WaivedFinding{Waiver: work.Waiver{Reason: "Operator accepts the unresolved issue", At: at(50)}})
		require.NoError(t, state.Validate())
		outcome, err := w.ReviewOutcome(work.ReviewRef{Phase: 2})
		require.NoError(t, err)
		require.Equal(t, work.ReviewPassedWithWaivers, outcome)
	})

	t.Run("capped override requires suffix check before publication", func(t *testing.T) {
		state := continuedCappedReviewState(t)
		w := state.ActiveWorkflow()
		r := w.Phases[2].(*work.ReviewPhase)
		contract := &w.ReviewContracts[r.Contract]
		contract.Slots = append(contract.Slots, work.ReviewSlot{Kind: work.ReviewCheck, ConfigKey: "final-check"})

		publication := &work.PublicationPhase{Target: &work.PullRequestTarget{}}
		w.Phases = append(w.Phases, publication)
		testutil.SeedPublicationInputs(&state)
		require.ErrorContains(t, state.Validate(), "passed review")

		r.Steps = append(r.Steps, &work.CheckStep{Slot: 4, Result: &work.CheckResult{ExitCode: exitValue(0), FinishedAt: at(25)}})
		require.NoError(t, state.Validate())
	})
}

func TestPublicationRequiresPassedReviewAndIndependentMatchingRemoteEvidence(t *testing.T) {
	cases := []struct {
		name   string
		change func(*work.State, *work.PublicationPhase)
		want   string
	}{
		{"failed latest reviewer", func(s *work.State, _ *work.PublicationPhase) {
			*s.Workflows[0].Phases[8].(*work.ReviewPhase).Steps[2].(*work.AgentReviewStep).Execution.Process.(*work.ExitedProcess).Code = 1
		}, "passed review"},
		{"packaging intent without result", func(_ *work.State, p *work.PublicationPhase) {
			p.Packaging = &work.PublicationPackaging{StartedAt: at(101), Ref: "refs/orpheus/public"}
		}, "packaged PR delivery"},
		{"invalid native PR", func(_ *work.State, p *work.PublicationPhase) {
			p.Delivery.(*work.PullRequestDelivery).PullRequest.URL = "invalid-native-url"
		}, "native HTTP(S) URL"},
		{"private ref release without delivery", func(_ *work.State, p *work.PublicationPhase) {
			p.Delivery = nil
			t := at(102)
			p.PrivateRefsReleasedAt = &t
		}, "release requires observed PR delivery"},
		{"private ref release before delivery", func(_ *work.State, p *work.PublicationPhase) {
			t := at(100)
			p.PrivateRefsReleasedAt = &t
		}, "released before delivery"},
		{"PR creation intent without packaging public", func(_ *work.State, p *work.PublicationPhase) {
			p.Delivery = nil
			t := at(101)
			p.PRCreationStartedAt = &t
		}, "PR creation intent requires recorded public output"},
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
	p := &work.PublicationPhase{Target: &work.DirectMergeTarget{}}
	s.Workflows[0].Phases = append(s.Workflows[0].Phases, p)
	testutil.SeedPublicationInputs(&s)
	s.Workflows[0].Phases = append(s.Workflows[0].Phases, &work.FinalizationPhase{})
	require.ErrorContains(t, s.Validate(), "observed destination push")
	p.Delivery = &work.DirectDelivery{ObservedAt: at(31)}
	require.ErrorContains(t, s.Validate(), "recorded active integration")
	testutil.SeedDirectCheckpoints(p, *s.Workflows[0].FixedDestination(), at(30), "P3", "M3")
	receipt := p.Delivery
	p.Delivery = nil
	require.ErrorContains(t, s.Validate(), "observed destination push", "the local integration result is not delivery")
	p.Delivery = receipt
	require.NoError(t, s.Validate(), "direct publication reaches finalization without an external-review phase")
	intent := at(39)
	s.Workflows[0].Phases[4].(*work.FinalizationPhase).ClosureIntentAt = &intent
	s.Workflows[0].Phases[4].(*work.FinalizationPhase).Closure = &work.TaskClosure{At: at(40), Reason: "destination_published"}
	require.NoError(t, s.Validate())
	p.Integrations[0].Result.Tree = "different-tree"
	require.ErrorContains(t, s.Validate(), "preserves sync result tree")
	p.Integrations[0].Result.Tree = p.DirectSyncs[0].Result.Tree
	require.NoError(t, s.Validate())

	// Appending a newer direct sync past an active or unrecovered integration is rejected.
	dest := *s.Workflows[0].FixedDestination()
	newerResult := work.CodeIdentity{Commit: "M4", Tree: p.DirectSyncs[0].Result.Tree}
	p.DirectSyncs = append(p.DirectSyncs, work.DirectPublicationSync{StartedAt: at(32), Source: *p.DirectSyncs[0].Result, Destination: dest, Result: &newerResult})
	require.ErrorContains(t, s.Validate(), "unrecovered or active integration must reference the latest direct sync")
	p.Delivery = nil
	s.Workflows[0].Phases = s.Workflows[0].Phases[:4]
	invalidated := at(31)
	p.Integrations[0].InvalidatedAt = &invalidated
	require.ErrorContains(t, s.Validate(), "unrecovered or active integration must reference the latest direct sync")
	p.Integrations[0].Recovery = &work.DirectRecovery{At: at(31), Kind: work.DirectRecoveryRestored, Result: *p.DirectSyncs[0].Result}
	require.NoError(t, s.Validate(), "a recovered integration permits appending a newer direct sync")
}

func TestPublicationExpectedPublicHead(t *testing.T) {
	pubCode := work.CodeIdentity{Commit: "P1", Tree: "T1"}
	syncCode := work.CodeIdentity{Commit: "S1", Tree: "T2"}
	recoveredSync := work.CodeIdentity{Commit: "R1", Tree: "T3"}
	recoveredInteg := work.CodeIdentity{Commit: "R2", Tree: "T4"}
	dest := work.Destination{Remote: "origin", Branch: "main", Commit: "D1"}

	phase := &work.PublicationPhase{
		Target:    &work.DirectMergeTarget{},
		Packaging: &work.PublicationPackaging{StartedAt: at(1), Ref: "refs/orpheus/public", Public: &pubCode},
	}
	got, ok := phase.ExpectedPublicHead()
	require.True(t, ok)
	require.Equal(t, pubCode, got)

	phase.DirectSyncs = append(phase.DirectSyncs, work.DirectPublicationSync{StartedAt: at(2), Source: pubCode, Destination: dest, Result: &syncCode})
	got, ok = phase.ExpectedPublicHead()
	require.True(t, ok)
	require.Equal(t, syncCode, got)

	// Newer unsettled sync must not fall back to Packaging.Public.
	phase.DirectSyncs = append(phase.DirectSyncs, work.DirectPublicationSync{StartedAt: at(3), Source: syncCode, Destination: dest})
	_, ok = phase.ExpectedPublicHead()
	require.False(t, ok)

	phase.DirectSyncs[1].Recovery = &work.DirectRecovery{At: at(4), Kind: work.DirectRecoveryManualRepair, Result: recoveredSync}
	got, ok = phase.ExpectedPublicHead()
	require.True(t, ok)
	require.Equal(t, recoveredSync, got)

	// Pending or invalidated integration also clears ExpectedPublicHead until recovered.
	phase.DirectSyncs = append(phase.DirectSyncs, work.DirectPublicationSync{StartedAt: at(5), Source: recoveredSync, Destination: dest, Result: &syncCode})
	invalidated := at(7)
	phase.Integrations = append(phase.Integrations, work.DirectIntegration{Sync: 2, StartedAt: at(6), Result: &syncCode, InvalidatedAt: &invalidated})
	_, ok = phase.ExpectedPublicHead()
	require.False(t, ok)

	phase.Integrations[0].Recovery = &work.DirectRecovery{At: at(8), Kind: work.DirectRecoveryManualRepair, Result: recoveredInteg}
	got, ok = phase.ExpectedPublicHead()
	require.True(t, ok)
	require.Equal(t, recoveredInteg, got)
}

func updateDelivery() *work.PullRequestDelivery {
	return &work.PullRequestDelivery{PullRequest: nativePR(), ObservedAt: at(101)}
}

func deliveredHistory(t *testing.T) work.State {
	t.Helper()
	s := repairHistory(t)
	p := s.Workflows[0].Phases[9].(*work.PublicationPhase)
	p.Packaging = &work.PublicationPackaging{StartedAt: at(100), Ref: "refs/orpheus/public", Public: &work.CodeIdentity{Commit: "P2", Tree: p.Input.Tree}}
	p.Delivery = updateDelivery()
	return s
}
