-- Current libSQL/SQLite schema for Atrium. Applied to an empty database and
-- reconciled against existing databases by inspecting their actual state.

CREATE TABLE schema_state (
    singleton INTEGER PRIMARY KEY DEFAULT 1 CHECK (singleton = 1),
    initialized_at TEXT NOT NULL,
    schema_hash TEXT NOT NULL DEFAULT ''
);

CREATE TABLE app_tenant (
    id TEXT PRIMARY KEY,
    slug TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('active', 'suspended', 'archived')),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    brand_name TEXT NOT NULL DEFAULT '',
    brand_color TEXT NOT NULL DEFAULT '',
    logo_data TEXT NOT NULL DEFAULT '',
    support_email TEXT NOT NULL DEFAULT '',
    locale TEXT NOT NULL DEFAULT 'zh-CN' CHECK (locale IN ('zh-CN', 'en-US'))
);

CREATE TABLE org_unit (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    parent_id TEXT REFERENCES org_unit (id) ON DELETE RESTRICT,
    key TEXT NOT NULL,
    name TEXT NOT NULL,
    path TEXT NOT NULL,
    created_at TEXT NOT NULL,
    UNIQUE (tenant_id, key),
    UNIQUE (tenant_id, path)
);

CREATE TABLE user_group (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    key TEXT NOT NULL,
    name TEXT NOT NULL,
    created_at TEXT NOT NULL,
    UNIQUE (tenant_id, key)
);

CREATE TABLE app_user (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    username TEXT NOT NULL,
    email TEXT NOT NULL,
    display_name TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('pending', 'active', 'disabled', 'archived')),
    password_hash TEXT NOT NULL,
    password_updated_at TEXT NOT NULL,
    failed_attempts INTEGER NOT NULL DEFAULT 0,
    locked_until TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    disabled_at TEXT,
    archived_at TEXT,
    purge_after TEXT,
    locale TEXT CHECK (locale IS NULL OR locale IN ('zh-CN', 'en-US')),
    email_verified_at TEXT,
    UNIQUE (tenant_id, username)
);
CREATE UNIQUE INDEX app_user_email_uq ON app_user (tenant_id, lower(email));

CREATE TABLE membership (
    user_id TEXT NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    org_unit_id TEXT NOT NULL REFERENCES org_unit (id) ON DELETE CASCADE,
    is_primary INTEGER NOT NULL DEFAULT 0 CHECK (is_primary IN (0, 1)),
    created_at TEXT NOT NULL,
    PRIMARY KEY (user_id, org_unit_id)
);
CREATE UNIQUE INDEX membership_primary_uq ON membership (user_id) WHERE is_primary = 1;

CREATE TABLE group_member (
    group_id TEXT NOT NULL REFERENCES user_group (id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    created_at TEXT NOT NULL,
    PRIMARY KEY (group_id, user_id)
);

CREATE TABLE password_history (
    user_id TEXT NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    password_hash TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (user_id, created_at)
);

CREATE TABLE permission (
    key TEXT PRIMARY KEY,
    description TEXT NOT NULL
);

CREATE TABLE iam_role (
    id TEXT PRIMARY KEY,
    tenant_id TEXT REFERENCES app_tenant (id) ON DELETE CASCADE,
    key TEXT NOT NULL,
    name TEXT NOT NULL,
    description TEXT NOT NULL,
    platform_managed INTEGER NOT NULL DEFAULT 0 CHECK (platform_managed IN (0, 1)),
    created_at TEXT NOT NULL
);
CREATE UNIQUE INDEX iam_role_platform_uq ON iam_role (key) WHERE tenant_id IS NULL;
CREATE UNIQUE INDEX iam_role_tenant_uq ON iam_role (tenant_id, key) WHERE tenant_id IS NOT NULL;

CREATE TABLE role_permission (
    role_id TEXT NOT NULL REFERENCES iam_role (id) ON DELETE CASCADE,
    permission_key TEXT NOT NULL REFERENCES permission (key) ON DELETE CASCADE,
    PRIMARY KEY (role_id, permission_key)
);

CREATE TABLE role_binding (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    role_id TEXT NOT NULL REFERENCES iam_role (id) ON DELETE CASCADE,
    subject_user_id TEXT REFERENCES app_user (id) ON DELETE CASCADE,
    subject_group_id TEXT REFERENCES user_group (id) ON DELETE CASCADE,
    subject_org_unit_id TEXT REFERENCES org_unit (id) ON DELETE CASCADE,
    scope_kind TEXT NOT NULL CHECK (scope_kind IN ('tenant', 'org_unit', 'space')),
    scope_id TEXT,
    granted_by TEXT REFERENCES app_user (id) ON DELETE SET NULL,
    created_at TEXT NOT NULL,
    CHECK ((subject_user_id IS NOT NULL) + (subject_group_id IS NOT NULL) + (subject_org_unit_id IS NOT NULL) = 1),
    CHECK ((scope_kind = 'tenant' AND scope_id IS NULL) OR (scope_kind <> 'tenant' AND scope_id IS NOT NULL))
);
CREATE INDEX role_binding_user_ix ON role_binding (tenant_id, subject_user_id) WHERE subject_user_id IS NOT NULL;
CREATE INDEX role_binding_group_ix ON role_binding (tenant_id, subject_group_id) WHERE subject_group_id IS NOT NULL;
CREATE INDEX role_binding_org_unit_ix ON role_binding (tenant_id, subject_org_unit_id) WHERE subject_org_unit_id IS NOT NULL;

CREATE TABLE mfa_totp (
    user_id TEXT PRIMARY KEY REFERENCES app_user (id) ON DELETE CASCADE,
    secret_ciphertext BLOB NOT NULL,
    confirmed_at TEXT,
    last_used_step INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL
);

CREATE TABLE webauthn_credential (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    credential_id BLOB NOT NULL UNIQUE,
    public_key BLOB NOT NULL,
    attestation_type TEXT NOT NULL,
    transports TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(transports) AND json_type(transports) = 'array'),
    aaguid BLOB NOT NULL,
    sign_count INTEGER NOT NULL,
    clone_warning INTEGER NOT NULL DEFAULT 0 CHECK (clone_warning IN (0, 1)),
    attachment TEXT NOT NULL DEFAULT 'cross-platform',
    name TEXT NOT NULL,
    created_at TEXT NOT NULL,
    last_used_at TEXT
);

CREATE TABLE recovery_code (
    user_id TEXT NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    code_hash BLOB NOT NULL,
    batch INTEGER NOT NULL,
    used_at TEXT,
    PRIMARY KEY (user_id, code_hash)
);

CREATE TABLE auth_session (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    client_id TEXT NOT NULL,
    auth_time TEXT NOT NULL,
    amr TEXT NOT NULL CHECK (json_valid(amr) AND json_type(amr) = 'array'),
    acr TEXT NOT NULL,
    source_ip TEXT NOT NULL,
    user_agent TEXT NOT NULL,
    created_at TEXT NOT NULL,
    last_seen_at TEXT NOT NULL,
    idle_expires_at TEXT NOT NULL,
    absolute_expires_at TEXT NOT NULL,
    revoked_at TEXT,
    revoke_reason TEXT
);
CREATE INDEX auth_session_user_ix ON auth_session (tenant_id, user_id);
CREATE INDEX auth_session_live_ix ON auth_session (id) WHERE revoked_at IS NULL;

CREATE TABLE oidc_client (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    client_id TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    secret_hash BLOB,
    is_public INTEGER NOT NULL CHECK (is_public IN (0, 1)),
    redirect_uris TEXT NOT NULL CHECK (json_valid(redirect_uris) AND json_type(redirect_uris) = 'array'),
    post_logout_redirect_uris TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(post_logout_redirect_uris) AND json_type(post_logout_redirect_uris) = 'array'),
    grant_types TEXT NOT NULL CHECK (json_valid(grant_types) AND json_type(grant_types) = 'array'),
    scopes TEXT NOT NULL CHECK (json_valid(scopes) AND json_type(scopes) = 'array'),
    require_pkce INTEGER NOT NULL DEFAULT 1 CHECK (require_pkce IN (0, 1)),
    backchannel_logout_uri TEXT,
    backchannel_logout_session_required INTEGER NOT NULL DEFAULT 0 CHECK (backchannel_logout_session_required IN (0, 1)),
    created_at TEXT NOT NULL,
    CHECK (is_public = 1 OR secret_hash IS NOT NULL)
);

CREATE TABLE auth_request (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    client_id TEXT NOT NULL,
    redirect_uri TEXT NOT NULL,
    scopes TEXT NOT NULL CHECK (json_valid(scopes) AND json_type(scopes) = 'array'),
    state TEXT NOT NULL,
    nonce TEXT NOT NULL,
    code_challenge TEXT NOT NULL,
    code_challenge_method TEXT NOT NULL,
    prompt TEXT NOT NULL,
    max_age_seconds INTEGER,
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    user_id TEXT REFERENCES app_user (id) ON DELETE CASCADE,
    session_id TEXT REFERENCES auth_session (id) ON DELETE SET NULL,
    auth_time TEXT,
    amr TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(amr) AND json_type(amr) = 'array'),
    acr TEXT NOT NULL DEFAULT '',
    pending_totp_secret BLOB,
    code_hash BLOB UNIQUE,
    code_issued_at TEXT,
    consumed_at TEXT
);
CREATE INDEX auth_request_expiry_ix ON auth_request (expires_at);

CREATE TABLE mfa_ceremony (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('webauthn_registration', 'webauthn_login', 'webauthn_discoverable')),
    auth_request_id TEXT REFERENCES auth_request (id) ON DELETE CASCADE,
    user_id TEXT REFERENCES app_user (id) ON DELETE CASCADE,
    session_data TEXT NOT NULL CHECK (json_valid(session_data)),
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL
);
CREATE INDEX mfa_ceremony_expiry_ix ON mfa_ceremony (expires_at);

CREATE TABLE refresh_token (
    token_hash BLOB PRIMARY KEY,
    id TEXT NOT NULL UNIQUE,
    family_id TEXT NOT NULL,
    client_id TEXT NOT NULL,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    session_id TEXT NOT NULL REFERENCES auth_session (id) ON DELETE CASCADE,
    scopes TEXT NOT NULL CHECK (json_valid(scopes) AND json_type(scopes) = 'array'),
    amr TEXT NOT NULL CHECK (json_valid(amr) AND json_type(amr) = 'array'),
    auth_time TEXT NOT NULL,
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    rotated_at TEXT,
    replaced_by BLOB,
    revoked_at TEXT,
    revoked_reason TEXT
);
CREATE INDEX refresh_token_family_ix ON refresh_token (family_id);
CREATE INDEX refresh_token_user_ix ON refresh_token (tenant_id, user_id);

CREATE TABLE access_token_revocation (
    jti TEXT PRIMARY KEY,
    expires_at TEXT NOT NULL,
    revoked_at TEXT NOT NULL,
    reason TEXT NOT NULL
);
CREATE INDEX access_token_revocation_expiry_ix ON access_token_revocation (expires_at);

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
    encrypted INTEGER NOT NULL DEFAULT 0 CHECK (encrypted IN (0, 1)),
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
CREATE INDEX audit_log_occurred_ix ON audit_log (occurred_at);

CREATE TABLE audit_head (
    singleton INTEGER PRIMARY KEY DEFAULT 1 CHECK (singleton = 1),
    seq INTEGER NOT NULL,
    hash BLOB NOT NULL
);
INSERT OR IGNORE INTO audit_head (singleton, seq, hash)
VALUES (1, 0, X'010f888611ec7f2c46379af09c2503e87f6476774e9af7db56c3959e03aa7439');

CREATE TABLE audit_prune_anchor (
    singleton INTEGER PRIMARY KEY DEFAULT 1 CHECK (singleton = 1),
    cutoff_seq INTEGER NOT NULL,
    cutoff_hash BLOB NOT NULL,
    pruned_at TEXT NOT NULL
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

CREATE TABLE archive_message (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    room_id TEXT NOT NULL,
    event_id TEXT NOT NULL UNIQUE,
    sender TEXT NOT NULL,
    sent_at TEXT NOT NULL,
    body TEXT NOT NULL,
    message_type TEXT NOT NULL,
    received_at TEXT NOT NULL,
    search_vector TEXT GENERATED ALWAYS AS (lower(coalesce(body, ''))) STORED
);
CREATE INDEX archive_message_tenant_time_ix ON archive_message (tenant_id, sent_at DESC);
CREATE INDEX archive_message_room_ix ON archive_message (tenant_id, room_id, sent_at DESC);
CREATE INDEX archive_message_search_ix ON archive_message (search_vector);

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

CREATE TABLE detect_counter (
    key TEXT PRIMARY KEY,
    value INTEGER NOT NULL CHECK (value >= 0),
    expires_at TEXT NOT NULL
);
CREATE INDEX detect_counter_expiry_ix ON detect_counter (expires_at);

CREATE TABLE detect_device (
    user_id TEXT NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    device_id TEXT NOT NULL,
    first_seen TEXT NOT NULL,
    PRIMARY KEY (user_id, device_id)
);
CREATE INDEX detect_device_seen_ix ON detect_device (first_seen);

CREATE TABLE detect_location (
    user_id TEXT PRIMARY KEY REFERENCES app_user (id) ON DELETE CASCADE,
    country TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE oidc_consent (
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    client_id TEXT NOT NULL REFERENCES oidc_client (client_id) ON DELETE CASCADE,
    scopes TEXT NOT NULL CHECK (json_valid(scopes) AND json_type(scopes) = 'array'),
    granted_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (user_id, client_id)
);
CREATE INDEX oidc_consent_client_idx ON oidc_consent (client_id);

CREATE TABLE account_token (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('email_verification', 'password_reset')),
    token_hash BLOB NOT NULL UNIQUE,
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    consumed_at TEXT
);
CREATE INDEX account_token_user_idx ON account_token (user_id, kind);
CREATE INDEX account_token_expiry_idx ON account_token (expires_at);

CREATE TABLE upstream_identity (
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    provider TEXT NOT NULL,
    subject TEXT NOT NULL,
    user_id TEXT NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    email TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    last_login_at TEXT NOT NULL,
    PRIMARY KEY (tenant_id, provider, subject)
);
CREATE INDEX upstream_identity_tenant_user_idx ON upstream_identity (tenant_id, user_id);

CREATE TABLE request_rate_limit (
    scope TEXT NOT NULL,
    subject TEXT NOT NULL,
    window_started_at TEXT NOT NULL,
    hits INTEGER NOT NULL CHECK (hits >= 0),
    PRIMARY KEY (scope, subject)
);
CREATE INDEX request_rate_limit_window_idx ON request_rate_limit (window_started_at);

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

CREATE TABLE jml_event (
    event_id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    event_type TEXT NOT NULL CHECK (event_type IN ('joiner', 'mover', 'leaver')),
    occurred_at TEXT NOT NULL,
    received_at TEXT NOT NULL,
    user_id TEXT,
    payload TEXT NOT NULL CHECK (json_valid(payload)),
    result TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(result))
);
CREATE INDEX jml_event_tenant_ix ON jml_event (tenant_id, occurred_at DESC);

CREATE TABLE archive_legal_hold (
    tenant_id TEXT PRIMARY KEY REFERENCES app_tenant (id) ON DELETE CASCADE,
    enabled INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    reason TEXT NOT NULL,
    actor_type TEXT NOT NULL,
    actor_id TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX archive_legal_hold_enabled_ix ON archive_legal_hold (enabled) WHERE enabled = 1;

-- Platform identity is the durable person directory that correlates the same human
-- across tenant-scoped accounts.

CREATE TABLE platform_identity (
    id TEXT PRIMARY KEY,
    primary_email TEXT NOT NULL CHECK (primary_email = lower(trim(primary_email))),
    display_name TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('active', 'suspended', 'merged')),
    merged_into TEXT,
    credential_user_id TEXT REFERENCES app_user (id),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    CONSTRAINT platform_identity_merged_into_fk
        FOREIGN KEY (merged_into) REFERENCES platform_identity (id) ON DELETE SET NULL,
    CONSTRAINT platform_identity_merge_shape
        CHECK (status <> 'merged' OR merged_into IS NOT NULL),
    CONSTRAINT platform_identity_merge_self
        CHECK (merged_into IS NULL OR merged_into <> id)
);
CREATE INDEX platform_identity_email_ix
    ON platform_identity (primary_email)
    WHERE status <> 'merged' AND primary_email <> '';
CREATE INDEX platform_identity_status_ix ON platform_identity (status);
CREATE INDEX platform_identity_credential_user_ix
    ON platform_identity (credential_user_id);

CREATE TABLE platform_identity_member (
    platform_identity_id TEXT NOT NULL REFERENCES platform_identity (id) ON DELETE CASCADE,
    tenant_id TEXT NOT NULL,
    user_id TEXT NOT NULL,
    link_source TEXT NOT NULL,
    linked_at TEXT NOT NULL,
    PRIMARY KEY (tenant_id, user_id),
    CONSTRAINT platform_identity_member_tenant_fk
        FOREIGN KEY (tenant_id) REFERENCES app_tenant (id) ON DELETE CASCADE,
    CONSTRAINT platform_identity_member_user_fk
        FOREIGN KEY (user_id) REFERENCES app_user (id) ON DELETE CASCADE
);
CREATE INDEX platform_identity_member_identity_ix
    ON platform_identity_member (platform_identity_id);
CREATE INDEX platform_identity_member_user_ix
    ON platform_identity_member (user_id);

CREATE TRIGGER platform_identity_member_tenant_follow
AFTER UPDATE OF tenant_id ON app_user
FOR EACH ROW
WHEN OLD.tenant_id IS NOT NEW.tenant_id
BEGIN
    UPDATE platform_identity_member
       SET tenant_id = NEW.tenant_id
     WHERE user_id = NEW.id;
END;

CREATE TABLE scim_token (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    token_hash BLOB NOT NULL UNIQUE,
    created_at TEXT NOT NULL,
    created_by TEXT NOT NULL,
    revoked_at TEXT,
    last_used_at TEXT
);
CREATE INDEX scim_token_tenant_ix ON scim_token (tenant_id, created_at DESC);

CREATE TABLE app_setting (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL DEFAULT '',
    secret INTEGER NOT NULL DEFAULT 0 CHECK (secret IN (0, 1)),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000Z','now')),
    updated_by TEXT NOT NULL DEFAULT ''
);

CREATE TABLE client_registration_token (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    token_hash BLOB NOT NULL UNIQUE,
    label TEXT NOT NULL DEFAULT '',
    created_by TEXT REFERENCES app_user (id) ON DELETE SET NULL,
    created_at TEXT NOT NULL,
    revoked_at TEXT
);
CREATE INDEX client_registration_token_tenant_ix ON client_registration_token (tenant_id, created_at);

CREATE TABLE client_role (
    id TEXT PRIMARY KEY,
    client_id TEXT NOT NULL REFERENCES oidc_client (client_id) ON DELETE CASCADE,
    key TEXT NOT NULL,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    UNIQUE (client_id, key)
);

CREATE TABLE client_role_binding (
    user_id TEXT NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    client_role_id TEXT NOT NULL REFERENCES client_role (id) ON DELETE CASCADE,
    created_at TEXT NOT NULL,
    PRIMARY KEY (user_id, client_role_id)
);
CREATE INDEX client_role_binding_role_ix ON client_role_binding (client_role_id);

CREATE TABLE saml_service_provider (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    entity_id TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    acs_url TEXT NOT NULL,
    slo_url TEXT NOT NULL DEFAULT '',
    sp_certificate_pem TEXT NOT NULL DEFAULT '',
    name_id_format TEXT NOT NULL DEFAULT 'persistent'
        CHECK (name_id_format IN ('persistent', 'email', 'username')),
    attribute_mapping TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(attribute_mapping)),
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE (tenant_id, entity_id)
);
CREATE INDEX saml_service_provider_tenant_ix ON saml_service_provider (tenant_id, created_at DESC);

CREATE TABLE runtime_lock (
    name TEXT PRIMARY KEY,
    owner TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

INSERT OR IGNORE INTO permission (key, description) VALUES
    ('platform.tenant.manage', '创建与停用租户'),
    ('platform.role.bind', '绑定平台级角色'),
    ('identity.user.read', '读取用户目录'),
    ('identity.user.create', '创建用户'),
    ('identity.user.modify', '修改用户资料'),
    ('identity.user.disable', '禁用用户'),
    ('identity.user.archive', '归档用户'),
    ('identity.user.role.assign', '分配角色'),
    ('identity.user.session.revoke', '强制下线会话'),
    ('identity.mfa.reset', '重置多因素认证因子'),
    ('identity.export.read', '导出权限视图'),
    ('directory.org_unit.manage', '管理组织单元'),
    ('directory.group.manage', '管理用户组'),
    ('policy.e2ee.read', '读取加密策略'),
    ('policy.e2ee.write', '写入加密策略'),
    ('policy.mfa.write', '写入多因素认证策略'),
    ('audit.read', '读取审计日志'),
    ('collab.space.manage', '管理协作空间'),
    ('oidc.client.manage', '管理 OIDC 客户端'),
    ('deployment.settings.read', '读取安装配置'),
    ('deployment.settings.write', '修改安装配置'),
    ('identity.role.read', '读取角色与权限目录'),
    ('identity.role.manage', '管理租户自定义角色与权限'),
    ('sync.dead_letter.manage', '重放或清除同步死信'),
    ('archive.legal_hold.manage', '启用或解除归档法律保留'),
    ('platform.identity.read', '读取平台身份目录与成员关系'),
    ('platform.identity.manage', '管理平台身份目录、成员关系与合并'),
    ('saml.sp.read', '读取 SAML 服务提供方与身份提供方元数据'),
    ('saml.sp.manage', '管理 SAML 服务提供方');

INSERT OR IGNORE INTO iam_role (id, tenant_id, key, name, description, platform_managed, created_at) VALUES
    ('00000000-0000-0000-0000-0000000000a1', NULL, 'platform.admin', '平台管理员', '跨租户的平台管理角色', 1, strftime('%Y-%m-%dT%H:%M:%f000Z','now')),
    ('00000000-0000-0000-0000-0000000000a2', NULL, 'tenant.admin', '租户管理员', '租户范围内的目录、策略与会话管理', 0, strftime('%Y-%m-%dT%H:%M:%f000Z','now')),
    ('00000000-0000-0000-0000-0000000000a3', NULL, 'org.manager', '组织管理者', '组织单元与协作空间管理', 0, strftime('%Y-%m-%dT%H:%M:%f000Z','now')),
    ('00000000-0000-0000-0000-0000000000a4', NULL, 'member', '成员', '基础成员角色', 0, strftime('%Y-%m-%dT%H:%M:%f000Z','now')),
    ('00000000-0000-0000-0000-0000000000a5', NULL, 'space.admin', '空间管理员', '协作空间内最高权限', 0, strftime('%Y-%m-%dT%H:%M:%f000Z','now')),
    ('00000000-0000-0000-0000-0000000000a6', NULL, 'space.moderator', '空间版主', '协作空间内内容管理权限', 0, strftime('%Y-%m-%dT%H:%M:%f000Z','now'));

INSERT OR IGNORE INTO role_permission (role_id, permission_key)
SELECT '00000000-0000-0000-0000-0000000000a1', key FROM permission;

INSERT OR IGNORE INTO role_permission (role_id, permission_key)
SELECT '00000000-0000-0000-0000-0000000000a2', key FROM permission
WHERE key NOT LIKE 'platform.%';

INSERT OR IGNORE INTO role_permission (role_id, permission_key) VALUES
    ('00000000-0000-0000-0000-0000000000a3', 'identity.user.read'),
    ('00000000-0000-0000-0000-0000000000a3', 'identity.export.read'),
    ('00000000-0000-0000-0000-0000000000a3', 'directory.org_unit.manage'),
    ('00000000-0000-0000-0000-0000000000a3', 'collab.space.manage'),
    ('00000000-0000-0000-0000-0000000000a3', 'policy.e2ee.read');
