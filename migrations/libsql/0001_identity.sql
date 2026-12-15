CREATE TABLE app_tenant (
    id TEXT PRIMARY KEY,
    slug TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('active', 'suspended', 'archived')),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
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
