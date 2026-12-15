CREATE TABLE archive_attachment (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    event_id TEXT NOT NULL UNIQUE,
    room_id TEXT NOT NULL,
    sender TEXT NOT NULL,
    sent_at TEXT NOT NULL,
    message_type TEXT NOT NULL,
    filename TEXT,
    content_type TEXT,
    media_url TEXT,
    size_bytes INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL CHECK (status IN ('stored', 'failed')),
    error TEXT,
    content BLOB,
    received_at TEXT NOT NULL
);
CREATE INDEX archive_attachment_tenant_time_ix ON archive_attachment (tenant_id, sent_at DESC);
