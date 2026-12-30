package finalization

import (
	"strings"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

func (s *Service) reporter() progress.Reporter {
	return progress.OrNop(s.Reporter)
}

func (s *Service) reportContext(current work.State) error {
	if s.LiveHandoff || s.contextReported {
		return nil
	}
	fields := finalizationContextFields(current)
	if len(fields) > 0 {
		if err := s.reporter().Context(fields...); err != nil {
			return err
		}
	}
	s.contextReported = true
	return nil
}

func finalizationContextFields(current work.State) []progress.Field {
	if len(current.Workflows) == 0 {
		return nil
	}
	w := &current.Workflows[len(current.Workflows)-1]
	switch last := w.LastPhase().(type) {
	case *work.FinalizationPhase:
		if last.Closure != nil {
			return []progress.Field{progress.Fieldf("", "Task already closed")}
		}
		prerequisite, err := w.FinalizationContext(len(w.Phases) - 1)
		if err != nil {
			return nil
		}
		if prerequisite.Outcome != nil && prerequisite.PullRequest.URL != "" {
			return []progress.Field{progress.Fieldf("Merged PR", "%s", prerequisite.PullRequest.URL)}
		}
		if pub, ok := w.Phases[prerequisite.Publication.Phase].(*work.PublicationPhase); ok && pub != nil {
			return directDeliveryContextFields(w, pub)
		}
		return nil
	case *work.PublicationPhase:
		if _, direct := last.Delivery.(*work.DirectDelivery); direct {
			return directDeliveryContextFields(w, last)
		}
		return nil
	default:
		return nil
	}
}

func directDeliveryContextFields(w *work.Workflow, pub *work.PublicationPhase) []progress.Field {
	var dest string
	if sync := pub.LatestSync(); sync != nil {
		dest = destinationLabel(sync.Destination)
	} else if fixed := w.FixedDestination(); fixed != nil {
		dest = destinationLabel(*fixed)
	}
	commit := ""
	if integ := pub.ActiveIntegration(); integ != nil && integ.Result != nil {
		commit = strings.TrimSpace(integ.Result.Commit)
	}
	switch {
	case dest != "" && commit != "":
		return []progress.Field{progress.Fieldf("Delivered", "%s (%.7s)", dest, commit)}
	case dest != "":
		return []progress.Field{progress.Fieldf("Delivered", "%s", dest)}
	case commit != "":
		return []progress.Field{progress.Fieldf("Delivered", "%.7s", commit)}
	default:
		return nil
	}
}

func destinationLabel(dest work.Destination) string {
	branch := strings.TrimSpace(dest.Branch)
	remote := strings.TrimSpace(dest.Remote)
	if remote != "" && branch != "" {
		return remote + "/" + branch
	}
	return branch
}

func (s *Service) retryField() progress.Field {
	return progress.Fieldf("Retry with", "orpheus task run %s", s.Task.ID)
}

func (s *Service) reportTaskClosed(closedNow bool) {
	if closedNow {
		s.reporter().Outcome(progress.Success("Closed task"))
		return
	}
	s.reporter().Outcome(progress.Success("Confirmed task closed"))
}

func (s *Service) reportTaskClosureSaveFailure(closedNow bool) {
	if closedNow {
		s.reporter().Outcome(progress.Warning("Closed task · closure not saved").WithDetails(s.retryField()))
		return
	}
	s.reporter().Outcome(progress.Warning("Confirmed task closed · closure not saved").WithDetails(s.retryField()))
}

func (s *Service) reportWorktreeCleanup(cleanup *WorktreeCleanupResult, fallbackDir string, saveErr error) {
	if cleanup == nil {
		return
	}
	worktree := strings.TrimSpace(cleanup.Worktree)
	if worktree == "" {
		worktree = strings.TrimSpace(fallbackDir)
	}
	switch cleanup.Outcome {
	case WorktreeCleanupRemoved:
		if saveErr == nil {
			s.reporter().Outcome(progress.Success("Removed worktree %s", worktree))
			return
		}
		s.reporter().Outcome(progress.Warning("Removed worktree %s · cleanup history not saved", worktree).WithDetails(
			progress.Fieldf("Reason", "%s", saveErr.Error()),
			s.retryField(),
		))
	case WorktreeCleanupAlreadyAbsent:
		if saveErr == nil {
			s.reporter().Outcome(progress.Success("Confirmed worktree absent"))
			return
		}
		s.reporter().Outcome(progress.Warning("Confirmed worktree absent · cleanup history not saved").WithDetails(
			progress.Fieldf("Reason", "%s", saveErr.Error()),
			s.retryField(),
		))
	case WorktreeCleanupUnsafe, WorktreeCleanupFailed:
		reason := strings.TrimSpace(cleanup.Reason)
		if saveErr != nil {
			reason = joinCleanupReason(reason, "could not record local cleanup history: "+saveErr.Error())
		}
		if reason == "" {
			reason = "worktree cleanup needs attention"
		}
		s.reporter().Outcome(progress.Warning("Retained worktree %s", worktree).WithDetails(
			progress.Fieldf("Reason", "%s", reason),
			s.retryField(),
		))
	}
}
