package externalreview

import "github.com/hea3ven/orpheus/internal/workflow/progress"

func (s *Service) reporter() progress.Reporter {
	return progress.OrNop(s.Reporter)
}

func (s *Service) resolverRecoveryAdvice(rollbackErr error) progress.Field {
	if rollbackErr != nil {
		return progress.Fieldf("Next", "inspect `orpheus task show workflow %s` before retrying `orpheus task run %s`", s.Task.ID, s.Task.ID)
	}
	return progress.Fieldf("Retry with", "orpheus task run %s", s.Task.ID)
}
