package domain_test

import (
	"github.com/dustywusty/yak/sdk/go/yak"
	"testing"

	"github.com/dustywusty/yak/internal/domain"
)

func TestBoardLinksRespectChannelAccess(t *testing.T) {
	x := inviteFixture(t)
	ctx := t.Context()
	task := x.task("other", "Private request")
	reader := x.actor("other", "read")
	outsider := x.actor("work", "read", "post")
	in := yak.NewLink{Item: task.ID, URL: "https://example.org/private/1", Recipient: "someone"}
	if _, err := x.svc.AddBoardLink(ctx, reader, x.board, x.key(), in); code(err) != "forbidden" {
		t.Fatal(err)
	}
	r, err := x.svc.AddBoardLink(ctx, x.admin, x.board, x.key(), in)
	if err != nil {
		t.Fatal(err)
	}
	l := r.Body.(yak.BoardLink)
	if l.TaskID == nil || *l.TaskID != task.ID {
		t.Fatal(l)
	}
	if p, err := x.svc.ListBoardLinks(ctx, reader, x.board, yak.LinkFilter{Recipient: in.Recipient, Item: task.ID}, 0, 5); err != nil || len(p.Links) != 1 {
		t.Fatal(p, err)
	}
	if p, err := x.svc.ListBoardLinks(ctx, outsider, x.board, yak.LinkFilter{URL: in.URL}, 0, 5); err != nil || len(p.Links) != 0 {
		t.Fatal(p, err)
	}
	if _, err := x.svc.GetBoardLink(ctx, outsider, x.board, l.ID); code(err) != "not_found" {
		t.Fatal(err)
	}
	update := yak.LinkUpdate{State: "replied", Reply: "Sent", Revision: 1}
	if _, err := x.svc.UpdateBoardLink(ctx, reader, x.board, l.ID, x.key(), update); code(err) != "forbidden" {
		t.Fatal(err)
	}
	if _, err := x.svc.UpdateBoardLink(ctx, outsider, x.board, l.ID, x.key(), update); code(err) != "not_found" {
		t.Fatal(err)
	}
	if _, err := x.svc.UpdateBoardLink(ctx, x.admin, x.board, l.ID, x.key(), update); err != nil {
		t.Fatal(err)
	}
}

func TestReplyReservationHasOneSender(t *testing.T) {
	x := setupP2(t)
	task := x.task("work", "Verify the build")
	ctx := t.Context()
	other := x.actor("work", "read", "post", "task_manage")
	worker := x.actor("work", "read", "post")
	l, err := x.svc.AddBoardLink(ctx, x.admin, x.board, x.key(), yak.NewLink{Item: task.ID, URL: "https://example.org/thread/2", Recipient: "T/U"})
	if err != nil {
		t.Fatal(err)
	}
	a := yak.ReplyAction{Action: "verify", Revision: 1, DirectAsk: true, Text: "Merged.", EvidenceURL: "https://example.org/pr/1"}
	if _, err = x.svc.ActOnReply(ctx, worker, x.board, l.ResourceID, x.key(), a); code(err) != "forbidden" {
		t.Fatal(err)
	}
	if _, err = x.svc.ActOnReply(ctx, x.admin, x.board, l.ResourceID, x.key(), a); err != nil {
		t.Fatal(err)
	}
	type result struct {
		actor *domain.Principal
		err   error
	}
	results := make(chan result, 2)
	for _, p := range []*domain.Principal{x.admin, other} {
		key := x.key()
		go func() {
			_, err := x.svc.ActOnReply(ctx, p, x.board, l.ResourceID, key, yak.ReplyAction{Revision: 2, Action: "take"})
			results <- result{p, err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || code(second.err) != "revision_conflict" {
		t.Fatalf("concurrent reserves: %v / %v", first.err, second.err)
	}
	confirm := yak.ReplyAction{Revision: 3, Action: "confirm", ReceiptURL: "https://example.org/sent/42"}
	if _, err = x.svc.ActOnReply(ctx, second.actor, x.board, l.ResourceID, x.key(), confirm); err == nil {
		t.Fatal("second sender confirmed without reservation")
	}
	if _, err = x.svc.ActOnReply(ctx, first.actor, x.board, l.ResourceID, x.key(), confirm); err != nil {
		t.Fatal(err)
	}
}
