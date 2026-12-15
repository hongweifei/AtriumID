CREATE TABLE detect_counter (
    key TEXT PRIMARY KEY,
    value INTEGER NOT NULL CHECK (value >= 0),
    expires_at TEXT NOT NULL
);
CREATE INDEX detect_counter_expiry_ix ON detect_counter (expires_at);

CREATE TABLE detect_device (
    user_id TEXT NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    device_id TEXT NOT NULL,
    first_seen TEXT NOT NULL,
    PRIMARY KEY (user_id, device_id)
);
CREATE INDEX detect_device_seen_ix ON detect_device (first_seen);

CREATE TABLE detect_location (
    user_id TEXT PRIMARY KEY REFERENCES app_user (id) ON DELETE CASCADE,
    country TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
