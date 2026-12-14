-- Dynamic client registration tokens and client-scoped application roles.

CREATE TABLE client_registration_token (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    token_hash bytea NOT NULL UNIQUE,
    label text NOT NULL DEFAULT '',
    created_by uuid REFERENCES app_user (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL,
    revoked_at timestamptz
);
CREATE INDEX client_registration_token_tenant_ix ON client_registration_token (tenant_id, created_at);

CREATE TABLE client_role (
    id uuid PRIMARY KEY,
    client_id text NOT NULL REFERENCES oidc_client (client_id) ON DELETE CASCADE,
    key text NOT NULL,
    name text NOT NULL,
    description text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL,
    UNIQUE (client_id, key)
);

CREATE TABLE client_role_binding (
    user_id uuid NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    client_role_id uuid NOT NULL REFERENCES client_role (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (user_id, client_role_id)
);
CREATE INDEX client_role_binding_role_ix ON client_role_binding (client_role_id);
