-- 回滚初始表结构（按依赖逆序删除）。
-- 不删除 vector 扩展，避免影响同一数据库中的其他应用。

DROP TABLE IF EXISTS model_configs;
DROP TABLE IF EXISTS message_citations;
DROP TABLE IF EXISTS messages;
DROP TABLE IF EXISTS conversations;
DROP TABLE IF EXISTS document_tasks;
DROP TABLE IF EXISTS document_chunks;
DROP TABLE IF EXISTS documents;
DROP TABLE IF EXISTS knowledge_base_members;
DROP TABLE IF EXISTS knowledge_bases;
DROP TABLE IF EXISTS users;
