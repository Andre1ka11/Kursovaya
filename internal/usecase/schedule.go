package usecase

import (
	"context"
	"errors"
	"slices"
	"time"

	"study-agent/internal/domain"
)

const (
	ScheduleHorizonDays = 90
	MaxScheduleLessons  = 4000
)

type LessonRepository interface {
	ReplaceLessons(context.Context, int64, string, time.Time, []domain.Lesson) error
}

type ScheduleSource struct {
	Name    string
	OwnerID int64 // Zero makes the source available to all configured owners.
	Load    func(context.Context, time.Time, time.Time) ([]domain.Lesson, error)
}

type ScheduleResult struct {
	Source string
	Count  int
	Err    error
}

type Schedule struct {
	store   LessonRepository
	sources []ScheduleSource
	zone    *time.Location
	gate    chan struct{}
}

func NewSchedule(store LessonRepository, sources []ScheduleSource, zone *time.Location) *Schedule {
	return &Schedule{store: store, sources: slices.Clone(sources), zone: zone, gate: make(chan struct{}, 1)}
}

// Sync serializes manual and background refreshes so an older import cannot replace a newer one.
func (s *Schedule) Sync(ctx context.Context, owners ...int64) []ScheduleResult {
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	case <-ctx.Done():
		return []ScheduleResult{{Err: ctx.Err()}}
	}
	now := time.Now().In(s.zone)
	from := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.zone)
	before := from.AddDate(0, 0, ScheduleHorizonDays)
	results := make([]ScheduleResult, 0, len(s.sources))
	for _, src := range s.sources {
		recipients := owners
		if src.OwnerID != 0 {
			if !slices.Contains(owners, src.OwnerID) {
				continue
			}
			recipients = []int64{src.OwnerID}
		}
		items, err := src.Load(ctx, from, before)
		if err == nil && len(items) > MaxScheduleLessons {
			err = errors.New("слишком много занятий в календаре")
		}
		result := ScheduleResult{Source: src.Name, Err: err}
		if err == nil {
			for _, owner := range recipients {
				if err := s.store.ReplaceLessons(ctx, owner, src.Name, from, items); err != nil {
					result.Err = errors.New("не удалось сохранить занятия в БД")
				}
			}
			result.Count = len(items)
		}
		results = append(results, result)
	}
	return results
}
