package service

import (
	"context"
	"fmt"
	"time"

	"study-agent/internal/domain"
	"study-agent/internal/schedule"
)

type CalendarSync interface {
	Sync(context.Context, int64) []schedule.Result
}

type lessonRepository interface {
	FindLessons(context.Context, int64, time.Time, time.Time, int, int) ([]domain.Lesson, error)
}

func (c *Commands) SetCalendarSync(syncer CalendarSync) {
	c.calendar = syncer
}

func (c *Commands) syncCalendar(ctx context.Context, owner int64) Response {
	if c.calendar == nil {
		return say("Источники расписания не настроены.")
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	results := c.calendar.Sync(ctx, owner)
	if len(results) == 0 {
		return say("Для твоего аккаунта источники расписания не настроены.")
	}
	out := say("Обновление расписания")
	for _, r := range results {
		label := map[string]string{"yaml": "Расписание YAML", "ical": "Календарь iCal"}[r.Source]
		if label == "" {
			out.Text += "\nНе удалось дождаться синхронизации. Попробуй /sync ещё раз."
		} else if r.Err != nil {
			out.Text += fmt.Sprintf("\n%s: %s. Последняя сохранённая версия доступна.", label, r.Err)
		} else {
			out.Text += fmt.Sprintf("\n%s: %d занятий на ближайшие 90 дней.", label, r.Count)
		}
	}
	return out
}

func (c *Commands) appendLessons(ctx context.Context, out *Response, owner int64, f domain.TaskFilter) (bool, error) {
	repo, ok := c.repo.(lessonRepository)
	if !ok || f.DueFrom == nil {
		return false, nil
	}
	lessons, err := repo.FindLessons(ctx, owner, *f.DueFrom, *f.DueBefore, f.Limit, f.Offset)
	if err != nil {
		return false, err
	}
	out.Text += "\n\nЗанятия"
	if len(lessons) == 0 {
		out.Text += "\nНа этой странице занятий нет."
	}
	for _, l := range lessons[:min(len(lessons), pageSize)] {
		start, end := l.StartsAt.In(c.zone), l.EndsAt.In(c.zone)
		endFormat := "15:04"
		if start.Format(time.DateOnly) != end.Format(time.DateOnly) {
			endFormat = "02.01 15:04"
		}
		out.Text += fmt.Sprintf("\n%s–%s · %s", start.Format("02.01 15:04"), end.Format(endFormat), short(l.Title, 100))
		if l.Location != "" {
			out.Text += " · " + short(l.Location, 40)
		}
	}
	return len(lessons) > pageSize, nil
}
