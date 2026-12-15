-- Current PostgreSQL schema for Atrium. Applied to an empty database and reconciled
-- against existing databases by inspecting their actual state.

CREATE TABLE schema_state (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    initialized_at timestamptz NOT NULL,
    schema_hash text NOT NULL DEFAULT ''
);

CREATE TABLE app_tenant (
    id uuid PRIMARY KEY,
    slug text NOT NULL UNIQUE,
    name text NOT NULL,
    status text NOT NULL CHECK (status IN ('active', 'suspended', 'archived')),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    brand_name text NOT NULL DEFAULT '',
    brand_color text NOT NULL DEFAULT '',
    logo_data text NOT NULL DEFAULT '',
    support_email text NOT NULL DEFAULT '',
    locale text NOT NULL DEFAULT 'zh-CN' CHECK (locale IN ('zh-CN', 'en-US'))
);

CREATE TABLE org_unit (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    parent_id uuid REFERENCES org_unit (id) ON DELETE RESTRICT,
    key text NOT NULL,
    name text NOT NULL,
    path text NOT NULL,
    created_at timestamptz NOT NULL,
    UNIQUE (tenant_id, key),
    UNIQUE (tenant_id, path)
);

CREATE TABLE user_group (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    key text NOT NULL,
    name text NOT NULL,
    created_at timestamptz NOT NULL,
    UNIQUE (tenant_id, key)
);

CREATE TABLE app_user (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    username text NOT NULL,
    email text NOT NULL,
    display_name text NOT NULL,
    status text NOT NULL CHECK (status IN ('pending', 'active', 'disabled', 'archived')),
    password_hash text NOT NULL,
    password_updated_at timestamptz NOT NULL,
    failed_attempts integer NOT NULL DEFAULT 0,
    locked_until timestamptz,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    disabled_at timestamptz,
    archived_at timestamptz,
    purge_after timestamptz,
    locale text CHECK (locale IS NULL OR locale IN ('zh-CN', 'en-US')),
    email_verified_at timestamptz,
    UNIQUE (tenant_id, username)
);
CREATE UNIQUE INDEX app_user_email_uq ON app_user (tenant_id, lower(email));

CREATE TABLE membership (
    user_id uuid NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    org_unit_id uuid NOT NULL REFERENCES org_unit (id) ON DELETE CASCADE,
    is_primary boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (user_id, org_unit_id)
);
CREATE UNIQUE INDEX membership_primary_uq ON membership (user_id) WHERE is_primary;

CREATE TABLE group_member (
    group_id uuid NOT NULL REFERENCES user_group (id) ON DELETE CASCADE,
    user_id uuid NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (group_id, user_id)
);

CREATE TABLE password_history (
    user_id uuid NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    password_hash text NOT NULL,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (user_id, created_at)
);

CREATE TABLE permission (
    key text PRIMARY KEY,
    description text NOT NULL
);

CREATE TABLE iam_role (
    id uuid PRIMARY KEY,
    tenant_id uuid REFERENCES app_tenant (id) ON DELETE CASCADE,
    key text NOT NULL,
    name text NOT NULL,
    description text NOT NULL,
    platform_managed boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL
);
CREATE UNIQUE INDEX iam_role_platform_uq ON iam_role (key) WHERE tenant_id IS NULL;
CREATE UNIQUE INDEX iam_role_tenant_uq ON iam_role (tenant_id, key) WHERE tenant_id IS NOT NULL;

CREATE TABLE role_permission (
    role_id uuid NOT NULL REFERENCES iam_role (id) ON DELETE CASCADE,
    permission_key text NOT NULL REFERENCES permission (key) ON DELETE CASCADE,
    PRIMARY KEY (role_id, permission_key)
);

CREATE TABLE role_binding (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    role_id uuid NOT NULL REFERENCES iam_role (id) ON DELETE CASCADE,
    subject_user_id uuid REFERENCES app_user (id) ON DELETE CASCADE,
    subject_group_id uuid REFERENCES user_group (id) ON DELETE CASCADE,
    subject_org_unit_id uuid REFERENCES org_unit (id) ON DELETE CASCADE,
    scope_kind text NOT NULL CHECK (scope_kind IN ('tenant', 'org_unit', 'space')),
    scope_id uuid,
    granted_by uuid REFERENCES app_user (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL,
    CHECK (num_nonnulls(subject_user_id, subject_group_id, subject_org_unit_id) = 1),
    CHECK ((scope_kind = 'tenant' AND scope_id IS NULL) OR (scope_kind <> 'tenant' AND scope_id IS NOT NULL))
);
CREATE INDEX role_binding_user_ix ON role_binding (tenant_id, subject_user_id) WHERE subject_user_id IS NOT NULL;
CREATE INDEX role_binding_group_ix ON role_binding (tenant_id, subject_group_id) WHERE subject_group_id IS NOT NULL;
CREATE INDEX role_binding_org_unit_ix ON role_binding (tenant_id, subject_org_unit_id) WHERE subject_org_unit_id IS NOT NULL;

CREATE TABLE mfa_totp (
    user_id uuid PRIMARY KEY REFERENCES app_user (id) ON DELETE CASCADE,
    secret_ciphertext bytea NOT NULL,
    confirmed_at timestamptz,
    last_used_step bigint NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL
);

CREATE TABLE webauthn_credential (
    id uuid PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    credential_id bytea NOT NULL UNIQUE,
    public_key bytea NOT NULL,
    attestation_type text NOT NULL,
    transports text[] NOT NULL DEFAULT '{}',
    aaguid bytea NOT NULL,
    sign_count bigint NOT NULL,
    clone_warning boolean NOT NULL DEFAULT false,
    attachment text NOT NULL DEFAULT 'cross-platform',
    name text NOT NULL,
    created_at timestamptz NOT NULL,
    last_used_at timestamptz
);

CREATE TABLE recovery_code (
    user_id uuid NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    code_hash bytea NOT NULL,
    batch integer NOT NULL,
    used_at timestamptz,
    PRIMARY KEY (user_id, code_hash)
);

CREATE TABLE auth_session (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    user_id uuid NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    client_id text NOT NULL,
    auth_time timestamptz NOT NULL,
    amr text[] NOT NULL,
    acr text NOT NULL,
    source_ip text NOT NULL,
    user_agent text NOT NULL,
    created_at timestamptz NOT NULL,
    last_seen_at timestamptz NOT NULL,
    idle_expires_at timestamptz NOT NULL,
    absolute_expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    revoke_reason text
);
CREATE INDEX auth_session_user_ix ON auth_session (tenant_id, user_id);
CREATE INDEX auth_session_live_ix ON auth_session (id) WHERE revoked_at IS NULL;

CREATE TABLE oidc_client (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    client_id text NOT NULL UNIQUE,
    name text NOT NULL,
    secret_hash bytea,
    is_public boolean NOT NULL,
    redirect_uris text[] NOT NULL,
    post_logout_redirect_uris text[] NOT NULL DEFAULT '{}',
    grant_types text[] NOT NULL,
    scopes text[] NOT NULL,
    require_pkce boolean NOT NULL DEFAULT true,
    backchannel_logout_uri text,
    backchannel_logout_session_required boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL,
    CHECK (is_public OR secret_hash IS NOT NULL)
);

CREATE TABLE auth_request (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    client_id text NOT NULL,
    redirect_uri text NOT NULL,
    scopes text[] NOT NULL,
    state text NOT NULL,
    nonce text NOT NULL,
    code_challenge text NOT NULL,
    code_challenge_method text NOT NULL,
    prompt text NOT NULL,
    max_age_seconds integer,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    user_id uuid REFERENCES app_user (id) ON DELETE CASCADE,
    session_id uuid REFERENCES auth_session (id) ON DELETE SET NULL,
    auth_time timestamptz,
    amr text[] NOT NULL DEFAULT '{}',
    acr text NOT NULL DEFAULT '',
    pending_totp_secret bytea,
    code_hash bytea UNIQUE,
    code_issued_at timestamptz,
    consumed_at timestamptz
);
CREATE INDEX auth_request_expiry_ix ON auth_request (expires_at);

CREATE TABLE mfa_ceremony (
    id uuid PRIMARY KEY,
    kind text NOT NULL CHECK (kind IN ('webauthn_registration', 'webauthn_login', 'webauthn_discoverable')),
    auth_request_id uuid REFERENCES auth_request (id) ON DELETE CASCADE,
    user_id uuid REFERENCES app_user (id) ON DELETE CASCADE,
    session_data jsonb NOT NULL,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL
);
CREATE INDEX mfa_ceremony_expiry_ix ON mfa_ceremony (expires_at);

CREATE TABLE refresh_token (
    token_hash bytea PRIMARY KEY,
    id uuid NOT NULL UNIQUE,
    family_id uuid NOT NULL,
    client_id text NOT NULL,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    user_id uuid NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    session_id uuid NOT NULL REFERENCES auth_session (id) ON DELETE CASCADE,
    scopes text[] NOT NULL,
    amr text[] NOT NULL,
    auth_time timestamptz NOT NULL,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    rotated_at timestamptz,
    replaced_by bytea,
    revoked_at timestamptz,
    revoked_reason text
);
CREATE INDEX refresh_token_family_ix ON refresh_token (family_id);
CREATE INDEX refresh_token_user_ix ON refresh_token (tenant_id, user_id);

CREATE TABLE access_token_revocation (
    jti text PRIMARY KEY,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz NOT NULL,
    reason text NOT NULL
);
CREATE INDEX access_token_revocation_expiry_ix ON access_token_revocation (expires_at);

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
    encrypted boolean NOT NULL DEFAULT false,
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
CREATE INDEX audit_log_occurred_ix ON audit_log (occurred_at);

CREATE TABLE audit_head (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    seq bigint NOT NULL,
    hash bytea NOT NULL
);
INSERT INTO audit_head (singleton, seq, hash)
VALUES (TRUE, 0, sha256(convert_to('atrium.audit.genesis', 'UTF8')))
ON CONFLICT DO NOTHING;

CREATE TABLE audit_prune_anchor (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    cutoff_seq bigint NOT NULL,
    cutoff_hash bytea NOT NULL,
    pruned_at timestamptz NOT NULL
);

CREATE FUNCTION audit_log_reject_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' AND current_setting('atrium.audit_prune', true) = 'on' THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'audit_log is append-only';
END;
$$;

CREATE TRIGGER audit_log_append_only
BEFORE UPDATE OR DELETE ON audit_log
FOR EACH ROW EXECUTE FUNCTION audit_log_reject_mutation();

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

CREATE TABLE archive_message (
    id bigserial PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    room_id text NOT NULL,
    event_id text NOT NULL UNIQUE,
    sender text NOT NULL,
    sent_at timestamptz NOT NULL,
    body text NOT NULL,
    message_type text NOT NULL,
    received_at timestamptz NOT NULL,
    search_vector tsvector GENERATED ALWAYS AS (to_tsvector('simple', coalesce(body, ''))) STORED
);
CREATE INDEX archive_message_tenant_time_ix ON archive_message (tenant_id, sent_at DESC);
CREATE INDEX archive_message_room_ix ON archive_message (tenant_id, room_id, sent_at DESC);
CREATE INDEX archive_message_search_ix ON archive_message USING GIN (search_vector);

CREATE TABLE archive_attachment (
    id bigserial PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    event_id text NOT NULL UNIQUE,
    room_id text NOT NULL,
    sender text NOT NULL,
    sent_at timestamptz NOT NULL,
    message_type text NOT NULL,
    filename text,
    content_type text,
    media_url text,
    size_bytes bigint NOT NULL DEFAULT 0,
    status text NOT NULL CHECK (status IN ('stored', 'failed')),
    error text,
    content bytea,
    received_at timestamptz NOT NULL
);
CREATE INDEX archive_attachment_tenant_time_ix ON archive_attachment (tenant_id, sent_at DESC);

CREATE TABLE detect_counter (
    key text PRIMARY KEY,
    value bigint NOT NULL CHECK (value >= 0),
    expires_at timestamptz NOT NULL
);
CREATE INDEX detect_counter_expiry_ix ON detect_counter (expires_at);

CREATE TABLE detect_device (
    user_id uuid NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    device_id text NOT NULL,
    first_seen timestamptz NOT NULL,
    PRIMARY KEY (user_id, device_id)
);
CREATE INDEX detect_device_seen_ix ON detect_device (first_seen);

CREATE TABLE detect_location (
    user_id uuid PRIMARY KEY REFERENCES app_user (id) ON DELETE CASCADE,
    country text NOT NULL,
    updated_at timestamptz NOT NULL
);

CREATE TABLE oidc_consent (
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    user_id uuid NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    client_id text NOT NULL REFERENCES oidc_client (client_id) ON DELETE CASCADE,
    scopes text[] NOT NULL,
    granted_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (user_id, client_id)
);
CREATE INDEX oidc_consent_client_idx ON oidc_consent (client_id);

CREATE TABLE account_token (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    user_id uuid NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('email_verification', 'password_reset')),
    token_hash bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    consumed_at timestamptz
);
CREATE INDEX account_token_user_idx ON account_token (user_id, kind);
CREATE INDEX account_token_expiry_idx ON account_token (expires_at);

CREATE TABLE upstream_identity (
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    provider text NOT NULL,
    subject text NOT NULL,
    user_id uuid NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    email text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL,
    last_login_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, provider, subject)
);
CREATE INDEX upstream_identity_tenant_user_idx ON upstream_identity (tenant_id, user_id);

CREATE TABLE request_rate_limit (
    scope text NOT NULL,
    subject text NOT NULL,
    window_started_at timestamptz NOT NULL,
    hits bigint NOT NULL CHECK (hits >= 0),
    PRIMARY KEY (scope, subject)
);
CREATE INDEX request_rate_limit_window_idx ON request_rate_limit (window_started_at);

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

CREATE TABLE jml_event (
    event_id text PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    event_type text NOT NULL CHECK (event_type IN ('joiner', 'mover', 'leaver')),
    occurred_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL,
    user_id uuid,
    payload jsonb NOT NULL,
    result jsonb NOT NULL DEFAULT '{}'::jsonb
);
CREATE INDEX jml_event_tenant_ix ON jml_event (tenant_id, occurred_at DESC);

CREATE TABLE archive_legal_hold (
    tenant_id uuid PRIMARY KEY REFERENCES app_tenant (id) ON DELETE CASCADE,
    enabled boolean NOT NULL,
    reason text NOT NULL,
    actor_type text NOT NULL,
    actor_id text NOT NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);
CREATE INDEX archive_legal_hold_enabled_ix ON archive_legal_hold (enabled) WHERE enabled;

-- Platform identity is the durable person directory that correlates the same human
-- across tenant-scoped accounts. Every linked tenant account authenticates against one
-- credential owner account: the owner holds the password, MFA factors, recovery codes
-- and lockout state, while roles, status, sessions and audit identity remain
-- tenant-scoped on each linked account.

CREATE TABLE platform_identity (
    id uuid PRIMARY KEY,
    primary_email text NOT NULL CHECK (primary_email = lower(btrim(primary_email))),
    display_name text NOT NULL,
    status text NOT NULL CHECK (status IN ('active', 'suspended', 'merged')),
    merged_into uuid,
    credential_user_id uuid REFERENCES app_user (id),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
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
    platform_identity_id uuid NOT NULL REFERENCES platform_identity (id) ON DELETE CASCADE,
    tenant_id uuid NOT NULL,
    user_id uuid NOT NULL,
    link_source text NOT NULL,
    linked_at timestamptz NOT NULL,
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

CREATE FUNCTION platform_identity_member_follow_user() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE platform_identity_member
       SET tenant_id = NEW.tenant_id
     WHERE user_id = NEW.id;
    RETURN NEW;
END;
$$;

CREATE TRIGGER platform_identity_member_tenant_follow
AFTER UPDATE OF tenant_id ON app_user
FOR EACH ROW
WHEN (OLD.tenant_id IS DISTINCT FROM NEW.tenant_id)
EXECUTE FUNCTION platform_identity_member_follow_user();

CREATE TABLE scim_token (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    name text NOT NULL,
    token_hash bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL,
    created_by text NOT NULL,
    revoked_at timestamptz,
    last_used_at timestamptz
);
CREATE INDEX scim_token_tenant_ix ON scim_token (tenant_id, created_at DESC);

CREATE TABLE app_setting (
    key text PRIMARY KEY,
    value text NOT NULL DEFAULT '',
    secret boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT now(),
    updated_by text NOT NULL DEFAULT ''
);

CREATE TABLE client_registration_token (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    token_hash bytea NOT NULL UNIQUE,
    label text NOT NULL DEFAULT '',
    created_by uuid REFERENCES app_user (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL,
    revoked_at timestamptz
);
CREATE INDEX client_registration_token_tenant_ix ON client_registration_token (tenant_id, created_at);

CREATE TABLE client_role (
    id uuid PRIMARY KEY,
    client_id text NOT NULL REFERENCES oidc_client (client_id) ON DELETE CASCADE,
    key text NOT NULL,
    name text NOT NULL,
    description text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL,
    UNIQUE (client_id, key)
);

CREATE TABLE client_role_binding (
    user_id uuid NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    client_role_id uuid NOT NULL REFERENCES client_role (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (user_id, client_role_id)
);
CREATE INDEX client_role_binding_role_ix ON client_role_binding (client_role_id);

CREATE TABLE saml_service_provider (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    entity_id text NOT NULL,
    display_name text NOT NULL DEFAULT '',
    acs_url text NOT NULL,
    slo_url text NOT NULL DEFAULT '',
    sp_certificate_pem text NOT NULL DEFAULT '',
    name_id_format text NOT NULL DEFAULT 'persistent'
        CHECK (name_id_format IN ('persistent', 'email', 'username')),
    attribute_mapping jsonb NOT NULL DEFAULT '{}'::jsonb,
    enabled boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    UNIQUE (tenant_id, entity_id)
);
CREATE INDEX saml_service_provider_tenant_ix ON saml_service_provider (tenant_id, created_at DESC);

CREATE TABLE runtime_lock (
    name text PRIMARY KEY,
    owner text NOT NULL,
    expires_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);

INSERT INTO permission (key, description) VALUES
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
    ('saml.sp.manage', '管理 SAML 服务提供方')
ON CONFLICT DO NOTHING;

INSERT INTO iam_role (id, tenant_id, key, name, description, platform_managed, created_at) VALUES
    ('00000000-0000-0000-0000-0000000000a1', NULL, 'platform.admin', '平台管理员', '跨租户的平台管理角色', true, now()),
    ('00000000-0000-0000-0000-0000000000a2', NULL, 'tenant.admin', '租户管理员', '租户范围内的目录、策略与会话管理', false, now()),
    ('00000000-0000-0000-0000-0000000000a3', NULL, 'org.manager', '组织管理者', '组织单元与协作空间管理', false, now()),
    ('00000000-0000-0000-0000-0000000000a4', NULL, 'member', '成员', '基础成员角色', false, now()),
    ('00000000-0000-0000-0000-0000000000a5', NULL, 'space.admin', '空间管理员', '协作空间内最高权限', false, now()),
    ('00000000-0000-0000-0000-0000000000a6', NULL, 'space.moderator', '空间版主', '协作空间内内容管理权限', false, now())
ON CONFLICT DO NOTHING;

INSERT INTO role_permission (role_id, permission_key)
SELECT '00000000-0000-0000-0000-0000000000a1', key FROM permission
ON CONFLICT DO NOTHING;

INSERT INTO role_permission (role_id, permission_key)
SELECT '00000000-0000-0000-0000-0000000000a2', key FROM permission
WHERE key NOT LIKE 'platform.%'
ON CONFLICT DO NOTHING;

INSERT INTO role_permission (role_id, permission_key) VALUES
    ('00000000-0000-0000-0000-0000000000a3', 'identity.user.read'),
    ('00000000-0000-0000-0000-0000000000a3', 'identity.export.read'),
    ('00000000-0000-0000-0000-0000000000a3', 'directory.org_unit.manage'),
    ('00000000-0000-0000-0000-0000000000a3', 'collab.space.manage'),
    ('00000000-0000-0000-0000-0000000000a3', 'policy.e2ee.read')
ON CONFLICT DO NOTHING;
