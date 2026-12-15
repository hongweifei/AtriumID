-- libSQL has no tsvector/GIN full-text index. search_vector keeps the case-folded body
-- for LIKE/token search; the archiver translates its search query for this dialect.
ALTER TABLE archive_message
    ADD COLUMN search_vector TEXT
    GENERATED ALWAYS AS (lower(coalesce(body, ''))) STORED;

CREATE INDEX archive_message_search_ix ON archive_message (search_vector);
