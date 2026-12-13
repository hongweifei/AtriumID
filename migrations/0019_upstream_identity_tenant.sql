ALTER TABLE upstream_identity ADD COLUMN tenant_id uuid;

UPDATE upstream_identity AS identity
SET tenant_id = user_row.tenant_id
FROM app_user AS user_row
WHERE user_row.id = identity.user_id;

ALTER TABLE upstream_identity ALTER COLUMN tenant_id SET NOT NULL;
ALTER TABLE upstream_identity DROP CONSTRAINT upstream_identity_pkey;
ALTER TABLE upstream_identity
    ADD CONSTRAINT upstream_identity_pkey PRIMARY KEY (tenant_id, provider, subject);
ALTER TABLE upstream_identity
    ADD CONSTRAINT upstream_identity_tenant_fk
    FOREIGN KEY (tenant_id) REFERENCES app_tenant (id) ON DELETE CASCADE;

CREATE INDEX upstream_identity_tenant_user_idx ON upstream_identity (tenant_id, user_id);
