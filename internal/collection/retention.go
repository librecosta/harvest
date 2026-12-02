package collection

import (
	"context"
	"time"
)

func (s *Service) Prune(ctx context.Context, workCutoff, runCutoff time.Time) (int, error) {
	expired, err := s.q.PruneCollectionRequests(ctx)
	if err != nil {
		return 0, err
	}
	work, err := s.q.PruneFinishedCollectionWork(ctx, workCutoff)
	if err != nil {
		return 0, err
	}
	sources, err := s.q.PruneFinishedCollectionSources(ctx, runCutoff)
	if err != nil {
		return int(work), err
	}
	runs, err := s.q.PruneFinishedCollectionRuns(ctx, runCutoff)
	return int(expired + work + sources + runs), err
}
