package usecase

import (
	"context"

	"study-agent/internal/domain"
)

type FallbackExtractor struct {
	primary   Extractor
	fallback  Extractor
	onFailure func(error)
}

func NewFallbackExtractor(primary, fallback Extractor, onFailure func(error)) *FallbackExtractor {
	return &FallbackExtractor{primary: primary, fallback: fallback, onFailure: onFailure}
}

func (s *FallbackExtractor) Extract(ctx context.Context, input domain.ExtractionInput) ([]domain.TaskCandidate, error) {
	tasks, err := s.primary.Extract(ctx, input)
	if err == nil {
		return tasks, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if s.onFailure != nil {
		s.onFailure(err)
	}
	return s.fallback.Extract(ctx, input)
}
