package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"study-agent/internal/config"
	"study-agent/internal/domain"
	"study-agent/internal/extraction"
	"study-agent/internal/ollama"
	"study-agent/internal/usecase"
)

func previewText(ctx context.Context, cfg config.Config, mode, text string, output io.Writer, logger *slog.Logger) error {
	if strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > 4096 {
		return errors.New("provide a message of 1 to 4096 characters with -extract-text")
	}
	rules := extraction.NewRules(cfg.Timezone, nil)
	var extractor usecase.Extractor = rules
	engineUsed := mode
	switch mode {
	case "rules":
	case "ollama":
		model, err := ollama.New("http://127.0.0.1:11434", cfg.Ollama.Model, cfg.Ollama.Timeout, rules)
		if err != nil {
			return err
		}
		extractor = usecase.NewFallbackExtractor(model, rules, func(err error) {
			engineUsed = "rules"
			logger.Warn("Ollama extraction failed, using rules", "error", err)
		})
	default:
		return errors.New("-extract-mode must be ollama or rules")
	}

	sentAt := time.Now().In(cfg.Timezone)
	tasks, err := extractor.Extract(ctx, domain.ExtractionInput{Text: text, SentAt: sentAt})
	if err != nil {
		return err
	}
	if tasks == nil {
		tasks = []domain.TaskCandidate{}
	}
	result := struct {
		Engine string                 `json:"engine"`
		SentAt time.Time              `json:"sent_at"`
		Tasks  []domain.TaskCandidate `json:"tasks"`
	}{Engine: engineUsed, SentAt: sentAt, Tasks: tasks}
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	return encoder.Encode(result)
}
