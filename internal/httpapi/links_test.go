package httpapi

import (
	"net/url"
	"testing"
)

func TestBoardLinkLifecycleHTTP(t *testing.T) {
	base, do := localBoardHTTP(t)
	task := do("POST", base+"/tasks", "new-task", map[string]any{"thread": map[string]string{"channel": "general", "title": "Upgrade a package", "text": "Run tests and rescan."}}, 201)
	const source = "https://example.org/thread/42"
	path := base + "/links"
	in := map[string]string{"item": task["id"].(string), "url": "https://EXAMPLE.ORG:443/thread/42", "relation": "conversation", "recipient": "T1/U1"}
	do("POST", path, "", in, 400)
	l := do("POST", path, "first", in, 201)
	if l["state"] != "waiting" || l["url"] != source || l["task_id"] != task["id"] || l["thread_id"] != task["thread_id"] {
		t.Fatal(l)
	}
	id := l["id"].(string)
	in["item"] = task["thread_id"].(string)
	if dupe := do("POST", path, "second", in, 200); dupe["id"] != id {
		t.Fatal(dupe)
	}
	in["recipient"] = "T1/U2"
	do("POST", path, "other-contact", in, 201)
	ref := do("POST", path, "evidence", map[string]string{"item": in["item"], "url": "https://scanner.example/123", "relation": "scanner"}, 201)
	if ref["state"] != "reference" {
		t.Fatal(ref)
	}
	close := map[string]any{"state": "replied", "revision": 1, "reply": "Sent the rescan results."}
	do("POST", path+"/"+ref["id"].(string), "cannot-close-reference", close, 400)
	do("POST", path+"/"+id, "no-summary", map[string]any{"state": "replied", "revision": 1}, 400)
	do("POST", path+"/"+id, "sent", close, 200)
	res := do("POST", path+"/"+id, "sent", close, 200)
	if res["state"] != "replied" || res["replied_at"] == nil || res["replied_by"] == nil || res["revision"] != 2.0 {
		t.Fatal(res)
	}
	do("POST", path+"/"+id, "stale", close, 412)
	in["recipient"] = "T1/U1"
	if dupe := do("POST", path, "redelivery", in, 200); dupe["state"] != "replied" {
		t.Fatal(dupe)
	}
	list := func(q string) []any { return do("GET", path+"?"+q, "", nil, 200)["links"].([]any) }
	if len(list("state=waiting&recipient=T1%2FU1")) != 0 || len(list("state=replied&relation=conversation&recipient=T1%2FU1&url="+url.QueryEscape(source))) != 1 || len(list("item="+task["id"].(string))) != 3 {
		t.Fatal("bad follow-up filters")
	}
	page := do("GET", path+"?limit=2", "", nil, 200)
	if len(page["links"].([]any)) != 2 || len(list("limit=2&page_token="+page["next_page_token"].(string))) != 1 {
		t.Fatal(page)
	}
	re := do("POST", path+"/"+id, "reopen", map[string]any{"state": "waiting", "revision": 2}, 200)
	if re["last_reply"] != close["reply"] || re["state"] != "waiting" {
		t.Fatal(re)
	}
	do("GET", path+"?recipient=A&recipient=B", "", nil, 400)
	do("POST", path, "bad-source", map[string]string{"item": in["item"], "url": "http://yak.localhost/#local=secret"}, 400)
}

func TestReplyOutboxHTTP(t *testing.T) {
	base, do := localBoardHTTP(t)
	thread := do("POST", base+"/knowledge", "ask", map[string]string{"channel": "general", "title": "Did the fix land?", "summary": "Original request"}, 201)
	path := base + "/links"
	origin := map[string]string{"item": thread["thread_id"].(string), "url": "https://example.org/thread/1", "relation": "conversation", "recipient": "T/U"}
	newLink := do("POST", path, "origin", origin, 201)
	id := newLink["id"].(string)
	act := func(action string, rev int, extras map[string]any, key string, code int) map[string]any {
		in := map[string]any{"action": action, "revision": rev}
		for k, v := range extras {
			in[k] = v
		}
		return do("POST", path+"/"+id+"/reply", key, in, code)
	}
	act("draft", 1, map[string]any{"text": "unasked"}, "indirect", 400)
	draft := act("draft", 1, map[string]any{"direct_ask": true, "text": "It merged."}, "draft", 200)
	if draft["delivery"] != "draft" || draft["state"] != "waiting" {
		t.Fatal(draft)
	}
	queue := act("queue", 2, map[string]any{"text": "The fix merged in PR 7."}, "queue", 200)
	if queue["draft"] != "The fix merged in PR 7." {
		t.Fatal(queue)
	}
	act("release", 3, nil, "withdraw", 200)
	act("verify", 4, map[string]any{"text": "Confirmed", "direct_ask": true}, "no-proof", 400)
	act("verify", 4, map[string]any{"text": "Merged in PR 7.", "direct_ask": true, "evidence_url": "https://example.org/pr/7"}, "verified", 200)
	items := do("GET", path+"?delivery=queued", "", nil, 200)["links"].([]any)
	if len(items) != 1 {
		t.Fatal(items)
	}
	taken := act("take", 5, nil, "take", 200)
	if taken["sender_id"] == nil || taken["delivery"] != "sending" {
		t.Fatal(taken)
	}
	act("take", 5, nil, "other-take", 412)
	act("take", 6, nil, "retry-without-key", 400)
	act("queue", 6, map[string]any{"text": "new"}, "edit-in-flight", 400)
	do("POST", path+"/"+id, "bypass", map[string]any{"state": "replied", "reply": "bypass", "revision": 6}, 400)
	act("confirm", 6, nil, "no-receipt", 400)
	sent := act("confirm", 6, map[string]any{"receipt_url": "https://example.org/thread/1/msg/6"}, "sent", 200)
	replay := act("confirm", 6, map[string]any{"receipt_url": "https://example.org/thread/1/msg/6"}, "sent", 200)
	if sent["state"] != "replied" || sent["delivery"] != "sent" || sent["last_reply"] != "Merged in PR 7." || replay["revision"] != sent["revision"] {
		t.Fatal(sent, replay)
	}
	act("take", 5, nil, "take", 412)
	delete(origin, "recipient")
	origin["url"] = "https://example.org/feedback"
	id = do("POST", path, "feedback", origin, 201)["id"].(string)
	act("verify", 1, map[string]any{"text": "never", "direct_ask": true, "evidence_url": "https://example.org/pr/7"}, "feedback-is-silent", 400)
}
