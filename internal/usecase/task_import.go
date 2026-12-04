package usecase

import (
	"context"
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
	"time"

	"study-agent/internal/domain"
)

type ImportedTaskWriter interface {
	ApplyImportedTask(context.Context, domain.ImportedTask) (domain.TaskImportOutcome, error)
}

type TaskImportSummary struct {
	ExtractionSummary
	Created         int
	Linked          int
	DeadlineUpdated int
	RuleFallbacks   int
	Repeated        int
	Deleted         int
}

func (s *MessageExtraction) Apply(ctx context.Context, writer ImportedTaskWriter, owner, chat int64, from, until time.Time) (TaskImportSummary, error) {
	var summary TaskImportSummary
	extraction, err := s.Preview(ctx, owner, chat, from, until, func(result MessageCandidates) error {
		for _, candidate := range result.Tasks {
			outcome, err := writer.ApplyImportedTask(ctx, importedCandidate(owner, result.ChatID, result.SourceID, candidate))
			if err != nil {
				return fmt.Errorf("save task from source %d: %w", result.SourceID, err)
			}
			summary.addOutcome(outcome)
		}
		return nil
	})
	summary.ExtractionSummary = extraction
	return summary, err
}

func (s *TaskImportSummary) addOutcome(outcome domain.TaskImportOutcome) {
	switch outcome {
	case domain.ImportCreated:
		s.Created++
	case domain.ImportLinked:
		s.Linked++
	case domain.ImportDeadlineUpdated:
		s.Linked++
		s.DeadlineUpdated++
	case domain.ImportRepeated:
		s.Repeated++
	case domain.ImportDeleted:
		s.Deleted++
	}
}

func importedCandidate(owner, chat, source int64, candidate domain.TaskCandidate) domain.ImportedTask {
	task := domain.Task{
		OwnerID: owner,
		Title:   limitImportText(candidate.Title, MaxTaskTitle),
		Subject: limitImportText(candidate.Subject, MaxTaskSubject),
		Kind:    candidate.Kind,
	}
	if candidate.DeadlineStatus == domain.DeadlineResolved {
		task.DueAt = candidate.DueAt
	}
	return domain.ImportedTask{Task: task, ChatID: chat, SourceID: source, Fingerprint: importFingerprint(source, candidate)}
}

func limitImportText(text string, limit int) string {
	characters := []rune(strings.TrimSpace(text))
	if len(characters) > limit {
		characters = characters[:limit]
	}
	return strings.TrimSpace(string(characters))
}

var (
	importTokens              = regexp.MustCompile(`[0-9]+(?:[./-][0-9]+)*|\p{L}+`)
	importAction              = regexp.MustCompile(`^(?:надо|нужно|требуется|сда(?:ть|вать|йте|ем|вайте)|ски(?:нуть|ньте)|присла(?:ть|йте)|присылайте|отправ(?:ить|ьте|ляйте)|подготов(?:ить|ьте)|сдела(?:ть|йте)|реш(?:ить|ите)|выполн(?:ить|ите)|загруз(?:ить|ите)|прочита(?:ть|йте))\s+`)
	importDeadlinePrefix      = regexp.MustCompile(`^(?:срок\s+сдачи|дедлайн)[\s:]+`)
	importDeadlineAlternative = regexp.MustCompile(`\s+(?:или|либо)$`)
	importDeadlineSuffix      = regexp.MustCompile(`\s+(?:перенесли|перенесен|перенесена|переносится|изменился|сдвинули)$`)
	importSubject             = map[string]*regexp.Regexp{
		"математика":       regexp.MustCompile(`\s+по\s+(?:математик\p{L}*|матан\p{L}*)`),
		"физика":           regexp.MustCompile(`\s+по\s+физик\p{L}*`),
		"базы данных":      regexp.MustCompile(`\s+по\s+(?:баз\p{L}*\s+данных|бд)(?:$|\s)`),
		"программирование": regexp.MustCompile(`\s+по\s+программировани\p{L}*`),
		"информатика":      regexp.MustCompile(`\s+по\s+информатик\p{L}*`),
		"английский язык":  regexp.MustCompile(`\s+по\s+английск\p{L}*(?:\s+язык\p{L}*)?`),
		"история":          regexp.MustCompile(`\s+по\s+истори\p{L}*`),
	}
	importKind = map[string]*regexp.Regexp{
		"lab":        regexp.MustCompile(`^(?:лабораторн\p{L}*(?:\s+работ\p{L}*)?|лаб(?:а|у|ы|е|ой)?|лр)(?:$|\s)`),
		"homework":   regexp.MustCompile(`^(?:домашн\p{L}*\s+задани\p{L}*|дз)(?:$|\s)`),
		"report":     regexp.MustCompile(`^отчет\p{L}*(?:$|\s)`),
		"project":    regexp.MustCompile(`^проект\p{L}*(?:$|\s)`),
		"test":       regexp.MustCompile(`^тест\p{L}*(?:$|\s)`),
		"assignment": regexp.MustCompile(`^задани\p{L}*(?:$|\s)`),
	}
)

func importFingerprint(source int64, candidate domain.TaskCandidate) string {
	normalize := func(text string) string { return strings.ReplaceAll(strings.ToLower(text), "ё", "е") }
	title := normalize(candidate.Title)
	deadlines := strings.Split(candidate.DeadlineText, " / ")
	for _, phrase := range deadlines {
		if phrase != "" {
			title = strings.ReplaceAll(title, normalize(phrase), " ")
		}
	}
	title = strings.Join(importTokens.FindAllString(title, -1), " ")
	title = importDeadlinePrefix.ReplaceAllString(title, "")
	for {
		body := importAction.ReplaceAllString(title, "")
		if body == title {
			break
		}
		title = body
	}
	if len(deadlines) > 1 {
		title = importDeadlineAlternative.ReplaceAllString(title, "")
	}
	title = importDeadlineSuffix.ReplaceAllString(title, "")
	// Keep the source-based identity of tasks originally extracted without a subject.
	subject := ""
	if !candidate.SubjectFromTopic {
		subject = strings.Join(importTokens.FindAllString(normalize(candidate.Subject), -1), " ")
	}
	if pattern := importSubject[subject]; pattern != nil {
		title = pattern.ReplaceAllString(title, " ")
	}
	if pattern := importKind[candidate.Kind]; pattern != nil {
		title = pattern.ReplaceAllString(title, "")
	}
	title = strings.TrimPrefix(title, "номер ")
	title = strings.Join(strings.Fields(title), " ")

	// A bare work type or a message without a subject is insufficient to merge different messages.
	var fallbackSource int64
	if title == "" || subject == "" {
		fallbackSource = source
	}
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%q %q %q %d", subject, candidate.Kind, title, fallbackSource)))
}
