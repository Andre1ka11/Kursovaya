package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"time"

	"study-agent/internal/config"
	"study-agent/internal/extraction"
	"study-agent/internal/storage/postgres"
	"study-agent/internal/usecase"
)

func previewExtraction(ctx context.Context, cfg config.Config, store *postgres.Store, output io.Writer, logger *slog.Logger) error {
	if cfg.Chat.ID == 0 || cfg.Chat.OwnerID <= 0 {
		return errors.New("set AGENT_CHAT_ID and configure the chat owner for -extract")
	}
	rules := extraction.NewRules(cfg.Timezone, store)
	preview := usecase.NewMessageExtraction(store, rules)
	encoder := json.NewEncoder(output)
	until := time.Now()
	from := until.Add(-cfg.Chat.InitialHistory)
	summary, err := preview.Preview(ctx, cfg.Chat.OwnerID, cfg.Chat.ID, from, until, func(result usecase.MessageCandidates) error {
		result.SentAt = result.SentAt.In(cfg.Timezone)
		return encoder.Encode(result)
	})
	if err != nil {
		return err
	}
	logger.Info("extraction preview completed", "messages", summary.Messages, "candidates", summary.Candidates)
	return nil
}
