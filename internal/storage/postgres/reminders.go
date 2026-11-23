package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"study-agent/internal/domain"
)

const reminderColumns = `id,owner_id,task_id,lesson_id,remind_at,status,attempts,last_attempt_at,sent_at,kind,target_at,next_attempt_at,parent_id`

func scanReminder(row scanner) (domain.Reminder, error) {
	var r domain.Reminder
	err := row.Scan(&r.ID, &r.OwnerID, &r.TaskID, &r.LessonID, &r.RemindAt, &r.Status, &r.Attempts, &r.LastAttemptAt, &r.SentAt, &r.Kind, &r.TargetAt, &r.NextAttemptAt, &r.ParentID)
	return r, dbError(err)
}

// ReconcileReminders backfills schedules, cancels stale deadlines and coalesces missed notices.
func (s *Store) ReconcileReminders(ctx context.Context, now time.Time, owners []int64) error {
	return s.WithinTx(ctx, func(tx *Store) error {
		_, err := tx.db.Exec(ctx, `UPDATE study_agent.reminders r
SET status='canceled',lease_token=NULL,lease_until=NULL
WHERE r.owner_id=ANY($2::bigint[]) AND status IN ('pending','sending') AND (
 (r.task_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM study_agent.tasks t WHERE t.id=r.task_id AND t.owner_id=r.owner_id AND t.status='todo'
 AND (t.due_at IS NULL OR t.due_at>$1) AND (r.target_at IS NULL OR r.target_at=t.due_at)))
 OR (r.lesson_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM study_agent.lessons l WHERE l.id=r.lesson_id AND l.owner_id=r.owner_id AND l.starts_at>$1 AND (r.target_at IS NULL OR r.target_at=l.starts_at)))
)`, now, owners)
		if err != nil {
			return dbError(err)
		}
		_, err = tx.db.Exec(ctx, `INSERT INTO study_agent.reminders(owner_id,task_id,remind_at,kind,target_at)
SELECT t.owner_id,t.id,t.due_at-v.delta,v.kind,t.due_at FROM study_agent.tasks t
CROSS JOIN (VALUES ('task_24h',interval '24 hours'),('task_3h',interval '3 hours')) v(kind,delta)
WHERE t.owner_id=ANY($2::bigint[]) AND t.status='todo' AND t.due_at>$1
ON CONFLICT (task_id,kind,target_at) WHERE kind IN ('task_24h','task_3h')
DO UPDATE SET status='pending',next_attempt_at=NULL,lease_token=NULL,lease_until=NULL
WHERE reminders.status='canceled'`, now, owners)
		if err != nil {
			return dbError(err)
		}
		_, err = tx.db.Exec(ctx, `INSERT INTO study_agent.reminders(owner_id,lesson_id,remind_at,kind,target_at)
SELECT owner_id,id,starts_at-interval '30 minutes','lesson_30m',starts_at FROM study_agent.lessons
WHERE owner_id=ANY($2::bigint[]) AND starts_at>$1
ON CONFLICT (lesson_id,kind,target_at) WHERE kind='lesson_30m'
DO UPDATE SET status='pending',next_attempt_at=NULL,lease_token=NULL,lease_until=NULL
WHERE reminders.status='canceled'`, now, owners)
		if err != nil {
			return dbError(err)
		}
		_, err = tx.db.Exec(ctx, `UPDATE study_agent.reminders old SET status='canceled',lease_token=NULL,lease_until=NULL
WHERE old.owner_id=ANY($2::bigint[]) AND old.kind IN ('task_24h','task_3h')
AND (old.status='pending' OR (old.status='sending' AND old.lease_until<=$1))
AND EXISTS (SELECT 1 FROM study_agent.reminders newer WHERE newer.task_id=old.task_id AND newer.target_at=old.target_at
AND newer.kind IN ('task_24h','task_3h') AND newer.remind_at>old.remind_at AND newer.remind_at<=$1
AND newer.status IN ('pending','sending','sent','failed'))`, now, owners)
		if err != nil {
			return dbError(err)
		}
		_, err = tx.db.Exec(ctx, `UPDATE study_agent.reminder_attempts a SET outcome='canceled',finished_at=$1
FROM study_agent.reminders r WHERE a.reminder_id=r.id AND r.owner_id=ANY($2::bigint[])
AND r.status='canceled' AND a.outcome='started'`, now, owners)
		return dbError(err)
	})
}

// ClaimReminder leases one item and persists the attempt before contacting Telegram.
func (s *Store) ClaimReminder(ctx context.Context, now time.Time, owners []int64) (domain.ReminderDelivery, error) {
	var d domain.ReminderDelivery
	err := s.WithinTx(ctx, func(tx *Store) error {
		var id int64
		err := tx.db.QueryRow(ctx, `SELECT r.id FROM study_agent.reminders r
WHERE r.owner_id=ANY($2::bigint[]) AND r.remind_at<=$1 AND (r.next_attempt_at IS NULL OR r.next_attempt_at<=$1)
AND (r.status='pending' OR (r.status='sending' AND r.lease_until<=$1))
ORDER BY r.remind_at,r.id LIMIT 1 FOR UPDATE SKIP LOCKED`, now, owners).Scan(&id)
		if err != nil {
			return dbError(err)
		}
		_, err = tx.db.Exec(ctx, `UPDATE study_agent.reminder_attempts SET outcome='interrupted',finished_at=$2
WHERE reminder_id=$1 AND outcome='started'`, id, now)
		if err != nil {
			return dbError(err)
		}
		var token [16]byte
		if _, err := rand.Read(token[:]); err != nil {
			return errors.New("cannot create reminder lease")
		}
		d.LeaseToken = hex.EncodeToString(token[:])
		d.Reminder, err = scanReminder(tx.db.QueryRow(ctx, `UPDATE study_agent.reminders SET status='sending',attempts=attempts+1,
last_attempt_at=$2::timestamptz,lease_token=$3,lease_until=$2::timestamptz+interval '1 minute' WHERE id=$1 RETURNING `+reminderColumns, id, now, d.LeaseToken))
		if err != nil {
			return err
		}
		err = tx.db.QueryRow(ctx, `SELECT COALESCE(t.title,l.title),COALESCE(t.due_at,l.starts_at)
FROM study_agent.reminders r LEFT JOIN study_agent.tasks t ON t.id=r.task_id
LEFT JOIN study_agent.lessons l ON l.id=r.lesson_id WHERE r.id=$1`, id).Scan(&d.Title, &d.TargetAt)
		if err != nil {
			return dbError(err)
		}
		err = tx.db.QueryRow(ctx, `INSERT INTO study_agent.reminder_attempts(reminder_id,started_at,outcome)
VALUES ($1,$2,'started') RETURNING id`, id, now).Scan(&d.AttemptID)
		return dbError(err)
	})
	return d, err
}

// ReminderActive checks cancellation and current deadline again immediately before sending.
func (s *Store) ReminderActive(ctx context.Context, d domain.ReminderDelivery, now time.Time) (bool, error) {
	var active bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM study_agent.reminders r
LEFT JOIN study_agent.tasks t ON t.id=r.task_id LEFT JOIN study_agent.lessons l ON l.id=r.lesson_id
WHERE r.id=$1 AND r.owner_id=$2 AND r.status='sending' AND r.lease_token=$3 AND r.lease_until>$4
AND ((r.task_id IS NOT NULL AND t.status='todo' AND (t.due_at IS NULL OR t.due_at>$4) AND (r.target_at IS NULL OR r.target_at=t.due_at))
OR (r.lesson_id IS NOT NULL AND l.starts_at>$4 AND (r.target_at IS NULL OR r.target_at=l.starts_at))))`,
		d.Reminder.ID, d.Reminder.OwnerID, d.LeaseToken, now).Scan(&active)
	return active, dbError(err)
}

func (s *Store) FinishReminder(ctx context.Context, d domain.ReminderDelivery, result domain.DeliveryResult, now time.Time) error {
	status := map[string]string{"sent": "sent", "retry": "pending", "interrupted": "pending", "failed": "failed", "canceled": "canceled"}[result.Outcome]
	if status == "" {
		return ErrInvalid
	}
	return s.WithinTx(ctx, func(tx *Store) error {
		var current string
		var token *string
		err := tx.db.QueryRow(ctx, "SELECT status,lease_token FROM study_agent.reminders WHERE id=$1 AND owner_id=$2 FOR UPDATE", d.Reminder.ID, d.Reminder.OwnerID).Scan(&current, &token)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return dbError(err)
		}
		outcome := result.Outcome
		if current == "sending" && token != nil && *token == d.LeaseToken {
			_, err = tx.db.Exec(ctx, `UPDATE study_agent.reminders SET status=$2,next_attempt_at=$3,
sent_at=CASE WHEN $2='sent' THEN $4::timestamptz ELSE NULL END,lease_token=NULL,lease_until=NULL WHERE id=$1`, d.Reminder.ID, status, result.RetryAt, now)
			if err != nil {
				return dbError(err)
			}
		} else if current == "canceled" {
			outcome = "canceled"
		} else {
			outcome = "interrupted"
		}
		_, err = tx.db.Exec(ctx, `UPDATE study_agent.reminder_attempts SET outcome=$2,error_code=$3,finished_at=$4
WHERE id=$1 AND reminder_id=$5 AND outcome='started'`, d.AttemptID, outcome, result.ErrorCode, now, d.Reminder.ID)
		return dbError(err)
	})
}

func (s *Store) DeferReminder(ctx context.Context, d domain.ReminderDelivery, until, now time.Time) error {
	return s.FinishReminder(ctx, d, domain.DeliveryResult{Outcome: "retry", ErrorCode: "quiet_hours", RetryAt: &until}, now)
}

func (s *Store) SnoozeReminder(ctx context.Context, owner, id int64, now time.Time) (domain.Reminder, error) {
	var child domain.Reminder
	err := s.WithinTx(ctx, func(tx *Store) error {
		parent, err := scanReminder(tx.db.QueryRow(ctx, "SELECT "+reminderColumns+" FROM study_agent.reminders WHERE owner_id=$1 AND id=$2 FOR UPDATE", owner, id))
		if err != nil {
			return err
		}
		if parent.Status != "sent" {
			return ErrInvalid
		}
		var active bool
		var target *time.Time
		err = tx.db.QueryRow(ctx, `SELECT COALESCE(t.due_at,l.starts_at),
COALESCE(t.status='todo',l.starts_at>$2) FROM study_agent.reminders r
LEFT JOIN study_agent.tasks t ON t.id=r.task_id LEFT JOIN study_agent.lessons l ON l.id=r.lesson_id
WHERE r.id=$1`, id, now).Scan(&target, &active)
		if err != nil {
			return dbError(err)
		}
		if !active || (parent.TargetAt != nil && (target == nil || !parent.TargetAt.Equal(*target))) {
			return ErrNotFound
		}
		child, err = scanReminder(tx.db.QueryRow(ctx, "SELECT "+reminderColumns+" FROM study_agent.reminders WHERE parent_id=$1", id))
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		at := now.Add(time.Hour)
		if target != nil && !at.Before(*target) {
			return ErrInvalid
		}
		child, err = scanReminder(tx.db.QueryRow(ctx, `INSERT INTO study_agent.reminders(owner_id,task_id,lesson_id,remind_at,kind,target_at,parent_id)
VALUES ($1,$2,$3,$4,'snooze',$5,$6) RETURNING `+reminderColumns, owner, parent.TaskID, parent.LessonID, at, target, id))
		return err
	})
	return child, err
}

func (s *Store) CreateReminder(ctx context.Context, r domain.Reminder) (domain.Reminder, error) {
	return scanReminder(s.db.QueryRow(ctx, `INSERT INTO study_agent.reminders (owner_id,task_id,lesson_id,remind_at)
VALUES ($1,$2,$3,$4) RETURNING `+reminderColumns, r.OwnerID, r.TaskID, r.LessonID, r.RemindAt))
}

func (s *Store) Reminder(ctx context.Context, ownerID, id int64) (domain.Reminder, error) {
	return scanReminder(s.db.QueryRow(ctx, "SELECT "+reminderColumns+" FROM study_agent.reminders WHERE owner_id=$1 AND id=$2", ownerID, id))
}

// RecordReminderAttempt stores delivery progress; the scheduler will use this in stage 5.
func (s *Store) RecordReminderAttempt(ctx context.Context, ownerID, id int64, sent bool) (domain.Reminder, error) {
	return scanReminder(s.db.QueryRow(ctx, `UPDATE study_agent.reminders
SET attempts=attempts+1, last_attempt_at=now(), status=CASE WHEN $3 THEN 'sent' ELSE 'pending' END,
sent_at=CASE WHEN $3 THEN now() ELSE NULL END
WHERE owner_id=$1 AND id=$2 AND status='pending' RETURNING `+reminderColumns, ownerID, id, sent))
}
