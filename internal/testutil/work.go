package testutil

import (
	"time"

	"github.com/hea3ven/orpheus/internal/work"
)

// ReviewableWork is explicit synthetic history for package-owned reader/policy
// fixtures. It does not observe Git or a process; boundary tests must instead use
// their native adapters or semantic collaborators. All fixture identities are
// deliberately recognizable and never become application defaults.
func ReviewableWork(repositoryID, taskID, directory, branch string) work.State {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	zero := 0
	return work.State{RepositoryID: repositoryID, TaskID: taskID, Workflows: []work.Workflow{{Publication: &work.PublicationContent{CommitSubject: "feat: fixture intent", CommitBody: "Synthetic completed implementation", PRDescription: "Synthetic PR description"}, Phases: []work.Phase{
		&work.PreparationPhase{EstablishedAt: &at, Context: &work.WorkContext{Directory: directory, TaskBranch: branch, CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: work.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}}},
		&work.ImplementationPhase{Execution: work.AgentExecution{Profile: "fixture-implementer", Harness: "pi", Command: "fixture-agent", StartedAt: at.Add(time.Second), Process: &work.ExitedProcess{At: at.Add(3 * time.Second), Code: &zero}}, Completion: &work.Completion{CommitSubject: "feat: fixture intent", CommitBody: "Synthetic completed implementation", CompletedAt: at.Add(2 * time.Second)}, Output: &work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: "fixture-output", Tree: "fixture-tree"}, RetainedRef: "refs/orpheus/fixture-output"}},
	}}}}
}

// DeliveredPRWork adds an explicitly fixture-delivered PR observation.
// It must never be used by application defaults.
func DeliveredPRWork(repositoryID, taskID, directory, branch, url string) (work.State, error) {
	snapshot := ReviewableWork(repositoryID, taskID, directory, branch)
	w := &snapshot.Workflows[0]
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	zero := 0
	w.ReviewContracts = []work.ReviewContract{{PipelineKey: "fixture-review", Slots: []work.ReviewSlot{{Kind: work.ReviewAgent, ConfigKey: "reviewer"}}}}
	w.Phases = append(w.Phases, &work.ReviewPhase{Contract: 0, Scope: work.ReviewScope{Requirements: "Synthetic task requirements", Output: work.OutputRef{Phase: 1}, Destination: &work.Destination{Remote: "origin", Branch: "main", Commit: "initial-commit"}}, StartedAt: at.Add(4 * time.Second), Steps: []work.ReviewStep{&work.AgentReviewStep{Slot: 0, Execution: work.AgentExecution{Profile: "fixture-reviewer", Harness: "pi", Command: "fixture-agent", StartedAt: at.Add(5 * time.Second), Process: &work.ExitedProcess{At: at.Add(6 * time.Second), Code: &zero}}}}}, &work.PublicationPhase{Target: &work.PullRequestTarget{}})
	SeedPublicationInputs(&snapshot)
	w.Phases[3].(*work.PublicationPhase).Delivery = &work.PullRequestDelivery{PullRequest: work.PullRequestRef{URL: url}, ObservedAt: at.Add(8 * time.Second)}
	w.Phases = append(w.Phases, &work.ExternalReviewPhase{Publication: work.PublicationRef{Phase: 3}})
	return snapshot, snapshot.Validate()
}

// SeedPublicationInputs adds explicit reviewed input to synthetic reader/history
// fixtures. It is test setup only, never an application default or conversion.
func SeedPublicationInputs(snapshot *work.State) {
	for wi := range snapshot.Workflows {
		w := &snapshot.Workflows[wi]
		if w.Publication == nil {
			w.Publication = &work.PublicationContent{CommitSubject: "Fixture title", CommitBody: "Fixture commit body", PRDescription: "Fixture PR description"}
		}
		for i, phase := range w.Phases {
			p, ok := phase.(*work.PublicationPhase)
			if !ok || p == nil || p.Input.Commit != "" {
				continue
			}
			_, r, err := w.PublicationReview(i)
			if err != nil || r == nil {
				continue
			}
			output, err := w.Output(r.Scope.Output)
			if err != nil {
				continue
			}
			p.Input = *output
		}
	}
}

// SeedDirectCheckpoints supplies explicit synthetic preparation and integration
// facts for reader/domain fixtures. Application workflow tests must exercise
// the real controller instead.
func SeedDirectCheckpoints(p *work.PublicationPhase, dest work.Destination, startedAt time.Time, publicCommit, destinationCommit string) {
	public := work.CodeIdentity{Commit: publicCommit, Tree: p.Input.Tree}
	released := startedAt.Add(time.Nanosecond)
	p.Packaging = &work.PublicationPackaging{StartedAt: startedAt, Ref: "refs/orpheus/fixture-public/input", Public: &public}
	p.PrivateRefsReleasedAt = &released
	p.DirectSyncs = []work.DirectPublicationSync{{StartedAt: released.Add(time.Nanosecond), Source: public, Destination: dest, Result: &public}}
	destination := work.CodeIdentity{Commit: destinationCommit, Tree: public.Tree}
	p.Integrations = []work.DirectIntegration{{Sync: 0, StartedAt: released.Add(2 * time.Nanosecond), Result: &destination}}
}
