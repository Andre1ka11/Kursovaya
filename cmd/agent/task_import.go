package main

import (
	"context"
	"log/slog"
	"time"

	"study-agent/internal/config"
	"study-agent/internal/extraction"
	"study-agent/internal/storage/postgres"
	"study-agent/internal/usecase"
)

func applyExtraction(ctx context.Context, cfg config.Config, store *postgres.Store, logger *slog.Logger) error {
	until := time.Now()
	scan := usecase.NewMessageExtraction(store, extraction.NewRules(cfg.Timezone, store))
	summary, err := scan.Apply(ctx, store, cfg.Chat.OwnerID, cfg.Chat.ID, until.Add(-cfg.Chat.InitialHistory), until)
	message := "extracted task import completed"
	if err != nil {
		message = "extracted task import interrupted"
	}
	logger.Info(message, "messages", summary.Messages, "candidates", summary.Candidates,
		"created", summary.Created, "linked", summary.Linked, "deadline_updated", summary.DeadlineUpdated,
		"repeated", summary.Repeated, "deleted_skipped", summary.Deleted)
	return err
}
