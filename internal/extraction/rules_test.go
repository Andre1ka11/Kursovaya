package extraction

import (
	"context"
	"fmt"
	"testing"
	"time"

	"study-agent/internal/domain"
)

func TestRulesClassifyAndResolveDeadlines(t *testing.T) {
	zone := time.FixedZone("MSK", 3*3600)
	rules := NewRules(zone, nil)
	// It is already December 4 in Moscow, although the stored timestamp is still December 3 UTC.
	sent := time.Date(2026, 12, 3, 22, 0, 0, 0, time.UTC)
	tests := []struct {
		name, text         string
		kind, subject, due string
		status             domain.DeadlineStatus
	}{
		{name: "tomorrow from local send date", text: "Сдаём лабораторную №3 по физике завтра.", kind: "lab", subject: "Физика", due: "2026-12-05 23:59", status: domain.DeadlineResolved},
		{name: "explicit date and time", text: "Сдать отчёт по базам данных до 11 декабря в 18:30", kind: "report", subject: "Базы данных", due: "2026-12-11 18:30", status: domain.DeadlineResolved},
		{name: "numeric date", text: "Отправить ДЗ по математике до 11.12.2026 9:05", kind: "homework", subject: "Математика", due: "2026-12-11 09:05", status: domain.DeadlineResolved},
		{name: "ISO date", text: "Дедлайн проекта 2026-12-11", kind: "project", due: "2026-12-11 23:59", status: domain.DeadlineResolved},
		{name: "next weekday abbreviation", text: "Сдать лабу №2 до след. понедельника.", kind: "lab", due: "2026-12-07 23:59", status: domain.DeadlineResolved},
		{name: "year rollover", text: "Сдать проект до 12 января", kind: "project", due: "2027-01-12 23:59", status: domain.DeadlineResolved},
		{name: "invalid date", text: "Отправить проект до 31.02", kind: "project", status: domain.DeadlineAmbiguous},
		{name: "invalid time", text: "Отправить проект до 11.12 в 25:30", kind: "project", status: domain.DeadlineAmbiguous},
		{name: "numeric alternatives", text: "Сдать лабу до 11.12 или 12.12", kind: "lab", status: domain.DeadlineAmbiguous},
		{name: "short explicit date", text: "Сдать реферат 11.12", kind: "report", due: "2026-12-11 23:59", status: domain.DeadlineResolved},
		{name: "conflicting dates", text: "Сдать лабу в пятницу или в понедельник", kind: "lab", status: domain.DeadlineAmbiguous},
		{name: "vague date", text: "Прислать отчёт на следующей неделе", kind: "report", status: domain.DeadlineAmbiguous},
		{name: "task number not a date", text: "Сдать лабу 1.5 по физике", kind: "lab", subject: "Физика", status: domain.DeadlineMissing},
		{name: "unknown lesson", text: "Сдать отчёт к следующей паре", kind: "report", status: domain.DeadlineAmbiguous},
		{name: "question", text: "Когда сдавать лабу №3 по физике?"},
		{name: "chat with a date", text: "Кто в пятницу идёт на пару?"},
		{name: "personal statement", text: "Я могу сдать лабу завтра."},
		{name: "canceled task", text: "Отчёт сдавать не нужно. Не отправляйте отчёт."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := rules.Extract(t.Context(), domain.ExtractionInput{OwnerID: 42, Text: tt.text, SentAt: sent})
			if err != nil {
				t.Fatal(err)
			}
			if tt.kind == "" {
				if len(got) != 0 {
					t.Fatalf("ordinary chat produced tasks: %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].Kind != tt.kind || got[0].Subject != tt.subject || got[0].DeadlineStatus != tt.status {
				t.Fatalf("unexpected tasks: %+v", got)
			}
			due := ""
			if got[0].DueAt != nil {
				due = got[0].DueAt.Format("2006-01-02 15:04")
			}
			if due != tt.due {
				t.Fatalf("due = %q, want %q; candidate %+v", due, tt.due, got[0])
			}
		})
	}
}

func TestRulesKeepSeveralTasksAndTheAssociatedDeadlines(t *testing.T) {
	rules := NewRules(time.UTC, nil)
	sent := time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC)
	text := "Кто сегодня идёт на пару? Сдать лабу №3 по физике до пятницы и отправить отчёт по БД до понедельника.\nПодготовить реферат по истории\nДедлайн: 11 декабря"
	got, err := rules.Extract(t.Context(), domain.ExtractionInput{Text: text, SentAt: sent})
	if err != nil || len(got) != 3 {
		t.Fatalf("got %+v, %v", got, err)
	}
	for i, want := range []struct {
		subject string
		day     int
	}{
		{"Физика", 4}, {"Базы данных", 7}, {"История", 11},
	} {
		task := got[i]
		if task.Subject != want.subject || task.DueAt == nil || task.DueAt.Day() != want.day {
			t.Errorf("task %d: %+v; want %s and day %d", i, task, want.subject, want.day)
		}
	}
}

type lessonReaderFunc func(context.Context, int64, time.Time, time.Time, int, int) ([]domain.Lesson, error)

func (f lessonReaderFunc) FindLessons(ctx context.Context, owner int64, from, until time.Time, limit, offset int) ([]domain.Lesson, error) {
	return f(ctx, owner, from, until, limit, offset)
}

func TestRulesResolveNextClassFromTheOwnersSchedule(t *testing.T) {
	sent := time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC)
	next := sent.AddDate(0, 0, 4)
	lessons := lessonReaderFunc(func(_ context.Context, owner int64, from, _ time.Time, _, _ int) ([]domain.Lesson, error) {
		if owner != 42 || !from.Equal(sent) {
			return nil, fmt.Errorf("wrong schedule query")
		}
		return []domain.Lesson{
			{Title: "Физика", StartsAt: sent.Add(time.Hour)},
			{Title: "Лабораторная по программированию", StartsAt: next},
		}, nil
	})
	rules := NewRules(time.UTC, lessons)
	got, err := rules.Extract(t.Context(), domain.ExtractionInput{
		OwnerID: 42, Text: "К следующей паре сдать отчёт по программированию", SentAt: sent,
	})
	if err != nil || len(got) != 1 || got[0].DueAt == nil || !got[0].DueAt.Equal(next) {
		t.Fatalf("got %+v, %v, want the next programming class at %s", got, err, next)
	}
}
