CREATE TABLE archive_attachment (
    id bigserial PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    event_id text NOT NULL UNIQUE,
    room_id text NOT NULL,
    sender text NOT NULL,
    sent_at timestamptz NOT NULL,
    message_type text NOT NULL,
    filename text,
    content_type text,
    media_url text,
    size_bytes bigint NOT NULL DEFAULT 0,
    status text NOT NULL CHECK (status IN ('stored', 'failed')),
    error text,
    content bytea,
    received_at timestamptz NOT NULL
);
CREATE INDEX archive_attachment_tenant_time_ix ON archive_attachment (tenant_id, sent_at DESC);
