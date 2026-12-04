package domain

import "time"

type ExtractionInput struct {
	OwnerID    int64
	Text       string
	TopicTitle string
	SentAt     time.Time
}

type DeadlineStatus string

const (
	DeadlineMissing   DeadlineStatus = "missing"
	DeadlineResolved  DeadlineStatus = "resolved"
	DeadlineAmbiguous DeadlineStatus = "ambiguous"
)

type TaskCandidate struct {
	SubjectFromTopic bool           `json:"-"`
	Title            string         `json:"title"`
	Subject          string         `json:"subject,omitempty"`
	Kind             string         `json:"kind"`
	DueAt            *time.Time     `json:"due_at,omitempty"`
	DeadlineText     string         `json:"deadline_text,omitempty"`
	DeadlineStatus   DeadlineStatus `json:"deadline_status"`
}
