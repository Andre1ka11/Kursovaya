package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"study-agent/internal/config"
	"study-agent/internal/storage/postgres"
	"study-agent/internal/telegram/chat"
	"study-agent/internal/usecase"
)

func backfillChat(ctx context.Context, cfg config.Config, store *postgres.Store, logger *slog.Logger) error {
	if cfg.Chat.ID == 0 || cfg.Chat.OwnerID <= 0 {
		return errors.New("set AGENT_CHAT_ID and configure the chat owner for -chat-backfill")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	syncer := usecase.NewChatSync(store, cfg.Chat.OwnerID, cfg.Chat.ID, cfg.Chat.InitialHistory)
	count, err := chat.Backfill(ctx, cfg.Chat, syncer, store.SaveMessages)
	if err != nil {
		return err
	}
	logger.Info("chat history backfill completed", "messages", count)
	return nil
}
