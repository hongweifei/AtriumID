CREATE TABLE audit_prune_anchor (
    singleton INTEGER PRIMARY KEY DEFAULT 1 CHECK (singleton = 1),
    cutoff_seq INTEGER NOT NULL,
    cutoff_hash BLOB NOT NULL,
    pruned_at TEXT NOT NULL
);

CREATE INDEX audit_log_occurred_ix ON audit_log (occurred_at);

DROP TRIGGER IF EXISTS audit_log_append_only_delete;
CREATE TRIGGER audit_log_append_only_delete
BEFORE DELETE ON audit_log
WHEN NOT EXISTS (SELECT 1 FROM audit_prune_permit WHERE singleton = 1)
BEGIN
    SELECT RAISE(ABORT, 'audit_log is append-only');
END;
