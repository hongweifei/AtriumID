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
    -- Shared credential owner: linked accounts authenticate against this account's
    -- password, MFA factors, recovery codes and lockout state. NULL before resolution.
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

-- The directory does not assume one row per normalised email: under the verified and
-- manual policies an account without a verified email gets its own placeholder identity,
-- which may legitimately share an email with another account's identity. Uniqueness is
-- enforced by policy and by the verification merge rather than by the schema.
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

-- A future tenant transfer changes app_user.tenant_id; the membership must follow so the
-- unique (tenant_id,user_id) invariant and tenant-scoped lookups stay correct.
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

INSERT INTO permission (key, description) VALUES
    ('platform.identity.read', '读取平台身份目录与成员关系'),
    ('platform.identity.manage', '管理平台身份目录、成员关系与合并')
ON CONFLICT (key) DO NOTHING;

-- Only the platform administrator role receives the new platform permissions. The
-- tenant administrator role keeps its tenant-scoped catalogue unchanged.
INSERT INTO role_permission (role_id, permission_key) VALUES
    ('00000000-0000-0000-0000-0000000000a1', 'platform.identity.read'),
    ('00000000-0000-0000-0000-0000000000a1', 'platform.identity.manage')
ON CONFLICT (role_id, permission_key) DO NOTHING;
