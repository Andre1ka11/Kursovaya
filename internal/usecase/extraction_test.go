package usecase

import (
	"context"
	"fmt"
	"testing"
	"time"

	"study-agent/internal/domain"
)

type extractionMessageReader struct {
	requests []int64
	now      time.Time
}

func (r *extractionMessageReader) ListMessagesForExtraction(_ context.Context, owner, chat, after int64, from, until time.Time, limit int) ([]domain.Message, error) {
	if owner != 42 || chat != -140 || !from.Equal(r.now.Add(-24*time.Hour)) || !until.Equal(r.now) || limit != 100 {
		return nil, fmt.Errorf("unexpected extraction query")
	}
	r.requests = append(r.requests, after)
	var messages []domain.Message
	for id := after + 1; id <= 101 && len(messages) < limit; id++ {
		text := "обычная переписка"
		if id == 101 {
			text = "сдать лабораторную"
		}
		messages = append(messages, domain.Message{ID: id, OwnerID: owner, ChatID: chat, MessageID: id + 500, Text: text, SentAt: from})
	}
	return messages, nil
}

type extractionStub struct{}

func (extractionStub) Extract(_ context.Context, input domain.ExtractionInput) ([]domain.TaskCandidate, error) {
	if input.Text == "сдать лабораторную" {
		return []domain.TaskCandidate{{Title: input.Text}}, nil
	}
	return nil, nil
}

func TestExtractionPreviewPaginatesAndKeepsSourceIDs(t *testing.T) {
	now := time.Now()
	repo := &extractionMessageReader{now: now}
	preview := NewMessageExtraction(repo, extractionStub{})
	var output []MessageCandidates
	got, err := preview.Preview(t.Context(), 42, -140, now.Add(-24*time.Hour), now, func(result MessageCandidates) error {
		output = append(output, result)
		return nil
	})
	if err != nil || got.Messages != 101 || got.Candidates != 1 || len(output) != 1 ||
		output[0].SourceID != 101 || output[0].MessageID != 601 || len(repo.requests) != 2 || repo.requests[1] != 100 {
		t.Fatalf("summary=%+v output=%+v requests=%v error=%v", got, output, repo.requests, err)
	}
}
