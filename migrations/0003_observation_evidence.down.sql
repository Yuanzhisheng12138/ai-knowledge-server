-- 回滚 0003_observation_evidence。
ALTER TABLE message_citations DROP COLUMN IF EXISTS label;
ALTER TABLE message_citations DROP COLUMN IF EXISTS attachment_id;
ALTER TABLE message_citations DROP COLUMN IF EXISTS source_type;
DROP TABLE IF EXISTS message_attachments;
