CREATE TABLE request_rate_limit (
    scope TEXT NOT NULL,
    subject TEXT NOT NULL,
    window_started_at TEXT NOT NULL,
    hits INTEGER NOT NULL CHECK (hits >= 0),
    PRIMARY KEY (scope, subject)
);

CREATE INDEX request_rate_limit_window_idx ON request_rate_limit (window_started_at);
