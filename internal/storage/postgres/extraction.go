package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"study-agent/internal/domain"
)

func (s *Store) ListMessagesForExtraction(ctx context.Context, owner, chat, afterID int64, from, until time.Time, limit int) ([]domain.Message, error) {
	if owner <= 0 || chat == 0 || afterID < 0 || !from.Before(until) || limit < 1 || limit > 100 {
		return nil, domain.ErrInvalid
	}
	rows, err := s.db.Query(ctx, `SELECT id,owner_id,chat_id,message_id,text,sent_at,topic_id,topic_title FROM study_agent.messages
WHERE owner_id=$1 AND chat_id=$2 AND id>$3 AND sent_at>=$4 AND sent_at<$5
ORDER BY id LIMIT $6`, owner, chat, afterID, from, until, limit)
	if err != nil {
		return nil, dbError(err)
	}
	return collectMessages(rows)
}

func collectMessages(rows pgx.Rows) ([]domain.Message, error) {
	defer rows.Close()
	var messages []domain.Message
	for rows.Next() {
		var m domain.Message
		if err := rows.Scan(&m.ID, &m.OwnerID, &m.ChatID, &m.MessageID, &m.Text, &m.SentAt, &m.TopicID, &m.TopicTitle); err != nil {
			return nil, dbError(err)
		}
		messages = append(messages, m)
	}
	return messages, dbError(rows.Err())
}
