package usecase

import (
	"context"
	"testing"
	"time"

	"study-agent/internal/domain"
	"study-agent/internal/extraction"
)

func TestImportFingerprintFromActualRules(t *testing.T) {
	rules := extraction.NewRules(time.UTC, nil)
	sent := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	key := func(source int64, message string) string {
		t.Helper()
		tasks, err := rules.Extract(context.Background(), domain.ExtractionInput{OwnerID: 1, Text: message, SentAt: sent})
		if err != nil || len(tasks) != 1 {
			t.Fatalf("want one candidate for %q, got %+v and %v", message, tasks, err)
		}
		return importFingerprint(source, tasks[0])
	}
	base := key(1, "Сдать лабораторную №2 по физике до следующего понедельника")
	for _, message := range []string{
		"Прислать лабу № 2 по физике до 14 декабря",
		"Дедлайн лабораторной №2 по физике перенесли на 14 декабря",
		"Сдать лабораторную №2 по физике до 14 декабря или 15 декабря",
	} {
		if got := key(2, message); got != base {
			t.Errorf("same assignment received a different fingerprint: %s", message)
		}
	}
	for _, message := range []string{
		"Сдать лабораторную №3 по физике до 14 декабря",
		"Сдать лабораторную №2 по математике до 14 декабря",
		"Сдать лабораторную №2 по физике, вариант 1 до 14 декабря",
		"Сдать лабораторную №2.1 по физике до 14 декабря",
	} {
		if got := key(2, message); got == base {
			t.Errorf("different assignment received the same fingerprint: %s", message)
		}
	}
	if key(4, "Сдать лабораторную №2.1 по физике") == key(5, "Сдать лабораторную №2.2 по физике") {
		t.Fatal("different assignment subnumbers were merged")
	}
	for _, message := range []string{"Сдать лабораторную №2", "Сдать отчёт по физике"} {
		if key(5, message) != key(5, message) || key(5, message) == key(6, message) {
			t.Errorf("weak candidate must have a stable source-specific fingerprint: %s", message)
		}
	}
}
