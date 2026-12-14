-- Platform identity enforcement and email-link policy support.

-- A tenant account becomes email-verifiable: self-service verification and a verified
-- external-provider email stamp this column. The platform email-link policy uses it to
-- decide whether a new account may join an existing directory row by email.
ALTER TABLE app_user ADD COLUMN email_verified_at timestamptz;

-- The directory no longer assumes one row per normalised email. Under the verified and
-- manual policies an account without a verified email gets its own placeholder identity,
-- which may legitimately share an email with another account's identity. The lookup index
-- keeps email resolution fast; uniqueness is enforced by policy and by the verification
-- merge rather than by the schema.
DROP INDEX platform_identity_email_uq;
CREATE INDEX platform_identity_email_ix
    ON platform_identity (primary_email)
    WHERE status <> 'merged' AND primary_email <> '';

-- Existing directory rows are not duplicated or rewritten. The tenant accounts that
-- migration 0020 linked keep their verified timestamp NULL: the schema has no trustworthy
-- record of which historical email was verified, so the policy must not claim verification
-- for them. New verifications stamp the column.
