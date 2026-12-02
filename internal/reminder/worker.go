// Package reminder delivers durable notifications without depending on Telegram's SDK.
package reminder

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"study-agent/internal/domain"
)

type Repository interface {
	ReconcileReminders(context.Context, time.Time, []int64) error
	ClaimReminder(context.Context, time.Time, []int64) (domain.ReminderDelivery, error)
	ReminderActive(context.Context, domain.ReminderDelivery, time.Time) (bool, error)
	FinishReminder(context.Context, domain.ReminderDelivery, domain.DeliveryResult, time.Time) error
	DeferReminder(context.Context, domain.ReminderDelivery, time.Time, time.Time) error
}

type Sender interface {
	SendReminder(context.Context, domain.ReminderDelivery, *time.Location) error
}

type Options struct {
	PollInterval         time.Duration
	QuietStart, QuietEnd int
}

type Worker struct {
	repo    Repository
	sender  Sender
	options Options
	zone    *time.Location
	owners  []int64
	logger  *slog.Logger
	now     func() time.Time
}

func New(repo Repository, sender Sender, options Options, zone *time.Location, owners []int64, logger *slog.Logger) *Worker {
	return &Worker{repo: repo, sender: sender, options: options, zone: zone, owners: append([]int64(nil), owners...), logger: logger, now: time.Now}
}

func (w *Worker) Run(ctx context.Context) error {
	if w.options.PollInterval <= 0 || w.zone == nil || len(w.owners) == 0 {
		return errors.New("invalid reminder worker configuration")
	}
	w.logger.Info("reminder scheduler started", "poll_interval", w.options.PollInterval, "timezone", w.zone.String(), "quiet_hours_enabled", w.options.QuietStart != w.options.QuietEnd)
	defer w.logger.Info("reminder scheduler stopped")
	ticker := time.NewTicker(w.options.PollInterval)
	defer ticker.Stop()
	for {
		if err := w.Tick(ctx); err != nil && ctx.Err() == nil {
			w.logger.Warn("reminder tick failed", "category", "storage")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// Tick drains a bounded batch so shutdown and new schedules are checked regularly.
func (w *Worker) Tick(ctx context.Context) error {
	if err := w.repo.ReconcileReminders(ctx, w.now(), w.owners); err != nil {
		return err
	}
	for range 20 {
		now := w.now()
		if _, quiet := QuietUntil(now, w.zone, w.options.QuietStart, w.options.QuietEnd); quiet {
			return nil
		}
		d, err := w.repo.ClaimReminder(ctx, now, w.owners)
		if errors.Is(err, domain.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := w.deliver(ctx, d); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}

func (w *Worker) deliver(ctx context.Context, d domain.ReminderDelivery) error {
	now := w.now()
	active, err := w.repo.ReminderActive(ctx, d, now)
	if err != nil {
		return err
	}
	result := domain.DeliveryResult{Outcome: "canceled"}
	if active {
		if until, quiet := QuietUntil(now, w.zone, w.options.QuietStart, w.options.QuietEnd); quiet {
			return w.repo.DeferReminder(ctx, d, until, now)
		}
		if d.Reminder.Attempts > 5 {
			result = domain.DeliveryResult{Outcome: "failed", ErrorCode: "attempt_limit"}
		} else {
			sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err = w.sender.SendReminder(sendCtx, d, w.zone)
			cancel()
			result = deliveryResult(err, d.Reminder.Attempts, w.now())
		}
	}
	// Persist a canceled in-flight request even when the application's signal context is done.
	finishCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := w.repo.FinishReminder(finishCtx, d, result, w.now()); err != nil {
		return err
	}
	w.logger.Info("reminder processed", "reminder_id", d.Reminder.ID, "user_id", d.Reminder.OwnerID,
		"attempt", d.Reminder.Attempts, "outcome", result.Outcome, "category", result.ErrorCode)
	return nil
}

func deliveryResult(err error, attempt int, now time.Time) domain.DeliveryResult {
	if err == nil {
		return domain.DeliveryResult{Outcome: "sent"}
	}
	code := "request_error"
	permanent := false
	delay := time.Minute
	var failure *domain.DeliveryError
	if errors.As(err, &failure) {
		code = failure.Code
		permanent = failure.Permanent
		if failure.RetryAfter > delay {
			delay = failure.RetryAfter
		}
	}
	if errors.Is(err, context.Canceled) {
		at := now.Add(15 * time.Second)
		return domain.DeliveryResult{Outcome: "interrupted", ErrorCode: "shutdown", RetryAt: &at}
	}
	if permanent || attempt >= 5 {
		return domain.DeliveryResult{Outcome: "failed", ErrorCode: code}
	}
	backoff := time.Minute * time.Duration(1<<min(attempt-1, 4))
	if backoff > 15*time.Minute {
		backoff = 15 * time.Minute
	}
	if delay < backoff {
		delay = backoff
	}
	at := now.Add(delay)
	return domain.DeliveryResult{Outcome: "retry", ErrorCode: code, RetryAt: &at}
}

// QuietUntil uses local calendar dates, including windows spanning midnight.
func QuietUntil(now time.Time, zone *time.Location, start, end int) (time.Time, bool) {
	if start == end {
		return time.Time{}, false
	}
	local := now.In(zone)
	minute := local.Hour()*60 + local.Minute()
	quiet := false
	day := 0
	if start < end {
		quiet = minute >= start && minute < end
	} else {
		quiet = minute >= start || minute < end
		if minute >= start {
			day = 1
		}
	}
	if !quiet {
		return time.Time{}, false
	}
	date := local.AddDate(0, 0, day)
	return time.Date(date.Year(), date.Month(), date.Day(), end/60, end%60, 0, 0, zone), true
}
