package chat

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tgerr"

	"study-agent/internal/config"
	"study-agent/internal/usecase"
)

type Worker struct {
	cfg    config.Chat
	syncer *usecase.ChatSync
	logger *slog.Logger
}

func NewWorker(cfg config.Chat, syncer *usecase.ChatSync, logger *slog.Logger) *Worker {
	return &Worker{cfg: cfg, syncer: syncer, logger: logger}
}

func (w *Worker) Run(ctx context.Context) error {
	if _, err := os.Stat(w.cfg.SessionFile); err != nil {
		return errUnauthorized
	}
	for ctx.Err() == nil {
		client := newClient(w.cfg)
		err := client.Run(ctx, func(ctx context.Context) error { return w.connected(ctx, client) })
		if ctx.Err() != nil {
			break
		}
		if errors.Is(err, errUnauthorized) || errors.Is(err, errWrongAccount) || errors.Is(err, errGroupUnavailable) {
			return err
		}
		delay := retryDelay(err, w.cfg.PollInterval)
		w.logger.Warn("telegram chat disconnected", "retry_in", delay)
		wait(ctx, delay)
	}
	return nil
}

func (w *Worker) connected(ctx context.Context, client *telegram.Client) error {
	setupCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	status, err := client.Auth().Status(setupCtx)
	if err != nil {
		return err
	}
	if !status.Authorized {
		return errUnauthorized
	}
	if status.User == nil || status.User.Bot || status.User.ID != w.cfg.OwnerID {
		return errWrongAccount
	}
	peer, err := findGroup(setupCtx, client.API(), w.cfg.ID)
	if err != nil {
		return err
	}
	cancel()

	source := history{api: client.API(), peer: peer}
	w.logger.Info("telegram chat import started", "chat_id", w.cfg.ID, "poll_interval", w.cfg.PollInterval)
	defer w.logger.Info("telegram chat import stopped")
	for ctx.Err() == nil {
		pollCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		count, err := w.syncer.Sync(pollCtx, source)
		cancel()
		if ctx.Err() != nil {
			break
		}
		if tgerr.Is(err, "AUTH_KEY_UNREGISTERED", "SESSION_REVOKED", "AUTH_KEY_INVALID") {
			return errUnauthorized
		}
		if tgerr.Is(err, "CHANNEL_PRIVATE", "CHAT_ID_INVALID", "CHANNEL_INVALID") {
			return errGroupUnavailable
		}
		if count > 0 {
			w.logger.Info("telegram chat messages saved", "chat_id", w.cfg.ID, "count", count)
		}
		delay := retryDelay(err, w.cfg.PollInterval)
		if err != nil {
			w.logger.Warn("telegram chat sync failed", "chat_id", w.cfg.ID, "retry_in", delay)
		}
		wait(ctx, delay)
	}
	return nil
}

func retryDelay(err error, fallback time.Duration) time.Duration {
	if delay, ok := tgerr.AsFloodWait(err); ok {
		return max(fallback, delay)
	}
	return fallback
}

func wait(ctx context.Context, delay time.Duration) {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
