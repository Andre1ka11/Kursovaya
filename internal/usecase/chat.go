package usecase

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"study-agent/internal/domain"
)

const (
	chatStateSource  = "telegram_chat"
	chatPageSize     = 100
	chatPagesPerSync = 4
)

type ChatHistory interface {
	// History returns messages from newest to oldest. Both ID bounds are exclusive; zero means unset.
	History(ctx context.Context, after, before int64, limit int) ([]domain.Message, error)
}

type ChatRepository interface {
	SyncState(context.Context, int64, string, string) (domain.SyncState, error)
	SaveChatPage(context.Context, string, domain.SyncState, []domain.Message) error
}

type ChatSync struct {
	repo            ChatRepository
	ownerID, chatID int64
	initialHistory  time.Duration
	now             func() time.Time
}

func NewChatSync(repo ChatRepository, ownerID, chatID int64, initialHistory time.Duration) *ChatSync {
	return &ChatSync{repo: repo, ownerID: ownerID, chatID: chatID, initialHistory: initialHistory, now: time.Now}
}

type chatCursor struct {
	last   int64 // Last completed synchronization.
	high   int64 // Newest message in the backlog being imported.
	before int64 // Oldest committed page boundary in that backlog.
	since  int64 // Initial import cutoff in Unix seconds. Zero for incremental imports.
}

func (s *ChatSync) Sync(ctx context.Context, source ChatHistory) (int, error) {
	state, err := s.repo.SyncState(ctx, s.ownerID, chatStateSource, strconv.FormatInt(s.chatID, 10))
	var cursor chatCursor
	previous := state.Cursor
	if errors.Is(err, domain.ErrNotFound) {
		cursor.since = max(1, s.now().Add(-s.initialHistory).Unix())
	} else if err != nil {
		return 0, err
	} else {
		cursor, err = parseChatCursor(previous)
		if err != nil {
			return 0, err
		}
	}
	saved := 0
	for range chatPagesPerSync {
		messages, err := s.page(ctx, source, cursor, chatPageSize)
		if err != nil {
			return saved, err
		}
		if len(messages) == 0 {
			if cursor.before == 0 && previous != "" {
				return saved, nil
			}
			_, err := s.save(ctx, previous, chatCursor{last: cursor.high}, nil)
			return saved, err
		}
		if cursor.high == 0 {
			cursor.high = messages[0].MessageID
		}
		cursor.before = messages[len(messages)-1].MessageID
		messages, finished := initialHistoryPage(messages, cursor.since)
		if finished {
			cursor = chatCursor{last: cursor.high}
		}
		count, err := s.save(ctx, previous, cursor, messages)
		if err != nil {
			return saved, err
		}
		saved += count
		if finished {
			return saved, nil
		}
		previous = cursor.String()
	}
	return saved, nil
}

// Backfill revisits a time window without advancing the incremental synchronization cursor.
func (s *ChatSync) Backfill(ctx context.Context, source ChatHistory, save func(context.Context, []domain.Message) error) (int, error) {
	since := max(1, s.now().Add(-s.initialHistory).Unix())
	var before int64
	var count int
	for {
		page, err := s.page(ctx, source, chatCursor{before: before}, chatPageSize)
		if err != nil || len(page) == 0 {
			return count, err
		}
		before = page[len(page)-1].MessageID
		page, finished := initialHistoryPage(page, since)
		messages := s.textMessages(page)
		if len(messages) != 0 {
			if err := save(ctx, messages); err != nil {
				return count, err
			}
			count += len(messages)
		}
		if finished {
			return count, nil
		}
	}
}

func initialHistoryPage(messages []domain.Message, since int64) ([]domain.Message, bool) {
	if since == 0 {
		return messages, false
	}
	cutoff := time.Unix(since, 0)
	for i, message := range messages {
		if !message.SentAt.IsZero() && message.SentAt.Before(cutoff) {
			return messages[:i], true
		}
	}
	return messages, false
}

func (s *ChatSync) page(ctx context.Context, source ChatHistory, cursor chatCursor, limit int) ([]domain.Message, error) {
	page, err := source.History(ctx, cursor.last, cursor.before, limit)
	if err != nil {
		return nil, err
	}
	if len(page) > limit {
		return nil, errors.New("invalid chat history page size")
	}
	before := cursor.before
	for _, message := range page {
		if message.MessageID <= cursor.last || (before != 0 && message.MessageID >= before) {
			return nil, errors.New("invalid chat history order or ID")
		}
		before = message.MessageID
	}
	return page, nil
}

func (s *ChatSync) textMessages(page []domain.Message) []domain.Message {
	messages := make([]domain.Message, 0, len(page))
	for _, message := range page {
		if strings.TrimSpace(message.Text) != "" && !message.SentAt.IsZero() {
			message.OwnerID, message.ChatID = s.ownerID, s.chatID
			messages = append(messages, message)
		}
	}
	return messages
}

func (s *ChatSync) save(ctx context.Context, previous string, cursor chatCursor, page []domain.Message) (int, error) {
	messages := s.textMessages(page)
	state := domain.SyncState{
		OwnerID:  s.ownerID,
		Source:   chatStateSource,
		SourceID: strconv.FormatInt(s.chatID, 10),
		Cursor:   cursor.String(),
	}
	if err := s.repo.SaveChatPage(ctx, previous, state, messages); err != nil {
		return 0, err
	}
	return len(messages), nil
}

func (c chatCursor) String() string {
	if c.since != 0 {
		return fmt.Sprintf("%d/%d/%d/%d", c.last, c.high, c.before, c.since)
	}
	return fmt.Sprintf("%d/%d/%d", c.last, c.high, c.before)
}

func parseChatCursor(value string) (chatCursor, error) {
	var cursor chatCursor
	parts := strings.Split(value, "/")
	if len(parts) != 3 && len(parts) != 4 {
		return cursor, errors.New("invalid Telegram chat sync cursor")
	}
	for index, field := range []*int64{&cursor.last, &cursor.high, &cursor.before} {
		id, err := strconv.ParseInt(parts[index], 10, 64)
		if err != nil || id < 0 || id > 2147483647 {
			return chatCursor{}, errors.New("invalid Telegram chat sync cursor")
		}
		*field = id
	}
	if len(parts) == 4 {
		since, err := strconv.ParseInt(parts[3], 10, 64)
		if err != nil || since <= 0 || cursor.last != 0 || cursor.before == 0 {
			return chatCursor{}, errors.New("invalid initial Telegram chat sync cursor")
		}
		cursor.since = since
	}
	if cursor.high == 0 && cursor.before == 0 || cursor.last < cursor.before && cursor.before <= cursor.high {
		return cursor, nil
	}
	return chatCursor{}, errors.New("invalid Telegram chat sync cursor")
}
