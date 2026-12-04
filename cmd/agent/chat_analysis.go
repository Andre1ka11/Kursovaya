package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"study-agent/internal/config"
	"study-agent/internal/domain"
	"study-agent/internal/extraction"
	"study-agent/internal/ollama"
	"study-agent/internal/storage/postgres"
	"study-agent/internal/usecase"
)

type chatAnalysisWorker struct {
	analysis *usecase.ChatAnalysis
	cfg      config.Chat
	logger   *slog.Logger
}

func newChatAnalysisWorker(cfg config.Config, store *postgres.Store, logger *slog.Logger) (*chatAnalysisWorker, error) {
	rules := extraction.NewRules(cfg.Timezone, store)
	model, err := ollama.New("http://127.0.0.1:11434", cfg.Ollama.Model, cfg.Ollama.Timeout, rules)
	if err != nil {
		return nil, err
	}
	return &chatAnalysisWorker{analysis: usecase.NewChatAnalysis(store, model, rules), cfg: cfg.Chat,
		logger: logger.With("engine", "ollama", "model", cfg.Ollama.Model)}, nil
}

func (w *chatAnalysisWorker) Run(ctx context.Context) error {
	w.logger.Info("chat analysis started")
	defer w.logger.Info("chat analysis stopped")
	ticker := time.NewTicker(w.cfg.PollInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		_, err := w.drain(ctx, time.Now())
		if err != nil && ctx.Err() == nil {
			w.logger.Warn("chat analysis will retry", "error", err)
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	return nil
}

func (w *chatAnalysisWorker) drain(ctx context.Context, until time.Time) (int, error) {
	total := 0
	from := until.Add(-w.cfg.InitialHistory)
	for ctx.Err() == nil {
		started := time.Now()
		summary, err := w.analysis.Next(ctx, w.cfg.OwnerID, w.cfg.ID, from, until)
		if errors.Is(err, domain.ErrConflict) {
			continue
		}
		if err != nil || summary.Messages == 0 {
			return total, err
		}
		total += summary.Messages
		w.logger.Info("chat analysis batch saved", "messages", summary.Messages, "candidates", summary.Candidates,
			"created", summary.Created, "linked", summary.Linked, "deadline_updated", summary.DeadlineUpdated,
			"repeated", summary.Repeated, "deleted_skipped", summary.Deleted, "rules_fallbacks", summary.RuleFallbacks, "duration_ms", time.Since(started).Milliseconds())
	}
	return total, ctx.Err()
}

func applyModelExtraction(ctx context.Context, cfg config.Config, store *postgres.Store, logger *slog.Logger) error {
	worker, err := newChatAnalysisWorker(cfg, store, logger)
	if err != nil {
		return err
	}
	total, err := worker.drain(ctx, time.Now())
	if err == nil {
		worker.logger.Info("chat analysis completed", "messages", total)
	}
	return err
}
