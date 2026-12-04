package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"study-agent/internal/domain"
)

type importRecord struct {
	taskID            *int64
	appliedDue        *time.Time
	deadlineSentAt    *time.Time
	deadlineMessageID *int64
}

func (s *Store) ApplyImportedTask(ctx context.Context, item domain.ImportedTask) (domain.TaskImportOutcome, error) {
	var outcome domain.TaskImportOutcome
	err := s.WithinTx(ctx, func(tx *Store) error {
		var err error
		outcome, err = tx.applyImportedTask(ctx, item)
		return err
	})
	return outcome, err
}

func (s *Store) applyImportedTask(ctx context.Context, item domain.ImportedTask) (domain.TaskImportOutcome, error) {
	owner := item.Task.OwnerID
	deadlineSource := item.SourceID
	if item.DeadlineSourceID != 0 {
		deadlineSource = item.DeadlineSourceID
	}
	var sentAt time.Time
	var messageID int64
	err := s.db.QueryRow(ctx, `SELECT d.sent_at,d.message_id
FROM study_agent.messages m JOIN study_agent.messages d ON d.id=$4 AND d.owner_id=m.owner_id AND d.chat_id=m.chat_id
WHERE m.owner_id=$1 AND m.chat_id=$2 AND m.id=$3`,
		owner, item.ChatID, item.SourceID, deadlineSource).Scan(&sentAt, &messageID)
	if err != nil {
		return 0, dbError(err)
	}

	// Serialize imports for this key, including the first one when no row exists.
	_, err = s.db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
        'study-agent.task-import:' || $1::bigint::text || ':' || $2::bigint::text || ':' || $3::text,0))`,
		owner, item.ChatID, item.Fingerprint)
	if err != nil {
		return 0, dbError(err)
	}

	var record importRecord
	err = s.db.QueryRow(ctx, `SELECT task_id,applied_due_at,deadline_sent_at,deadline_message_id
FROM study_agent.task_imports WHERE owner_id=$1 AND chat_id=$2 AND fingerprint=$3`, owner, item.ChatID, item.Fingerprint).
		Scan(&record.taskID, &record.appliedDue, &record.deadlineSentAt, &record.deadlineMessageID)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.createImportedTask(ctx, item, sentAt, messageID)
	}
	if err != nil {
		return 0, dbError(err)
	}
	if record.taskID == nil {
		return domain.ImportDeleted, nil
	}

	// Lock the task first, in the same order as DeleteTask and its foreign key action.
	current, err := scanTask(s.db.QueryRow(ctx, "SELECT "+taskColumns+" FROM study_agent.tasks WHERE owner_id=$1 AND id=$2 FOR UPDATE", owner, *record.taskID))
	if errors.Is(err, ErrNotFound) {
		return domain.ImportDeleted, nil
	}
	if err != nil {
		return 0, err
	}
	if current.Subject == "" && item.Task.Subject != "" {
		_, err := s.db.Exec(ctx, "UPDATE study_agent.tasks SET subject=$3,updated_at=now() WHERE owner_id=$1 AND id=$2",
			owner, current.ID, item.Task.Subject)
		if err != nil {
			return 0, dbError(err)
		}
	}
	linked, err := s.linkTaskMessage(ctx, owner, current.ID, item.SourceID)
	if err != nil {
		return 0, err
	}
	if err := s.linkRelatedMessages(ctx, item, current.ID); err != nil {
		return 0, err
	}
	if !linked && item.DeadlineSourceID == 0 {
		return domain.ImportRepeated, nil
	}

	outcome := domain.ImportRepeated
	if linked {
		outcome = domain.ImportLinked
	}
	due := item.Task.DueAt
	newer := record.deadlineSentAt == nil || sentAt.After(*record.deadlineSentAt) ||
		(sentAt.Equal(*record.deadlineSentAt) && messageID > *record.deadlineMessageID)
	if current.Status != domain.TaskTodo || due == nil || !newer || !sameImportDeadline(current.DueAt, record.appliedDue) {
		return outcome, nil
	}
	if !sameImportDeadline(current.DueAt, due) {
		if _, err := s.SetTaskDeadline(ctx, owner, current.ID, due); err != nil {
			return 0, err
		}
		outcome = domain.ImportDeadlineUpdated
	}
	_, err = s.db.Exec(ctx, `UPDATE study_agent.task_imports
SET applied_due_at=$4,deadline_sent_at=$5,deadline_message_id=$6
WHERE owner_id=$1 AND chat_id=$2 AND fingerprint=$3`, owner, item.ChatID, item.Fingerprint, due, sentAt, messageID)
	return outcome, dbError(err)
}

func (s *Store) createImportedTask(ctx context.Context, item domain.ImportedTask, sentAt time.Time, messageID int64) (domain.TaskImportOutcome, error) {
	task, err := s.CreateTask(ctx, item.Task)
	if err != nil {
		return 0, err
	}
	if err := s.LinkTaskMessage(ctx, item.Task.OwnerID, task.ID, item.SourceID); err != nil {
		return 0, err
	}
	if err := s.linkRelatedMessages(ctx, item, task.ID); err != nil {
		return 0, err
	}
	var deadlineSentAt *time.Time
	var deadlineMessageID *int64
	if task.DueAt != nil {
		deadlineSentAt, deadlineMessageID = &sentAt, &messageID
	}
	_, err = s.db.Exec(ctx, `INSERT INTO study_agent.task_imports
(owner_id,chat_id,fingerprint,task_id,applied_due_at,deadline_sent_at,deadline_message_id)
VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		item.Task.OwnerID, item.ChatID, item.Fingerprint, task.ID, task.DueAt, deadlineSentAt, deadlineMessageID)
	return domain.ImportCreated, dbError(err)
}

func (s *Store) linkRelatedMessages(ctx context.Context, item domain.ImportedTask, taskID int64) error {
	if len(item.RelatedSourceIDs) == 0 {
		return nil
	}
	_, err := s.db.Exec(ctx, `INSERT INTO study_agent.task_sources (owner_id,task_id,message_id)
SELECT owner_id,$3,id FROM study_agent.messages WHERE owner_id=$1 AND chat_id=$2 AND id=ANY($4::bigint[])
ON CONFLICT DO NOTHING`, item.Task.OwnerID, item.ChatID, taskID, item.RelatedSourceIDs)
	return dbError(err)
}

func sameImportDeadline(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}
