CREATE TABLE detect_counter (
    key text PRIMARY KEY,
    value bigint NOT NULL CHECK (value >= 0),
    expires_at timestamptz NOT NULL
);
CREATE INDEX detect_counter_expiry_ix ON detect_counter (expires_at);

CREATE TABLE detect_device (
    user_id uuid NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    device_id text NOT NULL,
    first_seen timestamptz NOT NULL,
    PRIMARY KEY (user_id, device_id)
);
CREATE INDEX detect_device_seen_ix ON detect_device (first_seen);

CREATE TABLE detect_location (
    user_id uuid PRIMARY KEY REFERENCES app_user (id) ON DELETE CASCADE,
    country text NOT NULL,
    updated_at timestamptz NOT NULL
);
