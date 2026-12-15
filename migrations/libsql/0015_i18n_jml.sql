ALTER TABLE app_tenant
    ADD COLUMN locale TEXT NOT NULL DEFAULT 'zh-CN'
        CHECK (locale IN ('zh-CN', 'en-US'));

ALTER TABLE app_user
    ADD COLUMN locale TEXT
        CHECK (locale IS NULL OR locale IN ('zh-CN', 'en-US'));

-- Idempotency record for signed Joiner/Mover/Leaver ingestion. The row is written in
-- the same transaction as the side effects, so a retry sees either the completed
-- result or nothing at all.
CREATE TABLE jml_event (
    event_id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    event_type TEXT NOT NULL CHECK (event_type IN ('joiner', 'mover', 'leaver')),
    occurred_at TEXT NOT NULL,
    received_at TEXT NOT NULL,
    user_id TEXT,
    payload TEXT NOT NULL CHECK (json_valid(payload)),
    result TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(result))
);
CREATE INDEX jml_event_tenant_ix ON jml_event (tenant_id, occurred_at DESC);
