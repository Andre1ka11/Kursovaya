ALTER TABLE study_agent.messages
    ADD COLUMN topic_id bigint NOT NULL DEFAULT 0 CHECK (topic_id >= 0),
    ADD COLUMN topic_title text NOT NULL DEFAULT '';
