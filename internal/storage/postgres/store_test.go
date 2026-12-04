package postgres

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"study-agent/internal/config"
	"study-agent/internal/domain"
	"study-agent/internal/schedule"
	"study-agent/internal/telegram/dialog"
	"study-agent/internal/usecase"
)

func TestErrorsHideSecrets(t *testing.T) {
	for _, code := range []string{"28P01", "3D000", "42501", "23505", "23503", "23514", "57014", "XX000"} {
		err := dbError(fmt.Errorf("wrapper: %w", &pgconn.PgError{Code: code, Message: "secret-password", Detail: "private content"}))
		if err == nil || strings.Contains(err.Error(), "secret-password") || strings.Contains(err.Error(), "private content") {
			t.Fatal("database details leaked")
		}
	}
	if !errors.Is(dbError(fmt.Errorf("wrapped: %w", context.Canceled)), context.Canceled) {
		t.Fatal("context cancellation was lost")
	}
}

func TestPostgresIntegration(t *testing.T) {
	if os.Getenv("AGENT_TEST_DATABASE") != "true" {
		t.Skip("set AGENT_TEST_DATABASE=true to test the configured PostgreSQL database")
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
	newOwner := func(t *testing.T) int64 {
		t.Helper()
		owner := time.Now().UnixNano()
		t.Cleanup(func() {
			cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for _, table := range []string{"task_imports", "tasks", "messages", "lessons", "sync_state"} {
				if _, err := s.db.Exec(cleanCtx, "DELETE FROM study_agent."+table+" WHERE owner_id=$1", owner); err != nil {
					t.Error(dbError(err))
				}
			}
		})
		return owner
	}

	t.Run("ImportedTasks", func(t *testing.T) {
		checkImportedTasks(t, ctx, s, newOwner(t))
	})

	t.Run("DeadlineBoundsAndPagination", func(t *testing.T) {
		owner := newOwner(t)
		from := time.Date(2026, 11, 18, 21, 0, 0, 0, time.UTC)
		before := from.AddDate(0, 0, 1)
		previous := from.Add(-time.Microsecond)
		last := before.Add(-time.Microsecond)
		var ids []int64
		for _, due := range []*time.Time{&previous, &from, &last, &before, nil} {
			task, err := s.CreateTask(ctx, domain.Task{OwnerID: owner, Title: "Boundary", DueAt: due})
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, task.ID)
		}
		filter := domain.TaskFilter{Status: domain.TaskTodo, DueFrom: &from, DueBefore: &before, Limit: 10}
		tasks, err := s.FindTasks(ctx, owner, filter)
		if err != nil || len(tasks) != 2 || tasks[0].ID != ids[1] || tasks[1].ID != ids[2] {
			t.Fatalf("deadline range must be [from,before): %+v %v", tasks, err)
		}
		filter.Limit = 1
		filter.Offset = 1
		tasks, err = s.FindTasks(ctx, owner, filter)
		if err != nil || len(tasks) != 1 || tasks[0].ID != ids[2] {
			t.Fatalf("pagination failed: %v", err)
		}
	})

	t.Run("CalendarRefreshMovesAndCancelsWithoutDuplicates", func(t *testing.T) {
		owner := newOwner(t)
		from := time.Now().UTC().Truncate(time.Second)
		at := from.Add(time.Hour)
		makeLesson := func(id string, start time.Time) domain.Lesson {
			return domain.Lesson{SourceID: id, Title: id, StartsAt: start, EndsAt: start.Add(time.Hour)}
		}
		items := []domain.Lesson{makeLesson("move", at), makeLesson("remove", at)}
		for range 2 {
			if err := s.ReplaceLessons(ctx, owner, "ical", from, items); err != nil {
				t.Fatal(err)
			}
		}
		list := func() []domain.Lesson {
			t.Helper()
			lessons, err := s.FindLessons(ctx, owner, from, from.Add(24*time.Hour), 20, 0)
			if err != nil {
				t.Fatal(err)
			}
			return lessons
		}
		original := list()
		if len(original) != 2 {
			t.Fatalf("duplicate or missing lessons: %+v", original)
		}
		if err := s.ReconcileReminders(ctx, from, []int64{owner}); err != nil {
			t.Fatal(err)
		}
		if err := s.ReplaceLessons(ctx, owner, "yaml", from, []domain.Lesson{makeLesson("yaml", at)}); err != nil {
			t.Fatal(err)
		}
		moved := makeLesson("move", at.Add(time.Hour))
		if err := s.ReplaceLessons(ctx, owner, "ical", from, []domain.Lesson{moved}); err != nil {
			t.Fatal(err)
		}
		lessons := list()
		if len(lessons) != 2 || lessons[0].Source != "yaml" || lessons[1].ID != original[0].ID || !lessons[1].StartsAt.Equal(moved.StartsAt) {
			t.Fatalf("wrong refresh results: %+v", lessons)
		}
		var pending int
		if err := s.db.QueryRow(ctx, "SELECT count(*) FROM study_agent.reminders WHERE owner_id=$1 AND status='pending'", owner).Scan(&pending); err != nil || pending != 0 {
			t.Fatalf("outdated reminder remained pending: %d %v", pending, dbError(err))
		}
		if err := s.ReconcileReminders(ctx, from, []int64{owner}); err != nil {
			t.Fatal(err)
		}
		var remindAt time.Time
		if err := s.db.QueryRow(ctx, "SELECT remind_at FROM study_agent.reminders WHERE lesson_id=$1 AND status='pending'", lessons[1].ID).Scan(&remindAt); err != nil || !remindAt.Equal(moved.StartsAt.Add(-30*time.Minute)) {
			t.Fatalf("moved reminder was not scheduled correctly: %v", dbError(err))
		}
		bad := moved
		bad.EndsAt = bad.StartsAt
		if err := s.ReplaceLessons(ctx, owner, "ical", from, []domain.Lesson{makeLesson("new", at), bad}); err == nil {
			t.Fatal("invalid snapshot was accepted")
		}
		if len(list()) != 2 {
			t.Fatal("partially applied snapshot")
		}
		commands := dialog.NewCommands(usecase.NewTasks(s, s, s), nil, time.UTC)
		reply, err := commands.Handle(ctx, dialog.Request{UserID: owner, Text: "/week"})
		if err != nil || !strings.Contains(reply.Text, "Занятия") || !strings.Contains(reply.Text, "move") {
			t.Fatalf("weekly view omitted lessons: %s %v", reply.Text, err)
		}
	})

	t.Run("SyncCommandImportsExampleSchedule", func(t *testing.T) {
		owner := newOwner(t)
		sources := schedule.NewSources(config.Schedule{YAMLPath: "../../../configs/schedule.example.yaml"}, cfg.Timezone)
		syncer := usecase.NewSchedule(s, sources, cfg.Timezone)
		commands := dialog.NewCommands(usecase.NewTasks(s, s, s), syncer, cfg.Timezone)
		for range 2 {
			reply, err := commands.Handle(ctx, dialog.Request{UserID: owner, Text: "/sync"})
			if err != nil || !strings.Contains(reply.Text, "занятий на ближайшие 90 дней") {
				t.Fatalf("schedule sync command failed: %s %v", reply.Text, err)
			}
		}
		reply, err := commands.Handle(ctx, dialog.Request{UserID: owner, Text: "/week"})
		if err != nil || strings.Count(reply.Text, "Базы данных") != 1 {
			t.Fatalf("example lesson missing or duplicated: %s %v", reply.Text, err)
		}
	})

	t.Run("TaskCommandLifecycleWithPostgreSQL", func(t *testing.T) {
		owner := newOwner(t)
		zone, _ := time.LoadLocation("Europe/Moscow")
		commands := dialog.NewCommands(usecase.NewTasks(s, s, s), nil, zone)
		due := time.Now().In(zone).Format("02.01.2006") + " 18:00"
		handle := func(text, data string) dialog.Response {
			t.Helper()
			out, err := commands.Handle(ctx, dialog.Request{UserID: owner, Text: text, CallbackData: data})
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
		var card dialog.Response
		for _, text := range []string{"/add", "Проверка этапа 4", "Базы данных", due, "Проверить полный цикл"} {
			card = handle(text, "")
		}
		tasks, err := s.FindTasks(ctx, owner, domain.TaskFilter{Status: domain.TaskTodo, Limit: 10})
		if err != nil || len(tasks) != 1 {
			t.Fatalf("dialog did not persist task: %v", err)
		}
		task := tasks[0]
		reminder, err := s.CreateReminder(ctx, domain.Reminder{OwnerID: owner, TaskID: &task.ID, RemindAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		// A new service has no dialog state; the saved task must still be visible.
		commands = dialog.NewCommands(usecase.NewTasks(s, s, s), nil, zone)
		for _, text := range []string{"/tasks", "/today", "/week"} {
			if out := handle(text, ""); !strings.Contains(out.Text, "Проверка этапа 4") {
				t.Fatalf("saved task missing from %s", text)
			}
		}
		if out := handle("", card.Buttons[0][0].Data); !strings.Contains(out.Text, "выполнена") {
			t.Fatal("completion callback failed")
		}
		reminder, err = s.Reminder(ctx, owner, reminder.ID)
		if err != nil || reminder.Status != "canceled" {
			t.Fatalf("completion left a pending reminder: %v", err)
		}
		if out := handle("/tasks done", ""); !strings.Contains(out.Text, "Проверка этапа 4") {
			t.Fatal("completed task missing")
		}
		confirmation := handle(fmt.Sprintf("/delete %d", task.ID), "")
		if _, err := s.Task(ctx, owner, task.ID); err != nil {
			t.Fatal("task deleted before confirmation")
		}
		handle("", confirmation.Buttons[0][0].Data)
		if _, err := s.Task(ctx, owner, task.ID); !errors.Is(err, ErrNotFound) {
			t.Fatal("confirmed deletion failed")
		}
	})

	t.Run("MigrationsAreRepeatableAndSerialized", func(t *testing.T) {
		results := make(chan error, 2)
		var wg sync.WaitGroup
		for range 2 {
			wg.Add(1)
			go func() { defer wg.Done(); results <- s.Migrate(ctx) }()
		}
		wg.Wait()
		close(results)
		for err := range results {
			if err != nil {
				t.Fatal(err)
			}
		}
		paths, err := fs.Glob(migrations, "migrations/*.sql")
		if err != nil {
			t.Fatal(err)
		}
		var count int
		if err := s.db.QueryRow(ctx, "SELECT count(*) FROM study_agent.schema_migrations").Scan(&count); err != nil || count != len(paths) {
			t.Fatalf("expected %d migrations, count=%d err=%v", len(paths), count, dbError(err))
		}
	})

	t.Run("TaskSurvivesNewConnectionAndChecksOwner", func(t *testing.T) {
		owner := newOwner(t)
		due := time.Date(2026, 12, 1, 18, 0, 0, 0, time.FixedZone("MSK", 3*3600))
		task, err := s.CreateTask(ctx, domain.Task{OwnerID: owner, Title: "Проверка сохранения", DueAt: &due})
		if err != nil {
			t.Fatal(err)
		}
		other := openTestStore(t, ctx, cfg.Database)
		loaded, err := other.Task(ctx, owner, task.ID)
		if err != nil || loaded.Title != task.Title || loaded.DueAt == nil || !loaded.DueAt.Equal(due) || loaded.Status != domain.TaskTodo {
			t.Fatalf("task did not persist correctly: %v", err)
		}
		if _, err := other.Task(ctx, owner+1, task.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("another owner can read task: %v", err)
		}
		if _, err := s.CompleteTask(ctx, owner+1, task.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("another owner can complete task: %v", err)
		}
		if err := s.DeleteTask(ctx, owner+1, task.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("another owner can delete task: %v", err)
		}
		if _, err := s.CreateTask(ctx, domain.Task{OwnerID: owner, Title: "  "}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("blank task title accepted: %v", err)
		}
		undated, err := s.CreateTask(ctx, domain.Task{OwnerID: owner, Title: "Без срока"})
		if err != nil {
			t.Fatal(err)
		}
		tasks, err := s.Tasks(ctx, owner, domain.TaskTodo, 10, 0)
		if err != nil || len(tasks) != 2 || tasks[0].ID != task.ID || tasks[1].ID != undated.ID {
			t.Fatalf("deadline ordering failed: %v", err)
		}
		done, err := s.CompleteTask(ctx, owner, task.ID)
		if err != nil || done.CompletedAt == nil || done.Status != domain.TaskDone {
			t.Fatalf("completion failed: %v", err)
		}
		again, err := s.CompleteTask(ctx, owner, task.ID)
		if err != nil || !again.CompletedAt.Equal(*done.CompletedAt) {
			t.Fatalf("completion is not idempotent: %v", err)
		}
		tasks, err = s.Tasks(ctx, owner, domain.TaskTodo, 10, 0)
		if err != nil || len(tasks) != 1 || tasks[0].ID != undated.ID {
			t.Fatalf("status filter failed: %v", err)
		}
		if _, err := s.Tasks(ctx, owner, "", 0, 0); err == nil {
			t.Fatal("unbounded list accepted")
		}
	})

	t.Run("TransactionRollsBackTaskReminderAndCursor", func(t *testing.T) {
		owner := newOwner(t)
		abort := errors.New("abort transaction")
		var taskID int64
		err := s.WithinTx(ctx, func(tx *Store) error {
			task, err := tx.CreateTask(ctx, domain.Task{OwnerID: owner, Title: "Rollback"})
			if err != nil {
				return err
			}
			taskID = task.ID
			if _, err := tx.CreateReminder(ctx, domain.Reminder{OwnerID: owner, TaskID: &task.ID, RemindAt: time.Now()}); err != nil {
				return err
			}
			if err := tx.SaveSyncState(ctx, domain.SyncState{OwnerID: owner, Source: "telegram", SourceID: "chat", Cursor: "100"}); err != nil {
				return err
			}
			return abort
		})
		if !errors.Is(err, abort) {
			t.Fatal(err)
		}
		if _, err := s.Task(ctx, owner, taskID); !errors.Is(err, ErrNotFound) {
			t.Fatal("task escaped rollback")
		}
		if _, err := s.SyncState(ctx, owner, "telegram", "chat"); !errors.Is(err, ErrNotFound) {
			t.Fatal("cursor escaped rollback")
		}
		var count int
		if err := s.db.QueryRow(ctx, "SELECT count(*) FROM study_agent.reminders WHERE owner_id=$1", owner).Scan(&count); err != nil || count != 0 {
			t.Fatal("reminder escaped rollback")
		}
	})

	t.Run("SourceUpsertsAndAtomicCommit", func(t *testing.T) {
		owner := newOwner(t)
		now := time.Now().UTC().Truncate(time.Microsecond)
		message := domain.Message{OwnerID: owner, ChatID: -100, MessageID: 1, Text: "Задание", SentAt: now, TopicID: 23, TopicTitle: "Английский"}
		lesson := domain.Lesson{OwnerID: owner, Source: "ical", SourceID: "event/occurrence", Title: "Занятие", StartsAt: now, EndsAt: now.Add(time.Hour)}
		var messageID, lessonID int64
		err := s.WithinTx(ctx, func(tx *Store) error {
			m, err := tx.SaveMessage(ctx, message)
			if err != nil {
				return err
			}
			messageID = m.ID
			l, err := tx.SaveLesson(ctx, lesson)
			if err != nil {
				return err
			}
			lessonID = l.ID
			task, err := tx.CreateTask(ctx, domain.Task{OwnerID: owner, Title: "Из сообщения"})
			if err != nil {
				return err
			}
			if err := tx.LinkTaskMessage(ctx, owner, task.ID, messageID); err != nil {
				return err
			}
			return tx.SaveSyncState(ctx, domain.SyncState{OwnerID: owner, Source: "telegram", SourceID: "chat", Cursor: "1"})
		})
		if err != nil {
			t.Fatal(err)
		}
		message.Text = "Исправленное задание"
		updated, err := s.SaveMessage(ctx, message)
		if err != nil || updated.ID != messageID || updated.Text != message.Text ||
			updated.TopicID != 23 || updated.TopicTitle != "Английский" || !updated.SentAt.Equal(now) {
			t.Fatalf("message metadata was not preserved: %+v, %v", updated, err)
		}
		message.TopicID, message.TopicTitle = 0, ""
		if err := s.SaveMessages(ctx, []domain.Message{message}); err != nil {
			t.Fatal(err)
		}
		saved, err := s.ListMessagesForExtraction(ctx, owner, message.ChatID, 0, now, now.Add(time.Second), 10)
		if err != nil || len(saved) != 1 || saved[0].TopicID != 23 || saved[0].TopicTitle != "Английский" {
			t.Fatalf("topic missing from extraction history: %+v, %v", saved, err)
		}
		lesson.Title = "Перенесённое занятие"
		updatedLesson, err := s.SaveLesson(ctx, lesson)
		if err != nil || updatedLesson.ID != lessonID || updatedLesson.Title != lesson.Title {
			t.Fatalf("lesson was duplicated: %v", err)
		}
		state, err := s.SyncState(ctx, owner, "telegram", "chat")
		if err != nil || state.Cursor != "1" {
			t.Fatalf("cursor missing after commit: %v", err)
		}
		if _, err := s.SyncState(ctx, owner+1, "telegram", "chat"); !errors.Is(err, ErrNotFound) {
			t.Fatal("cursor is not isolated by owner")
		}
		foreign, err := s.CreateTask(ctx, domain.Task{OwnerID: newOwner(t), Title: "Чужая задача"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.LinkTaskMessage(ctx, owner, foreign.ID, messageID); !errors.Is(err, ErrInvalid) {
			t.Fatalf("cross-owner source link accepted: %v", err)
		}
		lesson.EndsAt = lesson.StartsAt
		if _, err := s.SaveLesson(ctx, lesson); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid lesson interval accepted: %v", err)
		}
	})

	t.Run("ReminderConstraintsAttemptsAndCascade", func(t *testing.T) {
		owner := newOwner(t)
		task, err := s.CreateTask(ctx, domain.Task{OwnerID: owner, Title: "Напомнить"})
		if err != nil {
			t.Fatal(err)
		}
		input := domain.Reminder{OwnerID: owner, TaskID: &task.ID, RemindAt: time.Now().UTC().Truncate(time.Microsecond)}
		r, err := s.CreateReminder(ctx, input)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateReminder(ctx, input); !errors.Is(err, ErrConflict) {
			t.Fatalf("duplicate reminder accepted: %v", err)
		}
		if _, err := s.Reminder(ctx, owner+1, r.ID); !errors.Is(err, ErrNotFound) {
			t.Fatal("another owner can read reminder")
		}
		input.OwnerID = owner + 1
		input.RemindAt = input.RemindAt.Add(time.Minute)
		if _, err := s.CreateReminder(ctx, input); !errors.Is(err, ErrInvalid) {
			t.Fatalf("cross-owner reminder accepted: %v", err)
		}
		if _, err := s.CreateReminder(ctx, domain.Reminder{OwnerID: owner, RemindAt: time.Now()}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("reminder without target accepted: %v", err)
		}
		lesson, err := s.SaveLesson(ctx, domain.Lesson{OwnerID: owner, Source: "yaml", SourceID: "lesson", Title: "Занятие", StartsAt: time.Now(), EndsAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateReminder(ctx, domain.Reminder{OwnerID: owner, TaskID: &task.ID, LessonID: &lesson.ID, RemindAt: time.Now()}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("reminder with two targets accepted: %v", err)
		}
		if _, err := s.CreateReminder(ctx, domain.Reminder{OwnerID: owner, LessonID: &lesson.ID, RemindAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		r, err = s.RecordReminderAttempt(ctx, owner, r.ID, false)
		if err != nil || r.Attempts != 1 || r.Status != "pending" || r.LastAttemptAt == nil {
			t.Fatalf("failed attempt was not recorded: %v", err)
		}
		r, err = s.RecordReminderAttempt(ctx, owner, r.ID, true)
		if err != nil || r.Attempts != 2 || r.Status != "sent" || r.SentAt == nil {
			t.Fatalf("delivery was not recorded: %v", err)
		}
		if _, err := s.RecordReminderAttempt(ctx, owner, r.ID, true); !errors.Is(err, ErrNotFound) {
			t.Fatal("sent reminder was processed twice")
		}
		if err := s.DeleteTask(ctx, owner, task.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Reminder(ctx, owner, r.ID); !errors.Is(err, ErrNotFound) {
			t.Fatal("task deletion left an orphan reminder")
		}
	})

	t.Run("CanceledRequestDoesNotBreakPool", func(t *testing.T) {
		owner := newOwner(t)
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := s.CreateTask(canceled, domain.Task{OwnerID: owner, Title: "Canceled"}); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation was lost: %v", err)
		}
		if _, err := s.CreateTask(ctx, domain.Task{OwnerID: owner, Title: "After cancellation"}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("FailedMigrationRollsBackAndChecksumsAreChecked", func(t *testing.T) {
		original, err := migrations.ReadFile("migrations/001_initial.sql")
		if err != nil {
			t.Fatal(err)
		}
		altered := fstest.MapFS{"migrations/001_initial.sql": &fstest.MapFile{Data: append(append([]byte{}, original...), []byte("\n-- changed")...)}}
		if err := s.migrate(ctx, altered); err == nil || !strings.Contains(err.Error(), "modified") {
			t.Fatalf("modified migration accepted: %v", err)
		}
		probe := fmt.Sprintf("migration_probe_%d", time.Now().UnixNano())
		deliverySQL, err := migrations.ReadFile("migrations/002_reminder_delivery.sql")
		if err != nil {
			t.Fatal(err)
		}
		broken := fstest.MapFS{
			"migrations/001_initial.sql":           &fstest.MapFile{Data: original},
			"migrations/002_reminder_delivery.sql": &fstest.MapFile{Data: deliverySQL},
			"migrations/003_broken.sql":            &fstest.MapFile{Data: []byte("CREATE TABLE study_agent." + probe + " (id bigint); SELECT 1/0;")},
		}
		if err := s.migrate(ctx, broken); err == nil {
			t.Fatal("broken migration succeeded")
		}
		var exists bool
		if err := s.db.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_tables WHERE schemaname='study_agent' AND tablename=$1)", probe).Scan(&exists); err != nil || exists {
			t.Fatal("broken migration was not rolled back")
		}
		if err := s.Migrate(ctx); err != nil {
			t.Fatalf("failed migration damaged migration history: %v", err)
		}
	})
}

func openTestStore(t *testing.T, ctx context.Context, cfg config.Database) *Store {
	t.Helper()
	s, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return s
}
