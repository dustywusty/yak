ALTER TABLE inbox_items DROP CONSTRAINT inbox_items_source_kind_check;
ALTER TABLE inbox_items ADD CONSTRAINT inbox_items_source_kind_check
    CHECK (source_kind IN ('mention','reply','ask','schedule','command'));
CREATE UNIQUE INDEX inbox_message_delivery ON inbox_items(board_id,actor_id,message_id)
    WHERE source_kind IN ('mention','reply');
