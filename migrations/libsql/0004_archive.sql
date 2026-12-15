ALTER TABLE collaboration_space ADD COLUMN encrypted INTEGER NOT NULL DEFAULT 0 CHECK (encrypted IN (0, 1));

CREATE TABLE archive_message (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    room_id TEXT NOT NULL,
    event_id TEXT NOT NULL UNIQUE,
    sender TEXT NOT NULL,
    sent_at TEXT NOT NULL,
    body TEXT NOT NULL,
    message_type TEXT NOT NULL,
    received_at TEXT NOT NULL
);
CREATE INDEX archive_message_tenant_time_ix ON archive_message (tenant_id, sent_at DESC);
CREATE INDEX archive_message_room_ix ON archive_message (tenant_id, room_id, sent_at DESC);
