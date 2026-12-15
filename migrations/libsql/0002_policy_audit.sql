CREATE TABLE mfa_policy (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    scope_kind TEXT NOT NULL CHECK (scope_kind IN ('tenant', 'role')),
    scope_id TEXT,
    requirement TEXT NOT NULL CHECK (requirement IN ('required', 'optional', 'disabled')),
    triggers TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(triggers) AND json_type(triggers) = 'array'),
    updated_by TEXT REFERENCES app_user (id) ON DELETE SET NULL,
    updated_at TEXT NOT NULL,
    CHECK ((scope_kind = 'tenant' AND scope_id IS NULL) OR (scope_kind = 'role' AND scope_id IS NOT NULL))
);
CREATE UNIQUE INDEX mfa_policy_tenant_uq ON mfa_policy (tenant_id) WHERE scope_kind = 'tenant';
CREATE UNIQUE INDEX mfa_policy_role_uq ON mfa_policy (tenant_id, scope_id) WHERE scope_kind = 'role';

CREATE TABLE e2ee_policy (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    scope_kind TEXT NOT NULL CHECK (scope_kind IN ('tenant', 'space')),
    scope_id TEXT,
    policy TEXT NOT NULL CHECK (policy IN ('required', 'allowed', 'forbidden')),
    updated_by TEXT REFERENCES app_user (id) ON DELETE SET NULL,
    updated_at TEXT NOT NULL,
    CHECK ((scope_kind = 'tenant' AND scope_id IS NULL) OR (scope_kind = 'space' AND scope_id IS NOT NULL))
);
CREATE UNIQUE INDEX e2ee_policy_tenant_uq ON e2ee_policy (tenant_id) WHERE scope_kind = 'tenant';
CREATE UNIQUE INDEX e2ee_policy_space_uq ON e2ee_policy (tenant_id, scope_id) WHERE scope_kind = 'space';

CREATE TABLE collaboration_space (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    key TEXT NOT NULL,
    name TEXT NOT NULL,
    matrix_room_id TEXT,
    status TEXT NOT NULL CHECK (status IN ('pending', 'ready', 'failed')),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE (tenant_id, key)
);

CREATE TABLE space_binding (
    space_id TEXT NOT NULL REFERENCES collaboration_space (id) ON DELETE CASCADE,
    subject_kind TEXT NOT NULL CHECK (subject_kind IN ('org_unit', 'group', 'role')),
    subject_id TEXT NOT NULL,
    power_level INTEGER NOT NULL CHECK (power_level BETWEEN 0 AND 100),
    PRIMARY KEY (space_id, subject_kind, subject_id)
);

CREATE TABLE matrix_user (
    user_id TEXT PRIMARY KEY REFERENCES app_user (id) ON DELETE CASCADE,
    localpart TEXT NOT NULL UNIQUE,
    matrix_id TEXT NOT NULL UNIQUE,
    state TEXT NOT NULL CHECK (state IN ('provisioned', 'deactivated')),
    display_name TEXT NOT NULL,
    synced_at TEXT NOT NULL
);

CREATE TABLE matrix_applied_event (
    event_id TEXT NOT NULL,
    handler TEXT NOT NULL,
    applied_at TEXT NOT NULL,
    PRIMARY KEY (event_id, handler)
);

CREATE TABLE audit_log (
    seq INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT NOT NULL UNIQUE,
    occurred_at TEXT NOT NULL,
    tenant_id TEXT,
    actor_type TEXT NOT NULL,
    actor_id TEXT NOT NULL,
    action TEXT NOT NULL,
    target_type TEXT NOT NULL,
    target_id TEXT NOT NULL,
    outcome TEXT NOT NULL CHECK (outcome IN ('success', 'failure', 'denied')),
    source_ip TEXT,
    request_id TEXT NOT NULL,
    detail TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(detail)),
    detail_canonical TEXT NOT NULL,
    prev_hash BLOB NOT NULL,
    hash BLOB NOT NULL
);
CREATE INDEX audit_log_tenant_time_ix ON audit_log (tenant_id, occurred_at DESC);
CREATE INDEX audit_log_action_time_ix ON audit_log (action, occurred_at DESC);

CREATE TABLE audit_head (
    singleton INTEGER PRIMARY KEY DEFAULT 1 CHECK (singleton = 1),
    seq INTEGER NOT NULL,
    hash BLOB NOT NULL
);

INSERT INTO audit_head (singleton, seq, hash)
VALUES (1, 0, X'010f888611ec7f2c46379af09c2503e87f6476774e9af7db56c3959e03aa7439');

CREATE TABLE domain_event (
    seq INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL,
    tenant_id TEXT,
    aggregate_type TEXT NOT NULL,
    aggregate_id TEXT NOT NULL,
    payload TEXT NOT NULL CHECK (json_valid(payload)),
    occurred_at TEXT NOT NULL
);
CREATE INDEX domain_event_aggregate_ix ON domain_event (aggregate_type, aggregate_id);
CREATE INDEX domain_event_tenant_ix ON domain_event (tenant_id, seq);

CREATE TABLE event_consumer (
    name TEXT PRIMARY KEY,
    last_seq INTEGER NOT NULL,
    updated_at TEXT NOT NULL
);

-- libSQL uses an in-transaction permit row instead of PostgreSQL's transaction-local
-- custom setting to let the retention job delete audit rows.
CREATE TABLE audit_prune_permit (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1)
);

CREATE TRIGGER audit_log_append_only_update
BEFORE UPDATE ON audit_log
BEGIN
    SELECT RAISE(ABORT, 'audit_log is append-only');
END;

CREATE TRIGGER audit_log_append_only_delete
BEFORE DELETE ON audit_log
WHEN NOT EXISTS (SELECT 1 FROM audit_prune_permit WHERE singleton = 1)
BEGIN
    SELECT RAISE(ABORT, 'audit_log is append-only');
END;
