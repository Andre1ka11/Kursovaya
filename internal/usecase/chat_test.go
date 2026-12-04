package usecase

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	"study-agent/internal/domain"
)

type chatMemory struct {
	state domain.SyncState
	rows  map[int64]domain.Message
	fail  bool
}

func (r *chatMemory) SyncState(context.Context, int64, string, string) (domain.SyncState, error) {
	if r.state.Cursor == "" {
		return domain.SyncState{}, domain.ErrNotFound
	}
	return r.state, nil
}

func (r *chatMemory) SaveChatPage(_ context.Context, previous string, state domain.SyncState, messages []domain.Message) error {
	if r.fail {
		return errors.New("simulated write failure")
	}
	if r.state.Cursor != previous {
		return domain.ErrConflict
	}
	for _, message := range messages {
		r.rows[message.MessageID] = message
	}
	r.state = state
	return nil
}

type historyFixture struct {
	total  int64
	sentAt func(int64) time.Time
}

func (f historyFixture) History(_ context.Context, after, before int64, limit int) ([]domain.Message, error) {
	var page []domain.Message
	for id := f.total; id > after && len(page) < limit; id-- {
		if before != 0 && id >= before {
			continue
		}
		date := time.Unix(id, 0)
		if f.sentAt != nil {
			date = f.sentAt(id)
		}
		message := domain.Message{MessageID: id, SentAt: date, Text: "test assignment"}
		if id == 4 {
			message.Text = ""
		}
		page = append(page, message)
	}
	return page, nil
}

func TestChatSyncResumesIncrementalImportAfterFailedPage(t *testing.T) {
	repo := &chatMemory{state: domain.SyncState{Cursor: "0/0/0"}, rows: map[int64]domain.Message{}}
	newSyncer := func() *ChatSync { return NewChatSync(repo, 42, -123, 5*24*time.Hour) }
	ctx := t.Context()

	count, err := newSyncer().Sync(ctx, historyFixture{total: 5})
	if err != nil || count != 4 || len(repo.rows) != 4 || repo.rows[5].ChatID != -123 || repo.rows[5].OwnerID != 42 {
		t.Fatalf("first incremental import = %d, %v, stored %#v", count, err, repo.rows)
	}
	count, err = newSyncer().Sync(ctx, historyFixture{total: 430})
	if err != nil || count != 400 {
		t.Fatalf("bounded pass = %d, %v", count, err)
	}
	cursor := repo.state.Cursor
	repo.fail = true
	if count, err := newSyncer().Sync(ctx, historyFixture{total: 431}); err == nil || count != 0 || repo.state.Cursor != cursor {
		t.Fatalf("failed pass = %d, %v, cursor = %q", count, err, repo.state.Cursor)
	}
	repo.fail = false
	for range 3 {
		if _, err := newSyncer().Sync(ctx, historyFixture{total: 431}); err != nil {
			t.Fatal(err)
		}
	}
	ids := make([]int64, 0, len(repo.rows))
	for id := range repo.rows {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	if len(ids) != 430 {
		t.Fatalf("got %d saved messages, want 430", len(ids))
	}
	for i, id := range ids {
		expected := int64(i) + 1
		if expected >= 4 {
			expected++ // Message 4 has an empty body.
		}
		if id != expected {
			t.Fatalf("message IDs have a gap at %d, found %d", expected, id)
		}
	}
	if count, err := newSyncer().Sync(ctx, historyFixture{total: 431}); err != nil || count != 0 {
		t.Fatalf("repeated sync = %d, %v", count, err)
	}
}

func TestChatSyncStartsAfterAnEmptyFirstImport(t *testing.T) {
	repo := &chatMemory{rows: map[int64]domain.Message{}}
	syncer := NewChatSync(repo, 42, -123, 5*24*time.Hour)
	if _, err := syncer.Sync(t.Context(), historyFixture{}); err != nil {
		t.Fatal(err)
	}
	if count, err := syncer.Sync(t.Context(), historyFixture{total: 3}); err != nil || count != 3 {
		t.Fatalf("got %d, %v; want all three messages after the empty import", count, err)
	}
}

func TestChatSyncKeepsInitialTimeWindowAcrossRestart(t *testing.T) {
	repo := &chatMemory{rows: map[int64]domain.Message{}}
	window := 5 * 24 * time.Hour
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	cutoff := now.Add(-window)
	fixture := historyFixture{total: 560, sentAt: func(id int64) time.Time {
		return cutoff.Add(time.Duration(id-31) * time.Minute)
	}}
	newSyncer := func() *ChatSync {
		syncer := NewChatSync(repo, 42, -123, window)
		syncer.now = func() time.Time { return now }
		return syncer
	}
	ctx := t.Context()
	count, err := newSyncer().Sync(ctx, fixture)
	if err != nil || count != 400 {
		t.Fatalf("first import pass = %d, %v", count, err)
	}

	// Resume a day later while a new message has arrived.
	now = now.Add(24 * time.Hour)
	fixture.total = 561
	count, err = newSyncer().Sync(ctx, fixture)
	if err != nil || count != 130 || repo.state.Cursor != "560/0/0" {
		t.Fatalf("resumed pass = %d, %v, cursor %q", count, err, repo.state.Cursor)
	}
	for id := int64(1); id <= 560; id++ {
		_, found := repo.rows[id]
		if found != (id >= 31) {
			t.Fatalf("message %d found = %v, want %v", id, found, id >= 31)
		}
	}
	count, err = newSyncer().Sync(ctx, fixture)
	if err != nil || count != 1 || repo.rows[561].MessageID != 561 {
		t.Fatalf("incremental pass = %d, %v", count, err)
	}
}

func TestChatBackfillDoesNotChangeTheLiveCursor(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	repo := &chatMemory{state: domain.SyncState{Cursor: "120/0/0"}}
	syncer := NewChatSync(repo, 42, -123, 7*24*time.Hour)
	syncer.now = func() time.Time { return now }
	cutoff := now.Add(-7 * 24 * time.Hour)
	fixture := historyFixture{total: 120, sentAt: func(id int64) time.Time {
		return cutoff.Add(time.Duration(id-5) * time.Minute)
	}}
	var messages []domain.Message
	count, err := syncer.Backfill(t.Context(), fixture, func(_ context.Context, page []domain.Message) error {
		messages = append(messages, page...)
		return nil
	})
	if err != nil || count != 116 || len(messages) != 116 || messages[0].MessageID != 120 || messages[115].MessageID != 5 {
		t.Fatalf("saved %d messages, err=%v", count, err)
	}
	if messages[0].OwnerID != 42 || messages[0].ChatID != -123 || repo.state.Cursor != "120/0/0" {
		t.Fatalf("scope or live synchronization position changed")
	}
}
