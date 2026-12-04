package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"study-agent/internal/domain"
	"study-agent/internal/extraction"
)

type chatAnalysisFixture struct {
	batch     domain.ChatBatch
	commits   int
	persisted []domain.ImportedTask
	modelErr  error
}

func (f *chatAnalysisFixture) PendingChatBatch(context.Context, int64, int64, time.Time, time.Time) (domain.ChatBatch, error) {
	return f.batch, nil
}

func (f *chatAnalysisFixture) CommitChatBatch(_ context.Context, _ domain.ChatBatch, tasks []domain.ImportedTask) ([]domain.TaskImportOutcome, error) {
	f.commits++
	f.persisted = tasks
	f.batch.Pending = nil
	return []domain.TaskImportOutcome{domain.ImportRepeated}, nil
}

func (f *chatAnalysisFixture) ExtractBatch(_ context.Context, batch domain.ChatBatch) ([]domain.SourcedCandidate, error) {
	if f.modelErr != nil {
		return nil, f.modelErr
	}
	return []domain.SourcedCandidate{{
		SourceID: batch.Pending[0].ID, Quote: "26 упр",
		Task: domain.TaskCandidate{Title: "Упражнение 26", Kind: "homework", Subject: "Англ"},
	}}, nil
}

func TestChatAnalysisRetriesAndKeepsExistingRuleTaskIdentity(t *testing.T) {
	now := time.Now()
	source := domain.Message{ID: 100, MessageID: 11, OwnerID: 1, ChatID: -1, TopicID: 23, TopicTitle: "Англ", SentAt: now, Text: "26 упр"}
	f := &chatAnalysisFixture{batch: domain.ChatBatch{Pending: []domain.Message{source}}, modelErr: errors.New("offline")}
	rules := extraction.NewRules(time.UTC, nil)
	worker := NewChatAnalysis(f, f, rules)
	if _, err := worker.Next(t.Context(), 1, -1, now.Add(-time.Hour), now); !errors.Is(err, f.modelErr) || f.commits != 0 {
		t.Fatalf("failed inference was checkpointed: %v, %d", err, f.commits)
	}
	f.modelErr = nil
	summary, err := worker.Next(t.Context(), 1, -1, now.Add(-time.Hour), now)
	if err != nil || summary.Messages != 1 || summary.Repeated != 1 || len(f.persisted) != 1 {
		t.Fatalf("chat analysis summary: %+v, %v", summary, err)
	}
	old, err := rules.Extract(t.Context(), domain.ExtractionInput{OwnerID: 1, SentAt: now, TopicTitle: "Англ", Text: source.Text})
	if err != nil || len(old) != 1 || f.persisted[0].Fingerprint != importFingerprint(source.ID, old[0]) {
		t.Fatal("model recognized the same assignment but changed its prior identity")
	}
	if _, err := worker.Next(t.Context(), 1, -1, now.Add(-time.Hour), now); err != nil || f.commits != 1 {
		t.Fatal("completed batch was processed again")
	}
}

func TestChatAnalysisIsolatesMalformedModelOutput(t *testing.T) {
	now := time.Now()
	source := domain.Message{ID: 10, MessageID: 11, OwnerID: 1, ChatID: -1, Text: "Сдать лабораторную №2", SentAt: now}
	f := &chatAnalysisFixture{batch: domain.ChatBatch{Pending: []domain.Message{source, {ID: 20}}},
		modelErr: domain.ErrUnverifiedAnalysis}
	worker := NewChatAnalysis(f, f, extraction.NewRules(time.UTC, nil))
	got, err := worker.Next(t.Context(), 1, -1, now.Add(-time.Hour), now)
	if err != nil || got.Messages != 1 || got.RuleFallbacks != 1 ||
		len(f.persisted) != 1 || f.persisted[0].SourceID != source.ID {
		t.Fatalf("malformed output did not fall back for the single affected message: %+v, %v", got, err)
	}
}
