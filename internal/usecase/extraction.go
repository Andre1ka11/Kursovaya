package usecase

import (
	"context"
	"fmt"
	"time"

	"study-agent/internal/domain"
)

type Extractor interface {
	Extract(context.Context, domain.ExtractionInput) ([]domain.TaskCandidate, error)
}

type MessageReader interface {
	ListMessagesForExtraction(ctx context.Context, owner, chat, afterID int64, from, until time.Time, limit int) ([]domain.Message, error)
}

type MessageCandidates struct {
	SourceID   int64                  `json:"source_id"`
	ChatID     int64                  `json:"chat_id"`
	MessageID  int64                  `json:"message_id"`
	TopicID    int64                  `json:"topic_id,omitempty"`
	TopicTitle string                 `json:"topic_title,omitempty"`
	SentAt     time.Time              `json:"sent_at"`
	Tasks      []domain.TaskCandidate `json:"tasks"`
}

type ExtractionSummary struct {
	Messages   int
	Candidates int
}

type MessageExtraction struct {
	messages  MessageReader
	extractor Extractor
}

func NewMessageExtraction(messages MessageReader, extractor Extractor) *MessageExtraction {
	return &MessageExtraction{messages: messages, extractor: extractor}
}

func (s *MessageExtraction) Preview(ctx context.Context, owner, chat int64, from, until time.Time, emit func(MessageCandidates) error) (ExtractionSummary, error) {
	if owner <= 0 || chat == 0 || !from.Before(until) {
		return ExtractionSummary{}, domain.ErrInvalid
	}
	const pageSize = 100
	var summary ExtractionSummary
	var afterID int64
	for {
		page, err := s.messages.ListMessagesForExtraction(ctx, owner, chat, afterID, from, until, pageSize)
		if err != nil {
			return summary, err
		}
		for _, message := range page {
			if err := ctx.Err(); err != nil {
				return summary, err
			}
			if message.ID <= afterID || message.OwnerID != owner || message.ChatID != chat {
				return summary, domain.ErrInvalid
			}
			afterID = message.ID
			input := domain.ExtractionInput{OwnerID: owner, Text: message.Text, SentAt: message.SentAt}
			if message.TopicID > 1 {
				input.TopicTitle = message.TopicTitle
			}
			tasks, err := s.extractor.Extract(ctx, input)
			if err != nil {
				return summary, fmt.Errorf("extract tasks from source %d: %w", message.ID, err)
			}
			summary.Messages++
			if len(tasks) == 0 {
				continue
			}
			result := MessageCandidates{
				SourceID: message.ID, ChatID: chat, MessageID: message.MessageID, SentAt: message.SentAt,
				TopicID: message.TopicID, TopicTitle: message.TopicTitle, Tasks: tasks,
			}
			if err := emit(result); err != nil {
				return summary, err
			}
			summary.Candidates += len(tasks)
		}
		if len(page) < pageSize {
			return summary, nil
		}
	}
}
