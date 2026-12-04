package ollama

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"study-agent/internal/domain"
	"study-agent/internal/extraction"
)

func TestChatBatchUsesTopicContextAndTheQuotedDeadlineDate(t *testing.T) {
	sent := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	batch := domain.ChatBatch{
		Context: []domain.Message{{ID: 1, MessageID: 90, TopicID: 23, TopicTitle: "Англ", Text: "Что задали? Нужно до завтра", SentAt: sent.AddDate(0, 0, -1)}},
		Pending: []domain.Message{{ID: 2, MessageID: 91, TopicID: 23, TopicTitle: "Англ", Text: "26 упр", SentAt: sent}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) != 2 || req.Messages[0].Role != "system" {
			t.Error("chat request was not structured")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var payload struct {
			Topic    string         `json:"topic"`
			Messages []batchMessage `json:"messages"`
		}
		if err := json.Unmarshal([]byte(req.Messages[1].Content), &payload); err != nil || payload.Topic != "Англ" ||
			len(payload.Messages) != 2 || payload.Messages[0].Target || !payload.Messages[1].Target || payload.Messages[1].Text != "26 упр" {
			t.Error("topic context, target and task text were not preserved")
		}
		answer := `{"tasks":[{"title":"Упражнение 26","subject":"","kind":"homework","deadline_text":"до завтра","source_message_id":91,"source_quote":"26 упр","related_message_ids":[90],"deadline_message_id":90}]}`
		_ = json.NewEncoder(w).Encode(chatResponse{Done: true, Message: chatMessage{Content: answer}})
	}))
	defer server.Close()
	client, err := New(server.URL, "qwen3:4b", time.Second, extraction.NewRules(time.UTC, nil))
	if err != nil {
		t.Fatal(err)
	}
	out, err := client.ExtractBatch(t.Context(), batch)
	if err != nil || len(out) != 1 {
		t.Fatalf("batch candidates: %+v, %v", out, err)
	}
	got := out[0]
	if got.SourceID != 2 || got.DeadlineSourceID != 1 || len(got.RelatedSourceIDs) != 1 ||
		got.RelatedSourceIDs[0] != 1 || got.Task.Subject != "Англ" || got.Task.DueAt == nil ||
		!got.Task.DueAt.Equal(time.Date(2026, 12, 4, 23, 59, 0, 0, time.UTC)) {
		t.Fatalf("incorrect source mapping or deadline: %+v", got)
	}
}

func TestChatBatchRejectsUnprovedTaskAndDeadline(t *testing.T) {
	client, err := New("http://127.0.0.1:11434", "qwen3:4b", time.Second, extraction.NewRules(time.UTC, nil))
	if err != nil {
		t.Fatal(err)
	}
	m := domain.Message{ID: 1, MessageID: 11, Text: "26 упр", SentAt: time.Now()}
	for _, reply := range []string{
		`{"tasks":[{"title":"Упражнение","subject":"","kind":"homework","deadline_text":"","source_message_id":90,"source_quote":"26 упр","related_message_ids":[],"deadline_message_id":0}]}`,
		`{"tasks":[{"title":"Упражнение","subject":"","kind":"homework","deadline_text":"до завтра","source_message_id":11,"source_quote":"26 упр","related_message_ids":[],"deadline_message_id":11}]}`,
		`{"tasks":[{"title":"Упражнение","subject":"","kind":"homework","deadline_text":"","source_message_id":11,"source_quote":"42 упр","related_message_ids":[],"deadline_message_id":0}]}`,
	} {
		if _, err := client.parseChatBatch(t.Context(), reply, []domain.Message{m}, map[int64]domain.Message{11: m}); err == nil {
			t.Fatalf("unproved output accepted: %s", reply)
		}
	}
}

func TestChatBatchKeepsAssignmentsAndOmitsAdministrativeAndCasualTexts(t *testing.T) {
	client, err := New("http://127.0.0.1:11434", "qwen3:4b", time.Second, extraction.NewRules(time.UTC, nil))
	if err != nil {
		t.Fatal(err)
	}
	for i, example := range []struct {
		text, quote, title string
		want               int
	}{
		{"А почта есть?", "А почта есть", "Проверить почту", 0},
		{"Можно и не вставать", "не вставать", "Можно и не вставать", 0},
		{"Нужно продлить паспорт здоровья", "продлить паспорт здоровья", "Заполнить форму", 0},
		{"Обновили график приёма", "график приёма", "Изменение расписания", 0},
		{"26 упр", "26 упр", "Сделать упражнение 26", 1},
		{"Для зачёта нужны конспекты. Есть вопросы?", "Для зачёта нужны конспекты", "Подготовить конспекты", 1},
	} {
		message := domain.Message{ID: 1, MessageID: int64(i + 1), Text: example.text, SentAt: time.Now()}
		reply := fmt.Sprintf(`{"tasks":[{"title":%q,"subject":"","kind":"assignment","deadline_text":"","source_message_id":%d,"source_quote":%q,"related_message_ids":[],"deadline_message_id":0}]}`,
			example.title, message.MessageID, example.quote)
		tasks, err := client.parseChatBatch(t.Context(), reply, []domain.Message{message}, map[int64]domain.Message{message.MessageID: message})
		if err != nil || len(tasks) != example.want {
			t.Errorf("%q: got %d tasks, expected %d: %v", example.text, len(tasks), example.want, err)
		}
	}
}
