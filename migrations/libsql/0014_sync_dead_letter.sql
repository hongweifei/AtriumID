CREATE TABLE matrix_dead_letter (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    event_seq INTEGER NOT NULL,
    event_id TEXT NOT NULL,
    tenant_id TEXT,
    kind TEXT NOT NULL,
    handler TEXT NOT NULL,
    last_error TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 1 CHECK (attempts > 0),
    first_failed_at TEXT NOT NULL,
    last_failed_at TEXT NOT NULL,
    UNIQUE (event_id, handler)
);
CREATE INDEX matrix_dead_letter_failed_ix ON matrix_dead_letter (last_failed_at DESC);
CREATE INDEX matrix_dead_letter_tenant_ix ON matrix_dead_letter (tenant_id, last_failed_at DESC);
