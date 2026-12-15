-- Cooperative runtime locks for backends without session advisory locks. libSQL stores
-- consumer and migration locks here; PostgreSQL uses pg_advisory_lock instead.
CREATE TABLE runtime_lock (
    name TEXT PRIMARY KEY,
    owner TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
