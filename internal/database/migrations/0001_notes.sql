CREATE TABLE notes (
    id           bytea PRIMARY KEY CHECK (octet_length(id) = 16),
    read_hash    bytea NOT NULL CHECK (octet_length(read_hash) = 32),
    manage_hash  bytea NOT NULL CHECK (octet_length(manage_hash) = 32),
    content_key  text NOT NULL UNIQUE,
    content_size bigint NOT NULL CHECK (content_size > 0),
    state        text NOT NULL CHECK (state IN ('available', 'issued', 'revoked', 'expired', 'closed')),
    created_at   timestamptz NOT NULL,
    expires_at   timestamptz NOT NULL,
    ended_at     timestamptz,
    CHECK ((state = 'available') = (ended_at IS NULL))
);

CREATE INDEX notes_expires_at ON notes (expires_at) WHERE state = 'available';
CREATE INDEX notes_ended_at ON notes (ended_at) WHERE ended_at IS NOT NULL;
