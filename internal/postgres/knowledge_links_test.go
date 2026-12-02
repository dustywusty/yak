package postgres

import "testing"

func TestKnowledgeLinksUpgradeFromV8(t *testing.T) {
	conn, dsn := migrationFixture(t, 8)
	ctx := t.Context()
	_, err := conn.Exec(ctx, `
		INSERT INTO server_state(history_epoch) VALUES ('existing');
		INSERT INTO actors(id,kind,handle,display_name) VALUES ('a','human','a','A');
		INSERT INTO credentials(id,actor_id,scopes,verifier,expires_at) VALUES ('c','a','{*}',decode('00','hex'),now());
		INSERT INTO boards(id,name,owner_actor_id) VALUES ('b','Board','a');
		INSERT INTO channels(id,board_id,path,access_mode,created_by) VALUES ('channel','b','work','inherited','a');
		INSERT INTO threads(id,board_id,channel_id,title,root_message_id,created_by,last_message_id,created_position,activity_position)
		    VALUES ('thread','b','channel','Old finding','root','a','root',1,1);
		INSERT INTO messages(id,board_id,thread_id,seq,author_actor_id,credential_id,text) VALUES ('root','b','thread',1,'a','c','Previous summary');
		INSERT INTO message_labels(message_id,key,value) VALUES ('root','kind','knowledge'),('root','tag.prod','1');`)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := Migrate(ctx, dsn)
	if err != nil || len(applied) == 0 || applied[0] != "0009_knowledge_links.sql" {
		t.Fatalf("v8 upgrade: %v %v", applied, err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO knowledge_links(board_id,thread_id,kind,target) VALUES ('b','thread','channel','work')`); err != nil {
		t.Fatal(err)
	}
	if applied, err := Migrate(ctx, dsn); err != nil || len(applied) != 0 {
		t.Fatalf("repeat migration: %v %v", applied, err)
	}
	var summary, epoch string
	var labels, links int
	err = conn.QueryRow(ctx, `SELECT m.text,(SELECT history_epoch FROM server_state),
		(SELECT count(*) FROM message_labels WHERE message_id=m.id),(SELECT count(*) FROM knowledge_links WHERE thread_id=m.thread_id) FROM messages m WHERE id='root'`).Scan(&summary, &epoch, &labels, &links)
	if err != nil || summary != "Previous summary" || epoch != "existing" || labels != 2 || links != 1 {
		t.Fatalf("legacy and new rows: %q %q %d %d %v", summary, epoch, labels, links, err)
	}
}
