ALTER TABLE study_agent.messages ADD COLUMN analyzed_at timestamptz;
CREATE INDEX messages_pending_analysis ON study_agent.messages (owner_id, chat_id, sent_at, message_id)
    WHERE analyzed_at IS NULL;
CREATE INDEX messages_topic_history ON study_agent.messages (owner_id, chat_id, topic_id, sent_at, message_id);
