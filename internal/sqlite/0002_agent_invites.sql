ALTER TABLE credentials ADD COLUMN channel_path text;

CREATE TABLE agent_invites (
    credential_id text PRIMARY KEY,
    verifier blob NOT NULL CHECK (length(verifier) = 32),
    board_id text NOT NULL,
    channel_path text NOT NULL,
    read_only integer NOT NULL CHECK (read_only IN (0, 1)),
    issued_by_credential_id text NOT NULL REFERENCES credentials(id),
    expires_at text NOT NULL,
    FOREIGN KEY (board_id, channel_path) REFERENCES channels(board_id, path)
) STRICT;
CREATE INDEX agent_invites_expiry ON agent_invites (expires_at);

INSERT INTO schema_migrations(version, name) VALUES (8, '0008_agent_invites.sql');
