package main

import (
	"log/slog"

	"study-agent/internal/config"
	"study-agent/internal/telegram/chat"
	"study-agent/internal/usecase"
)

func newChatWorker(cfg config.Chat, repo usecase.ChatRepository, logger *slog.Logger) *chat.Worker {
	syncer := usecase.NewChatSync(repo, cfg.OwnerID, cfg.ID, cfg.InitialHistory)
	return chat.NewWorker(cfg, syncer, logger)
}
