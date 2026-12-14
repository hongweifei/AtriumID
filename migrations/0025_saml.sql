-- SAML 2.0 identity provider: service providers (relying parties) trusted by a tenant.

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

INSERT INTO permission (key, description) VALUES
    ('saml.sp.read', '读取 SAML 服务提供方与身份提供方元数据'),
    ('saml.sp.manage', '管理 SAML 服务提供方')
ON CONFLICT (key) DO NOTHING;

-- Both administrative roles need the dedicated SAML permissions; the platform
-- administrator also keeps its "all permissions" invariant through this insert.
INSERT INTO role_permission (role_id, permission_key) VALUES
    ('00000000-0000-0000-0000-0000000000a1', 'saml.sp.read'),
    ('00000000-0000-0000-0000-0000000000a1', 'saml.sp.manage'),
    ('00000000-0000-0000-0000-0000000000a2', 'saml.sp.read'),
    ('00000000-0000-0000-0000-0000000000a2', 'saml.sp.manage')
ON CONFLICT (role_id, permission_key) DO NOTHING;
