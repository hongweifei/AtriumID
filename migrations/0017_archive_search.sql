ALTER TABLE archive_message
    ADD COLUMN search_vector tsvector
    GENERATED ALWAYS AS (to_tsvector('simple', coalesce(body, ''))) STORED;

CREATE INDEX archive_message_search_ix ON archive_message USING GIN (search_vector);
