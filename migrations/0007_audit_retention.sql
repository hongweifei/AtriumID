CREATE TABLE audit_prune_anchor (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    cutoff_seq bigint NOT NULL,
    cutoff_hash bytea NOT NULL,
    pruned_at timestamptz NOT NULL
);

CREATE INDEX audit_log_occurred_ix ON audit_log (occurred_at);

CREATE OR REPLACE FUNCTION audit_log_reject_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' AND current_setting('atrium.audit_prune', true) = 'on' THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'audit_log is append-only';
END;
$$;
