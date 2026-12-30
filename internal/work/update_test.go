package work_test

import (
	"slices"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/require"
)

func TestSuccessorSettlesOwnedWorkAndAppendsAttemptsWithoutRewritingHistory(t *testing.T) {
	previous, next := runningImplementation(t), runningImplementation(t)
	p := next.Workflows[0].Phases[1].(*work.ImplementationPhase)
	p.Execution.Process = &work.ExitedProcess{At: at(12), Code: exitValue(0)}
	p.Completion = implementation(t, "feat: original feature", "1", 10).Completion
	p.Output = code("1")
	p.Execution.Usage = &work.Usage{InputTokens: 100, CachedInputTokens: 80, TotalTokens: 120}
	p.Execution.Cost = &work.UsageCost{Kind: "reported", Currency: "USD", AmountMicroUSD: 12}
	p.Execution.UsageCapture = work.UsageCapture{Status: work.UsageCaptured}
	require.NoError(t, next.ValidateSuccessor(&previous))
	require.IsType(t, &work.RunningProcess{}, previous.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Process)
	require.Nil(t, previous.Workflows[0].Phases[1].(*work.ImplementationPhase).Completion)
	require.Nil(t, previous.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Usage)

	previous, next = failedImplementation(t), failedImplementation(t)
	retry := implementation(t, "Retry", "2", 20)
	retry.Execution.Process, retry.Completion, retry.Output = &work.RunningProcess{}, nil, nil
	next.Workflows[0].Phases = append(next.Workflows[0].Phases, retry)
	require.NoError(t, next.ValidateSuccessor(&previous))
	require.Equal(t, 1, *next.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Process.(*work.ExitedProcess).Code)
	require.NoError(t, next.CheckActiveAttempt(attempt(t, 0, 2, nil)))
	require.Error(t, next.CheckActiveAttempt(attempt(t, 0, 1, nil)))

	previous, next = reviewingState(t), reviewingState(t)
	oldContract := next.Workflows[0].ReviewContracts[0]
	newSlots := append(slices.Clone(oldContract.Slots), work.ReviewSlot{Kind: work.ReviewCheck, ConfigKey: "extra-lint"})
	next.Workflows[0].ReviewContracts = append(next.Workflows[0].ReviewContracts, work.ReviewContract{PipelineKey: "changed-policy", Slots: newSlots})
	newReview := review(t, 1, 50)
	newReview.Contract = 1
	next.Workflows[0].Phases = append(next.Workflows[0].Phases, newReview)
	require.NoError(t, next.ValidateSuccessor(&previous))
	outcome, err := next.Workflows[0].ReviewOutcome(work.ReviewRef{Phase: 2})
	require.NoError(t, err)
	require.Equal(t, work.ReviewPassed, outcome, "new configuration must not reinterpret historical acceptance")
	outcome, err = next.Workflows[0].ReviewOutcome(work.ReviewRef{Phase: 3})
	require.NoError(t, err)
	require.Equal(t, work.ReviewPending, outcome)
	require.Empty(t, newReview.Steps, "required definitions are not started-work placeholders")

	previous, next = reviewingState(t), reviewingState(t)
	observed := &next.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution
	observed.Usage = &work.Usage{InputTokens: 250, TotalTokens: 300}
	observed.UsageCapture = work.UsageCapture{Status: work.UsageCaptured}
	require.NoError(t, next.ValidateSuccessor(&previous), "safe telemetry capture may finish after later work starts")
	require.Nil(t, previous.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Usage)
	require.Equal(t, "feat: original feature", next.Workflows[0].FeatureCompletion().CommitSubject)

	previous, next = completedReviewerState(t), completedReviewerState(t)
	oldReviewer := previous.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[1].(*work.AgentReviewStep)
	newReviewer := next.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[1].(*work.AgentReviewStep)
	oldReviewer.Execution.Process = &work.RunningProcess{}
	newReviewer.Report.Findings = []work.Finding{blocker("Reported while settling")}
	require.NoError(t, next.ValidateSuccessor(&previous), "an active reviewer can report findings while settling")
	require.Empty(t, oldReviewer.Report.Findings)
	require.IsType(t, &work.RunningProcess{}, oldReviewer.Execution.Process)
	require.Equal(t, "Reported while settling", newReviewer.Report.Findings[0].Title)
	previous, next = interruptedManualState(t), interruptedManualState(t)
	manual := next.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[2].(*work.ManualReviewStep)
	manual.CommandInterruptions = append(manual.CommandInterruptions, work.ExitedProcess{At: at(25), Code: exitValue(-1)})
	require.NoError(t, next.ValidateSuccessor(&previous))
	manual.CommandResult = &work.ExitedProcess{At: at(26), Code: exitValue(0)}
	manual.Decision = &work.ApprovedReview{At: at(27)}
	require.NoError(t, next.ValidateSuccessor(&previous))
	retained := previous.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[2].(*work.ManualReviewStep)
	require.Len(t, retained.CommandInterruptions, 1)
	require.Equal(t, -1, *retained.CommandInterruptions[0].Code)
	require.Nil(t, retained.CommandResult)
	require.Nil(t, retained.Decision)

}

func TestSuccessorReviewContinuationPreservesStartedDefinitionsAndFreezesPublishedEvidence(t *testing.T) {
	t.Run("skipped name", func(t *testing.T) {
		previous, next := continuedCappedReviewState(t), continuedCappedReviewState(t)
		w := next.ActiveWorkflow()
		forward := w.ReviewContracts[0]
		forward.Slots = slices.Clone(forward.Slots)
		forward.Slots[2].ConfigKey = "different-reviewer"
		w.ReviewContracts = append(w.ReviewContracts, forward)
		w.LastPhase().(*work.ReviewPhase).Contract = 1
		require.NoError(t, previous.Validate())
		require.NoError(t, next.Validate(), "the replacement alone looks like a valid captured contract")

		require.ErrorContains(t, next.ValidateSuccessor(&previous), "recorded review slot definition")
	})

	for _, change := range []string{"forward suffix", "started name", "pipeline identity", "old contract", "published review"} {
		t.Run(change, func(t *testing.T) {
			previous, next := reviewingState(t), reviewingState(t)
			for _, snapshot := range []*work.State{&previous, &next} {
				snapshot.Workflows[0].Phases[2].(*work.ReviewPhase).Steps = snapshot.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[:1]
			}
			w := &next.Workflows[0]
			contract := work.ReviewContract{PipelineKey: w.ReviewContracts[0].PipelineKey, Slots: []work.ReviewSlot{
				{Kind: work.ReviewCheck, ConfigKey: "tests"},
				{Kind: work.ReviewManual, ConfigKey: "new-forward-assessment"},
			}}
			// Keep this expectation independent of the contract-copying code.
			require.Equal(t, work.ReviewSlot{Kind: work.ReviewCheck, ConfigKey: "tests"}, w.ReviewContracts[0].Slots[0])
			switch change {
			case "started name":
				contract.Slots[0].ConfigKey = "replacement-check"
			case "pipeline identity":
				contract.PipelineKey = "replacement-pipeline"
			case "old contract":
				previous.Workflows[0].ReviewContracts = append(previous.Workflows[0].ReviewContracts, contract)
				w.ReviewContracts = append(w.ReviewContracts, contract)
			case "published review":
				previous, next = deliveredHistory(t), deliveredHistory(t)
				w = &next.Workflows[0]
				contract = w.ReviewContracts[0]
			}
			w.ReviewContracts = append(w.ReviewContracts, contract)
			w.Phases[2].(*work.ReviewPhase).Contract = len(w.ReviewContracts) - 1
			if change == "old contract" {
				w.Phases[2].(*work.ReviewPhase).Contract--
			}

			err := next.ValidateSuccessor(&previous)

			if change != "forward suffix" {
				require.Error(t, err, "continuation must not relabel results, reuse old contracts or alter publication evidence")
				return
			}
			require.NoError(t, err)
			require.Len(t, previous.Workflows[0].ReviewContracts, 1)
			require.Equal(t, previous.Workflows[0].Phases[2].(*work.ReviewPhase).Steps, w.Phases[2].(*work.ReviewPhase).Steps)
			outcome, err := w.ReviewOutcome(work.ReviewRef{Phase: 2})
			require.NoError(t, err)
			require.Equal(t, work.ReviewPending, outcome, "an earlier check cannot stand in for the new forward requirement")
		})
	}
}

func TestSuccessorPreservesAddressesAndRecordedFacts(t *testing.T) {
	cases := []struct {
		name   string
		build  func(*testing.T) work.State
		change func(*work.State)
		want   string
	}{
		{"repository identity", reviewingState, func(s *work.State) { s.RepositoryID = "different" }, "repository identity"},
		{"removed workflow", reviewingState, func(s *work.State) { s.Workflows = nil }, "workflows are append-only"},
		{"removed phase", simpleState, func(s *work.State) { s.Workflows[0].Phases = s.Workflows[0].Phases[:1] }, "phases are append-only"},
		{"replaced current phase kind", simpleState, func(s *work.State) { s.Workflows[0].Phases[1] = &work.PreparationPhase{} }, "phase kind"},
		{"rewritten historical handoff", reviewingState, func(s *work.State) {
			s.Workflows[0].Phases[1].(*work.ImplementationPhase).Completion.CommitBody = "Replacement rationale"
		}, "historical phase"},
		{"changed captured contract", reviewingState, func(s *work.State) {
			s.Workflows[0].ReviewContracts[0].Slots = append(s.Workflows[0].ReviewContracts[0].Slots, work.ReviewSlot{Kind: work.ReviewCheck, ConfigKey: "new-required-check"})
		}, "review contracts is append-only"},
		{"changed review scope", reviewingState, func(s *work.State) {
			s.Workflows[0].Phases[2].(*work.ReviewPhase).Scope.Requirements = "Different scope"
		}, "review scope"},
		{"rewritten manual decision", reviewingState, func(s *work.State) {
			s.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[2].(*work.ManualReviewStep).Decision.(*work.ApprovedReview).At = at(29)
		}, "manual assessment"},
		{"rewritten interrupted command exit", interruptedManualState, func(s *work.State) {
			*s.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[2].(*work.ManualReviewStep).CommandInterruptions[0].Code = -2
		}, "manual command interruptions is append-only"},
		{"new interruption after manual approval", answeredInterruptedManualState, func(s *work.State) {
			step := s.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[2].(*work.ManualReviewStep)
			step.CommandInterruptions = append(step.CommandInterruptions, work.ExitedProcess{At: at(25), Code: exitValue(-1)})
		}, "answered manual command interruptions cannot be rewritten"},
		{"reordered retry history", retryReviewState, func(s *work.State) {
			p := s.Workflows[0].Phases[2].(*work.ReviewPhase)
			p.Steps[1], p.Steps[2] = p.Steps[2], p.Steps[1]
		}, "terminal process result"},
		{"rewritten failed exit", failedImplementation, func(s *work.State) {
			*s.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Process.(*work.ExitedProcess).Code = 2
		}, "terminal process result"},
		{"replaced native session", failedImplementation, func(s *work.State) {
			s.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Session.ID = "other-session"
		}, "native session"},
		{"changed launch model", failedImplementation, func(s *work.State) {
			s.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Model = "other-model"
		}, "launch identity"},
		{"rewritten captured usage", capturedUsageState, func(s *work.State) {
			s.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Usage.InputTokens = 999
		}, "captured usage"},
		{"repriced captured cost", capturedUsageState, func(s *work.State) {
			s.Workflows[0].Phases[1].(*work.ImplementationPhase).Execution.Cost.AmountMicroUSD = 999
		}, "captured cost"},
		{"rewritten finding decision", waivedFindingState, func(s *work.State) {
			finding, err := s.Workflows[0].Finding(localFindingRef(t))
			require.NoError(t, err)
			finding.Dispositions[1].(*work.WaivedFinding).Reason = "Rewritten authorization rationale"
		}, "finding disposition history is append-only"},
		{"removed finding decision", waivedFindingState, func(s *work.State) {
			finding, err := s.Workflows[0].Finding(localFindingRef(t))
			require.NoError(t, err)
			finding.Dispositions = finding.Dispositions[:1]
		}, "finding disposition history is append-only"},
		{"rewritten reported issue", waivedFindingState, func(s *work.State) {
			finding, err := s.Workflows[0].Finding(localFindingRef(t))
			require.NoError(t, err)
			finding.Description = "Different issue than the reviewer reported"
		}, "reported finding"},
		{"late manual finding", approvedProposalState, func(s *work.State) {
			step := s.ActiveWorkflow().LastPhase().(*work.ReviewPhase).Steps[2].(*work.ManualReviewStep)
			step.Findings = append(step.Findings, work.Finding{Title: "Late note", Description: "After approval", Classification: work.FindingAdvisory})
		}, "answered manual findings"},
		{"rewritten proposal", approvedProposalState, func(s *work.State) { approvedProposal(s).Proposal.Title = "Different intent" }, "reported finding"},
		{"replaced follow-up", approvedProposalState, func(s *work.State) { approvedProposal(s).CreatedTask.TaskID = "other" }, "created follow-up task"},
		{"removed follow-up", approvedProposalState, func(s *work.State) { approvedProposal(s).CreatedTask = nil }, "created follow-up task"},
		{"late report findings", completedReviewerState, func(s *work.State) {
			p := s.Workflows[0].Phases[2].(*work.ReviewPhase)
			p.Steps[1].(*work.AgentReviewStep).Report.Findings = []work.Finding{blocker("Late child result")}
		}, "terminal report findings"},
		{"late implementation handoff", failedImplementation, func(s *work.State) {
			s.Workflows[0].Phases[1].(*work.ImplementationPhase).Completion = implementation(t, "Late handoff", "1", 10).Completion
		}, "terminal execution handoff"},
		{"changed publication intent", repairHistory, func(s *work.State) {
			s.Workflows[0].Phases[9].(*work.PublicationPhase).Target = &work.DirectMergeTarget{}
		}, "publication target"},
		{"changed publication content after publication starts", repairHistory, func(s *work.State) {
			s.Workflows[0].Publication.CommitSubject = "feat: rewritten subject"
		}, "publication content after publication starts"},
		{"removed public packaging after public commit", packagedPublicationHistory, func(s *work.State) {
			s.Workflows[0].Phases[9].(*work.PublicationPhase).Packaging = nil
		}, "packaged public commit"},
		{"rewritten packaging ref after public commit", packagedPublicationHistory, func(s *work.State) {
			s.Workflows[0].Phases[9].(*work.PublicationPhase).Packaging.Ref = "refs/orpheus/other-operation"
		}, "packaged public commit"},
		{"rewritten packaged commit", packagedPublicationHistory, func(s *work.State) {
			s.Workflows[0].Phases[9].(*work.PublicationPhase).Packaging.Public.Commit = "substituted-public-commit"
		}, "packaged public commit"},
		{"rewritten input after packaging", packagedPublicationHistory, func(s *work.State) {
			s.Workflows[0].Phases[9].(*work.PublicationPhase).Input.Commit = "operator-edit"
		}, "publication input after packaging"},

		{"rewritten private history release", releasedPublicationHistory, func(s *work.State) {
			t := at(103)
			s.Workflows[0].Phases[9].(*work.PublicationPhase).PrivateRefsReleasedAt = &t
		}, "private history release"},

		{"rewritten delivered observation", deliveredHistory, func(s *work.State) {
			s.Workflows[0].Phases[9].(*work.PublicationPhase).Delivery.(*work.PullRequestDelivery).ObservedAt = at(102)
		}, "observed delivery"},
		{"rewritten delivered direct integration", deliveredDirectHistory, func(s *work.State) {
			p := s.Workflows[0].Phases[3].(*work.PublicationPhase)
			inv := at(32)
			p.Integrations[0].InvalidatedAt = &inv
			p.Integrations[0].Recovery = &work.DirectRecovery{At: at(33), Kind: work.DirectRecoveryRestored, Result: *p.DirectSyncs[0].Result}
			newCode := work.CodeIdentity{Commit: "M4", Tree: "tree-M4"}
			p.DirectSyncs = append(p.DirectSyncs, work.DirectPublicationSync{StartedAt: at(34), Source: *p.DirectSyncs[0].Result, Destination: *s.Workflows[0].FixedDestination(), Result: &newCode})
			p.Integrations = append(p.Integrations, work.DirectIntegration{Sync: 1, StartedAt: at(35), Result: &newCode})
		}, "delivered direct integrations"},
		{"mutated recovered direct integration", recoveredDirectIntegrationHistory, func(s *work.State) {
			p := s.Workflows[0].Phases[3].(*work.PublicationPhase)
			inv := at(31)
			p.Integrations[0].Result = &work.CodeIdentity{Commit: "M3", Tree: p.DirectSyncs[0].Result.Tree}
			p.Integrations[0].InvalidatedAt = &inv
		}, "recovered direct integration"},
		{"rewritten terminal PR observation", finalizedBranchSyncState, func(s *work.State) {
			s.Workflows[0].Phases[10].(*work.ExternalReviewPhase).Outcome.ObservedAt = at(141)
		}, "PR outcome"},
		{"rewritten closure intent", closedState, func(s *work.State) {
			s.Workflows[0].Phases[11].(*work.FinalizationPhase).ClosureIntentAt = timePointer(at(118))
		}, "closure intent"},
		{"removed branch sync", pushedBranchSyncState, func(s *work.State) {
			branchMaintenance(s).BranchSyncs = branchMaintenance(s).BranchSyncs[:1]
		}, "branch syncs are append-only"},
		{"rewritten sync checkpoint", pushedBranchSyncState, func(s *work.State) {
			branchMaintenance(s).BranchSyncs[0].Checkpoint.MergeSource = "different-incoming-commit"
		}, "branch sync checkpoint"},
		{"rewritten settled sync result", pushedBranchSyncState, func(s *work.State) {
			branchMaintenance(s).BranchSyncs[1].LocalCommit.Head = "replacement"
		}, "settled branch sync local commit"},
		{"rewritten push observation", pushedBranchSyncState, func(s *work.State) {
			branchMaintenance(s).BranchSyncs[1].Push.ObservedAt = at(125)
		}, "settled branch sync push"},
		{"rewritten resolver PID", pushedBranchSyncState, func(s *work.State) {
			branchMaintenance(s).BranchSyncs[1].ConflictResolution.Execution.ChildPID = 999
		}, "native child PID"},
		{"rewritten conflict files", pushedBranchSyncState, func(s *work.State) {
			branchMaintenance(s).BranchSyncs[1].ConflictResolution.Files[0] = "different-file.go"
		}, "branch sync conflict files"},
		{"erased conflict resolution", pushedBranchSyncState, func(s *work.State) {
			branchMaintenance(s).BranchSyncs[1].ConflictResolution = nil
		}, "branch sync conflict resolution"},
		{"sync appended to historical phase", finalizedBranchSyncState, func(s *work.State) {
			branchMaintenance(s).BranchSyncs = append(branchMaintenance(s).BranchSyncs, cleanBranchSync("S2", "D4", "S3", 130))
		}, "historical branch syncs"},
		{"old workflow receives new finished work", resetState, func(s *work.State) {
			p := implementation(t, "Stale result", "old", 30)
			p.Execution.Process, p.Completion, p.Output = &work.ExitedProcess{At: at(32), Code: exitValue(1)}, nil, nil
			s.Workflows[0].Phases = append(s.Workflows[0].Phases, p)
		}, "inactive workflow history"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			previous, next := tc.build(t), tc.build(t)
			tc.change(&next)
			require.NoError(t, next.Validate(), "this case must distinguish legal snapshot shape from unsafe historical mutation")
			require.ErrorContains(t, next.ValidateSuccessor(&previous), tc.want)
			require.NoError(t, previous.Validate(), "independent previous evidence remains unchanged")
		})
	}
}

func TestSuccessorRecordsWaiverAndNewIntentWithoutOverwritingTheirSources(t *testing.T) {
	cases := []struct {
		name       string
		build      func(*testing.T) work.State
		finding    work.FindingRef
		decision   func() work.FindingDisposition
		wantReview work.ReviewOutcome
	}{
		{"completed reviewer", blockingReviewerState, localFindingRef(t), findingWaiver, work.ReviewPassedWithWaivers},
		{"earlier review attempt", blockingReviewState, localFindingRef(t), func() work.FindingDisposition {
			return &work.DowngradedFinding{Waiver: work.Waiver{Reason: "Operator treats the local issue as advisory", At: at(90)}}
		}, work.ReviewPassedWithWaivers},
		{"earlier review phase", repairHistory, localFindingRef(t), func() work.FindingDisposition {
			return &work.AddressedFinding{Waiver: work.Waiver{Reason: "Operator records an explicit local resolution", At: at(90)}}
		}, work.ReviewPending},
		{"manual assessment", manualFindingState, work.FindingRef{Phase: 2, Step: 2, Finding: 0}, findingWaiver, work.ReviewChangesRequired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before, after := tc.build(t), tc.build(t)
			original, err := before.Workflows[0].Finding(tc.finding)
			require.NoError(t, err)
			finding, err := after.Workflows[0].Finding(tc.finding)
			require.NoError(t, err)
			finding.Dispositions = append(finding.Dispositions, tc.decision())

			require.NoError(t, after.Validate())
			require.NoError(t, after.ValidateSuccessor(&before), "an explicit decision must not need a fabricated reviewer retry")
			require.Len(t, original.Dispositions, 1)
			require.IsType(t, &work.RepairRequired{}, original.Disposition())
			require.IsType(t, &work.RepairRequired{}, finding.Dispositions[0])
			require.IsType(t, tc.decision(), finding.Disposition())
			require.Equal(t, original.Classification, finding.Classification)
			require.Equal(t, original.Description, finding.Description)
			if tc.wantReview != "" {
				outcome, outcomeErr := after.Workflows[0].ReviewOutcome(work.ReviewRef{Phase: tc.finding.Phase})
				require.NoError(t, outcomeErr)
				require.Equal(t, tc.wantReview, outcome)
			}

			later := tc.build(t)
			latest, err := later.Workflows[0].Finding(tc.finding)
			require.NoError(t, err)
			latest.Dispositions = append(latest.Dispositions, tc.decision(), &work.DismissedFinding{Waiver: work.Waiver{Reason: "Further evidence supports dismissal", At: at(91)}})
			require.NoError(t, later.ValidateSuccessor(&after), "later decisions append instead of rewriting the previous decision")
			require.Len(t, finding.Dispositions, 2)
			require.IsType(t, &work.DismissedFinding{}, latest.Disposition())
		})
	}

	t.Run("decision on the delivered exact review", func(t *testing.T) {
		before, after := publishedWaivedFindingState(t), publishedWaivedFindingState(t)
		publication := after.Workflows[0].Phases[3].(*work.PublicationPhase)
		delivery := *publication.Delivery.(*work.PullRequestDelivery)
		finding, err := after.Workflows[0].Finding(localFindingRef(t))
		require.NoError(t, err)
		finding.Dispositions = append(finding.Dispositions, &work.DismissedFinding{Waiver: work.Waiver{Reason: "Later evidence supports dismissal", At: at(40)}})

		require.NoError(t, after.ValidateSuccessor(&before), "a later non-blocking disposition must not move historical delivery")
		require.Equal(t, delivery, *publication.Delivery.(*work.PullRequestDelivery))
		original, err := before.Workflows[0].Finding(localFindingRef(t))
		require.NoError(t, err)
		require.Len(t, original.Dispositions, 2)
		require.Len(t, finding.Dispositions, 3)
		outcome, err := after.Workflows[0].ReviewOutcome(work.ReviewRef{Phase: 2})
		require.NoError(t, err)
		require.Equal(t, work.ReviewPassedWithWaivers, outcome)
	})

	t.Run("packaging input and intent can be replaced before public commit is recorded", func(t *testing.T) {
		before, after := repairHistory(t), repairHistory(t)
		beforePub := before.Workflows[0].Phases[9].(*work.PublicationPhase)
		beforePub.Packaging = &work.PublicationPackaging{StartedAt: at(100), Ref: "refs/orpheus/public"}
		afterPub := after.Workflows[0].Phases[9].(*work.PublicationPhase)
		afterPub.Input = work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: "repaired-head", Tree: "repaired-tree"}, RetainedRef: "refs/orpheus/repaired"}
		afterPub.Packaging = nil
		require.NoError(t, after.ValidateSuccessor(&before))
	})
}

func TestSuccessorAllowsCleanupAfterClosureWithoutRepeatingPublicationOrInheritingIt(t *testing.T) {
	previous, next := closedState(t), closedState(t)
	next.Workflows = append(next.Workflows, freshWorkflow(t))
	old := next.Workflows[0].Phases[11].(*work.FinalizationPhase)
	old.Cleanup = append(old.Cleanup, &work.WorktreeRemoved{At: at(122), Evidence: "Safe cleanup completed later"})
	require.NoError(t, next.ValidateSuccessor(&previous))
	require.Len(t, previous.Workflows[0].Phases[11].(*work.FinalizationPhase).Cleanup, 1)
	w := &next.Workflows[0]
	public, ok := w.PublicCode(w.Phases[9].(*work.PublicationPhase))
	require.True(t, ok)
	require.Equal(t, "P2", public.Commit)
	require.Same(t, &next.Workflows[1], next.ActiveWorkflow())
	require.Empty(t, next.Workflows[1].Phases)
}

func reviewingState(t *testing.T) work.State {
	t.Helper()
	s := simpleState(t)
	s.Workflows[0].Phases = append(s.Workflows[0].Phases, passedReview(t, 1, 20))
	return s
}
func continuedCappedReviewState(t *testing.T) work.State {
	t.Helper()
	s := reviewingState(t)
	w := s.ActiveWorkflow()
	r := w.Phases[2].(*work.ReviewPhase)
	agent := r.Steps[1].(*work.AgentReviewStep)
	agent.Verdict = &work.ReviewVerdict{Decision: work.VerdictSendBack, At: at(22)}
	agent.CheckoutVerifiedAt = new(at(23))
	agent.LimitDecision = &work.LimitDecision{At: at(23), Route: work.LimitManual}
	r.RepairBudgetStops = []work.RepairBudgetStop{{At: at(23), Used: 1, Maximum: 1, ReviewerStep: 1}}
	r.AgentHandoff = &work.AgentReviewHandoff{At: at(23), ReviewerStep: 1, ManualStep: 2}
	contract := &w.ReviewContracts[r.Contract]
	contract.Slots = append(contract.Slots[:2],
		work.ReviewSlot{Kind: work.ReviewAgent, ConfigKey: "unrun"},
		work.ReviewSlot{Kind: work.ReviewManual, ConfigKey: "inspect"})
	r.Steps[2].(*work.ManualReviewStep).Slot = 3
	return s
}

func runningImplementation(t *testing.T) work.State {
	t.Helper()
	s := simpleState(t)
	p := s.Workflows[0].Phases[1].(*work.ImplementationPhase)
	p.Execution.Process, p.Completion, p.Output = &work.RunningProcess{}, nil, nil
	return s
}
func failedImplementation(t *testing.T) work.State {
	t.Helper()
	s := simpleState(t)
	p := s.Workflows[0].Phases[1].(*work.ImplementationPhase)
	p.Execution.Process, p.Completion, p.Output = &work.ExitedProcess{At: at(12), Code: exitValue(1)}, nil, nil
	return s
}
func capturedUsageState(t *testing.T) work.State {
	t.Helper()
	s := failedImplementation(t)
	p := s.Workflows[0].Phases[1].(*work.ImplementationPhase)
	p.Execution.Usage = &work.Usage{InputTokens: 10}
	p.Execution.Cost = &work.UsageCost{Kind: "reported", Currency: "USD", AmountMicroUSD: 12}
	p.Execution.UsageCapture = work.UsageCapture{Status: work.UsageCaptured}
	return s
}
func publishedWaivedFindingState(t *testing.T) work.State {
	t.Helper()
	s := blockingReviewState(t)
	finding, err := s.Workflows[0].Finding(localFindingRef(t))
	require.NoError(t, err)
	finding.Dispositions = append(finding.Dispositions, &work.WaivedFinding{Waiver: work.Waiver{Reason: "Operator accepts the reported limitation", At: at(25)}})
	publication := &work.PublicationPhase{Target: &work.PullRequestTarget{}}
	s.Workflows[0].Phases = append(s.Workflows[0].Phases, publication)
	testutil.SeedPublicationInputs(&s)
	publication.Delivery = &work.PullRequestDelivery{PullRequest: nativePR(), ObservedAt: at(31)}
	require.NoError(t, s.Validate())
	return s
}
func findingWaiver() work.FindingDisposition {
	return &work.WaivedFinding{Waiver: work.Waiver{Reason: "Operator accepts this limitation", At: at(90)}}
}
func blockingReviewState(t *testing.T) work.State {
	t.Helper()
	s := reviewingState(t)
	s.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[1].(*work.AgentReviewStep).Report.Findings = []work.Finding{blocker("Reported blocker")}
	return s
}
func blockingReviewerState(t *testing.T) work.State {
	t.Helper()
	s := blockingReviewState(t)
	s.Workflows[0].ReviewContracts[0].Slots = s.Workflows[0].ReviewContracts[0].Slots[:2]
	p := s.Workflows[0].Phases[2].(*work.ReviewPhase)
	p.Steps = p.Steps[:2]
	return s
}
func waivedFindingState(t *testing.T) work.State {
	t.Helper()
	s := blockingReviewState(t)
	finding, err := s.Workflows[0].Finding(localFindingRef(t))
	require.NoError(t, err)
	finding.Dispositions = append(finding.Dispositions, findingWaiver())
	return s
}
func manualFindingState(t *testing.T) work.State {
	t.Helper()
	s := reviewingState(t)
	step := s.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[2].(*work.ManualReviewStep)
	step.Findings = []work.Finding{blocker("Manually reported blocker")}
	step.Decision = &work.RequestedChanges{At: at(24)}
	return s
}
func approvedProposalState(t *testing.T) work.State {
	t.Helper()
	s := reviewingState(t)
	step := s.ActiveWorkflow().LastPhase().(*work.ReviewPhase).Steps[2].(*work.ManualReviewStep)
	step.Findings = []work.Finding{{Title: "Separate work", Description: "Keep outside this feature", Classification: work.FindingSeparateTask,
		Proposal:    &work.FollowUpProposal{Title: "Extract helper", Description: "Isolate the helper", AcceptanceCriteria: "Helper tested"},
		CreatedTask: &work.CreatedFollowUp{TaskID: "op-followup", ObservedAt: at(25)},
	}}
	return s
}

func approvedProposal(s *work.State) *work.Finding {
	return &s.ActiveWorkflow().LastPhase().(*work.ReviewPhase).Steps[2].(*work.ManualReviewStep).Findings[0]
}

func completedReviewerState(t *testing.T) work.State {
	t.Helper()
	s := reviewingState(t)
	p := s.Workflows[0].Phases[2].(*work.ReviewPhase)
	p.Steps = p.Steps[:2]
	return s
}
func retryReviewState(t *testing.T) work.State {
	t.Helper()
	s := reviewingState(t)
	p := s.Workflows[0].Phases[2].(*work.ReviewPhase)
	p.Steps = []work.ReviewStep{p.Steps[0], &work.AgentReviewStep{Slot: 1, Execution: execution(22, 23, 1)}, &work.AgentReviewStep{Slot: 1, Execution: execution(25, 26, 0), Report: &work.ReviewReport{}}, p.Steps[2]}
	return s
}
func resetState(t *testing.T) work.State {
	t.Helper()
	s := failedImplementation(t)
	s.Workflows = append(s.Workflows, freshWorkflow(t))
	return s
}
func closedState(t *testing.T) work.State {
	t.Helper()
	s := deliveredHistory(t)
	s.Workflows[0].Phases = append(s.Workflows[0].Phases,
		&work.ExternalReviewPhase{Publication: work.PublicationRef{Phase: 9}, Outcome: &work.PROutcome{State: work.PRMerged, ObservedAt: at(110)}},
		&work.FinalizationPhase{ClosureIntentAt: timePointer(at(119)), Closure: &work.TaskClosure{At: at(120), Reason: "pr_merged"}, Cleanup: []work.CleanupObservation{&work.WorktreeRetained{At: at(121), Reason: "Dirty worktree", Evidence: "Cleanup refused"}}})
	return s
}

func interruptedManualState(t *testing.T) work.State {
	t.Helper()
	s := reviewingState(t)
	step := s.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[2].(*work.ManualReviewStep)
	step.Decision = nil
	step.CommandInterruptions = []work.ExitedProcess{{At: at(24), Code: exitValue(-1)}}
	return s
}

func answeredInterruptedManualState(t *testing.T) work.State {
	t.Helper()
	s := interruptedManualState(t)
	step := s.Workflows[0].Phases[2].(*work.ReviewPhase).Steps[2].(*work.ManualReviewStep)
	step.CommandResult = &work.ExitedProcess{At: at(25), Code: exitValue(0)}
	step.Decision = &work.ApprovedReview{At: at(26)}
	return s
}

func packagedPublicationHistory(t *testing.T) work.State {
	t.Helper()
	s := repairHistory(t)
	s.Workflows[0].Phases[9].(*work.PublicationPhase).Packaging = &work.PublicationPackaging{StartedAt: at(101), Ref: "refs/orpheus/publication/update", Public: &work.CodeIdentity{Commit: "P2", Tree: "T3"}}
	require.NoError(t, s.Validate())
	return s
}

func releasedPublicationHistory(t *testing.T) work.State {
	t.Helper()
	s := deliveredHistory(t)
	released := at(102)
	s.Workflows[0].Phases[9].(*work.PublicationPhase).PrivateRefsReleasedAt = &released
	require.NoError(t, s.Validate())
	return s
}

func timePointer(at time.Time) *time.Time { return &at }

func TestSuccessorWorkflowConfigInvariants(t *testing.T) {
	t.Run("active workflow before preparation allows editing all config fields", func(t *testing.T) {
		previous := work.State{
			RepositoryID: "repo",
			TaskID:       "task",
			Workflows: []work.Workflow{{
				Config: work.WorkflowConfig{WorkDirectory: work.WorkDirectoryWorktree, Implementer: "impl-a", ReviewPipeline: "strict"},
			}},
		}
		next := work.State{
			RepositoryID: "repo",
			TaskID:       "task",
			Workflows: []work.Workflow{{
				Config: work.WorkflowConfig{WorkDirectory: work.WorkDirectoryRepoRoot, Implementer: "impl-b", ReviewPipeline: "quick"},
			}},
		}
		require.NoError(t, next.ValidateSuccessor(&previous))
	})

	t.Run("active workflow after preparation freezes work directory while allowing agent and pipeline edits", func(t *testing.T) {
		previous, next := simpleState(t), simpleState(t)
		next.Workflows[0].Config.Implementer = "custom"
		next.Workflows[0].Config.ReviewPipeline = "quick"
		require.NoError(t, next.ValidateSuccessor(&previous))

		previous, next = simpleState(t), simpleState(t)
		next.Workflows[0].Config.WorkDirectory = work.WorkDirectoryRepoRoot
		require.ErrorContains(t, next.ValidateSuccessor(&previous), "work directory mode after preparation")
	})

	t.Run("closed workflow freezes all config fields", func(t *testing.T) {
		for _, mutate := range []struct {
			name   string
			change func(*work.WorkflowConfig)
		}{
			{"work directory", func(c *work.WorkflowConfig) { c.WorkDirectory = work.WorkDirectoryRepoRoot }},
			{"implementer", func(c *work.WorkflowConfig) { c.Implementer = "custom" }},
			{"review pipeline", func(c *work.WorkflowConfig) { c.ReviewPipeline = "quick" }},
		} {
			t.Run(mutate.name, func(t *testing.T) {
				previous, next := closedState(t), closedState(t)
				mutate.change(&next.Workflows[0].Config)
				require.ErrorContains(t, next.ValidateSuccessor(&previous), "inactive workflow configuration")
			})
		}
	})

	t.Run("historical workflow freezes all config fields", func(t *testing.T) {
		previous, next := resetState(t), resetState(t)
		next.Workflows[0].Config.Implementer = "changed"
		require.ErrorContains(t, next.ValidateSuccessor(&previous), "inactive workflow configuration")
	})

	t.Run("validation rejects unknown work directory mode and surrounding whitespace", func(t *testing.T) {
		for _, cfg := range []work.WorkflowConfig{
			{WorkDirectory: work.WorkDirectoryMode("invalid")},
			{Implementer: " custom "},
			{ReviewPipeline: " strict"},
		} {
			state := work.State{RepositoryID: "repo", TaskID: "task", Workflows: []work.Workflow{{Config: cfg}}}
			require.Error(t, state.Validate())
		}
	})
}

func deliveredDirectHistory(t *testing.T) work.State {
	t.Helper()
	s := reviewingState(t)
	p := &work.PublicationPhase{Target: &work.DirectMergeTarget{}}
	s.Workflows[0].Phases = append(s.Workflows[0].Phases, p)
	testutil.SeedPublicationInputs(&s)
	testutil.SeedDirectCheckpoints(p, *s.Workflows[0].FixedDestination(), at(30), "P3", "M3")
	p.Delivery = &work.DirectDelivery{ObservedAt: at(31)}
	require.NoError(t, s.Validate())
	return s
}

func recoveredDirectIntegrationHistory(t *testing.T) work.State {
	t.Helper()
	s := reviewingState(t)
	p := &work.PublicationPhase{Target: &work.DirectMergeTarget{}}
	s.Workflows[0].Phases = append(s.Workflows[0].Phases, p)
	testutil.SeedPublicationInputs(&s)
	testutil.SeedDirectCheckpoints(p, *s.Workflows[0].FixedDestination(), at(30), "P3", "M3")
	p.Integrations[0].Result = nil
	p.Integrations[0].Recovery = &work.DirectRecovery{At: at(32), Kind: work.DirectRecoveryRestored, Result: *p.DirectSyncs[0].Result}
	require.NoError(t, s.Validate())
	return s
}
