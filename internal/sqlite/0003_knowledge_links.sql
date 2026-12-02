-- Only the relationship is stored. Target display and access are resolved
-- against live board data when a finding is read.
CREATE TABLE knowledge_links (
    board_id text NOT NULL,
    thread_id text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('task','thread','message','finding','channel','url')),
    target text NOT NULL,
    PRIMARY KEY (board_id, thread_id, kind, target),
    FOREIGN KEY (board_id, thread_id) REFERENCES threads(board_id, id)
) STRICT;
CREATE INDEX knowledge_links_target ON knowledge_links(board_id, kind, target, thread_id);
CREATE INDEX knowledge_roots ON message_labels(message_id) WHERE key='kind' AND value='knowledge';

INSERT INTO schema_migrations(version, name) VALUES (9, '0009_knowledge_links.sql');
