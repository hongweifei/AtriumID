CREATE TABLE request_rate_limit (
    scope text NOT NULL,
    subject text NOT NULL,
    window_started_at timestamptz NOT NULL,
    hits bigint NOT NULL CHECK (hits >= 0),
    PRIMARY KEY (scope, subject)
);

CREATE INDEX request_rate_limit_window_idx ON request_rate_limit (window_started_at);
