package chat

import (
	"context"
	"os"

	"study-agent/internal/config"
	"study-agent/internal/domain"
	"study-agent/internal/usecase"
)

func Backfill(ctx context.Context, cfg config.Chat, syncer *usecase.ChatSync, save func(context.Context, []domain.Message) error) (int, error) {
	if err := cfg.ValidateLogin(); err != nil {
		return 0, err
	}
	if _, err := os.Stat(cfg.SessionFile); err != nil {
		return 0, errUnauthorized
	}
	client := newClient(cfg)
	var count int
	err := client.Run(ctx, func(ctx context.Context) error {
		source, err := authorizedHistory(ctx, client, cfg)
		if err != nil {
			return err
		}
		count, err = syncer.Backfill(ctx, source, save)
		return err
	})
	return count, err
}
