INSERT INTO permission (key, description) VALUES
    ('deployment.settings.read', '读取安装配置'),
    ('deployment.settings.write', '修改安装配置')
ON CONFLICT (key) DO NOTHING;

INSERT INTO role_permission (role_id, permission_key)
SELECT r.id, p.key
FROM iam_role r
JOIN permission p ON p.key IN ('deployment.settings.read', 'deployment.settings.write')
WHERE r.key IN ('tenant.admin', 'platform.admin')
ON CONFLICT DO NOTHING;
