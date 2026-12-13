-- Platform identity is the durable person directory that correlates the same human
-- across tenant-scoped accounts. Tenant accounts remain the authentication principal;
-- passwords, MFA factors and sessions stay owned by each tenant account.

CREATE TABLE platform_identity (
    id uuid PRIMARY KEY,
    primary_email text NOT NULL CHECK (primary_email = lower(btrim(primary_email))),
    display_name text NOT NULL,
    status text NOT NULL CHECK (status IN ('active', 'suspended', 'merged')),
    merged_into uuid,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    CONSTRAINT platform_identity_merged_into_fk
        FOREIGN KEY (merged_into) REFERENCES platform_identity (id) ON DELETE SET NULL,
    CONSTRAINT platform_identity_merge_shape
        CHECK (status <> 'merged' OR merged_into IS NOT NULL),
    CONSTRAINT platform_identity_merge_self
        CHECK (merged_into IS NULL OR merged_into <> id)
);

-- A merged source surrenders its email so a fresh directory row can be created later.
CREATE UNIQUE INDEX platform_identity_email_uq
    ON platform_identity (primary_email)
    WHERE status <> 'merged' AND primary_email <> '';
CREATE INDEX platform_identity_status_ix ON platform_identity (status);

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

-- Backfill one durable identity per normalised email and link every matching account.
-- IDs are derived from md5(lower(btrim(email))) so the backfill is stable across reruns
-- and deployments: 8-4-4-4-12 with version nibble 5 and a fixed RFC 4122 variant nibble.
-- Archived accounts and anonymised archive placeholders are never auto-linked; when an
-- email only belongs to archived accounts no directory row is created.
WITH candidates AS (
    SELECT u.id AS user_id,
           u.tenant_id,
           u.display_name,
           u.created_at,
           lower(btrim(u.email)) AS email
      FROM app_user u
     WHERE u.status <> 'archived'
       AND btrim(u.email) <> ''
       AND lower(btrim(u.email)) NOT LIKE 'archived-%'
),
representatives AS (
    SELECT DISTINCT ON (email) email, display_name
      FROM candidates
     ORDER BY email, created_at, user_id
)
INSERT INTO platform_identity (id, primary_email, display_name, status, created_at, updated_at)
SELECT (substr(md5(email), 1, 8) || '-' ||
        substr(md5(email), 9, 4) || '-' ||
        '5' || substr(md5(email), 13, 3) || '-' ||
        '8' || substr(md5(email), 17, 3) || '-' ||
        substr(md5(email), 20, 12))::uuid,
       email,
       display_name,
       'active',
       now(),
       now()
  FROM representatives;

INSERT INTO platform_identity_member (platform_identity_id, tenant_id, user_id, link_source, linked_at)
SELECT identity.id, u.tenant_id, u.id, 'backfill', now()
  FROM app_user u
  JOIN platform_identity identity
    ON identity.primary_email = lower(btrim(u.email))
 WHERE u.status <> 'archived'
   AND btrim(u.email) <> ''
   AND identity.status <> 'merged';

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
