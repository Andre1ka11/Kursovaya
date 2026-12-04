package ollama

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"study-agent/internal/domain"
	"study-agent/internal/extraction"
	"study-agent/internal/usecase"
)

func TestClientAsksForStructuredJSONAndNormalizesDeadline(t *testing.T) {
	const prompt = "Сдать лабораторную №2 по физике до следующего понедельника"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/chat" || req.Model != "qwen3:4b" ||
			req.Stream || req.Think || req.Format == nil || len(req.Messages) != 2 || req.Messages[1].Content != prompt {
			t.Errorf("unexpected request: %+v", req)
		}
		writeReply(w, `{"tasks":[{"title":"Лабораторная №2","subject":"Физика","kind":"lab","deadline_text":"до следующего понедельника"}]}`)
	}))
	defer server.Close()
	rules := extraction.NewRules(time.UTC, nil)
	client, err := New(server.URL, "qwen3:4b", time.Second, rules)
	if err != nil {
		t.Fatal(err)
	}
	output, err := client.Extract(t.Context(), domain.ExtractionInput{
		Text: prompt, SentAt: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
	})
	if err != nil || len(output) != 1 {
		t.Fatalf("Extract = %+v, %v", output, err)
	}
	task := output[0]
	want := time.Date(2026, 12, 7, 23, 59, 0, 0, time.UTC)
	if task.Title != "Лабораторная №2" || task.Subject != "Физика" || task.Kind != "lab" ||
		task.DeadlineStatus != domain.DeadlineResolved || task.DueAt == nil || !task.DueAt.Equal(want) {
		t.Fatalf("candidate = %+v, want deadline %v", task, want)
	}
}

func TestClientRejectsBadCandidateAndFallsBack(t *testing.T) {
	tests := []struct{ name, reply string }{
		{"invented deadline", `{"tasks":[{"title":"Лаба","subject":"","kind":"lab","deadline_text":"до 31 декабря"}]}`},
		{"unexpected field", `{"tasks":[{"title":"Лаба","subject":"","kind":"lab","deadline_text":"","due_at":"2027-01-01"}]}`},
		{"unknown kind", `{"tasks":[{"title":"Лаба","subject":"","kind":"appointment","deadline_text":""}]}`},
		{"missing fields", `{"tasks":[{"title":"Лаба","kind":"lab","deadline_text":""}]}`},
		{"additional JSON", `{"tasks":[]} {}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeReply(w, tt.reply) }))
			defer server.Close()
			rules := extraction.NewRules(time.UTC, nil)
			client, err := New(server.URL, "qwen3:4b", time.Second, rules)
			if err != nil {
				t.Fatal(err)
			}
			var fallbackReason error
			fallback := usecase.NewFallbackExtractor(client, rules, func(err error) { fallbackReason = err })
			tasks, err := fallback.Extract(t.Context(), domain.ExtractionInput{
				Text: "Сдать лабу завтра", SentAt: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
			})
			if err != nil || fallbackReason == nil || len(tasks) != 1 || tasks[0].DeadlineStatus != domain.DeadlineResolved {
				t.Fatalf("fallback=%v tasks=%+v err=%v", fallbackReason, tasks, err)
			}
		})
	}
}

func TestClientBoundsQueueAndTimesOut(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
			http.Error(w, "did not cancel", http.StatusInternalServerError)
		}
	}))
	defer server.Close()
	client, err := New(server.URL, "qwen3:4b", 40*time.Millisecond, extraction.NewRules(time.UTC, nil))
	if err != nil {
		t.Fatal(err)
	}
	input := domain.ExtractionInput{Text: "Сдать лабораторную завтра"}
	for range cap(client.pending) {
		client.pending <- struct{}{}
	}
	if _, err := client.Extract(t.Context(), input); !errors.Is(err, ErrBusy) {
		t.Fatalf("busy error = %v", err)
	}
	for range cap(client.pending) {
		<-client.pending
	}
	if _, err := client.Extract(t.Context(), input); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout error = %v", err)
	}
	if len(client.pending) != 0 || len(client.active) != 0 {
		t.Fatal("canceled request retained an inference slot")
	}
}

func TestClientDoesNotFallbackOnAnEmptyResult(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeReply(w, `{"tasks":[]}`) }))
	defer server.Close()
	rules := extraction.NewRules(time.UTC, nil)
	client, err := New(server.URL, "qwen3:4b", time.Second, rules)
	if err != nil {
		t.Fatal(err)
	}
	extractor := usecase.NewFallbackExtractor(client, rules, func(err error) { t.Errorf("unexpected fallback: %v", err) })
	tasks, err := extractor.Extract(t.Context(), domain.ExtractionInput{Text: "Сдать отчёт"})
	if err != nil || len(tasks) != 0 {
		t.Fatalf("got %+v, %v", tasks, err)
	}
}

func writeReply(w http.ResponseWriter, content string) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(chatResponse{
		Message: chatMessage{Role: "assistant", Content: strings.TrimSpace(content)}, Done: true,
	}); err != nil {
		panic(fmt.Errorf("encode test response: %w", err))
	}
}
