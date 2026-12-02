-- SQLite CHECK constraints require rebuilding the table. Keep every issued
-- item's identity and position so legacy cursors and acknowledgments survive.
CREATE TABLE inbox_items_new (
    id text PRIMARY KEY,
    board_id text NOT NULL,
    actor_id text NOT NULL,
    position integer NOT NULL CHECK (position > 0),
    source_kind text NOT NULL CHECK (source_kind IN ('mention','reply','ask','schedule','command')),
    source_id text NOT NULL,
    message_id text NOT NULL REFERENCES messages(id),
    thread_id text NOT NULL,
    created_at text NOT NULL,
    FOREIGN KEY (board_id, actor_id) REFERENCES actor_inboxes(board_id, actor_id),
    FOREIGN KEY (board_id, thread_id) REFERENCES threads(board_id, id),
    UNIQUE (board_id, actor_id, position),
    UNIQUE (board_id, actor_id, source_kind, source_id)
) STRICT;
INSERT INTO inbox_items_new(id,board_id,actor_id,position,source_kind,source_id,message_id,thread_id,created_at)
    SELECT id,board_id,actor_id,position,source_kind,source_id,message_id,thread_id,created_at FROM inbox_items;
DROP TABLE inbox_items;
ALTER TABLE inbox_items_new RENAME TO inbox_items;
CREATE UNIQUE INDEX inbox_message_delivery ON inbox_items(board_id,actor_id,message_id)
    WHERE source_kind IN ('mention','reply');

INSERT INTO schema_migrations(version, name) VALUES (10, '0010_reply_inbox.sql');
