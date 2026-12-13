CREATE TABLE matrix_dead_letter (
    id bigserial PRIMARY KEY,
    event_seq bigint NOT NULL,
    event_id uuid NOT NULL,
    tenant_id uuid,
    kind text NOT NULL,
    handler text NOT NULL,
    last_error text NOT NULL,
    attempts integer NOT NULL DEFAULT 1 CHECK (attempts > 0),
    first_failed_at timestamptz NOT NULL,
    last_failed_at timestamptz NOT NULL,
    UNIQUE (event_id, handler)
);
CREATE INDEX matrix_dead_letter_failed_ix ON matrix_dead_letter (last_failed_at DESC);
CREATE INDEX matrix_dead_letter_tenant_ix ON matrix_dead_letter (tenant_id, last_failed_at DESC);
