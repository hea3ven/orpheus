package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow"
)

// workflowRead is the wire contract of task show workflow, not a workflow snapshot.
type workflowRead struct {
	TaskID                   string                   `json:"task_id"`
	RepositoryName           string                   `json:"repository_name"`
	Title                    string                   `json:"title"`
	Workflow                 *int                     `json:"workflow"`
	WorkflowCount            int                      `json:"workflow_count"`
	Config                   *workflowReadConfig      `json:"config"`
	Experiments              map[string]string        `json:"experiments"`
	Phase                    string                   `json:"phase"`
	PhaseNumber              *int                     `json:"phase_number"`
	PhaseAttempt             *int                     `json:"phase_attempt"`
	Step                     *workflowReadStep        `json:"step"`
	BranchSync               *int                     `json:"branch_sync"`
	Work                     *workflowReadWork        `json:"work"`
	Execution                *workflowReadExecution   `json:"execution"`
	Revision                 *workflowReadRevision    `json:"revision"`
	StartRevision            *workflowReadRevision    `json:"start_revision"`
	Scope                    *workflowReadScope       `json:"scope"`
	Findings                 []workflowReadFindingRef `json:"findings"`
	Publication              *workflowReadPublication `json:"publication"`
	PublicationContent       *workflowReadContent     `json:"publication_content"`
	PublicationContentLocked bool                     `json:"publication_content_locked"`
	Published                *workflowReadPublished   `json:"published"`
	ResetPending             bool                     `json:"reset_pending"`
	ClosureIntentAt          *time.Time               `json:"closure_intent_at"`
	Closure                  *workflowReadClosure     `json:"closure"`
	Next                     workflowReadNext         `json:"next"`
	Pending                  *workflowReadDecision    `json:"pending"`
}

type workflowReadConfig struct {
	WorkDirectory   string  `json:"work_directory"`
	Implementer     *string `json:"implementer"`
	Interactive     bool    `json:"interactive"`
	ReviewPipeline  *string `json:"review_pipeline"`
	IntegrationFlow *string `json:"integration_flow"`
	PRDraft         *bool   `json:"pr_draft"`
}

type workflowReadStep struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Attempt int    `json:"attempt"`
	Number  *int   `json:"number"`
}

type workflowReadWork struct {
	Directory     string           `json:"directory"`
	Branch        string           `json:"branch"`
	CheckpointRef string           `json:"checkpoint_ref"`
	Baseline      workflowReadCode `json:"baseline"`
}

type workflowReadCode struct {
	Commit string `json:"commit"`
	Tree   string `json:"tree"`
}

type workflowReadExecution struct {
	Profile     string `json:"profile"`
	Purpose     string `json:"purpose"`
	Interactive bool   `json:"interactive"`
}

type workflowReadRevision struct {
	Number int              `json:"number"`
	Code   workflowReadCode `json:"code"`
}

type workflowReadScope struct {
	Baseline *string `json:"baseline"`
	Head     *string `json:"head"`
}

type workflowReadFindingRef struct {
	reviewReadAttemptRef
	Step         int  `json:"step"`
	Finding      *int `json:"finding"`
	ReportNumber *int `json:"report_number"`
}

type workflowReadPublication struct {
	PhaseNumber         int                    `json:"phase_number"`
	Review              reviewReadAttemptRef   `json:"review"`
	ReviewOutcome       string                 `json:"review_outcome"`
	ReviewedDestination reviewReadDestination  `json:"reviewed_destination"`
	Input               workflowReadInput      `json:"input"`
	Comparison          workflowReadComparison `json:"comparison"`
	Flow                string                 `json:"flow"`
	PRDraft             *bool                  `json:"pr_draft"`
	Destination         reviewReadDestination  `json:"destination"`
	Operation           string                 `json:"operation"`
	Effects             []string               `json:"effects"`
	Consented           bool                   `json:"consented"`
	DeliveryObservedAt  *time.Time             `json:"delivery_observed_at"`
	PublicCommit        *string                `json:"public_commit"`
	PublicTree          *string                `json:"public_tree"`
	Delivered           *workflowReadCode      `json:"delivered"`
	PRURL               *string                `json:"pr_url"`
	PROutcome           *workflowReadPROutcome `json:"pr_outcome"`
}

type workflowReadInput struct {
	Code        workflowReadCode `json:"code"`
	RetainedRef string           `json:"retained_ref"`
	Provenance  string           `json:"provenance"`
}

type workflowReadComparison struct {
	Relationship string `json:"relationship"`
	Changes      string `json:"changes"`
}

type workflowReadPROutcome struct {
	State      string    `json:"state"`
	ObservedAt time.Time `json:"observed_at"`
}

type workflowReadContent struct {
	CommitSubject string `json:"commit_subject"`
	CommitBody    string `json:"commit_body"`
	PRDescription string `json:"pr_description"`
}

type workflowReadPublished struct {
	Input        workflowReadCode      `json:"input"`
	Revision     *workflowReadRevision `json:"revision"`
	PublicCommit string                `json:"public_commit"`
	PRURL        string                `json:"pr_url"`
}

type workflowReadClosure struct {
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
}

type workflowReadNext struct {
	Action   string                `json:"action"`
	Advice   string                `json:"advice"`
	Attempt  *int                  `json:"attempt"`
	Step     *string               `json:"step"`
	PRURL    *string               `json:"pr_url"`
	Recovery *workflowReadRecovery `json:"recovery"`
}

type workflowReadRecovery struct {
	Condition string `json:"condition"`
	Reason    string `json:"reason"`
}

type workflowReadDecision struct {
	ID        string                        `json:"id"`
	Kind      string                        `json:"kind"`
	Responses []string                      `json:"responses"`
	Findings  []workflowReadDecisionFinding `json:"findings"`
}

type workflowReadDecisionFinding struct {
	Ref   workflowReadFindingRef `json:"ref"`
	Title string                 `json:"title"`
}

func newWorkflowRead(repositoryName string, view workflow.View, reviews []taskstate.ReviewAttempt) (workflowRead, error) {
	read := workflowRead{
		TaskID: view.TaskID, RepositoryName: repositoryName, Title: view.Title,
		Workflow: positiveNumber(view.Workflow), WorkflowCount: view.WorkflowCount, Phase: string(view.Phase), PhaseNumber: positiveNumber(view.PhaseNumber),
		BranchSync: positiveNumber(view.BranchSyncNumber),
		Revision:   readWorkflowRevision(view.Revision), StartRevision: readWorkflowRevision(view.Start),
		ResetPending: view.ResetPending, ClosureIntentAt: reviewReadTime(view.ClosureIntentAt),
		Publication: readWorkflowPublication(view.Workflow, view.Publication), PublicationContentLocked: view.PublicationContentLocked,
		Next: readWorkflowNext(view.Next), Findings: []workflowReadFindingRef{}, Experiments: map[string]string{},
	}
	if view.PhaseNumber > 0 {
		read.PhaseAttempt = positiveNumber(view.PhaseAttempt)
		if step := view.Step; step != nil {
			read.Step = &workflowReadStep{Name: step.Name, Kind: step.Kind, Attempt: step.Attempt, Number: positiveNumber(step.Number)}
		}
	}
	maps.Copy(read.Experiments, view.Experiments)
	read.fillFacts(view)
	if err := read.fillDecisions(view, reviews); err != nil {
		return workflowRead{}, err
	}
	return read, nil
}

func (r *workflowRead) fillFacts(view workflow.View) {
	if cfg := view.Config; cfg != nil {
		r.Config = &workflowReadConfig{
			WorkDirectory:   string(cfg.EffectiveWorkDirectory()),
			Implementer:     optionalTaskShowString(cfg.Implementer),
			Interactive:     cfg.Interactive,
			ReviewPipeline:  optionalTaskShowString(cfg.ReviewPipeline),
			IntegrationFlow: optionalTaskShowString(cfg.IntegrationFlow),
			PRDraft:         cfg.PRDraft,
		}
	}
	if c := view.Context; c != nil {
		r.Work = &workflowReadWork{Directory: c.Directory, Branch: c.TaskBranch, CheckpointRef: c.CheckpointRef, Baseline: readWorkflowCode(c.Baseline)}
	}
	if e := view.Execution; e != nil {
		r.Execution = &workflowReadExecution{Profile: e.Profile, Purpose: string(e.Purpose), Interactive: e.Interactive}
	}
	if s := view.Scope; s != nil {
		r.Scope = &workflowReadScope{Baseline: optionalTaskShowString(s.Baseline), Head: optionalTaskShowString(s.Head)}
	}
	if c := view.PublicationContent; c != nil {
		r.PublicationContent = &workflowReadContent{CommitSubject: c.CommitSubject, CommitBody: c.CommitBody, PRDescription: c.PRDescription}
	}
	if p := view.Published; p != nil {
		r.Published = &workflowReadPublished{Input: readWorkflowCode(p.Input), Revision: readWorkflowRevision(p.Revision), PublicCommit: p.PublicCommit, PRURL: p.PRURL}
	}
	if c := view.Closure; c != nil {
		r.Closure = &workflowReadClosure{At: c.At.UTC(), Reason: c.Reason}
	}
}

func readWorkflowCode(code work.CodeIdentity) workflowReadCode {
	return workflowReadCode{Commit: code.Commit, Tree: code.Tree}
}

func readWorkflowRevision(revision *workflow.RevisionView) *workflowReadRevision {
	if revision == nil {
		return nil
	}
	return &workflowReadRevision{Number: revision.Number, Code: readWorkflowCode(revision.Code)}
}

func readWorkflowDestination(d work.Destination) reviewReadDestination {
	return reviewReadDestination{Remote: d.Remote, Branch: d.Branch, Commit: d.Commit}
}

func readWorkflowPublication(number int, p *workflow.PublicationView) *workflowReadPublication {
	if p == nil {
		return nil
	}
	r := &workflowReadPublication{
		PhaseNumber: p.Phase.Phase + 1, Review: reviewReadAttemptRef{Workflow: number, Attempt: p.ReviewAttempt}, ReviewOutcome: string(p.ReviewOutcome),
		ReviewedDestination: readWorkflowDestination(p.ReviewedDestination), Destination: readWorkflowDestination(p.Destination),
		Input:      workflowReadInput{Code: readWorkflowCode(p.Input.Code.CodeIdentity), RetainedRef: p.Input.Code.RetainedRef, Provenance: string(p.Input.Provenance)},
		Comparison: workflowReadComparison{Relationship: p.Comparison.Relationship, Changes: p.Comparison.Changes},
		Flow:       p.Flow, Operation: p.Operation, Effects: append([]string{}, p.Effects...), Consented: p.Consented,
		DeliveryObservedAt: reviewReadTime(p.DeliveryObservedAt), PublicCommit: optionalTaskShowString(p.PublicCommit), PublicTree: optionalTaskShowString(p.PublicTree), PRURL: optionalTaskShowString(p.PRURL),
	}
	if p.Delivered != nil {
		code := readWorkflowCode(*p.Delivered)
		r.Delivered = &code
	}
	if p.Flow == "pull-request" {
		r.PRDraft = &p.PRDraft
	}
	if p.PROutcome != nil {
		r.PROutcome = &workflowReadPROutcome{State: string(p.PROutcome.State), ObservedAt: p.PROutcome.ObservedAt.UTC()}
	}
	return r
}

func readWorkflowNext(route workflow.TaskRunRoute) workflowReadNext {
	next := workflowReadNext{Action: string(route.Action), Advice: route.Advice, Attempt: positiveNumber(route.Attempt), Step: optionalTaskShowString(route.Step), PRURL: optionalTaskShowString(route.PRURL)}
	if r := route.Recovery; r != nil {
		next.Recovery = &workflowReadRecovery{Condition: string(r.Condition), Reason: r.Reason}
	}
	return next
}

func (r *workflowRead) fillDecisions(view workflow.View, reviews []taskstate.ReviewAttempt) error {
	var refs map[work.FindingRef]workflowReadFindingRef
	if len(view.Findings) > 0 || (view.Pending != nil && len(view.Pending.Findings) > 0) {
		refs = workflowFindingReferences(view.Workflow, reviews)
	}
	for _, target := range view.Findings {
		ref, ok := refs[target]
		if !ok {
			return fmt.Errorf("cannot resolve workflow repair finding reference for task %s", view.TaskID)
		}
		r.Findings = append(r.Findings, ref)
	}
	if p := view.Pending; p != nil {
		r.Pending = &workflowReadDecision{ID: workflowDecisionID(p.ID), Kind: string(p.ID.Kind), Responses: make([]string, 0, len(p.Actions)), Findings: []workflowReadDecisionFinding{}}
		for _, action := range p.Actions {
			r.Pending.Responses = append(r.Pending.Responses, string(action))
		}
		for _, finding := range p.Findings {
			ref, ok := refs[finding.Ref]
			if !ok {
				return fmt.Errorf("cannot resolve pending decision finding reference for task %s", view.TaskID)
			}
			r.Pending.Findings = append(r.Pending.Findings, workflowReadDecisionFinding{Ref: ref, Title: finding.Title})
		}
	}
	return nil
}

func workflowFindingReferences(number int, reviews []taskstate.ReviewAttempt) map[work.FindingRef]workflowReadFindingRef {
	refs := make(map[work.FindingRef]workflowReadFindingRef)
	for _, attempt := range reviews {
		if attempt.Address.Workflow+1 != number {
			continue
		}
		for _, entry := range reviewReadFindingEntries(attempt) {
			if address := entry.finding.Address; address != nil {
				ref := workflowReadFindingRef{reviewReadAttemptRef: reviewReadAttemptRef{Workflow: number, Attempt: attempt.Attempt}, Step: entry.step, Finding: positiveNumber(entry.id)}
				if entry.id == 0 {
					ref.ReportNumber = positiveNumber(address.Finding + 1)
				}
				refs[*address] = ref
			}
		}
	}
	return refs
}

// Compare this token only for equality. It binds the pending kind to its exact
// owning effort and observed version without publishing a response address.
func workflowDecisionID(id workflow.InteractionID) string {
	o := id.Owner
	input := fmt.Sprintf("%q/%q/%d/%d/%d/%d/%d/%q", o.RepositoryID, o.TaskID, o.Workflow, o.Phase, optionalPosition(o.Step), optionalPosition(o.BranchSync), id.Version, id.Kind)
	digest := sha256.Sum256([]byte(input))
	return hex.EncodeToString(digest[:])
}

func positiveNumber(number int) *int {
	if number <= 0 {
		return nil
	}
	return &number
}

func optionalPosition(index *int) int {
	if index == nil {
		return 0
	}
	return *index + 1
}
