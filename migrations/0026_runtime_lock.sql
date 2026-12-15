-- PostgreSQL coordinates runtime locks through pg_advisory_lock; the table mirrors the
-- libSQL schema so both dialects expose the same catalog.
CREATE TABLE runtime_lock (
    name text PRIMARY KEY,
    owner text NOT NULL,
    expires_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);
