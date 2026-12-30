package work

import (
	"fmt"
	"time"
)

// PublicationContent is the authored cumulative outcome of one workflow.
// Commit text is independent of the PR description and generated PR sections.
type PublicationContent struct {
	CommitSubject string
	CommitBody    string
	PRDescription string
}

// CommitMessage contains only authored publication commit text.
func (c PublicationContent) CommitMessage() string { return c.CommitSubject + "\n\n" + c.CommitBody }

// PublicationLocked freezes authored content once Publication starts.
func (w *Workflow) PublicationLocked() bool {
	for _, phase := range w.Phases {
		if _, ok := phase.(*PublicationPhase); ok {
			return true
		}
	}
	return false
}

// PublicationTarget distinguishes initial PR creation from destination delivery.
type PublicationTarget interface{ publicationTarget() }

// PullRequestTarget selects one initial PR delivery. Recovery identity belongs
// to its operation rather than another PR-update publication target.
type PullRequestTarget struct {
	Draft bool `json:",omitempty"`
}

// DirectMergeTarget selects local synchronization, fast-forward integration,
// and verified destination push.
type DirectMergeTarget struct{}

func (*PullRequestTarget) publicationTarget() {}
func (*DirectMergeTarget) publicationTarget() {}

// PublicationPackaging records intent before packaging, then the retained
// public commit before any push, sync, or provider write.
type PublicationPackaging struct {
	StartedAt time.Time
	Ref       string
	Public    *CodeIdentity
}

// Delivery is an observed result, not a generic side-effect attempt or boolean flag.
type Delivery interface{ delivery() }

// PullRequestDelivery records independent confirmation of the PR and its published code.
type PullRequestDelivery struct {
	PullRequest PullRequestRef
	ObservedAt  time.Time
}

// DirectDelivery requires observed destination code, not just a local merge commit.
type DirectDelivery struct {
	ObservedAt time.Time
}

func (*PullRequestDelivery) delivery() {}
func (*DirectDelivery) delivery()      {}

// PullRequestRef retains the native URL exposed by the implemented PR provider.
type PullRequestRef struct{ URL string }

// TaskClosure records observed source closure, not a pending command or operation.
type TaskClosure struct {
	At     time.Time
	Reason string
}

// CleanupObservation preserves both removed and safely retained work directories.
// Cleanup can append after closure without pretending that publication ran again.
type CleanupObservation interface{ cleanupObservation() }

// WorktreeRemoved confirms removal or absence of the prepared worktree.
type WorktreeRemoved struct {
	At       time.Time
	Evidence string
}

// WorktreeRetained records refusal or failure without changing source closure.
type WorktreeRetained struct {
	At       time.Time
	Reason   string
	Evidence string
}

func (*WorktreeRemoved) cleanupObservation()  {}
func (*WorktreeRetained) cleanupObservation() {}

// DirectRecoveryKind distinguishes checkpoint restoration from manual repair.
type DirectRecoveryKind string

const (
	DirectRecoveryRestored     DirectRecoveryKind = "restored"
	DirectRecoveryManualRepair DirectRecoveryKind = "manual_repair"
)

// DirectRecovery records explicit operator recovery of an unsettled direct sync
// or local integration, along with the clean task-branch identity used to continue.
type DirectRecovery struct {
	At     time.Time
	Kind   DirectRecoveryKind
	Result CodeIdentity
}

// DirectPublicationSync owns one local-only reconciliation attempt against
// the fetched destination tip, never task-review approval.
// An unsettled entry (Result == nil && Recovery == nil) requires explicit operator recovery.
type DirectPublicationSync struct {
	StartedAt     time.Time
	Source        CodeIdentity
	Destination   Destination
	Result        *CodeIdentity
	ConflictFiles []string
	Execution     *AgentExecution
	Recovery      *DirectRecovery
}

// Settled reports whether this sync attempt reached a recorded result or recovery.
func (s *DirectPublicationSync) Settled() bool {
	return s != nil && (s.Result != nil || s.Recovery != nil)
}

// DirectIntegration records intent and the actual local fast-forward before pushing.
// Sync indexes the DirectPublicationSync whose result was integrated.
type DirectIntegration struct {
	Sync          int
	StartedAt     time.Time
	Result        *CodeIdentity
	InvalidatedAt *time.Time
	Recovery      *DirectRecovery
}

// NeedsRecovery reports whether this integration attempt has an unrecorded or
// invalidated local destination mutation that has not yet been recovered.
func (i *DirectIntegration) NeedsRecovery() bool {
	return i != nil && i.Recovery == nil && (i.Result == nil || i.InvalidatedAt != nil)
}

// Active reports whether this integration holds a valid, non-invalidated local
// fast-forward result ready for push or confirmed delivery.
func (i *DirectIntegration) Active() bool {
	return i != nil && i.Result != nil && i.InvalidatedAt == nil && i.Recovery == nil
}

// PublicationReview resolves the governing ReviewPhase for the PublicationPhase
// at index phase. In format-4 workflows this is always phase - 1; historical
// format-2/3 records with consecutive PublicationPhases walk back to that review.
func (w *Workflow) PublicationReview(phase int) (ReviewRef, *ReviewPhase, error) {
	pub, err := phaseAs[*PublicationPhase](w, phase)
	if err != nil || pub == nil || phase == 0 {
		return ReviewRef{}, nil, fmt.Errorf("publication requires a preceding review phase")
	}
	i := phase - 1
	for i > 0 {
		if _, prevPub := w.Phases[i].(*PublicationPhase); prevPub {
			i--
			continue
		}
		break
	}
	review, err := phaseAs[*ReviewPhase](w, i)
	if err != nil || review == nil {
		return ReviewRef{}, nil, fmt.Errorf("publication requires a preceding review phase")
	}
	return ReviewRef{Phase: i}, review, nil
}

// PublicCode gives the available public identity for inspection. Older PR
// deliveries without recorded packaging identify the selected publication input.
// The fallback does not imply that packaging was performed.
func (w *Workflow) PublicCode(p *PublicationPhase) (CodeIdentity, bool) {
	if p == nil {
		return CodeIdentity{}, false
	}
	if p.Packaging != nil && p.Packaging.Public != nil {
		return *p.Packaging.Public, true
	}
	if w != nil {
		for i, phase := range w.Phases {
			if phase != p {
				continue
			}
			for j := i - 1; j >= 0; j-- {
				prev, ok := w.Phases[j].(*PublicationPhase)
				if !ok || prev == nil {
					break
				}
				if prev.Packaging != nil && prev.Packaging.Public != nil {
					return *prev.Packaging.Public, true
				}
			}
			break
		}
	}
	if delivered, ok := p.Delivery.(*PullRequestDelivery); ok && delivered != nil {
		return p.Input.CodeIdentity, true
	}
	return CodeIdentity{}, false
}

// LatestSync returns the most recent direct-merge sync attempt, or nil.
func (p *PublicationPhase) LatestSync() *DirectPublicationSync {
	if p == nil || len(p.DirectSyncs) == 0 {
		return nil
	}
	return &p.DirectSyncs[len(p.DirectSyncs)-1]
}

// LatestIntegration returns the most recent local fast-forward attempt, or nil.
func (p *PublicationPhase) LatestIntegration() *DirectIntegration {
	if p == nil || len(p.Integrations) == 0 {
		return nil
	}
	return &p.Integrations[len(p.Integrations)-1]
}

// ActiveIntegration returns the latest integration if it is valid and unrecovered.
func (p *PublicationPhase) ActiveIntegration() *DirectIntegration {
	integ := p.LatestIntegration()
	if integ == nil || !integ.Active() {
		return nil
	}
	return integ
}

// NeedsPublicationRecovery identifies unrecorded or invalidated local effects, not remote retries.
func (p *PublicationPhase) NeedsPublicationRecovery() bool {
	if p == nil {
		return false
	}
	if p.Packaging != nil && p.Packaging.Public == nil {
		return true
	}
	if sync := p.LatestSync(); sync != nil && !sync.Settled() {
		return true
	}
	if integ := p.LatestIntegration(); integ != nil && integ.NeedsRecovery() {
		return true
	}
	return false
}

// ExpectedPublicHead returns the expected task-branch identity once public
// packaging has been recorded and no recovery is pending, accounting for
// subsequent direct syncs and explicit recoveries within the same PublicationPhase.
func (p *PublicationPhase) ExpectedPublicHead() (CodeIdentity, bool) {
	if p == nil || p.Packaging == nil || p.Packaging.Public == nil || p.NeedsPublicationRecovery() {
		return CodeIdentity{}, false
	}
	expected := *p.Packaging.Public
	if sync := p.LatestSync(); sync != nil {
		if sync.Result != nil {
			expected = *sync.Result
		} else if sync.Recovery != nil {
			expected = sync.Recovery.Result
		}
	}
	if integ := p.LatestIntegration(); integ != nil && integ.Sync == len(p.DirectSyncs)-1 && integ.Recovery != nil {
		expected = integ.Recovery.Result
	}
	return expected, true
}
