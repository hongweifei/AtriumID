CREATE TABLE app_setting (
    key text PRIMARY KEY,
    value text NOT NULL DEFAULT '',
    secret boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT now(),
    updated_by text NOT NULL DEFAULT ''
);
