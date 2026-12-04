package postgres

import (
	"context"
	"slices"
	"sort"
	"time"

	"study-agent/internal/domain"
)

const chatMessageColumns = "id,owner_id,chat_id,message_id,text,sent_at,topic_id,topic_title"

func (s *Store) PendingChatBatch(ctx context.Context, owner, chat int64, from, until time.Time) (domain.ChatBatch, error) {
	var batch domain.ChatBatch
	rows, err := s.db.Query(ctx, `SELECT `+chatMessageColumns+` FROM study_agent.messages
WHERE owner_id=$1 AND chat_id=$2 AND sent_at>=$3 AND sent_at<$4 AND analyzed_at IS NULL
AND topic_id=(SELECT topic_id FROM study_agent.messages
    WHERE owner_id=$1 AND chat_id=$2 AND sent_at>=$3 AND sent_at<$4 AND analyzed_at IS NULL
    ORDER BY sent_at,message_id LIMIT 1)
ORDER BY sent_at,message_id LIMIT 12`, owner, chat, from, until)
	if err != nil {
		return batch, dbError(err)
	}
	batch.Pending, err = collectMessages(rows)
	if err != nil || len(batch.Pending) == 0 {
		return batch, err
	}
	first := batch.Pending[0]
	rows, err = s.db.Query(ctx, `SELECT `+chatMessageColumns+` FROM study_agent.messages
WHERE owner_id=$1 AND chat_id=$2 AND topic_id=$3 AND sent_at>=$4 AND (sent_at,message_id)<($5,$6)
ORDER BY sent_at DESC,message_id DESC LIMIT 4`, owner, chat, first.TopicID, from, first.SentAt, first.MessageID)
	if err != nil {
		return batch, dbError(err)
	}
	batch.Context, err = collectMessages(rows)
	slices.Reverse(batch.Context)
	return batch, err
}

func (s *Store) CommitChatBatch(ctx context.Context, batch domain.ChatBatch, tasks []domain.ImportedTask) ([]domain.TaskImportOutcome, error) {
	if len(batch.Pending) == 0 {
		return nil, ErrInvalid
	}
	owner, chat := batch.Pending[0].OwnerID, batch.Pending[0].ChatID
	pending := make(map[int64]domain.Message, len(batch.Pending))
	ids := make([]int64, 0, len(batch.Pending))
	for _, m := range batch.Pending {
		if m.OwnerID != owner || m.ChatID != chat {
			return nil, ErrInvalid
		}
		pending[m.ID] = m
		ids = append(ids, m.ID)
	}
	ordered := slices.Clone(tasks)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Fingerprint < ordered[j].Fingerprint })
	outcomes := make([]domain.TaskImportOutcome, 0, len(tasks))
	err := s.WithinTx(ctx, func(tx *Store) error {
		current, err := tx.lockPendingMessages(ctx, owner, chat, ids)
		if err != nil {
			return err
		}
		if len(current) != len(pending) {
			return ErrConflict
		}
		for _, m := range current {
			original := pending[m.ID]
			if m.Text != original.Text || m.TopicID != original.TopicID || m.TopicTitle != original.TopicTitle || !m.SentAt.Equal(original.SentAt) {
				return ErrConflict
			}
		}
		for _, task := range ordered {
			if _, ok := pending[task.SourceID]; !ok || task.Task.OwnerID != owner || task.ChatID != chat {
				return ErrInvalid
			}
			outcome, err := tx.applyImportedTask(ctx, task)
			if err != nil {
				return err
			}
			outcomes = append(outcomes, outcome)
		}
		_, err = tx.db.Exec(ctx, `UPDATE study_agent.messages SET analyzed_at=now()
WHERE owner_id=$1 AND chat_id=$2 AND id=ANY($3::bigint[])`, owner, chat, ids)
		return dbError(err)
	})
	if err != nil {
		return nil, err
	}
	return outcomes, nil
}

func (s *Store) lockPendingMessages(ctx context.Context, owner, chat int64, ids []int64) ([]domain.Message, error) {
	rows, err := s.db.Query(ctx, `SELECT `+chatMessageColumns+` FROM study_agent.messages
WHERE owner_id=$1 AND chat_id=$2 AND analyzed_at IS NULL AND id=ANY($3::bigint[])
ORDER BY id FOR UPDATE`, owner, chat, ids)
	if err != nil {
		return nil, dbError(err)
	}
	return collectMessages(rows)
}
