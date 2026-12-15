-- SAML 2.0 identity provider: service providers (relying parties) trusted by a tenant.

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
