CREATE TABLE board_links (
    position integer PRIMARY KEY,
    id text NOT NULL UNIQUE,
    board_id text NOT NULL,
    thread_id text NOT NULL,
    relation text NOT NULL,
    url text NOT NULL,
    recipient text NOT NULL,
    state text NOT NULL CHECK (state IN ('reference','waiting','replied')),
    delivery text NOT NULL DEFAULT '' CHECK (delivery IN ('','draft','queued','sending','sent')),
    draft text NOT NULL DEFAULT '',
    evidence_url text NOT NULL DEFAULT '',
    sender_id text REFERENCES actors(id),
    receipt_url text NOT NULL DEFAULT '',
    last_reply text NOT NULL DEFAULT '',
    replied_at text,
    replied_by text REFERENCES actors(id),
    revision integer NOT NULL DEFAULT 1,
    UNIQUE (board_id, thread_id, relation, url, recipient),
    FOREIGN KEY (board_id, thread_id) REFERENCES threads(board_id,id)
);
CREATE INDEX board_links_waiting ON board_links(board_id,state,position);
CREATE INDEX board_links_url ON board_links(board_id,url);
INSERT INTO schema_migrations(version, name) VALUES (11, '0011_board_links.sql');
