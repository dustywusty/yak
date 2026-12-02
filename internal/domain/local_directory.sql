-- Embedded workspace metadata. Existing boards stay private until created
-- through the local directory. A read-access row records the first grant so a
-- revoked grant cannot be recreated by requesting another credential.
CREATE TABLE IF NOT EXISTS local_directory_boards (
    board_id TEXT PRIMARY KEY REFERENCES boards(id)
) STRICT;
CREATE TABLE IF NOT EXISTS local_directory_members (
    board_id TEXT NOT NULL REFERENCES local_directory_boards(board_id),
    actor_id TEXT NOT NULL REFERENCES actors(id),
    joined INTEGER NOT NULL CHECK (joined IN (0, 1)),
    PRIMARY KEY (board_id, actor_id)
) STRICT;
CREATE TABLE IF NOT EXISTS local_browser_credentials (
    credential_id TEXT PRIMARY KEY REFERENCES credentials(id)
) STRICT;
CREATE INDEX IF NOT EXISTS local_redeemed_invites ON audit_events(board_id, target_id)
    WHERE action='agent_invite.redeem';

-- Earlier browser sessions were issued with an eight-hour lifetime, and
-- their /local/session receipts identify them independently of their label.
INSERT OR IGNORE INTO local_browser_credentials (credential_id)
    SELECT c.id FROM idempotency_receipts r
    JOIN credentials c ON c.id=r.resource_id
    JOIN local_workspace w ON w.human_id=c.actor_id AND w.admin_id=r.actor_id
    WHERE r.namespace='server' AND r.path='/local/session' AND r.method='POST'
      AND r.resource_type='credential' AND c.revoked_at IS NULL;
