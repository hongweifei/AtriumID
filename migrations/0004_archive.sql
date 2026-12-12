ALTER TABLE collaboration_space ADD COLUMN encrypted boolean NOT NULL DEFAULT false;

CREATE TABLE archive_message (
    id bigserial PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    room_id text NOT NULL,
    event_id text NOT NULL UNIQUE,
    sender text NOT NULL,
    sent_at timestamptz NOT NULL,
    body text NOT NULL,
    message_type text NOT NULL,
    received_at timestamptz NOT NULL
);
CREATE INDEX archive_message_tenant_time_ix ON archive_message (tenant_id, sent_at DESC);
CREATE INDEX archive_message_room_ix ON archive_message (tenant_id, room_id, sent_at DESC);
