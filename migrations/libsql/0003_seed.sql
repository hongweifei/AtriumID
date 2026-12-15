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
    ('oidc.client.manage', '管理 OIDC 客户端');

INSERT INTO iam_role (id, tenant_id, key, name, description, platform_managed, created_at) VALUES
    ('00000000-0000-0000-0000-0000000000a1', NULL, 'platform.admin', '平台管理员', '跨租户的平台管理角色', 1, strftime('%Y-%m-%dT%H:%M:%f000Z','now')),
    ('00000000-0000-0000-0000-0000000000a2', NULL, 'tenant.admin', '租户管理员', '租户范围内的目录、策略与会话管理', 0, strftime('%Y-%m-%dT%H:%M:%f000Z','now')),
    ('00000000-0000-0000-0000-0000000000a3', NULL, 'org.manager', '组织管理者', '组织单元与协作空间管理', 0, strftime('%Y-%m-%dT%H:%M:%f000Z','now')),
    ('00000000-0000-0000-0000-0000000000a4', NULL, 'member', '成员', '基础成员角色', 0, strftime('%Y-%m-%dT%H:%M:%f000Z','now')),
    ('00000000-0000-0000-0000-0000000000a5', NULL, 'space.admin', '空间管理员', '协作空间内最高权限', 0, strftime('%Y-%m-%dT%H:%M:%f000Z','now')),
    ('00000000-0000-0000-0000-0000000000a6', NULL, 'space.moderator', '空间版主', '协作空间内内容管理权限', 0, strftime('%Y-%m-%dT%H:%M:%f000Z','now'));

INSERT INTO role_permission (role_id, permission_key)
SELECT '00000000-0000-0000-0000-0000000000a1', key FROM permission;

INSERT INTO role_permission (role_id, permission_key)
SELECT '00000000-0000-0000-0000-0000000000a2', key FROM permission
WHERE key NOT LIKE 'platform.%';

INSERT INTO role_permission (role_id, permission_key) VALUES
    ('00000000-0000-0000-0000-0000000000a3', 'identity.user.read'),
    ('00000000-0000-0000-0000-0000000000a3', 'identity.export.read'),
    ('00000000-0000-0000-0000-0000000000a3', 'directory.org_unit.manage'),
    ('00000000-0000-0000-0000-0000000000a3', 'collab.space.manage'),
    ('00000000-0000-0000-0000-0000000000a3', 'policy.e2ee.read');
