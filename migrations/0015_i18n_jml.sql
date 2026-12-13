ALTER TABLE app_tenant
    ADD COLUMN locale text NOT NULL DEFAULT 'zh-CN'
        CHECK (locale IN ('zh-CN', 'en-US'));

ALTER TABLE app_user
    ADD COLUMN locale text
        CHECK (locale IS NULL OR locale IN ('zh-CN', 'en-US'));

-- Idempotency record for signed Joiner/Mover/Leaver ingestion. The row is written in
-- the same transaction as the side effects, so a retry sees either the completed
-- result or nothing at all.
CREATE TABLE jml_event (
    event_id text PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    event_type text NOT NULL CHECK (event_type IN ('joiner', 'mover', 'leaver')),
    occurred_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL,
    user_id uuid,
    payload jsonb NOT NULL,
    result jsonb NOT NULL DEFAULT '{}'::jsonb
);
CREATE INDEX jml_event_tenant_ix ON jml_event (tenant_id, occurred_at DESC);
