CREATE TABLE mfa_policy (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    scope_kind text NOT NULL CHECK (scope_kind IN ('tenant', 'role')),
    scope_id uuid,
    requirement text NOT NULL CHECK (requirement IN ('required', 'optional', 'disabled')),
    triggers text[] NOT NULL DEFAULT '{}',
    updated_by uuid REFERENCES app_user (id) ON DELETE SET NULL,
    updated_at timestamptz NOT NULL,
    CHECK ((scope_kind = 'tenant' AND scope_id IS NULL) OR (scope_kind = 'role' AND scope_id IS NOT NULL))
);
CREATE UNIQUE INDEX mfa_policy_tenant_uq ON mfa_policy (tenant_id) WHERE scope_kind = 'tenant';
CREATE UNIQUE INDEX mfa_policy_role_uq ON mfa_policy (tenant_id, scope_id) WHERE scope_kind = 'role';

CREATE TABLE e2ee_policy (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    scope_kind text NOT NULL CHECK (scope_kind IN ('tenant', 'space')),
    scope_id uuid,
    policy text NOT NULL CHECK (policy IN ('required', 'allowed', 'forbidden')),
    updated_by uuid REFERENCES app_user (id) ON DELETE SET NULL,
    updated_at timestamptz NOT NULL,
    CHECK ((scope_kind = 'tenant' AND scope_id IS NULL) OR (scope_kind = 'space' AND scope_id IS NOT NULL))
);
CREATE UNIQUE INDEX e2ee_policy_tenant_uq ON e2ee_policy (tenant_id) WHERE scope_kind = 'tenant';
CREATE UNIQUE INDEX e2ee_policy_space_uq ON e2ee_policy (tenant_id, scope_id) WHERE scope_kind = 'space';

CREATE TABLE collaboration_space (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    key text NOT NULL,
    name text NOT NULL,
    matrix_room_id text,
    status text NOT NULL CHECK (status IN ('pending', 'ready', 'failed')),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    UNIQUE (tenant_id, key)
);

CREATE TABLE space_binding (
    space_id uuid NOT NULL REFERENCES collaboration_space (id) ON DELETE CASCADE,
    subject_kind text NOT NULL CHECK (subject_kind IN ('org_unit', 'group', 'role')),
    subject_id uuid NOT NULL,
    power_level integer NOT NULL CHECK (power_level BETWEEN 0 AND 100),
    PRIMARY KEY (space_id, subject_kind, subject_id)
);

CREATE TABLE matrix_user (
    user_id uuid PRIMARY KEY REFERENCES app_user (id) ON DELETE CASCADE,
    localpart text NOT NULL UNIQUE,
    matrix_id text NOT NULL UNIQUE,
    state text NOT NULL CHECK (state IN ('provisioned', 'deactivated')),
    display_name text NOT NULL,
    synced_at timestamptz NOT NULL
);

CREATE TABLE matrix_applied_event (
    event_id uuid NOT NULL,
    handler text NOT NULL,
    applied_at timestamptz NOT NULL,
    PRIMARY KEY (event_id, handler)
);

CREATE TABLE audit_log (
    seq bigserial PRIMARY KEY,
    id uuid NOT NULL UNIQUE,
    occurred_at timestamptz NOT NULL,
    tenant_id uuid,
    actor_type text NOT NULL,
    actor_id text NOT NULL,
    action text NOT NULL,
    target_type text NOT NULL,
    target_id text NOT NULL,
    outcome text NOT NULL CHECK (outcome IN ('success', 'failure', 'denied')),
    source_ip inet,
    request_id text NOT NULL,
    detail jsonb NOT NULL DEFAULT '{}'::jsonb,
    detail_canonical text NOT NULL,
    prev_hash bytea NOT NULL,
    hash bytea NOT NULL
);
CREATE INDEX audit_log_tenant_time_ix ON audit_log (tenant_id, occurred_at DESC);
CREATE INDEX audit_log_action_time_ix ON audit_log (action, occurred_at DESC);

CREATE TABLE audit_head (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    seq bigint NOT NULL,
    hash bytea NOT NULL
);

INSERT INTO audit_head (singleton, seq, hash)
VALUES (TRUE, 0, sha256(convert_to('atrium.audit.genesis', 'UTF8')));

CREATE TABLE domain_event (
    seq bigserial PRIMARY KEY,
    id uuid NOT NULL UNIQUE,
    kind text NOT NULL,
    tenant_id uuid,
    aggregate_type text NOT NULL,
    aggregate_id uuid NOT NULL,
    payload jsonb NOT NULL,
    occurred_at timestamptz NOT NULL
);
CREATE INDEX domain_event_aggregate_ix ON domain_event (aggregate_type, aggregate_id);
CREATE INDEX domain_event_tenant_ix ON domain_event (tenant_id, seq);

CREATE TABLE event_consumer (
    name text PRIMARY KEY,
    last_seq bigint NOT NULL,
    updated_at timestamptz NOT NULL
);

CREATE FUNCTION audit_log_reject_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_log is append-only';
END;
$$;

CREATE TRIGGER audit_log_append_only
BEFORE UPDATE OR DELETE ON audit_log
FOR EACH ROW EXECUTE FUNCTION audit_log_reject_mutation();
