package reminder

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"study-agent/internal/config"
	"study-agent/internal/domain"
)

func TestQuietHours(t *testing.T) {
	zone, _ := time.LoadLocation("Europe/Moscow")
	for _, tc := range []struct {
		at         string
		start, end int
		until      string
	}{
		{"2026-11-18T22:59:00+03:00", 23 * 60, 8 * 60, ""},
		{"2026-11-18T23:00:00+03:00", 23 * 60, 8 * 60, "2026-11-19T08:00:00+03:00"},
		{"2026-11-19T07:59:00+03:00", 23 * 60, 8 * 60, "2026-11-19T08:00:00+03:00"},
		{"2026-11-19T08:00:00+03:00", 23 * 60, 8 * 60, ""},
		{"2026-11-19T13:00:00+03:00", 12 * 60, 14 * 60, "2026-11-19T14:00:00+03:00"},
		{"2026-11-19T01:00:00+03:00", 0, 0, ""},
	} {
		now, _ := time.Parse(time.RFC3339, tc.at)
		until, quiet := QuietUntil(now, zone, tc.start, tc.end)
		if quiet != (tc.until != "") || (quiet && until.Format(time.RFC3339) != tc.until) {
			t.Fatalf("quiet window incorrect at %s: %s", tc.at, until)
		}
	}
	// A local quiet window crossing a DST change uses the next calendar morning.
	berlin, _ := time.LoadLocation("Europe/Berlin")
	now := time.Date(2026, 10, 24, 23, 30, 0, 0, berlin)
	until, quiet := QuietUntil(now, berlin, 23*60, 8*60)
	if !quiet || until.Hour() != 8 || until.Day() != 25 || until.Sub(now) != 9*time.Hour+30*time.Minute {
		t.Fatalf("DST handling failed: %s", until)
	}
}

func TestRetryPolicy(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		err     error
		attempt int
		outcome string
		delay   time.Duration
	}{
		{nil, 1, "sent", 0},
		{&domain.DeliveryError{Code: "network"}, 1, "retry", time.Minute},
		{&domain.DeliveryError{Code: "network"}, 3, "retry", 4 * time.Minute},
		{&domain.DeliveryError{Code: "rate_limit", RetryAfter: 10 * time.Minute}, 1, "retry", 10 * time.Minute},
		{&domain.DeliveryError{Code: "forbidden", Permanent: true}, 1, "failed", 0},
		{errors.New("failure"), 5, "failed", 0},
		{context.Canceled, 2, "interrupted", 15 * time.Second},
	} {
		r := deliveryResult(tc.err, tc.attempt, now)
		if r.Outcome != tc.outcome || (tc.delay > 0 && (r.RetryAt == nil || r.RetryAt.Sub(now) != tc.delay)) {
			t.Fatalf("incorrect retry result: %+v", r)
		}
	}
}

type queueRepo struct {
	deliveries []domain.ReminderDelivery
	claimCalls int
	results    []domain.DeliveryResult
	active     bool
	reconciled bool
}

func (q *queueRepo) ReconcileReminders(context.Context, time.Time, []int64) error {
	q.reconciled = true
	return nil
}
func (q *queueRepo) ClaimReminder(context.Context, time.Time, []int64) (domain.ReminderDelivery, error) {
	q.claimCalls++
	if len(q.deliveries) == 0 {
		return domain.ReminderDelivery{}, domain.ErrNotFound
	}
	d := q.deliveries[0]
	q.deliveries = q.deliveries[1:]
	return d, nil
}
func (q *queueRepo) ReminderActive(context.Context, domain.ReminderDelivery, time.Time) (bool, error) {
	return q.active, nil
}
func (q *queueRepo) FinishReminder(ctx context.Context, _ domain.ReminderDelivery, r domain.DeliveryResult, _ time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q.results = append(q.results, r)
	return nil
}

type blockingSender struct{ started chan struct{} }

func (s *blockingSender) SendReminder(ctx context.Context, _ domain.ReminderDelivery, _ *time.Location) error {
	close(s.started)
	<-ctx.Done()
	return ctx.Err()
}

func TestShutdownCancelsDeliveryAndPersistsInterruptedAttempt(t *testing.T) {
	q := &queueRepo{active: true, deliveries: []domain.ReminderDelivery{{Reminder: domain.Reminder{ID: 1, OwnerID: 42, Attempts: 1}}}}
	s := &blockingSender{started: make(chan struct{})}
	w := New(q, s, config.Reminders{PollInterval: time.Hour}, time.UTC, []int64{42}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	select {
	case <-s.started:
	case <-time.After(3 * time.Second):
		t.Fatal("delivery did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("scheduler did not stop")
	}
	if len(q.results) != 1 || q.results[0].Outcome != "interrupted" || q.results[0].RetryAt == nil {
		t.Fatal("canceled attempt was not persisted for retry")
	}
}
func (q *queueRepo) DeferReminder(context.Context, domain.ReminderDelivery, time.Time, time.Time) error {
	return nil
}

type fakeSender struct {
	calls int
	err   error
}

func (s *fakeSender) SendReminder(context.Context, domain.ReminderDelivery, *time.Location) error {
	s.calls++
	return s.err
}

func TestTickSuppressesQuietHoursAndCanceledWork(t *testing.T) {
	now := time.Date(2026, 11, 18, 23, 30, 0, 0, time.UTC)
	q := &queueRepo{active: true, deliveries: []domain.ReminderDelivery{{Reminder: domain.Reminder{ID: 1, OwnerID: 42, Attempts: 1}}}}
	s := &fakeSender{}
	w := New(q, s, config.Reminders{PollInterval: time.Second, QuietStart: 23 * 60, QuietEnd: 8 * 60}, time.UTC, []int64{42}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.now = func() time.Time { return now }
	if err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !q.reconciled || q.claimCalls != 0 || s.calls != 0 {
		t.Fatal("quiet hours claimed or sent a reminder")
	}
	now = now.Add(9 * time.Hour)
	q.active = false
	if err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.calls != 0 || len(q.results) != 1 || q.results[0].Outcome != "canceled" {
		t.Fatal("canceled work was sent")
	}
}
