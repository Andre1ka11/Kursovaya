package postgres

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"study-agent/internal/config"
	"study-agent/internal/domain"
)

func TestChatAnalysisCheckpointPostgres(t *testing.T) {
	if os.Getenv("AGENT_TEST_DATABASE") != "true" {
		t.Skip("set AGENT_TEST_DATABASE=true to test the configured PostgreSQL database")
	}
	cfg, err := config.Load("../../../configs/agent.yaml", "../../../.env")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	s := openTestStore(t, ctx, cfg.Database)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	owner, chat := time.Now().UnixNano(), int64(-42)
	t.Cleanup(func() {
		clean, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, table := range []string{"task_imports", "tasks", "messages"} {
			if _, err := s.db.Exec(clean, "DELETE FROM study_agent."+table+" WHERE owner_id=$1", owner); err != nil {
				t.Error(dbError(err))
			}
		}
	})
	start := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	until := start.Add(time.Hour)
	save := func(id, topic int64, text string) domain.Message {
		t.Helper()
		m, err := s.SaveMessage(ctx, domain.Message{OwnerID: owner, ChatID: chat, MessageID: id, TopicID: topic,
			TopicTitle: "Тема", Text: text, SentAt: start.Add(time.Minute * time.Duration(id))})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	question := save(1, 23, "Что задали?")
	if _, err := s.CommitChatBatch(ctx, domain.ChatBatch{Pending: []domain.Message{question}}, nil); err != nil {
		t.Fatal(err)
	}
	other := save(3, 42, "Другой предмет")
	answer := save(2, 23, "Диаграмма Ганта")
	batch, err := s.PendingChatBatch(ctx, owner, chat, start, until)
	if err != nil || len(batch.Pending) != 1 || batch.Pending[0].ID != answer.ID ||
		len(batch.Context) != 1 || batch.Context[0].ID != question.ID {
		t.Fatalf("batch crossed a topic or lost context: %+v %v", batch, err)
	}
	item := domain.ImportedTask{SourceID: answer.ID, ChatID: chat,
		RelatedSourceIDs: []int64{question.ID}, Fingerprint: "invalid",
		Task: domain.Task{OwnerID: owner, Title: "Диаграмма Ганта", Kind: "project"}}
	if _, err := s.CommitChatBatch(ctx, batch, []domain.ImportedTask{item}); err == nil {
		t.Fatal("invalid task did not roll back its batch")
	}
	current, err := s.PendingChatBatch(ctx, owner, chat, start, until)
	if err != nil || len(current.Pending) != 1 || current.Pending[0].ID != answer.ID {
		t.Fatalf("rollback lost pending message: %+v %v", current, err)
	}
	item.Fingerprint = strings.Repeat("a", 64)
	out, err := s.CommitChatBatch(ctx, current, []domain.ImportedTask{item})
	if err != nil || len(out) != 1 || out[0] != domain.ImportCreated {
		t.Fatalf("valid commit: %v %v", out, err)
	}
	// The same claim cannot write twice even if another instance already called the model.
	if _, err := s.CommitChatBatch(ctx, batch, []domain.ImportedTask{item}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("already-committed batch: %v", err)
	}
	save(2, 23, "Диаграмма Ганта")
	batch, err = s.PendingChatBatch(ctx, owner, chat, start, until)
	if err != nil || len(batch.Pending) != 1 || batch.Pending[0].ID != other.ID {
		t.Fatalf("unchanged re-import reopened analysis: %+v %v", batch, err)
	}
	var sources int
	err = s.db.QueryRow(ctx, `SELECT count(*) FROM study_agent.task_sources WHERE owner_id=$1`, owner).Scan(&sources)
	if err != nil || sources != 2 {
		t.Fatalf("wanted task with two source links, got %d: %v", sources, err)
	}
	save(2, 23, "Диаграмма Ганта и схема EPC")
	batch, err = s.PendingChatBatch(ctx, owner, chat, start, until)
	if err != nil || len(batch.Pending) != 1 || batch.Pending[0].ID != answer.ID {
		t.Fatalf("edited message was not queued: %+v %v", batch, err)
	}
}
