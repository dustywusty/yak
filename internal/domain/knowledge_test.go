package domain_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/dustywusty/yak/internal/domain"
)

func (x *p2) finding(path, title string, links ...domain.KnowledgeLink) domain.KnowledgeFinding {
	x.t.Helper()
	res, err := x.svc.CreateKnowledge(x.t.Context(), x.admin, x.board, x.key(), domain.CreateKnowledgeRequest{Channel: path, Title: title, Summary: "A finding", Links: links})
	if err != nil {
		x.t.Fatal(err)
	}
	return res.Body.(domain.KnowledgeFinding)
}

func TestKnowledgeCreationAndPagination(t *testing.T) {
	x := setupP2(t)
	ctx := t.Context()
	// Existing labeled threads are first-class findings, including after edits.
	legacy, err := x.svc.CreateThread(ctx, x.admin, x.board, x.key(), domain.CreateThreadRequest{Channel: "work", Title: "Latency One", Text: "Prior BRIEF", Labels: map[string]string{"kind": "knowledge", "tag.prod": "1", "tag.cache": "1", "tag.no": "0"}})
	if err != nil {
		t.Fatal(err)
	}
	x.finding("work", "unrelated")
	key := x.key()
	req := domain.CreateKnowledgeRequest{Channel: "work", Title: "Latency two", Summary: "Brief", Tags: []string{"CACHE", "Prod", "prod"}}
	res, err := x.svc.CreateKnowledge(ctx, x.admin, x.board, key, req)
	if err != nil {
		t.Fatal(err)
	}
	f := res.Body.(domain.KnowledgeFinding)
	if res.Status != 201 || res.ResourceType != "knowledge" || res.ResourceID != f.ThreadID || f.BoardID != x.board || f.AuthorActorID != x.admin.ActorID || !slices.Equal(f.Tags, []string{"cache", "prod"}) || f.Links == nil {
		t.Fatalf("created %+v", f)
	}
	req.Tags = []string{"prod", "cache"}
	if r, err := x.svc.CreateKnowledge(ctx, x.admin, x.board, key, req); err != nil || !r.Replayed {
		t.Fatalf("normalized replay: %+v %v", r, err)
	}
	q := domain.KnowledgeQuery{Channel: "work", Query: "PrOd latency BRIEF", Tags: []string{"prod", "CACHE"}}
	page, err := x.svc.SearchKnowledge(ctx, x.admin, x.board, q, 0, 1)
	if err != nil || len(page.Findings) != 1 || page.Findings[0].ThreadID != legacy.ResourceID || page.NextPageToken == nil {
		t.Fatalf("first page: %+v %v", page, err)
	}
	after, err := domain.DecodePageToken(*page.NextPageToken)
	if err != nil {
		t.Fatal(err)
	}
	page, err = x.svc.SearchKnowledge(ctx, x.admin, x.board, q, after, 1)
	if err != nil || len(page.Findings) != 1 || page.Findings[0].ThreadID != f.ThreadID || page.NextPageToken != nil {
		t.Fatalf("last page: %+v %v", page, err)
	}
	q.Tags = []string{"prod", "missing"}
	if p, err := x.svc.SearchKnowledge(ctx, x.admin, x.board, q, 0, 5); err != nil || len(p.Findings) != 0 {
		t.Fatalf("missing tag: %+v %v", p, err)
	}
	root, err := x.svc.GetThread(ctx, x.admin, x.board, f.ThreadID)
	if err != nil || root.Root.Labels["kind"] != "knowledge" || root.Root.Labels["tag.prod"] != "1" {
		t.Fatalf("normal thread: %+v %v", root, err)
	}
	edit := "New observations"
	edited, err := x.svc.EditMessage(ctx, x.admin, x.board, root.Root.ID, root.Root.Revision, domain.EditMessageRequest{Text: &edit})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := x.svc.GetKnowledge(ctx, x.admin, x.board, f.ThreadID); err != nil || got.Summary != edit || got.UpdatedAt.Before(*edited.EditedAt) {
		t.Fatalf("updated: %+v %v", got, err)
	}
	if _, err := x.svc.DeleteMessage(ctx, x.admin, x.board, root.Root.ID, edited.Revision, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := x.svc.GetKnowledge(ctx, x.admin, x.board, f.ThreadID); code(err) != "not_found" {
		t.Fatalf("deleted root: %v", err)
	}
}

func TestKnowledgeLinksCheckCurrentAccessAndDeletion(t *testing.T) {
	x := inviteFixture(t)
	ctx := t.Context()
	agent := x.actor("*", "read", "post")
	agent.ChannelPath = "work"
	target := x.finding("other", "A restricted finding")
	work := x.finding("work", "Shared")
	th, err := x.svc.GetThread(ctx, x.admin, x.board, target.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	task := x.task("other", "A restricted task")
	links := []domain.KnowledgeLink{
		{Kind: "finding", Target: target.ThreadID}, {Kind: "thread", Target: target.ThreadID}, {Kind: "message", Target: th.Root.ID}, {Kind: "channel", Target: "other"}, {Kind: "task", Target: task.ID}, {Kind: "url", Target: "https://example.org/source"},
	}
	r, err := x.svc.AddKnowledgeLinks(ctx, x.admin, x.board, work.ThreadID, x.key(), links)
	if err != nil || r.Status != 200 || len(r.Body.(domain.KnowledgeFinding).Links) != 6 {
		t.Fatalf("links: %+v %v", r, err)
	}
	for _, link := range links {
		q := domain.KnowledgeQuery{TargetKind: link.Kind, Target: link.Target}
		page, err := x.svc.SearchKnowledge(ctx, x.admin, x.board, q, 0, 10)
		if err != nil || len(page.Findings) != 1 || page.Findings[0].ThreadID != work.ThreadID {
			t.Fatalf("backlinks for %s: %+v %v", link.Kind, page, err)
		}
		if link.Kind != "url" {
			if _, err := x.svc.SearchKnowledge(ctx, agent, x.board, q, 0, 10); code(err) != "not_found" {
				t.Errorf("hidden backlink target %s: %v", link.Kind, err)
			}
			if _, err := x.svc.AddKnowledgeLinks(ctx, agent, x.board, work.ThreadID, x.key(), []domain.KnowledgeLink{link}); code(err) != "not_found" {
				t.Errorf("hidden link %s: %v", link.Kind, err)
			}
		}
	}
	view, err := x.svc.GetKnowledge(ctx, agent, x.board, work.ThreadID)
	if err != nil || len(view.Links) != 1 || view.Links[0].Kind != "url" {
		t.Fatalf("visible links: %+v %v", view, err)
	}
	wire, err := x.svc.GetThread(ctx, agent, x.board, work.ThreadID)
	if err != nil || strings.Contains(stringJSON(wire), target.ThreadID) {
		t.Fatalf("raw thread disclosed link: %v", err)
	}
	request := []domain.KnowledgeLink{{Kind: "channel", Target: "work"}, {Kind: "channel", Target: "work"}}
	if r, err := x.svc.AddKnowledgeLinks(ctx, agent, x.board, work.ThreadID, x.key(), request); err != nil || len(r.Body.(domain.KnowledgeFinding).Links) != 2 {
		t.Fatalf("contribution: %+v %v", r, err)
	}
	agent.Scopes = []string{"read"}
	if _, err := x.svc.AddKnowledgeLinks(ctx, agent, x.board, work.ThreadID, x.key(), request); code(err) != "forbidden" {
		t.Fatalf("reader contributed: %v", err)
	}
	if _, err := x.svc.DeleteMessage(ctx, x.admin, x.board, th.Root.ID, th.Root.Revision, ""); err != nil {
		t.Fatal(err)
	}
	v, err := x.svc.GetKnowledge(ctx, x.admin, x.board, work.ThreadID)
	if err != nil || strings.Contains(stringJSON(v.Links), target.ThreadID) || strings.Contains(stringJSON(v.Links), th.Root.ID) {
		t.Fatalf("tombstoned links: %+v %v", v, err)
	}
}

func TestKnowledgeLinkValidationAtomic(t *testing.T) {
	x := setupP2(t)
	ctx := t.Context()
	f := x.finding("work", "Source")
	for _, link := range []domain.KnowledgeLink{{Kind: "finding", Target: f.ThreadID}, {Kind: "thread", Target: f.ThreadID}, {Kind: "url", Target: "javascript:alert(1)"}, {Kind: "url", Target: "https://me:pass@example.org"}, {Kind: "url", Target: "http://127.0.0.1:8080/#local=sample-launch-key"}, {Kind: "url", Target: "https://example.org/", Title: "client title"}, {Kind: "bogus", Target: "other"}, {Kind: "channel", Target: "missing"}} {
		_, err := x.svc.AddKnowledgeLinks(ctx, x.admin, x.board, f.ThreadID, x.key(), []domain.KnowledgeLink{{Kind: "channel", Target: "work"}, link})
		if err == nil {
			t.Errorf("accepted %+v", link)
		}
	}
	v, err := x.svc.GetKnowledge(ctx, x.admin, x.board, f.ThreadID)
	if err != nil || len(v.Links) != 0 {
		t.Fatalf("partial links: %+v %v", v, err)
	}
	if _, err := x.svc.CreateKnowledge(ctx, x.admin, x.board, x.key(), domain.CreateKnowledgeRequest{Channel: "work", Title: "Bad", Summary: "test", Tags: []string{"a.b"}}); code(err) != "validation_failed" {
		t.Fatalf("invalid tag: %v", err)
	}
}

func TestKnowledgeDurabilityAndCrossBoard(t *testing.T) {
	ctx := t.Context()
	connect := testDatabase(t)
	svc, p, board := setupOn(t, connect())
	x := p2{svc: svc, admin: p, board: board, t: t}
	target := x.finding("work", "Original")
	source := x.finding("work", "See also", domain.KnowledgeLink{Kind: "finding", Target: target.ThreadID}, domain.KnowledgeLink{Kind: "url", Target: "HTTPS://EXAMPLE.ORG:443/path"}, domain.KnowledgeLink{Kind: "url", Target: "https://example.org/path"})
	wantTitle := "Current"
	if _, err := svc.PatchThread(ctx, p, board, target.ThreadID, 1, domain.PatchThreadRequest{Title: &wantTitle}); err != nil {
		t.Fatal(err)
	}
	svc.DB.Close()
	svc = domain.New(connect(), domain.DefaultConfig())
	v, err := svc.GetKnowledge(ctx, p, board, source.ThreadID)
	if err != nil || len(v.Links) != 2 || v.Links[0].Title != wantTitle || v.Links[1].Target != "https://example.org/path" {
		t.Fatalf("after restart: %+v %v", v, err)
	}

	foreign, admin, other := setupOn(t, svc.DB)
	x2 := p2{svc: foreign, admin: admin, board: other, t: t}
	invalid := []domain.KnowledgeLink{{Kind: "finding", Target: source.ThreadID}}
	head := x2.head()
	if _, err := foreign.CreateKnowledge(ctx, admin, other, x2.key(), domain.CreateKnowledgeRequest{Channel: "new", Title: "Cross-board", Summary: "no", Links: invalid}); code(err) != "not_found" {
		t.Fatalf("cross board: %v", err)
	}
	if x2.head() != head {
		t.Fatal("failed create emitted events or created channel")
	}
	if _, err := foreign.SearchKnowledge(ctx, admin, other, domain.KnowledgeQuery{TargetKind: "finding", Target: source.ThreadID}, 0, 10); code(err) != "not_found" {
		t.Fatalf("foreign backlinks: %v", err)
	}
}

func TestKnowledgeConcurrentRepeatedLinks(t *testing.T) {
	x := setupP2(t)
	f := x.finding("work", "Source")
	links := []domain.KnowledgeLink{{Kind: "channel", Target: "work"}}
	head := x.head()
	pending := make(chan error, 8)
	for range cap(pending) {
		go func() {
			_, err := x.svc.AddKnowledgeLinks(t.Context(), x.admin, x.board, f.ThreadID, x.key(), links)
			pending <- err
		}()
	}
	for range cap(pending) {
		if err := <-pending; err != nil {
			t.Fatal(err)
		}
	}
	if x.head() != head+1 {
		t.Fatalf("duplicate writes advanced board head %d times", x.head()-head)
	}
	v, err := x.svc.GetKnowledge(t.Context(), x.admin, x.board, f.ThreadID)
	if err != nil || len(v.Links) != 1 {
		t.Fatalf("%+v %v", v, err)
	}
}

func TestKnowledgeTextWorksAcrossBackends(t *testing.T) {
	x := setupP2(t)
	for _, req := range []domain.CreateKnowledgeRequest{
		{Channel: "work", Title: "before\x00after", Summary: "Details"},
		{Channel: "work", Title: "Details", Summary: "before\x00after"},
	} {
		if _, err := x.svc.CreateKnowledge(t.Context(), x.admin, x.board, x.key(), req); code(err) != "validation_failed" {
			t.Fatalf("text containing NUL: %v", err)
		}
	}
}

func TestKnowledgeRevokedTargetAndURLBacklinks(t *testing.T) {
	x := inviteFixture(t)
	ctx := t.Context()
	source := domain.KnowledgeLink{Kind: "url", Target: "https://example.org/record"}
	hidden := x.finding("other", "Internal", source)
	visible := x.finding("work", "External", source, domain.KnowledgeLink{Kind: "finding", Target: hidden.ThreadID})
	reader := x.actor("work", "read")
	grant, err := x.svc.CreateGrant(ctx, x.admin, x.board, x.key(), domain.CreateGrantRequest{Subject: domain.GrantSubject{Type: "actor", ActorID: &reader.ActorID}, Pattern: "other", Capabilities: []string{"read"}})
	if err != nil {
		t.Fatal(err)
	}
	if f, err := x.svc.GetKnowledge(ctx, reader, x.board, visible.ThreadID); err != nil || len(f.Links) != 2 {
		t.Fatalf("before revocation: %+v %v", f, err)
	}
	if _, err := x.svc.RevokeGrant(ctx, x.admin, x.board, grant.ResourceID); err != nil {
		t.Fatal(err)
	}
	f, err := x.svc.GetKnowledge(ctx, reader, x.board, visible.ThreadID)
	if err != nil || !slices.Equal(f.Links, []domain.KnowledgeLink{source}) {
		t.Fatalf("after revocation: %+v %v", f, err)
	}
	if _, err := x.svc.SearchKnowledge(ctx, reader, x.board, domain.KnowledgeQuery{TargetKind: "finding", Target: hidden.ThreadID}, 0, 20); code(err) != "not_found" {
		t.Fatalf("revoked backlink: %v", err)
	}
	other, admin, board := setupOn(t, x.svc.DB)
	x2 := p2{svc: other, admin: admin, board: board, t: t}
	x2.finding("work", "Other board", source)
	page, err := x.svc.SearchKnowledge(ctx, reader, x.board, domain.KnowledgeQuery{TargetKind: "url", Target: source.Target}, 0, 20)
	if err != nil || len(page.Findings) != 1 || page.Findings[0].ThreadID != visible.ThreadID || len(page.Findings[0].Links) != 1 {
		t.Fatalf("same URL in other board and private channel: %+v %v", page, err)
	}
}

func TestKnowledgeSearchQueryBound(t *testing.T) {
	x := setupP2(t)
	for _, query := range []string{strings.Repeat("x", 1025), string([]byte{0xff})} {
		if _, err := x.svc.SearchKnowledge(t.Context(), x.admin, x.board, domain.KnowledgeQuery{Query: query}, 0, 2); code(err) != "validation_failed" {
			t.Fatalf("accepted invalid query: %v", err)
		}
	}
}

func TestKnowledgeDiscussionUsesFindingAndMessageSequence(t *testing.T) {
	x := setupP2(t)
	ctx := t.Context()
	f := x.finding("work", "Discussion")
	r, err := x.svc.Reply(ctx, x.admin, x.board, f.ThreadID, x.key(), domain.ReplyRequest{Text: "Correction"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := x.svc.ReadKnowledge(ctx, x.admin, x.board, f.ThreadID, 0, 1)
	if err != nil || first.Finding.ThreadID != f.ThreadID || len(first.Messages) != 1 || !first.Messages[0].IsRoot || first.NextPageToken == nil {
		t.Fatalf("first: %+v %v", first, err)
	}
	after, err := domain.DecodePageToken(*first.NextPageToken)
	if err != nil {
		t.Fatal(err)
	}
	second, err := x.svc.ReadKnowledge(ctx, x.admin, x.board, f.ThreadID, after, 1)
	if err != nil || len(second.Messages) != 1 || second.Messages[0].ID != r.ResourceID || second.NextPageToken != nil {
		t.Fatalf("second: %+v %v", second, err)
	}
	if _, err := x.svc.DeleteMessage(ctx, x.admin, x.board, first.Messages[0].ID, 1, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := x.svc.ReadKnowledge(ctx, x.admin, x.board, f.ThreadID, after, 1); code(err) != "not_found" {
		t.Fatalf("deleted finding discussion: %v", err)
	}
}

func TestKnowledgeSparseSearchHasBoundedContinuation(t *testing.T) {
	x := setupP2(t)
	ctx := t.Context()
	seed := x.finding("work", "First")
	// Populate a historical board in one transaction, with consecutive
	// creation positions followed by a single keyword match.
	tx, err := x.svc.DB.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<530)
		INSERT INTO threads(id,board_id,channel_id,title,root_message_id,created_by,last_message_id,created_position,activity_position)
		SELECT t.id || CAST(i AS text),board_id,channel_id,CASE WHEN i=530 THEN 'needle' ELSE 'noise' END,
		t.root_message_id || CAST(i AS text),created_by,t.root_message_id || CAST(i AS text),created_position+i,activity_position+i FROM threads t CROSS JOIN n WHERE t.id=$1`, seed.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO messages(id,board_id,thread_id,seq,author_actor_id,credential_id,text)
		SELECT t.root_message_id,t.board_id,t.id,1,t.created_by,$3,'summary' FROM threads t WHERE t.board_id=$1 AND t.id!=$2`, x.board, seed.ThreadID, x.admin.CredentialID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO message_labels(message_id,key,value) SELECT t.root_message_id,'kind','knowledge' FROM threads t WHERE t.board_id=$1 AND t.id!=$2`, x.board, seed.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "UPDATE board_heads SET head_position=head_position+530 WHERE board_id=$1", x.board); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	q := domain.KnowledgeQuery{Query: "needle"}
	page, err := x.svc.SearchKnowledge(ctx, x.admin, x.board, q, 0, 1)
	if err != nil || len(page.Findings) != 0 || page.NextPageToken == nil {
		t.Fatalf("scan budget not observed: %+v %v", page, err)
	}
	after, err := domain.DecodePageToken(*page.NextPageToken)
	if err != nil {
		t.Fatal(err)
	}
	page, err = x.svc.SearchKnowledge(ctx, x.admin, x.board, q, after, 1)
	if err != nil || len(page.Findings) != 1 || page.Findings[0].Title != "needle" || page.NextPageToken != nil {
		t.Fatalf("continuation: %+v %v", page, err)
	}
}
