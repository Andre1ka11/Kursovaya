package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"study-agent/internal/domain"
)

func checkImportedTasks(t *testing.T, ctx context.Context, s *Store, owner int64) {
	const chat = -101
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	firstDue, updatedDue, manualDue := now.Add(72*time.Hour), now.Add(96*time.Hour), now.Add(120*time.Hour)
	fingerprint := strings.Repeat("a", 64)
	importItem := func(number int64, sent time.Time, key string, due *time.Time) domain.ImportedTask {
		t.Helper()
		message, err := s.SaveMessage(ctx, domain.Message{OwnerID: owner, ChatID: chat, MessageID: number, Text: "Fixture", SentAt: sent})
		if err != nil {
			t.Fatal(err)
		}
		return domain.ImportedTask{
			Task:   domain.Task{OwnerID: owner, Title: "Лабораторная №2", Subject: "Физика", Kind: "lab", DueAt: due},
			ChatID: chat, SourceID: message.ID, Fingerprint: key,
		}
	}
	apply := func(item domain.ImportedTask, want domain.TaskImportOutcome) {
		t.Helper()
		outcome, err := s.ApplyImportedTask(ctx, item)
		if err != nil || outcome != want {
			t.Fatalf("apply: outcome=%d want=%d err=%v", outcome, want, err)
		}
	}
	assertDue := func(taskID int64, want time.Time, status domain.TaskStatus) {
		t.Helper()
		task, err := s.Task(ctx, owner, taskID)
		if err != nil || task.Status != status || task.DueAt == nil || !task.DueAt.Equal(want) {
			t.Fatalf("task state: %+v, want due=%v, status=%s, err=%v", task, want, status, err)
		}
	}
	assertReminders := func(taskID int64, due time.Time, status string, want int) {
		t.Helper()
		var count int
		err := s.db.QueryRow(ctx, "SELECT count(*) FROM study_agent.reminders WHERE owner_id=$1 AND task_id=$2 AND target_at=$3 AND status=$4",
			owner, taskID, due, status).Scan(&count)
		if err != nil || count != want {
			t.Fatalf("reminders for %v with status=%s: %d want=%d err=%v", due, status, count, want, err)
		}
	}

	first := importItem(10, now, fingerprint, &firstDue)
	outcomes := make(chan domain.TaskImportOutcome, 2)
	failures := make(chan error, 2)
	for range 2 {
		go func() {
			result, err := s.ApplyImportedTask(ctx, first)
			outcomes <- result
			failures <- err
		}()
	}
	counts := make(map[domain.TaskImportOutcome]int)
	for range 2 {
		counts[<-outcomes]++
		if err := <-failures; err != nil {
			t.Fatal(err)
		}
	}
	if counts[domain.ImportCreated] != 1 || counts[domain.ImportRepeated] != 1 {
		t.Fatalf("concurrent import outcomes: %v", counts)
	}
	tasks, err := s.Tasks(ctx, owner, domain.TaskTodo, 10, 0)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("want one task, got %+v and %v", tasks, err)
	}
	id := tasks[0].ID
	if err := s.ReconcileReminders(ctx, now, []int64{owner}); err != nil {
		t.Fatal(err)
	}
	assertReminders(id, firstDue, "pending", 2)

	newer := importItem(11, now, fingerprint, &updatedDue)
	apply(newer, domain.ImportDeadlineUpdated)
	assertDue(id, updatedDue, domain.TaskTodo)
	assertReminders(id, firstDue, "canceled", 2)
	if err := s.ReconcileReminders(ctx, now, []int64{owner}); err != nil {
		t.Fatal(err)
	}
	assertReminders(id, updatedDue, "pending", 2)
	apply(newer, domain.ImportRepeated)
	apply(importItem(12, now.Add(-time.Hour), fingerprint, &firstDue), domain.ImportLinked)
	apply(importItem(13, now.Add(time.Hour), fingerprint, nil), domain.ImportLinked)
	assertDue(id, updatedDue, domain.TaskTodo)

	if _, err := s.SetTaskDeadline(ctx, owner, id, &manualDue); err != nil {
		t.Fatal(err)
	}
	apply(importItem(14, now.Add(2*time.Hour), fingerprint, &firstDue), domain.ImportLinked)
	assertDue(id, manualDue, domain.TaskTodo)
	if _, err := s.CompleteTask(ctx, owner, id); err != nil {
		t.Fatal(err)
	}
	apply(importItem(15, now.Add(3*time.Hour), fingerprint, &updatedDue), domain.ImportLinked)
	assertDue(id, manualDue, domain.TaskDone)

	independent := importItem(16, now.Add(3*time.Hour), strings.Repeat("b", 64), nil)
	wrongChat := independent
	wrongChat.ChatID--
	if _, err := s.ApplyImportedTask(ctx, wrongChat); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("source from another chat was accepted: %v", err)
	}
	apply(independent, domain.ImportCreated)
	var sources int
	err = s.db.QueryRow(ctx, "SELECT count(*) FROM study_agent.task_sources WHERE owner_id=$1 AND task_id=$2", owner, id).Scan(&sources)
	if err != nil || sources != 6 {
		t.Fatalf("source links=%d want=6 err=%v", sources, err)
	}
	if err := s.DeleteTask(ctx, owner, id); err != nil {
		t.Fatal(err)
	}
	apply(first, domain.ImportDeleted)
	apply(importItem(17, now.Add(4*time.Hour), fingerprint, &updatedDue), domain.ImportDeleted)
	tasks, err = s.Tasks(ctx, owner, domain.TaskTodo, 10, 0)
	if err != nil || len(tasks) != 1 || tasks[0].ID == id {
		t.Fatalf("deleted task reappeared: %+v %v", tasks, err)
	}
}
