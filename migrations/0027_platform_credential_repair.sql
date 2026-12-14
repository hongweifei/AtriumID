-- Repair credential owners that cannot own a password. Migration 0026 selected the
-- oldest active linked account without considering whether it had a usable local
-- password hash, which could leave every linked account unable to use password login.

-- Move each empty-hash owner to the oldest active linked account with a usable password.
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
           AND btrim(user_row.password_hash) <> ''
       ) candidate
 WHERE identity.id = candidate.platform_identity_id
   AND candidate.candidate_position = 1
   AND EXISTS (
        SELECT 1 FROM app_user owner_row
         WHERE owner_row.id = identity.credential_user_id
           AND btrim(owner_row.password_hash) = ''
       );

-- If no linked account has a usable password, no account can own a password. Clear the
-- unusable pointer; password login then fails explicitly until an administrator sets one.
UPDATE platform_identity identity
   SET credential_user_id = NULL
 WHERE identity.credential_user_id IS NOT NULL
   AND EXISTS (
        SELECT 1 FROM app_user owner_row
         WHERE owner_row.id = identity.credential_user_id
           AND btrim(owner_row.password_hash) = ''
       )
   AND NOT EXISTS (
        SELECT 1 FROM platform_identity_member member
          JOIN app_user user_row ON user_row.id = member.user_id
         WHERE member.platform_identity_id = identity.id
           AND user_row.status = 'active'
           AND btrim(user_row.password_hash) <> ''
       );
