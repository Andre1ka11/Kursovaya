CREATE TABLE study_agent.task_imports (
    owner_id bigint NOT NULL CHECK (owner_id > 0),
    chat_id bigint NOT NULL CHECK (chat_id <> 0),
    fingerprint text NOT NULL CHECK (length(fingerprint) = 64),
    task_id bigint,
    applied_due_at timestamptz,
    deadline_sent_at timestamptz,
    deadline_message_id bigint,
    PRIMARY KEY (owner_id, chat_id, fingerprint),
    UNIQUE (owner_id, task_id),
    FOREIGN KEY (owner_id, task_id) REFERENCES study_agent.tasks (owner_id, id) ON DELETE SET NULL (task_id),
    CHECK ((applied_due_at IS NULL AND deadline_sent_at IS NULL AND deadline_message_id IS NULL)
        OR (applied_due_at IS NOT NULL AND deadline_sent_at IS NOT NULL AND deadline_message_id IS NOT NULL))
);
