CREATE TABLE oidc_consent (
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    user_id uuid NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    client_id text NOT NULL REFERENCES oidc_client (client_id) ON DELETE CASCADE,
    scopes text[] NOT NULL,
    granted_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (user_id, client_id)
);

CREATE INDEX oidc_consent_client_idx ON oidc_consent (client_id);
