-- Local schema equivalent to server schema version 7.
-- Arrays and JSON documents are stored as JSON text. UTC timestamps use nine
-- fractional digits so lexical and chronological ordering agree in every index.

CREATE TABLE schema_migrations (
    version integer PRIMARY KEY,
    name text NOT NULL,
    applied_at text NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z')
) STRICT;
INSERT INTO schema_migrations(version, name) VALUES (7, 'sqlite_initial_schema');

CREATE TABLE server_state (
    singleton      integer PRIMARY KEY DEFAULT 1 CHECK (singleton = 1),
    history_epoch  text        NOT NULL,
    created_at     text NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z'),
    epoch_rotated_at text NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z')
) STRICT;

CREATE TABLE actors (
    id            text PRIMARY KEY,
    kind          text NOT NULL CHECK (kind IN ('human', 'agent', 'service')),
    handle        text NOT NULL UNIQUE,
    display_name  text NOT NULL,
    owner_actor_id text REFERENCES actors(id),
    server_admin  integer NOT NULL DEFAULT 0 CHECK (server_admin IN (0, 1)),
    revision      integer NOT NULL DEFAULT 1,
    created_at    text NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z'),
    disabled_at   text
) STRICT;

CREATE INDEX actors_keyset ON actors(created_at, id);

CREATE TABLE credentials (
    id            text PRIMARY KEY,
    actor_id      text NOT NULL REFERENCES actors(id),
    issued_by_credential_id text REFERENCES credentials(id),
    label         text NOT NULL DEFAULT '',
    may_manage_credentials integer NOT NULL DEFAULT 1 CHECK (may_manage_credentials IN (0, 1)),
    may_delegate integer NOT NULL DEFAULT 1 CHECK (may_delegate IN (0, 1)),
    scopes        text NOT NULL CHECK (json_valid(scopes) AND json_type(scopes) = 'array'),
    board_ids     text CHECK (board_ids IS NULL OR (json_valid(board_ids) AND json_type(board_ids) = 'array')),  -- NULL = any board; otherwise ceiling
    verifier      blob NOT NULL,       -- SHA-256 of the secret part
    created_at    text NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z'),
    expires_at    text NOT NULL,
    revoked_at    text
) STRICT;
CREATE INDEX credentials_keyset ON credentials(actor_id, created_at, id);

CREATE TABLE boards (
    id               text PRIMARY KEY,
    name             text NOT NULL,
    owner_actor_id   text NOT NULL REFERENCES actors(id),
    revision         integer NOT NULL DEFAULT 1,
    policy_revision  integer NOT NULL DEFAULT 1,
    created_at       text NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z'),
    updated_at       text NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z')
) STRICT;

CREATE INDEX boards_keyset ON boards(created_at, id);

-- Identifies the starter board and actors when the local server reopens.
CREATE TABLE local_workspace (
    singleton integer PRIMARY KEY CHECK (singleton = 1),
    admin_id text NOT NULL REFERENCES actors(id),
    human_id text NOT NULL REFERENCES actors(id),
    board_id text NOT NULL REFERENCES boards(id)
) STRICT;

CREATE TABLE board_heads (
    board_id              text PRIMARY KEY REFERENCES boards(id),
    head_position         integer NOT NULL DEFAULT 0,
    retained_from_position integer NOT NULL DEFAULT 1
) STRICT;

CREATE TABLE channels (
    id          text PRIMARY KEY,
    board_id    text NOT NULL REFERENCES boards(id),
    path        text NOT NULL,
    access_mode text NOT NULL CHECK (access_mode IN ('inherited', 'private')),
    created_by  text NOT NULL REFERENCES actors(id),
    created_at  text NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z'),
    UNIQUE (board_id, path),
    UNIQUE (board_id, id)
) STRICT;

CREATE TABLE grants (
    id            text PRIMARY KEY,
    board_id      text NOT NULL REFERENCES boards(id),
    subject_type  text NOT NULL CHECK (subject_type IN ('actor', 'any_actor')),
    subject_actor_id text REFERENCES actors(id),
    pattern       text NOT NULL,
    capabilities  text NOT NULL CHECK (json_valid(capabilities) AND json_type(capabilities) = 'array'),
    effect        text NOT NULL CHECK (effect IN ('allow', 'deny')),
    revision      integer NOT NULL DEFAULT 1,
    created_by    text NOT NULL REFERENCES actors(id),
    created_at    text NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z'),
    revoked_at    text,
    CHECK ((subject_type = 'actor') = (subject_actor_id IS NOT NULL))
) STRICT;
CREATE INDEX grants_keyset ON grants(board_id, created_at, id);
CREATE INDEX grants_board ON grants(board_id) WHERE revoked_at IS NULL;

CREATE TABLE threads (
    id               text PRIMARY KEY,
    board_id         text NOT NULL REFERENCES boards(id),
    channel_id       text NOT NULL,
    title            text NOT NULL,
    root_message_id  text NOT NULL,
    created_by       text NOT NULL REFERENCES actors(id),
    revision         integer NOT NULL DEFAULT 1,
    message_count    integer NOT NULL DEFAULT 1,
    last_message_id  text NOT NULL,
    last_seq         integer NOT NULL DEFAULT 1,
    created_position integer NOT NULL,
    activity_position integer NOT NULL,
    created_at       text NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z'),
    updated_at       text NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z'),
    FOREIGN KEY (board_id, channel_id) REFERENCES channels(board_id, id),
    UNIQUE (board_id, id)
) STRICT;
CREATE INDEX threads_board_created ON threads(board_id, created_position);

CREATE TABLE messages (
    id                 text PRIMARY KEY,
    board_id           text NOT NULL,
    thread_id          text NOT NULL,
    seq                integer NOT NULL,
    author_actor_id    text NOT NULL REFERENCES actors(id),
    credential_id      text NOT NULL REFERENCES credentials(id),
    run_id             text,
    reply_to_message_id text REFERENCES messages(id),
    text               text,  -- NULL after tombstone
    extensions         text CHECK (extensions IS NULL OR json_valid(extensions)),
    revision           integer NOT NULL DEFAULT 1,
    created_at         text NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z'),
    edited_at          text,
    deleted_at         text,
    deleted_by         text REFERENCES actors(id),
    deletion_kind      text CHECK (deletion_kind IN ('author', 'redaction')),
    FOREIGN KEY (board_id, thread_id) REFERENCES threads(board_id, id),
    UNIQUE (thread_id, seq)
) STRICT;

CREATE TABLE message_labels (
    message_id text NOT NULL REFERENCES messages(id),
    key        text NOT NULL,
    value      text NOT NULL,
    PRIMARY KEY (message_id, key)
) STRICT;

CREATE TABLE message_mentions (
    message_id text NOT NULL REFERENCES messages(id),
    actor_id   text NOT NULL REFERENCES actors(id),
    PRIMARY KEY (message_id, actor_id)
) STRICT;

CREATE TABLE events (
    board_id     text NOT NULL REFERENCES boards(id),
    position     integer NOT NULL,
    id           text NOT NULL UNIQUE,
    type         text NOT NULL,
    actor_id     text NOT NULL,
    credential_id text,
    run_id       text,
    channel_id   text,
    thread_id    text,
    resource_type text NOT NULL,
    resource_id  text NOT NULL,
    resource_revision integer,
    payload      text NOT NULL CHECK (json_valid(payload)),
    -- Redaction-safe match projections (before/after) used by filters.
    facets       text NOT NULL CHECK (json_valid(facets)),
    recorded_at  text NOT NULL,
    effective_at text NOT NULL,
    PRIMARY KEY (board_id, position)
) STRICT;
CREATE INDEX events_resource ON events(resource_id);
CREATE INDEX events_recorded ON events(board_id, recorded_at);

CREATE TABLE idempotency_receipts (
    actor_id      text NOT NULL,
    namespace     text NOT NULL,   -- board ID or 'server'
    method        text NOT NULL,
    path          text NOT NULL,
    key           text NOT NULL,
    fingerprint   blob NOT NULL,
    status        integer NOT NULL,
    resource_type text NOT NULL,
    resource_id   text NOT NULL,
    created_at    text NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z'),
    expires_at    text NOT NULL,
    PRIMARY KEY (actor_id, namespace, method, path, key)
) STRICT;
CREATE INDEX idempotency_expiry ON idempotency_receipts(expires_at);

CREATE TABLE snapshot_sessions (
    id                text PRIMARY KEY,
    board_id          text NOT NULL REFERENCES boards(id),
    actor_id          text NOT NULL REFERENCES actors(id),
    credential_id     text NOT NULL,
    query_hash        text NOT NULL,
    policy_fingerprint text NOT NULL,
    position          integer NOT NULL,
    item_count        integer NOT NULL,
    created_at        text NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z'),
    expires_at        text NOT NULL,
    invalidated_at    text,
    invalidated_reason text
) STRICT;

CREATE TABLE snapshot_items (
    snapshot_id   text NOT NULL REFERENCES snapshot_sessions(id) ON DELETE CASCADE,
    ordinal       integer NOT NULL,
    resource_type text NOT NULL,
    resource_id   text NOT NULL,
    payload       text NOT NULL CHECK (json_valid(payload)),
    PRIMARY KEY (snapshot_id, ordinal)
) STRICT;
CREATE INDEX snapshot_items_resource ON snapshot_items(resource_id);

CREATE TABLE audit_events (
    id          text PRIMARY KEY,
    board_id    text REFERENCES boards(id),
    actor_id    text NOT NULL,
    credential_id text,
    action      text NOT NULL,
    target_type text NOT NULL,
    target_id   text NOT NULL,
    reason      text,
    metadata    text NOT NULL DEFAULT '{}' CHECK (json_valid(metadata)),
    recorded_at text NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z')
) STRICT;
CREATE INDEX audit_board_keyset ON audit_events(board_id, recorded_at, id);
CREATE INDEX audit_keyset ON audit_events(recorded_at, id);

CREATE TABLE task_batches (
    id          text PRIMARY KEY,
    board_id    text NOT NULL REFERENCES boards(id),
    created_by  text NOT NULL REFERENCES actors(id),
    items       text NOT NULL CHECK (json_valid(items)),  -- [{ref, task_id}] in request order
    created_at  text NOT NULL
) STRICT;

CREATE TABLE tasks (
    id                 text PRIMARY KEY,
    board_id           text NOT NULL REFERENCES boards(id),
    thread_id          text NOT NULL,
    channel_id         text NOT NULL,  -- copy of the thread channel (threads do not move)
    owner_actor_id     text NOT NULL REFERENCES actors(id),
    assignee_actor_id  text REFERENCES actors(id),
    created_by         text NOT NULL REFERENCES actors(id),
    direct_action_required integer NOT NULL DEFAULT 0 CHECK (direct_action_required IN (0, 1)),
    origin             text NOT NULL CHECK (origin IN ('new_thread','converted','batch')),
    batch_id           text REFERENCES task_batches(id),
    state              text NOT NULL CHECK (state IN
                         ('waiting','ready','claimed','blocked','completed','failed','canceled')),
    revision           integer NOT NULL DEFAULT 1,
    epoch              integer NOT NULL DEFAULT 0,
    retry_count        integer    NOT NULL DEFAULT 0,
    brief_revision     integer    NOT NULL DEFAULT 1,
    current_claim_id   text,  -- set iff state = 'claimed'
    claim_expires_at   text,  -- copy of the claim's expires_at
    created_position   integer NOT NULL,  -- position of task.created
    block              text CHECK (block IS NULL OR json_valid(block)),  -- {reason, cause, by_actor_id, at}
    outcome            text CHECK (outcome IS NULL OR json_valid(outcome)),  -- spec §19.1
    root_redacted_at   text,
    created_at         text NOT NULL,
    updated_at         text NOT NULL,
    state_changed_at   text NOT NULL,
    UNIQUE (board_id, id),
    UNIQUE (thread_id),  -- at most one task per thread
    FOREIGN KEY (board_id, thread_id)  REFERENCES threads(board_id, id),
    FOREIGN KEY (board_id, channel_id) REFERENCES channels(board_id, id),
    CHECK ((state = 'claimed') = (current_claim_id IS NOT NULL)),
    CHECK ((state = 'claimed') = (claim_expires_at IS NOT NULL))
) STRICT;
CREATE INDEX tasks_ready_queue    ON tasks (board_id, created_position) WHERE state = 'ready';
CREATE INDEX tasks_ready_assignee ON tasks (board_id, assignee_actor_id, created_position) WHERE state = 'ready';
CREATE INDEX tasks_claim_expiry   ON tasks (board_id, claim_expires_at) WHERE state = 'claimed';
CREATE INDEX tasks_board_created  ON tasks (board_id, created_position);

CREATE TABLE claims (
    id                text PRIMARY KEY,
    board_id          text NOT NULL,
    task_id           text NOT NULL,
    actor_id          text NOT NULL REFERENCES actors(id),
    credential_id     text NOT NULL REFERENCES credentials(id),
    run_id            text,
    execution_id      text NOT NULL UNIQUE,
    epoch             integer NOT NULL,
    brief_revision    integer    NOT NULL,
    lease_seconds     integer    NOT NULL,
    status            text NOT NULL CHECK (status IN
                        ('active','released','expired','completed','failed','revoked')),
    revision          integer NOT NULL DEFAULT 1,      -- +1 per renewal
    acquired_at       text NOT NULL,
    expires_at        text NOT NULL,
    ended_at          text,  -- = expires_at for lapses
    end_recorded_at   text,
    proof_verifier    blob NOT NULL,  -- SHA-256(secret)
    proof_ciphertext  blob,  -- AES-256-GCM; NULL once ended or without a key
    proof_key_id      text,
    FOREIGN KEY (board_id, task_id) REFERENCES tasks(board_id, id),
    UNIQUE (task_id, epoch)
) STRICT;
-- CLAIM-002 belt and braces (recorded-active; lapses stay 'active' until materialized).
CREATE UNIQUE INDEX claims_one_active ON claims (task_id) WHERE status = 'active';
CREATE INDEX claims_task_history ON claims (task_id, epoch DESC);

CREATE TABLE task_briefs (
    board_id          text NOT NULL,
    task_id           text NOT NULL,
    revision          integer  NOT NULL,
    text              text,  -- NULL once redacted
    source_kind       text NOT NULL CHECK (source_kind IN ('root','brief_update')),
    source_message_id text NOT NULL REFERENCES messages(id),
    source_message_revision integer NOT NULL,
    reason            text,
    created_by        text NOT NULL REFERENCES actors(id),
    created_at        text NOT NULL,
    redacted_at       text,
    PRIMARY KEY (task_id, revision),
    FOREIGN KEY (board_id, task_id) REFERENCES tasks(board_id, id)
) STRICT;

CREATE TABLE task_dependencies (
    board_id            text NOT NULL,
    task_id             text NOT NULL,  -- dependent
    depends_on_task_id  text NOT NULL,  -- prerequisite
    created_by          text NOT NULL REFERENCES actors(id),
    created_at          text NOT NULL,
    PRIMARY KEY (task_id, depends_on_task_id),
    FOREIGN KEY (board_id, task_id)            REFERENCES tasks(board_id, id),
    FOREIGN KEY (board_id, depends_on_task_id) REFERENCES tasks(board_id, id),
    CHECK (task_id <> depends_on_task_id)
) STRICT;
CREATE INDEX task_dependencies_reverse ON task_dependencies (board_id, depends_on_task_id);

CREATE TABLE actor_inboxes (
    board_id text NOT NULL REFERENCES boards(id),
    actor_id text NOT NULL REFERENCES actors(id),
    head_position integer NOT NULL DEFAULT 0 CHECK (head_position >= 0),
    ack_position integer NOT NULL DEFAULT 0 CHECK (ack_position >= 0 AND ack_position <= head_position),
    acknowledged_at text NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f', 'now') || '000000Z'),
    PRIMARY KEY (board_id, actor_id)
) STRICT;

-- Acknowledgment never deletes the producer key. This table is also the
-- durable source deduplication record after an item has been acknowledged.
CREATE TABLE inbox_items (
    id text PRIMARY KEY,
    board_id text NOT NULL,
    actor_id text NOT NULL,
    position integer NOT NULL CHECK (position > 0),
    source_kind text NOT NULL CHECK (source_kind IN ('mention','ask','schedule','command')),
    source_id text NOT NULL,
    message_id text NOT NULL REFERENCES messages(id),
    thread_id text NOT NULL,
    created_at text NOT NULL,
    FOREIGN KEY (board_id, actor_id) REFERENCES actor_inboxes(board_id, actor_id),
    FOREIGN KEY (board_id, thread_id) REFERENCES threads(board_id, id),
    UNIQUE (board_id, actor_id, position),
    UNIQUE (board_id, actor_id, source_kind, source_id)
) STRICT;

-- Random opaque receipts prove that the server issued the examined boundary.
-- Token bytes contain no position, source identity, or hidden-item count.
CREATE TABLE inbox_cursors (
    token text PRIMARY KEY,
    board_id text NOT NULL REFERENCES boards(id),
    actor_id text NOT NULL REFERENCES actors(id),
    position integer NOT NULL CHECK (position >= 0),
    history_epoch text NOT NULL,
    policy_fingerprint text NOT NULL,
    UNIQUE (board_id, actor_id, position, history_epoch, policy_fingerprint)
) STRICT;

CREATE TABLE actor_presence (
    board_id text NOT NULL REFERENCES boards(id),
    actor_id text NOT NULL REFERENCES actors(id),
    state text NOT NULL CHECK (state IN ('online','away','offline')),
    revision integer NOT NULL CHECK (revision > 0),
    last_seen_at text NOT NULL,
    expires_at text,
    PRIMARY KEY (board_id, actor_id),
    CHECK (state = 'offline' OR expires_at IS NOT NULL)
) STRICT;
CREATE INDEX actor_presence_expiry ON actor_presence (board_id, expires_at)
    WHERE state <> 'offline';
