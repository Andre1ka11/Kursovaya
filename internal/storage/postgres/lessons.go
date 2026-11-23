package postgres

import (
	"context"
	"time"

	"study-agent/internal/domain"
)

// ReplaceLessons refreshes only the selected owner's source. Past lessons are retained.
func (s *Store) ReplaceLessons(ctx context.Context, owner int64, source string, from time.Time, items []domain.Lesson) error {
	if owner <= 0 || (source != "yaml" && source != "ical") {
		return domain.ErrInvalid
	}
	return s.WithinTx(ctx, func(tx *Store) error {
		_, err := tx.db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('lessons:' || $1::bigint::text || ':' || $2, 0))`, owner, source)
		if err != nil {
			return dbError(err)
		}
		ids := make([]string, 0, len(items))
		seen := make(map[string]bool, len(items))
		for _, l := range items {
			if seen[l.SourceID] || l.StartsAt.Before(from) {
				return domain.ErrInvalid
			}
			l.OwnerID, l.Source = owner, source
			if _, err := tx.SaveLesson(ctx, l); err != nil {
				return err
			}
			seen[l.SourceID] = true
			ids = append(ids, l.SourceID)
		}
		_, err = tx.db.Exec(ctx, `DELETE FROM study_agent.lessons
WHERE owner_id=$1 AND source=$2 AND starts_at>=$3 AND NOT (source_id=ANY($4::text[]))`, owner, source, from, ids)
		if err != nil {
			return dbError(err)
		}
		_, err = tx.db.Exec(ctx, `WITH canceled AS (
UPDATE study_agent.reminders r SET status='canceled',lease_token=NULL,lease_until=NULL
FROM study_agent.lessons l
WHERE r.lesson_id=l.id AND r.owner_id=l.owner_id AND l.owner_id=$1 AND l.source=$2
AND r.status IN ('pending','sending') AND r.target_at IS NOT NULL AND r.target_at<>l.starts_at
RETURNING r.id
) UPDATE study_agent.reminder_attempts a SET outcome='canceled',finished_at=now()
FROM canceled WHERE a.reminder_id=canceled.id AND a.outcome='started'`, owner, source)
		return dbError(err)
	})
}

func (s *Store) FindLessons(ctx context.Context, owner int64, from, before time.Time, limit, offset int) ([]domain.Lesson, error) {
	if limit < 1 || limit > 100 || offset < 0 || !before.After(from) {
		return nil, domain.ErrInvalid
	}
	rows, err := s.db.Query(ctx, `SELECT id,owner_id,source,source_id,title,location,starts_at,ends_at
FROM study_agent.lessons WHERE owner_id=$1 AND starts_at>=$2 AND starts_at<$3
ORDER BY starts_at,id LIMIT $4 OFFSET $5`, owner, from, before, limit, offset)
	if err != nil {
		return nil, dbError(err)
	}
	defer rows.Close()
	var lessons []domain.Lesson
	for rows.Next() {
		var l domain.Lesson
		if err := rows.Scan(&l.ID, &l.OwnerID, &l.Source, &l.SourceID, &l.Title, &l.Location, &l.StartsAt, &l.EndsAt); err != nil {
			return nil, dbError(err)
		}
		lessons = append(lessons, l)
	}
	return lessons, dbError(rows.Err())
}
