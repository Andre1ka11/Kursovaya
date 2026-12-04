// Package domain contains data shared by services and storage adapters.
package domain

import "time"

type TaskStatus string

const (
	TaskTodo TaskStatus = "todo"
	TaskDone TaskStatus = "done"
)

type Task struct {
	ID, OwnerID                       int64
	Title, Description, Subject, Kind string
	DueAt                             *time.Time
	Status                            TaskStatus
	CompletedAt                       *time.Time
	CreatedAt, UpdatedAt              time.Time
}

type TaskFilter struct {
	Status             TaskStatus
	DueFrom, DueBefore *time.Time
	Limit, Offset      int
}

type Lesson struct {
	ID, OwnerID                       int64
	Source, SourceID, Title, Location string
	StartsAt, EndsAt                  time.Time
}

type Message struct {
	ID, OwnerID, ChatID, MessageID int64
	TopicID                        int64
	TopicTitle                     string
	Text                           string
	SentAt                         time.Time
}

type Reminder struct {
	ID, OwnerID             int64
	TaskID, LessonID        *int64
	RemindAt                time.Time
	Status                  string
	Attempts                int
	LastAttemptAt, SentAt   *time.Time
	Kind                    string
	TargetAt, NextAttemptAt *time.Time
	ParentID                *int64
}

type ReminderDelivery struct {
	Reminder   Reminder
	Title      string
	TargetAt   *time.Time
	LeaseToken string
	AttemptID  int64
}

type DeliveryResult struct {
	Outcome, ErrorCode string
	RetryAt            *time.Time
}

// DeliveryError exposes safe categories, never raw Telegram payloads or request URLs.
type DeliveryError struct {
	Code       string
	Permanent  bool
	RetryAfter time.Duration
}

func (e *DeliveryError) Error() string { return "reminder delivery: " + e.Code }

type SyncState struct {
	OwnerID                  int64
	Source, SourceID, Cursor string
	SyncedAt                 time.Time
}
