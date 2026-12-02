package schedule

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"study-agent/internal/usecase"
)

type Synchronizer interface {
	Sync(context.Context, ...int64) []usecase.ScheduleResult
}

type Worker struct {
	syncer Synchronizer
	owners []int64
	logger *slog.Logger
}

func NewWorker(syncer Synchronizer, owners []int64, logger *slog.Logger) *Worker {
	return &Worker{syncer: syncer, owners: slices.Clone(owners), logger: logger}
}

func (w *Worker) Run(ctx context.Context) error {
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			w.Refresh(ctx)
		}
	}
}

func (w *Worker) Refresh(ctx context.Context) {
	refresh, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for _, result := range w.syncer.Sync(refresh, w.owners...) {
		if ctx.Err() != nil {
			break
		}
		if result.Err != nil {
			w.logger.Warn("schedule sync failed", "source", result.Source, "reason", result.Err)
		} else {
			w.logger.Info("schedule synced", "source", result.Source, "lessons", result.Count)
		}
	}
}
