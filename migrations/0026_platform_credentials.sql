-- One natural person (one platform_identity) owns one credential: the credential owner
-- account. Every linked tenant account authenticates against the owner's password, MFA
-- factors, recovery codes and lockout state, while roles, account status and sessions
-- remain tenant-scoped. No password/MFA tables are copied: the owner reuses its app_user
-- and factor rows as the single source of truth.

ALTER TABLE platform_identity ADD COLUMN credential_user_id uuid REFERENCES app_user (id);

-- Backfill deterministically with the oldest active linked account. linked_at and user_id
-- make the choice independent of insert order and stable across re-runs.
UPDATE platform_identity identity
   SET credential_user_id = candidate.user_id
  FROM (
        SELECT member.platform_identity_id, member.user_id,
               row_number() OVER (
                   PARTITION BY member.platform_identity_id
                   ORDER BY member.linked_at, member.user_id
                ) AS candidate_position
          FROM platform_identity_member member
          JOIN app_user user_row ON user_row.id = member.user_id
         WHERE user_row.status = 'active'
       ) candidate
 WHERE identity.id = candidate.platform_identity_id
   AND candidate.candidate_position = 1
   AND identity.credential_user_id IS NULL;

CREATE INDEX platform_identity_credential_user_ix
    ON platform_identity (credential_user_id);
