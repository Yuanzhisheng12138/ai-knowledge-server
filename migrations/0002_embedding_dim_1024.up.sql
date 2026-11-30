-- 0002: 向量维度切换到 BGE-M3 稠密向量（1024 维）
--
-- 重要：1536 维旧向量与 1024 维模型不兼容，无法复用。
-- 本迁移会清空 document_chunks 并删除全部旧向量，随后把所有文档重置为
-- pending 并重新入队，由 worker 重新解析 + 向量化。
-- 执行前请确认可以重新处理全部文档（原始文件仍保存在对象存储中）。

-- 1. 记录向量来源的元数据列
ALTER TABLE document_chunks ADD COLUMN IF NOT EXISTS embedding_model VARCHAR(128) NOT NULL DEFAULT '';
ALTER TABLE document_chunks ADD COLUMN IF NOT EXISTS embedding_version VARCHAR(64) NOT NULL DEFAULT '';
ALTER TABLE document_chunks ADD COLUMN IF NOT EXISTS embedding_dimension INTEGER NOT NULL DEFAULT 0;

-- 2. 删除旧索引与旧向量（维度不兼容，不能保留）
DROP INDEX IF EXISTS idx_chunks_embedding_hnsw;
DELETE FROM document_chunks;
ALTER TABLE document_chunks DROP COLUMN IF EXISTS embedding;

-- 3. 重建为 1024 维并重建 HNSW 索引（余弦距离）
ALTER TABLE document_chunks ADD COLUMN embedding vector(1024);
CREATE INDEX IF NOT EXISTS idx_chunks_embedding_hnsw
    ON document_chunks USING hnsw (embedding vector_cosine_ops)
    WITH (m = 16, ef_construction = 64);

-- 4. 清空待处理任务，避免重复，然后为所有文档重新入队
DELETE FROM document_tasks WHERE status = 'pending';
UPDATE documents
SET status = 'pending',
    error_message = '',
    chunk_count = 0,
    page_count = 0,
    updated_at = now();
INSERT INTO document_tasks (document_id, knowledge_base_id, type, status)
SELECT id, knowledge_base_id, 'ingest', 'pending' FROM documents;
