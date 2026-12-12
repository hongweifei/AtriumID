CREATE TABLE app_tenant (
    id uuid PRIMARY KEY,
    slug text NOT NULL UNIQUE,
    name text NOT NULL,
    status text NOT NULL CHECK (status IN ('active', 'suspended', 'archived')),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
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
