package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"

	"study-agent/internal/domain"
)

type taskCreationSpy struct {
	TaskRepository
	calls int
}

func (s *taskCreationSpy) CreateTask(_ context.Context, task domain.Task) (domain.Task, error) {
	s.calls++
	return task, nil
}

func TestCreateValidatesTasksBeforeWriting(t *testing.T) {
	repo := &taskCreationSpy{}
	tasks := NewTasks(repo, nil, nil)
	tests := map[string]domain.Task{
		"missing owner":    {Title: "Лабораторная"},
		"blank title":      {OwnerID: 42, Title: " \t"},
		"long title":       {OwnerID: 42, Title: strings.Repeat("я", MaxTaskTitle+1)},
		"long subject":     {OwnerID: 42, Title: "Лабораторная", Subject: strings.Repeat("я", MaxTaskSubject+1)},
		"long description": {OwnerID: 42, Title: "Лабораторная", Description: strings.Repeat("я", MaxTaskDescription+1)},
	}
	for name, task := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := tasks.Create(t.Context(), task); !errors.Is(err, domain.ErrInvalid) {
				t.Fatalf("Create error = %v, want invalid task", err)
			}
		})
	}
	if repo.calls != 0 {
		t.Fatalf("repository called %d times for invalid tasks", repo.calls)
	}

	valid := domain.Task{OwnerID: 42, Title: strings.Repeat("я", MaxTaskTitle)}
	got, err := tasks.Create(t.Context(), valid)
	if err != nil || got.Title != valid.Title || repo.calls != 1 {
		t.Fatalf("valid task not saved: title length %d bytes, calls = %d, error = %v", len(got.Title), repo.calls, err)
	}
}
