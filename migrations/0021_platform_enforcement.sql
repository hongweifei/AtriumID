-- A tenant account becomes email-verifiable: self-service verification and a verified
-- external-provider email stamp this column. The platform email-link policy uses it to
-- decide whether a new account may join an existing directory row by email.
ALTER TABLE app_user ADD COLUMN email_verified_at timestamptz;
