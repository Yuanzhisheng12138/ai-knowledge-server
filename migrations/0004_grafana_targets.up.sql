CREATE TABLE knowledge_base_grafana_targets (
    knowledge_base_id UUID NOT NULL REFERENCES knowledge_bases(id) ON DELETE CASCADE,
    alias VARCHAR(64) NOT NULL,
    url TEXT NOT NULL,
    query_index INTEGER NOT NULL DEFAULT 0 CHECK (query_index >= 0),
    PRIMARY KEY (knowledge_base_id, alias)
);
