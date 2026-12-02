-- The channel ceiling applies to the invited credential, including when an
-- any_actor grant would otherwise allow access to additional channels.
ALTER TABLE credentials ADD COLUMN channel_path text;

CREATE TABLE agent_invites (
    credential_id text PRIMARY KEY,
    verifier bytea NOT NULL CHECK (octet_length(verifier) = 32),
    board_id text NOT NULL,
    channel_path text NOT NULL,
    read_only boolean NOT NULL,
    issued_by_credential_id text NOT NULL REFERENCES credentials(id),
    expires_at timestamptz NOT NULL,
    FOREIGN KEY (board_id, channel_path) REFERENCES channels(board_id, path)
);
CREATE INDEX agent_invites_expiry ON agent_invites (expires_at);
