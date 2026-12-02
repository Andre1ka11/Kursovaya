// Package usecase coordinates application operations through its own ports.
package usecase

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"study-agent/internal/domain"
)

const (
	MaxTaskTitle       = 200
	MaxTaskSubject     = 100
	MaxTaskDescription = 2000
)

var ErrSnoozeUnavailable = errors.New("reminder snoozing unavailable")

type TaskRepository interface {
	CreateTask(context.Context, domain.Task) (domain.Task, error)
	Task(context.Context, int64, int64) (domain.Task, error)
	FindTasks(context.Context, int64, domain.TaskFilter) ([]domain.Task, error)
	CompleteTask(context.Context, int64, int64) (domain.Task, error)
	DeleteTask(context.Context, int64, int64) error
	SetTaskDeadline(context.Context, int64, int64, *time.Time) (domain.Task, error)
}

type LessonReader interface {
	FindLessons(context.Context, int64, time.Time, time.Time, int, int) ([]domain.Lesson, error)
}

type ReminderSnoozer interface {
	SnoozeReminder(context.Context, int64, int64, time.Time) (domain.Reminder, error)
}

type Tasks struct {
	repo      TaskRepository
	lessons   LessonReader
	reminders ReminderSnoozer
}

func NewTasks(repo TaskRepository, lessons LessonReader, reminders ReminderSnoozer) *Tasks {
	return &Tasks{repo: repo, lessons: lessons, reminders: reminders}
}

func (u *Tasks) Create(ctx context.Context, task domain.Task) (domain.Task, error) {
	if task.OwnerID <= 0 || strings.TrimSpace(task.Title) == "" ||
		utf8.RuneCountInString(task.Title) > MaxTaskTitle ||
		utf8.RuneCountInString(task.Subject) > MaxTaskSubject ||
		utf8.RuneCountInString(task.Description) > MaxTaskDescription {
		return domain.Task{}, domain.ErrInvalid
	}
	return u.repo.CreateTask(ctx, task)
}

func (u *Tasks) Get(ctx context.Context, owner, id int64) (domain.Task, error) {
	if owner <= 0 || id <= 0 {
		return domain.Task{}, domain.ErrInvalid
	}
	return u.repo.Task(ctx, owner, id)
}

func (u *Tasks) List(ctx context.Context, owner int64, filter domain.TaskFilter) ([]domain.Task, error) {
	if owner <= 0 {
		return nil, domain.ErrInvalid
	}
	return u.repo.FindTasks(ctx, owner, filter)
}

type Agenda struct {
	Tasks           []domain.Task
	Lessons         []domain.Lesson
	IncludesLessons bool
}

func (u *Tasks) Agenda(ctx context.Context, owner int64, filter domain.TaskFilter) (Agenda, error) {
	tasks, err := u.List(ctx, owner, filter)
	if err != nil {
		return Agenda{}, err
	}
	agenda := Agenda{Tasks: tasks}
	if u.lessons == nil || filter.DueFrom == nil || filter.DueBefore == nil {
		return agenda, nil
	}
	agenda.IncludesLessons = true
	agenda.Lessons, err = u.lessons.FindLessons(ctx, owner, *filter.DueFrom, *filter.DueBefore, filter.Limit, filter.Offset)
	return agenda, err
}

func (u *Tasks) Complete(ctx context.Context, owner, id int64) (domain.Task, error) {
	if owner <= 0 || id <= 0 {
		return domain.Task{}, domain.ErrInvalid
	}
	return u.repo.CompleteTask(ctx, owner, id)
}

func (u *Tasks) Delete(ctx context.Context, owner, id int64) error {
	if owner <= 0 || id <= 0 {
		return domain.ErrInvalid
	}
	return u.repo.DeleteTask(ctx, owner, id)
}

func (u *Tasks) ChangeDeadline(ctx context.Context, owner, id int64, due *time.Time) (domain.Task, error) {
	if owner <= 0 || id <= 0 {
		return domain.Task{}, domain.ErrInvalid
	}
	return u.repo.SetTaskDeadline(ctx, owner, id, due)
}

func (u *Tasks) Snooze(ctx context.Context, owner, id int64, now time.Time) (domain.Reminder, error) {
	if owner <= 0 || id <= 0 {
		return domain.Reminder{}, domain.ErrInvalid
	}
	if u.reminders == nil {
		return domain.Reminder{}, ErrSnoozeUnavailable
	}
	return u.reminders.SnoozeReminder(ctx, owner, id, now)
}
