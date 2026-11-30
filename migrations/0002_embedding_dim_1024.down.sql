-- 0002 回滚：把 embedding 改回 1536 维
--
-- 警告：会丢弃所有 1024 维向量（维度不兼容），文档会被重新置为 pending，
-- 需要用 1536 维模型重新向量化。元数据列保留，仅清空取值。

DROP INDEX IF EXISTS idx_chunks_embedding_hnsw;
ALTER TABLE document_chunks DROP COLUMN IF EXISTS embedding;
ALTER TABLE document_chunks ADD COLUMN embedding vector(1536);
CREATE INDEX IF NOT EXISTS idx_chunks_embedding_hnsw
    ON document_chunks USING hnsw (embedding vector_cosine_ops)
    WITH (m = 16, ef_construction = 64);

UPDATE document_chunks SET embedding_model = '', embedding_version = '', embedding_dimension = 0;

DELETE FROM document_tasks WHERE status = 'pending';
UPDATE documents
SET status = 'pending',
    error_message = '',
    chunk_count = 0,
    page_count = 0,
    updated_at = now();
INSERT INTO document_tasks (document_id, knowledge_base_id, type, status)
SELECT id, knowledge_base_id, 'ingest', 'pending' FROM documents;
