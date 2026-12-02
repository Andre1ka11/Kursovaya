package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"study-agent/internal/config"
	"study-agent/internal/domain"
	"study-agent/internal/reminder"
	"study-agent/internal/telegram/dialog"
	"study-agent/internal/usecase"
)

type countingSender struct {
	calls atomic.Int32
	err   error
}

func (s *countingSender) SendReminder(context.Context, domain.ReminderDelivery, *time.Location) error {
	s.calls.Add(1)
	return s.err
}

func TestReminderIntegration(t *testing.T) {
	if os.Getenv("AGENT_TEST_DATABASE") != "true" {
		t.Skip("set AGENT_TEST_DATABASE=true")
	}
	cfg, err := config.Load("../../../configs/agent.yaml", "../../../.env")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	s := openTestStore(t, ctx, cfg.Database)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	fixture := func(t *testing.T) int64 {
		t.Helper()
		owner := time.Now().UnixNano()
		t.Cleanup(func() {
			clean, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for _, table := range []string{"tasks", "lessons"} {
				if _, err := s.db.Exec(clean, "DELETE FROM study_agent."+table+" WHERE owner_id=$1", owner); err != nil {
					t.Error(dbError(err))
				}
			}
		})
		return owner
	}
	makeTask := func(t *testing.T, owner int64, due time.Time) domain.Task {
		t.Helper()
		task, err := s.CreateTask(ctx, domain.Task{OwnerID: owner, Title: "Reminder test", DueAt: &due})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	reconcile := func(t *testing.T, owner int64, at time.Time) {
		t.Helper()
		if err := s.ReconcileReminders(ctx, at, []int64{owner}); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(t *testing.T, owner int64, at time.Time) domain.ReminderDelivery {
		t.Helper()
		d, err := s.ClaimReminder(ctx, at, []int64{owner})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	finish := func(t *testing.T, d domain.ReminderDelivery, outcome string, at time.Time) {
		t.Helper()
		if err := s.FinishReminder(ctx, d, domain.DeliveryResult{Outcome: outcome}, at); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("SchedulesAndSnoozeAreIdempotent", func(t *testing.T) {
		owner := fixture(t)
		due := now.Add(30 * time.Hour)
		task := makeTask(t, owner, due)
		reconcile(t, owner, now)
		reconcile(t, owner, now)
		var count int
		if err := s.db.QueryRow(ctx, "SELECT count(*) FROM study_agent.reminders WHERE task_id=$1", task.ID).Scan(&count); err != nil || count != 2 {
			t.Fatalf("expected 24h and 3h schedules: %d %v", count, dbError(err))
		}
		if _, err := s.ClaimReminder(ctx, now, []int64{owner}); !errors.Is(err, ErrNotFound) {
			t.Fatal("future reminder was claimed")
		}
		at := now.Add(6 * time.Hour)
		d := claim(t, owner, at)
		if d.Reminder.Kind != "task_24h" || !d.Reminder.RemindAt.Equal(due.Add(-24*time.Hour)) {
			t.Fatal("24-hour interval is incorrect")
		}
		finish(t, d, "sent", at)
		child, err := s.SnoozeReminder(ctx, owner, d.Reminder.ID, at)
		if err != nil {
			t.Fatal(err)
		}
		again, err := s.SnoozeReminder(ctx, owner, d.Reminder.ID, at.Add(time.Minute))
		if err != nil || child.ID != again.ID || !child.RemindAt.Equal(at.Add(time.Hour)) {
			t.Fatalf("snooze was duplicated or shifted: %v", err)
		}
		if _, err := s.SnoozeReminder(ctx, owner+1, d.Reminder.ID, at); !errors.Is(err, ErrNotFound) {
			t.Fatal("another owner can snooze reminder")
		}
		if _, err := s.ClaimReminder(ctx, at, []int64{owner}); !errors.Is(err, ErrNotFound) {
			t.Fatal("snooze fired before an hour elapsed")
		}
		if next := claim(t, owner, at.Add(time.Hour)); next.Reminder.ID != child.ID {
			t.Fatal("snoozed reminder missing")
		}
	})

	t.Run("OverdueNoticesCoalesceAndLeaseRecovers", func(t *testing.T) {
		owner := fixture(t)
		makeTask(t, owner, now.Add(2*time.Hour))
		reconcile(t, owner, now)
		d := claim(t, owner, now)
		if d.Reminder.Kind != "task_3h" {
			t.Fatal("missed 24-hour notice was not coalesced")
		}
		if _, err := s.ClaimReminder(ctx, now, []int64{owner}); !errors.Is(err, ErrNotFound) {
			t.Fatal("leased reminder claimed twice")
		}
		other := openTestStore(t, ctx, cfg.Database)
		recovered, err := other.ClaimReminder(ctx, now.Add(61*time.Second), []int64{owner})
		if err != nil || recovered.Reminder.ID != d.Reminder.ID || recovered.Reminder.Attempts != 2 || recovered.LeaseToken == d.LeaseToken {
			t.Fatalf("expired lease did not recover: %v", err)
		}
		finish(t, d, "sent", now.Add(62*time.Second))
		current, err := s.Reminder(ctx, owner, d.Reminder.ID)
		if err != nil || current.Status != "sending" {
			t.Fatal("stale worker overwrote a new lease")
		}
		finish(t, recovered, "sent", now.Add(63*time.Second))
		var outcome string
		if err := s.db.QueryRow(ctx, "SELECT outcome FROM study_agent.reminder_attempts WHERE id=$1", d.AttemptID).Scan(&outcome); err != nil || outcome != "interrupted" {
			t.Fatalf("interrupted attempt not recorded: %v", dbError(err))
		}
		reconcile(t, owner, now.Add(64*time.Second))
		if _, err := s.ClaimReminder(ctx, now.Add(64*time.Second), []int64{owner}); !errors.Is(err, ErrNotFound) {
			t.Fatal("sent notice was sent again")
		}
	})

	t.Run("ConcurrentClaimsReserveOnlyOneCopy", func(t *testing.T) {
		owner := fixture(t)
		makeTask(t, owner, now.Add(time.Hour))
		reconcile(t, owner, now)
		results := make(chan error, 2)
		for range 2 {
			go func() { _, err := s.ClaimReminder(ctx, now, []int64{owner}); results <- err }()
		}
		success := 0
		empty := 0
		for range 2 {
			err := <-results
			if err == nil {
				success++
			} else if errors.Is(err, ErrNotFound) {
				empty++
			} else {
				t.Fatal(err)
			}
		}
		if success != 1 || empty != 1 {
			t.Fatalf("duplicate claims: success=%d empty=%d", success, empty)
		}
	})

	t.Run("RetriesWaitAndPermanentFailureDoesNotReviveOlderNotice", func(t *testing.T) {
		owner := fixture(t)
		makeTask(t, owner, now.Add(2*time.Hour))
		reconcile(t, owner, now)
		d := claim(t, owner, now)
		retryAt := now.Add(time.Minute)
		if err := s.FinishReminder(ctx, d, domain.DeliveryResult{Outcome: "retry", ErrorCode: "network", RetryAt: &retryAt}, now); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ClaimReminder(ctx, now.Add(30*time.Second), []int64{owner}); !errors.Is(err, ErrNotFound) {
			t.Fatal("retry fired too early")
		}
		d = claim(t, owner, retryAt)
		finish(t, d, "failed", retryAt)
		reconcile(t, owner, retryAt)
		if _, err := s.ClaimReminder(ctx, retryAt, []int64{owner}); !errors.Is(err, ErrNotFound) {
			t.Fatal("permanent failure revived an older notice")
		}
	})

	t.Run("DeadlineChangeCompletionAndExpirationCancelWork", func(t *testing.T) {
		owner := fixture(t)
		task := makeTask(t, owner, now.Add(2*time.Hour))
		reconcile(t, owner, now)
		d := claim(t, owner, now)
		newDue := now.Add(48 * time.Hour)
		if _, err := s.SetTaskDeadline(ctx, owner, task.ID, &newDue); err != nil {
			t.Fatal(err)
		}
		if active, err := s.ReminderActive(ctx, d, now); err != nil || active {
			t.Fatal("changed deadline did not invalidate delivery")
		}
		finish(t, d, "sent", now)
		r, err := s.Reminder(ctx, owner, d.Reminder.ID)
		if err != nil || r.Status != "canceled" {
			t.Fatal("late result revived a canceled reminder")
		}
		reconcile(t, owner, now)
		var count int
		if err := s.db.QueryRow(ctx, "SELECT count(*) FROM study_agent.reminders WHERE task_id=$1 AND status='pending'", task.ID).Scan(&count); err != nil || count != 2 {
			t.Fatal("new deadline did not get new reminders")
		}
		if _, err := s.CompleteTask(ctx, owner, task.ID); err != nil {
			t.Fatal(err)
		}
		reconcile(t, owner, now)
		if _, err := s.ClaimReminder(ctx, now.Add(3*24*time.Hour), []int64{owner}); !errors.Is(err, ErrNotFound) {
			t.Fatal("completed task still has active reminder")
		}
		task = makeTask(t, owner, now.Add(time.Minute))
		reconcile(t, owner, now)
		reconcile(t, owner, now.Add(2*time.Minute))
		if _, err := s.ClaimReminder(ctx, now.Add(2*time.Minute), []int64{owner}); !errors.Is(err, ErrNotFound) {
			t.Fatal("expired task notification was sent")
		}
	})

	t.Run("LessonReminderUsesThirtyMinutesAndRefreshes", func(t *testing.T) {
		owner := fixture(t)
		start := now.Add(time.Hour)
		lesson, err := s.SaveLesson(ctx, domain.Lesson{OwnerID: owner, Source: "test", SourceID: "lesson", Title: "Lesson", StartsAt: start, EndsAt: start.Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		reconcile(t, owner, now)
		if _, err := s.ClaimReminder(ctx, now.Add(29*time.Minute), []int64{owner}); !errors.Is(err, ErrNotFound) {
			t.Fatal("lesson reminder fired too early")
		}
		d := claim(t, owner, now.Add(30*time.Minute))
		if d.Reminder.Kind != "lesson_30m" {
			t.Fatal("incorrect lesson kind")
		}
		lesson.StartsAt = lesson.StartsAt.Add(time.Hour)
		lesson.EndsAt = lesson.EndsAt.Add(time.Hour)
		if _, err := s.SaveLesson(ctx, lesson); err != nil {
			t.Fatal(err)
		}
		reconcile(t, owner, now.Add(31*time.Minute))
		if active, err := s.ReminderActive(ctx, d, now.Add(31*time.Minute)); err != nil || active {
			t.Fatal("rescheduled lesson left stale delivery")
		}
	})

	t.Run("SchedulerAndCommandsUseTheSameDurableQueue", func(t *testing.T) {
		owner := fixture(t)
		task := makeTask(t, owner, time.Now().Add(2*time.Hour))
		sender := &countingSender{}
		worker := reminder.New(s, sender, reminder.Options{PollInterval: time.Second}, time.UTC, []int64{owner}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err := worker.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if err := worker.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if sender.calls.Load() != 1 {
			t.Fatalf("scheduler did not coalesce and persist delivery: %d", sender.calls.Load())
		}
		var id int64
		if err := s.db.QueryRow(ctx, "SELECT id FROM study_agent.reminders WHERE task_id=$1 AND status='sent'", task.ID).Scan(&id); err != nil {
			t.Fatal(dbError(err))
		}
		commands := dialog.NewCommands(usecase.NewTasks(s, s, s), nil, time.UTC)
		response, err := commands.Handle(ctx, dialog.Request{UserID: owner, CallbackData: fmt.Sprintf("snooze:%d", id)})
		if err != nil || !strings.Contains(response.Text, "Напомню") {
			t.Fatalf("snooze command failed: %v", err)
		}
	})
}
