-- 会话观测证据：在提问时附带 Grafana 监控截图或面板链接。
--
-- message_attachments 保存附件本体引用（对象存储 key）与视觉模型抽取出的结构化证据；
-- message_citations 增加 source_type / attachment_id / label，用于把“截图证据”
-- 和“文档片段”放在同一个引用列表里展示。

CREATE TABLE IF NOT EXISTS message_attachments (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    message_id    UUID         NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    kind          VARCHAR(32)  NOT NULL DEFAULT 'image',
    filename      VARCHAR(512) NOT NULL DEFAULT '',
    mime_type     VARCHAR(128) NOT NULL DEFAULT '',
    size_bytes    BIGINT       NOT NULL DEFAULT 0,
    storage_key   VARCHAR(1024) NOT NULL DEFAULT '',
    source_url    VARCHAR(2048) NOT NULL DEFAULT '',
    ocr_model     VARCHAR(128) NOT NULL DEFAULT '',
    ocr_status    VARCHAR(32)  NOT NULL DEFAULT 'pending',
    ocr_error     TEXT         NOT NULL DEFAULT '',
    evidence_json JSONB        NOT NULL DEFAULT '{}'::jsonb,
    created_at    TIMESTAMPTZ  NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ  NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_message_attachments_message ON message_attachments(message_id);

ALTER TABLE message_citations ADD COLUMN IF NOT EXISTS source_type VARCHAR(32) NOT NULL DEFAULT 'document';
ALTER TABLE message_citations ADD COLUMN IF NOT EXISTS attachment_id UUID;
ALTER TABLE message_citations ADD COLUMN IF NOT EXISTS label VARCHAR(512) NOT NULL DEFAULT '';
