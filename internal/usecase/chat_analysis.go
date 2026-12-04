package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"study-agent/internal/domain"
)

type ChatBatchExtractor interface {
	ExtractBatch(context.Context, domain.ChatBatch) ([]domain.SourcedCandidate, error)
}

type ChatAnalysisRepository interface {
	PendingChatBatch(ctx context.Context, owner, chat int64, from, until time.Time) (domain.ChatBatch, error)
	CommitChatBatch(context.Context, domain.ChatBatch, []domain.ImportedTask) ([]domain.TaskImportOutcome, error)
}

type ChatAnalysis struct {
	repo  ChatAnalysisRepository
	model ChatBatchExtractor
	rules Extractor
}

func NewChatAnalysis(repo ChatAnalysisRepository, model ChatBatchExtractor, rules Extractor) *ChatAnalysis {
	return &ChatAnalysis{repo: repo, model: model, rules: rules}
}

func (s *ChatAnalysis) Next(ctx context.Context, owner, chat int64, from, until time.Time) (TaskImportSummary, error) {
	var summary TaskImportSummary
	batch, err := s.repo.PendingChatBatch(ctx, owner, chat, from, until)
	if err != nil || len(batch.Pending) == 0 {
		return summary, err
	}
	batch, candidates, fallback, err := s.extractWithVerifiedSources(ctx, fitBatch(batch))
	if err != nil {
		return summary, err
	}
	tasks, err := s.importedTasks(ctx, batch.Pending, candidates)
	if err != nil {
		return summary, err
	}
	outcomes, err := s.repo.CommitChatBatch(ctx, batch, tasks)
	if err != nil {
		return summary, err
	}
	summary.Messages, summary.Candidates = len(batch.Pending), len(tasks)
	if fallback {
		summary.RuleFallbacks = 1
	}
	for _, outcome := range outcomes {
		summary.addOutcome(outcome)
	}
	return summary, nil
}

func (s *ChatAnalysis) extractWithVerifiedSources(ctx context.Context, batch domain.ChatBatch) (domain.ChatBatch, []domain.SourcedCandidate, bool, error) {
	for {
		candidates, err := s.model.ExtractBatch(ctx, batch)
		if !errors.Is(err, domain.ErrUnverifiedAnalysis) {
			return batch, candidates, false, err
		}
		if len(batch.Pending) > 1 {
			batch.Pending = batch.Pending[:len(batch.Pending)/2]
			continue
		}
		source := batch.Pending[0]
		input := domain.ExtractionInput{OwnerID: source.OwnerID, Text: source.Text, SentAt: source.SentAt}
		if source.TopicID > 1 {
			input.TopicTitle = source.TopicTitle
		}
		tasks, err := s.rules.Extract(ctx, input)
		if err != nil {
			return batch, nil, false, err
		}
		for _, task := range tasks {
			candidates = append(candidates, domain.SourcedCandidate{Task: task, SourceID: source.ID, Quote: task.Title})
		}
		return batch, candidates, true, nil
	}
}

func fitBatch(batch domain.ChatBatch) domain.ChatBatch {
	const messageBudget = 6400
	remaining := messageBudget
	for i, m := range batch.Pending {
		remaining -= utf8.RuneCountInString(m.Text)
		if remaining < 0 && i > 0 {
			remaining += utf8.RuneCountInString(m.Text)
			batch.Pending = batch.Pending[:i]
			break
		}
	}
	for i := len(batch.Context) - 1; i >= 0; i-- {
		remaining -= utf8.RuneCountInString(batch.Context[i].Text)
		if remaining < 0 {
			batch.Context = batch.Context[i+1:]
			break
		}
	}
	return batch
}

func (s *ChatAnalysis) importedTasks(ctx context.Context, pending []domain.Message, candidates []domain.SourcedCandidate) ([]domain.ImportedTask, error) {
	targets := make(map[int64]domain.Message, len(pending))
	for _, m := range pending {
		targets[m.ID] = m
	}
	counts := make(map[int64]int)
	for _, candidate := range candidates {
		counts[candidate.SourceID]++
	}
	tasks := make([]domain.ImportedTask, 0, len(candidates))
	for _, candidate := range candidates {
		source, ok := targets[candidate.SourceID]
		if !ok {
			return nil, domain.ErrInvalid
		}
		item := importedCandidate(source.OwnerID, source.ChatID, source.ID, candidate.Task)
		item.RelatedSourceIDs = candidate.RelatedSourceIDs
		item.DeadlineSourceID = candidate.DeadlineSourceID

		// Reuse a rules-based fingerprint when both engines point to the same assignment.
		// The model is called first and always receives the entire batch.
		if counts[source.ID] == 1 {
			fingerprint, err := s.previousFingerprint(ctx, source, candidate)
			if err != nil {
				return nil, fmt.Errorf("compare task identity with prior imports: %w", err)
			}
			if fingerprint != "" {
				item.Fingerprint = fingerprint
			}
		}
		tasks = append(tasks, item)
	}
	return tasks, nil
}

func (s *ChatAnalysis) previousFingerprint(ctx context.Context, source domain.Message, candidate domain.SourcedCandidate) (string, error) {
	input := domain.ExtractionInput{OwnerID: source.OwnerID, Text: source.Text, SentAt: source.SentAt}
	if source.TopicID > 1 {
		input.TopicTitle = source.TopicTitle
	}
	prior, err := s.rules.Extract(ctx, input)
	if err != nil || len(prior) != 1 {
		return "", err
	}
	normalize := func(text string) string { return strings.ToLower(strings.Join(strings.Fields(text), " ")) }
	oldTitle, quote := normalize(prior[0].Title), normalize(candidate.Quote)
	if oldTitle == normalize(candidate.Task.Title) || oldTitle == quote ||
		(oldTitle != "" && strings.Contains(quote, oldTitle)) ||
		(prior[0].Kind == candidate.Task.Kind && utf8.RuneCountInString(quote) >= 8 && strings.Contains(oldTitle, quote)) {
		return importFingerprint(source.ID, prior[0]), nil
	}
	return "", nil
}
