package collection

import (
	"context"
	"time"
)

func (s *Service) Prune(ctx context.Context, workCutoff, runCutoff time.Time) (int, error) {
	work, err := s.q.PruneFinishedCollectionWork(ctx, workCutoff)
	if err != nil {
		return 0, err
	}
	sources, err := s.q.PruneFinishedCollectionSources(ctx, runCutoff)
	if err != nil {
		return int(work), err
	}
	runs, err := s.q.PruneFinishedCollectionRuns(ctx, runCutoff)
	return int(work + sources + runs), err
}
