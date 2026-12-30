package work

import (
	"net/url"
	"strings"
	"time"
)

func (v *validator) publication(p *PublicationPhase) {
	if p == nil {
		v.check(false, "publication is required")
		return
	}
	v.prepared()
	if !v.historical {
		v.check(v.phase > 0, "publication requires a preceding review phase")
		if v.phase > 0 {
			_, prevReview := v.w.Phases[v.phase-1].(*ReviewPhase)
			v.check(prevReview, "publication must immediately follow review")
		}
	}
	reviewRef, review, err := v.w.PublicationReview(v.phase)
	v.check(err == nil && review != nil, "publication requires preceding review occurrence")
	if err != nil || review == nil {
		return
	}
	outcome, err := v.w.ReviewOutcome(reviewRef)
	v.check(err == nil && passed(outcome), "publication requires passed review: %v", err)
	v.check(v.w.Publication != nil, "publication content is required")
	v.check(review.Scope.Destination != nil, "publication requires review destination")
	code, err := v.w.Output(review.Scope.RevisionRef(reviewRef.Phase))
	v.check(err == nil && code != nil, "Git publication requires retained code output")
	v.publicationInput(p.Input)
	v.target(p.Target)
	v.publicationPackaging(p)
	v.privateHistoryRelease(p)
	v.directPublication(p)
	v.publicationDelivery(p)
}

func (v *validator) publicationInput(input CodeOutput) {
	v.code(input.CodeIdentity)
	v.check(strings.HasPrefix(input.RetainedRef, "refs/"), "publication input requires an owned retention ref")
}

func (v *validator) publicationPackaging(p *PublicationPhase) {
	if pkg := p.Packaging; pkg != nil {
		v.check(!pkg.StartedAt.IsZero() && strings.HasPrefix(pkg.Ref, "refs/orpheus/"), "publication packaging requires time and owned ref")
		if pkg.Public != nil {
			v.code(*pkg.Public)
		}
	}
	if p.PRCreationStartedAt != nil {
		_, pr := p.Target.(*PullRequestTarget)
		v.check(pr && p.Packaging != nil && p.Packaging.Public != nil && !p.PRCreationStartedAt.IsZero() && !p.PRCreationStartedAt.Before(p.Packaging.StartedAt), "PR creation intent requires recorded public output and ordered time")
	}
}

func (v *validator) privateHistoryRelease(p *PublicationPhase) {
	if p.PrivateRefsReleasedAt == nil {
		return
	}
	if _, pr := p.Target.(*PullRequestTarget); pr {
		d, ok := p.Delivery.(*PullRequestDelivery)
		v.check(ok && d != nil, "private history release requires observed PR delivery")
		if ok && d != nil {
			v.check(!p.PrivateRefsReleasedAt.Before(d.ObservedAt), "private history released before delivery")
		}
		return
	}
	v.check(p.Packaging != nil && p.Packaging.Public != nil, "private history release requires recorded public preparation")
	if p.Packaging != nil {
		v.check(!p.PrivateRefsReleasedAt.Before(p.Packaging.StartedAt), "private history release predates preparation")
	}
}

func (v *validator) directPublication(p *PublicationPhase) {
	if len(p.DirectSyncs) == 0 && len(p.Integrations) == 0 {
		return
	}
	_, direct := p.Target.(*DirectMergeTarget)
	v.check(direct, "direct checkpoints require direct target")
	if !v.historical {
		v.check(p.Packaging != nil && p.Packaging.Public != nil, "direct checkpoints require durable public preparation")
		v.check(p.PrivateRefsReleasedAt != nil, "direct sync requires private ref release")
	}
	for i := range p.DirectSyncs {
		v.step, v.sync = -1, i
		sync := &p.DirectSyncs[i]
		lastSync := i == len(p.DirectSyncs)-1
		activeSync := v.live && v.phase == len(v.w.Phases)-1 && lastSync && !sync.Settled()
		v.directSync(sync, p.PrivateRefsReleasedAt, activeSync)
		if !lastSync {
			v.check(sync.Settled(), "unfinished direct sync must be the last sync attempt")
		}
	}
	v.step, v.sync = -1, -1
	for i := range p.Integrations {
		integ := &p.Integrations[i]
		v.directIntegration(p, i, integ)
		if i < len(p.Integrations)-1 {
			v.check(integ.Recovery != nil, "prior integration attempt must be recovered before appending another")
		}
	}
	if !v.historical {
		if lastInteg := p.LatestIntegration(); lastInteg != nil && lastInteg.Recovery == nil {
			v.check(lastInteg.Sync == len(p.DirectSyncs)-1, "unrecovered or active integration must reference the latest direct sync")
		}
	}
}

func (v *validator) directSync(sync *DirectPublicationSync, releasedAt *time.Time, active bool) {
	v.check(!sync.StartedAt.IsZero(), "direct sync requires intent time")
	v.code(sync.Source)
	v.fixedDestination(&sync.Destination)
	if !v.historical && releasedAt != nil {
		v.check(!sync.StartedAt.Before(*releasedAt), "sync predates private ref release")
	}
	v.check(sync.Result == nil || sync.Recovery == nil, "direct sync cannot record both a result and recovery")
	if sync.Execution != nil {
		v.execution(sync.Execution, active)
	}
	if sync.Result != nil {
		v.code(*sync.Result)
		if sync.Execution != nil {
			v.check(successful(sync.Execution), "recorded sync output requires successful resolver exit")
		}
	}
	if sync.Recovery != nil {
		v.directRecovery(sync.Recovery, sync.StartedAt)
		if sync.Execution != nil {
			v.check(!running(sync.Execution), "recovered direct sync cannot have a running resolver")
		}
	}
}

func (v *validator) directIntegration(p *PublicationPhase, index int, integ *DirectIntegration) {
	v.check(!integ.StartedAt.IsZero(), "integration requires intent time")
	var sync *DirectPublicationSync
	// Historical format-2/3 continuation phases referenced a sync from an earlier phase (Sync == -1).
	if !v.historical || integ.Sync != -1 {
		v.check(integ.Sync >= 0 && integ.Sync < len(p.DirectSyncs), "integration requires a valid direct sync index")
		if integ.Sync >= 0 && integ.Sync < len(p.DirectSyncs) {
			sync = &p.DirectSyncs[integ.Sync]
			v.check(sync.Result != nil, "integration requires recorded synchronized source")
			v.check(!integ.StartedAt.Before(sync.StartedAt), "integration predates its direct sync")
		}
		if index > 0 {
			v.check(integ.Sync > p.Integrations[index-1].Sync, "new integration requires a newer direct sync")
		}
	}
	if integ.Result != nil {
		v.code(*integ.Result)
		if sync != nil && sync.Result != nil {
			v.check(integ.Result.Tree == sync.Result.Tree, "integration preserves sync result tree")
		}
	}
	if integ.InvalidatedAt != nil {
		v.check(!integ.InvalidatedAt.IsZero() && !integ.InvalidatedAt.Before(integ.StartedAt), "integration invalidation requires time after start")
	}
	if integ.Recovery != nil {
		v.check(integ.Result == nil || integ.InvalidatedAt != nil, "integration recovery requires an unrecorded or invalidated integration")
		v.directRecovery(integ.Recovery, integ.StartedAt)
		if integ.InvalidatedAt != nil {
			v.check(!integ.Recovery.At.Before(*integ.InvalidatedAt), "integration recovery predates invalidation")
		}
	}
}

func (v *validator) directRecovery(rec *DirectRecovery, startedAt time.Time) {
	v.check(!rec.At.IsZero() && !rec.At.Before(startedAt), "direct recovery requires time after start")
	v.check(rec.Kind == DirectRecoveryRestored || rec.Kind == DirectRecoveryManualRepair, "direct recovery requires a known kind")
	v.code(rec.Result)
}

func (v *validator) target(target PublicationTarget) {
	switch target := target.(type) {
	case *PullRequestTarget:
		if target == nil {
			v.check(false, "publication target is nil")
			return
		}
	case *DirectMergeTarget:
		v.check(target != nil, "publication target is nil")
	default:
		v.check(false, "publication target is required")
	}
}

func (v *validator) unmergedPR(pr PullRequestRef) {
	for i, phase := range v.w.Phases[:v.phase] {
		p, ok := phase.(*FinalizationPhase)
		if !ok || p == nil {
			continue
		}
		prerequisite, err := v.w.FinalizationContext(i)
		v.check(err != nil || prerequisite.PullRequest != pr, "merged PR requires reconciliation before further external review")
	}
}

func (v *validator) pullRequest(pr PullRequestRef) {
	parsed, err := url.Parse(pr.URL)
	v.check(err == nil && parsed.Host != "" && (parsed.Scheme == "https" || parsed.Scheme == "http"), "PR requires native HTTP(S) URL")
}

func (v *validator) delivery(target PublicationTarget, delivery Delivery) {
	switch delivery := delivery.(type) {
	case *PullRequestDelivery:
		if delivery == nil {
			v.check(false, "delivery is nil")
			return
		}
		planned, ok := target.(*PullRequestTarget)
		v.check(ok && planned != nil, "PR delivery disagrees with planned flow")
		v.pullRequest(delivery.PullRequest)
		v.check(!delivery.ObservedAt.IsZero(), "remote delivery requires observation time")
	case *DirectDelivery:
		if delivery == nil {
			v.check(false, "delivery is nil")
			return
		}
		planned, ok := target.(*DirectMergeTarget)
		v.check(ok && planned != nil, "direct delivery disagrees with planned flow")
		v.check(!delivery.ObservedAt.IsZero(), "destination push requires observation time")
	default:
		v.check(false, "invalid delivery alternative")
	}
}

func (v *validator) publicationDelivery(p *PublicationPhase) {
	if p.Delivery == nil {
		return
	}
	v.delivery(p.Target, p.Delivery)
	switch p.Delivery.(type) {
	case *PullRequestDelivery:
		if p.Packaging != nil {
			v.check(p.Packaging.Public != nil, "packaged PR delivery requires recorded public output")
		}
	case *DirectDelivery:
		integ := p.ActiveIntegration()
		v.check(integ != nil, "direct delivery requires recorded active integration")
		if sync := p.LatestSync(); sync != nil {
			v.check(sync.Settled(), "direct delivery requires settled direct sync")
		}
	}
}
