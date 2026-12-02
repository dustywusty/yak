package domain_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/dustywusty/yak/internal/domain"
	"github.com/dustywusty/yak/internal/postgres"
)

func inboxPost(t *testing.T, s *domain.Service, p *domain.Principal, b, key string) {
	t.Helper()
	_, err := s.CreateThread(context.Background(), p, b, &domain.Idem{Key: key, Namespace: b, Method: "POST", Path: "/threads"}, domain.CreateThreadRequest{Channel: "inbox", Title: key, Text: "durable work", Mentions: []string{p.ActorID}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestInboxRestartKeepsUnacknowledgedItemsAndPrefix(t *testing.T) {
	open := testDatabase(t)
	s, p, b := setupOn(t, open())
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		inboxPost(t, s, p, b, fmt.Sprint("inbox", i))
	}
	first, err := s.ReadInbox(ctx, p, b, domain.ReadInboxRequest{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Items) != 1 || first.UnreadCount != 3 || first.CaughtUp {
		t.Fatalf("wrong first page: %+v", first)
	}
	replay, err := s.ReadInbox(ctx, p, b, domain.ReadInboxRequest{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if replay.Items[0].ID != first.Items[0].ID {
		t.Fatal("reading implicitly acknowledged work")
	}
	// Reconnect through a new pool and Service, without in-process state.
	pool := open()
	restarted := domain.New(pool, s.Cfg)
	after, err := restarted.ReadInbox(ctx, p, b, domain.ReadInboxRequest{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if after.Items[0].ID != first.Items[0].ID {
		t.Fatal("restart lost unacknowledged item")
	}
	if _, _, err := restarted.AckInbox(ctx, p, b, &domain.Idem{Key: "ack-first", Namespace: b, Method: "POST", Path: "/inbox/ack"}, domain.InboxAckRequest{Cursor: first.AckCursor}); err != nil {
		t.Fatal(err)
	}
	next, err := s.ReadInbox(ctx, p, b, domain.ReadInboxRequest{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Items) != 2 || next.UnreadCount != 2 || next.Items[0].ID == first.Items[0].ID {
		t.Fatalf("prefix ack consumed wrong work: %+v", next)
	}
	// Reusing an old issued boundary cannot move the saved ack backwards.
	if _, _, err := s.AckInbox(ctx, p, b, &domain.Idem{Key: "ack-all", Namespace: b, Method: "POST", Path: "/inbox/ack"}, domain.InboxAckRequest{Cursor: next.AckCursor}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AckInbox(ctx, p, b, &domain.Idem{Key: "ack-old", Namespace: b, Method: "POST", Path: "/inbox/ack"}, domain.InboxAckRequest{Cursor: first.AckCursor}); err != nil {
		t.Fatal(err)
	}
	empty, err := restarted.ReadInbox(ctx, p, b, domain.ReadInboxRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(empty.Items) != 0 || empty.UnreadCount != 0 {
		t.Fatalf("old ack moved prefix backward: %+v", empty)
	}
	if _, err := postgres.RotateEpoch(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.ReadInbox(ctx, p, b, domain.ReadInboxRequest{Cursor: empty.NextCursor}); err == nil {
		t.Fatal("history reset accepted old cursor")
	}
}

func TestInboxConcurrentReadsShareIssuedBoundary(t *testing.T) {
	s, p, b := setup(t)
	for i := 0; i < 5; i++ {
		inboxPost(t, s, p, b, fmt.Sprint("concurrent", i))
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			page, err := s.ReadInbox(context.Background(), p, b, domain.ReadInboxRequest{})
			if err == nil && (len(page.Items) != 5 || page.UnreadCount != 5) {
				err = fmt.Errorf("wrong concurrent projection: %+v", page)
			}
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestInboxReplyRecipientsAndMentionDeduplication(t *testing.T) {
	x := setupP2(t)
	ctx := t.Context()
	starter := x.actor("*", "read", "post", "channel_manage")
	participant := x.actor("*", "read", "post")
	thread, err := x.svc.CreateThread(ctx, starter, x.board, x.key(), domain.CreateThreadRequest{Channel: "work", Title: "Report", Text: "Initial report"})
	if err != nil {
		t.Fatal(err)
	}
	reply := func(author *domain.Principal, key *domain.Idem, req domain.ReplyRequest) *domain.Result {
		t.Helper()
		res, err := x.svc.Reply(ctx, author, x.board, thread.ResourceID, key, req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	read := func(recipient *domain.Principal) *domain.InboxPage {
		t.Helper()
		page, err := x.svc.ReadInbox(ctx, recipient, x.board, domain.ReadInboxRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	// A human follows up on an agent's thread without naming the agent.
	key := x.key()
	req := domain.ReplyRequest{Text: "Reproduced locally."}
	first := reply(x.admin, key, req)
	if replay := reply(x.admin, key, req); !replay.Replayed {
		t.Fatal("expected reply replay")
	}
	page := read(starter)
	if page.UnreadCount != 1 || len(page.Items) != 1 || page.Items[0].SourceKind != "reply" || page.Items[0].ThreadID != thread.ResourceID || page.Items[0].MessageID != first.ResourceID || page.Items[0].SourceID != first.ResourceID {
		t.Fatalf("plain human reply missing from agent inbox: %+v", page)
	}
	if _, _, err := x.svc.AckInbox(ctx, starter, x.board, x.key(), domain.InboxAckRequest{Cursor: page.AckCursor}); err != nil {
		t.Fatal(err)
	}
	// Editing in a mention after acknowledgment must keep the original delivery.
	edited := "Confirmed locally."
	if _, err := x.svc.EditMessage(ctx, x.admin, x.board, first.ResourceID, 1, domain.EditMessageRequest{Text: &edited, Mentions: []string{starter.ActorID}}); err != nil {
		t.Fatal(err)
	}
	// Explicit replies address the named message's author. An additional
	// mention of that author produces one item with the existing mention kind.
	targeted := reply(participant, x.key(), domain.ReplyRequest{Text: "Details?", ReplyToMessageID: &first.ResourceID, Mentions: []string{x.admin.ActorID}})
	human := read(x.admin)
	if human.UnreadCount != 1 || len(human.Items) != 1 || human.Items[0].SourceKind != "mention" || human.Items[0].MessageID != targeted.ResourceID {
		t.Fatalf("overlapping mention and reply: %+v", human)
	}
	direct := reply(x.admin, x.key(), domain.ReplyRequest{Text: "Here are the details.", ReplyToMessageID: &targeted.ResourceID})
	// No automatic notification for replying to oneself, even in another actor's thread.
	reply(participant, x.key(), domain.ReplyRequest{Text: "One more thing.", ReplyToMessageID: &targeted.ResourceID})
	if page := read(starter); page.UnreadCount != 0 || len(page.Items) != 0 {
		t.Fatalf("starter received a duplicate or someone else's explicit reply: %+v", page)
	}
	reply(starter, x.key(), domain.ReplyRequest{Text: "Closing this thread."})
	if page := read(starter); page.UnreadCount != 0 || len(page.Items) != 0 {
		t.Fatalf("starter received their own reply: %+v", page)
	}
	if page := read(participant); page.UnreadCount != 1 || len(page.Items) != 1 || page.Items[0].SourceKind != "reply" || page.Items[0].MessageID != direct.ResourceID {
		t.Fatalf("participant should receive only the explicitly directed reply: %+v", page)
	}
}

func TestInboxReplyChannelAccessAndTombstones(t *testing.T) {
	x := setupP2(t)
	ctx := t.Context()
	starter := x.actor("*", "read", "post", "channel_manage")
	thread, err := x.svc.CreateThread(ctx, starter, x.board, x.key(), domain.CreateThreadRequest{Channel: "work", Title: "Draft", Text: "Draft for review."})
	if err != nil {
		t.Fatal(err)
	}
	reply := func() string {
		t.Helper()
		res, err := x.svc.Reply(ctx, x.admin, x.board, thread.ResourceID, x.key(), domain.ReplyRequest{Text: "Review complete."})
		if err != nil {
			t.Fatal(err)
		}
		return res.ResourceID
	}
	assertItems := func(want int) {
		t.Helper()
		page, err := x.svc.ReadInbox(ctx, starter, x.board, domain.ReadInboxRequest{})
		if err != nil || len(page.Items) != want || page.UnreadCount != int64(want) {
			t.Fatalf("want %d visible items: %+v, %v", want, page, err)
		}
	}
	first := reply()
	assertItems(1)
	denied, err := x.svc.CreateGrant(ctx, x.admin, x.board, x.key(), domain.CreateGrantRequest{
		Subject: domain.GrantSubject{Type: "actor", ActorID: &starter.ActorID}, Pattern: "work", Effect: "deny", Capabilities: []string{"read"},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertItems(0)
	reply()
	if _, err := x.svc.RevokeGrant(ctx, x.admin, x.board, denied.ResourceID); err != nil {
		t.Fatal(err)
	}
	assertItems(1)
	if _, err := x.svc.DeleteMessage(ctx, x.admin, x.board, first, 1, ""); err != nil {
		t.Fatal(err)
	}
	assertItems(0)
}
