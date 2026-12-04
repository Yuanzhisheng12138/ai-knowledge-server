ALTER TABLE knowledge_base_grafana_targets
    ADD COLUMN question_keywords JSONB NOT NULL DEFAULT '[]'::jsonb;
