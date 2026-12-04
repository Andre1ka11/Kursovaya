package extraction

import (
	"testing"
	"time"

	"study-agent/internal/domain"
)

func TestTopicAndShortAssignmentRules(t *testing.T) {
	rules := NewRules(time.UTC, nil)
	sent := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		text, topic, kind, subject string
		due                        bool
	}{
		{"26 упр", "Английский", "homework", "Английский язык", false},
		{"упр. 26 до пятницы", "Английский", "homework", "Английский язык", true},
		{"Ex. 26", "Английский", "homework", "Английский язык", false},
		{"Для зачета нужны будут конспекты лекций", "История", "assignment", "История", false},
		{"К экзамену понадобится конспект", "Математика", "assignment", "Математика", false},
		{"Сдать лабораторную №2 по физике", "Английский", "lab", "Физика", false},
		{"Сдать лабораторную №2", "Проектная деятельность", "lab", "Проектная деятельность", false},
		{"26 упр?", "Английский", "", "", false},
		{"26 упражнений уже сделали", "Английский", "", "", false},
		{"Для зачета не нужны будут конспекты лекций", "История", "", "", false},
		{"Для зачета нужны будут конспекты лекций?", "История", "", "", false},
		{"Продлить паспорт здоровья", "Общее", "", "", false},
	}
	for _, test := range tests {
		t.Run(test.text, func(t *testing.T) {
			got, err := rules.Extract(t.Context(), domain.ExtractionInput{Text: test.text, TopicTitle: test.topic, SentAt: sent})
			if err != nil {
				t.Fatal(err)
			}
			if test.kind == "" {
				if len(got) != 0 {
					t.Fatalf("unexpected tasks: %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].Kind != test.kind || got[0].Subject != test.subject || (got[0].DueAt != nil) != test.due {
				t.Fatalf("unexpected tasks: %+v", got)
			}
			if !test.due && got[0].DeadlineStatus != domain.DeadlineMissing {
				t.Fatalf("missing deadline status: %v", got[0].DeadlineStatus)
			}
		})
	}
}
