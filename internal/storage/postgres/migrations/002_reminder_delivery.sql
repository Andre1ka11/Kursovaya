ALTER TABLE study_agent.reminders DROP CONSTRAINT reminders_status_check;
ALTER TABLE study_agent.reminders ADD CONSTRAINT reminders_status_check
    CHECK (status IN ('pending','sending','sent','canceled','failed'));
ALTER TABLE study_agent.reminders
    ADD COLUMN kind text NOT NULL DEFAULT 'manual' CHECK (kind IN ('manual','task_24h','task_3h','lesson_30m','snooze')),
    ADD COLUMN target_at timestamptz,
    ADD COLUMN next_attempt_at timestamptz,
    ADD COLUMN lease_token text,
    ADD COLUMN lease_until timestamptz,
    ADD COLUMN parent_id bigint REFERENCES study_agent.reminders(id) ON DELETE CASCADE,
    ADD CONSTRAINT reminders_lease_check CHECK ((status='sending') = (lease_token IS NOT NULL AND lease_until IS NOT NULL));

DROP INDEX study_agent.reminders_task_time;
DROP INDEX study_agent.reminders_lesson_time;
CREATE UNIQUE INDEX reminders_task_time ON study_agent.reminders(task_id,remind_at) WHERE task_id IS NOT NULL AND kind='manual';
CREATE UNIQUE INDEX reminders_lesson_time ON study_agent.reminders(lesson_id,remind_at) WHERE lesson_id IS NOT NULL AND kind='manual';
CREATE UNIQUE INDEX reminders_task_schedule ON study_agent.reminders(task_id,kind,target_at) WHERE kind IN ('task_24h','task_3h');
CREATE UNIQUE INDEX reminders_lesson_schedule ON study_agent.reminders(lesson_id,kind,target_at) WHERE kind='lesson_30m';
CREATE UNIQUE INDEX reminders_parent ON study_agent.reminders(parent_id) WHERE parent_id IS NOT NULL;
CREATE INDEX reminders_recovery ON study_agent.reminders(lease_until) WHERE status='sending';

CREATE TABLE study_agent.reminder_attempts (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    reminder_id bigint NOT NULL REFERENCES study_agent.reminders(id) ON DELETE CASCADE,
    started_at timestamptz NOT NULL,
    finished_at timestamptz,
    outcome text NOT NULL CHECK (outcome IN ('started','sent','retry','failed','canceled','interrupted')),
    error_code text NOT NULL DEFAULT '',
    CHECK ((outcome='started') = (finished_at IS NULL))
);
CREATE INDEX reminder_attempts_reminder ON study_agent.reminder_attempts(reminder_id,id);
