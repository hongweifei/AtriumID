-- Tenant-defined roles reuse the iam_role / role_permission model: tenant rows are
-- mutable, while rows with tenant_id IS NULL remain the shared builtin catalogue.
INSERT INTO permission (key, description) VALUES
    ('identity.role.read', '读取角色与权限目录'),
    ('identity.role.manage', '管理租户自定义角色与权限')
ON CONFLICT (key) DO NOTHING;

-- Keep the platform administrator's "all permissions" invariant alive and let the
-- seeded tenant administrator manage tenant roles without re-creating the bootstrap.
INSERT INTO role_permission (role_id, permission_key) VALUES
    ('00000000-0000-0000-0000-0000000000a1', 'identity.role.read'),
    ('00000000-0000-0000-0000-0000000000a1', 'identity.role.manage'),
    ('00000000-0000-0000-0000-0000000000a2', 'identity.role.read'),
    ('00000000-0000-0000-0000-0000000000a2', 'identity.role.manage')
ON CONFLICT (role_id, permission_key) DO NOTHING;
