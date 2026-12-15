INSERT INTO permission (key, description) VALUES
    ('sync.dead_letter.manage', '重放或清除同步死信'),
    ('archive.legal_hold.manage', '启用或解除归档法律保留')
ON CONFLICT (key) DO NOTHING;

INSERT INTO role_permission (role_id, permission_key)
SELECT r.id, p.key
FROM iam_role r
JOIN permission p ON p.key IN ('sync.dead_letter.manage', 'archive.legal_hold.manage')
WHERE r.key IN ('tenant.admin', 'platform.admin')
ON CONFLICT DO NOTHING;

CREATE TABLE archive_legal_hold (
    tenant_id TEXT PRIMARY KEY REFERENCES app_tenant (id) ON DELETE CASCADE,
    enabled INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    reason TEXT NOT NULL,
    actor_type TEXT NOT NULL,
    actor_id TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX archive_legal_hold_enabled_ix ON archive_legal_hold (enabled) WHERE enabled = 1;
