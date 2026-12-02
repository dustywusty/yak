package conformance

import (
	"net/url"
	"slices"
	"testing"
)

func TestSharedKnowledgeHandoff(t *testing.T) {
	a := admin(t)
	discovery := a.must(200, a.do("GET", "/v1/server", nil)).Body
	if !slices.Contains(discovery["capabilities"].([]any), any("yak.knowledge")) {
		t.Skip("server does not advertise yak.knowledge")
	}

	f := newBoard(t)
	writer := newActor(t, "observer")
	reader := newActor(t, "nextshift", "read")
	f.grant(t, writer, "*", "allow", "read", "post", "channel_manage")
	f.grant(t, reader, "*", "allow", "read")
	_, source := f.post(t, writer, "lab", "Queue measurements", "Two runs took 18 seconds each.")
	path := f.p("/knowledge")
	create := J{"channel": "work", "title": "Queue drain time", "summary": "The retry test drained in 18 seconds.", "tags": []string{"queues"}}
	created := sendJSON(t, writer, "CreateKnowledgeRequest", "POST", path, create, newKey())
	liveCheck(t, "save finding", "KnowledgeFinding", 201, created)
	id := created.Body["thread_id"].(string)
	link := J{"kind": "message", "target": source["id"]}
	linked := sendJSON(t, writer, "AddKnowledgeLinksRequest", "POST", path+"/"+id+"/links", J{"links": []J{link}}, newKey())
	liveCheck(t, "attach source post", "KnowledgeFinding", 200, linked)
	reply := f.reply(t, writer, id, "Correction: these runs both started with a cold cache.")

	filters := url.Values{"q": {"retry"}, "tag": {"queues"}, "target_kind": {"message"}, "target": {source["id"].(string)}}
	page := reader.do("GET", path+"?"+filters.Encode(), nil)
	liveCheck(t, "find by source and topic", "KnowledgePage", 200, page)
	findings := page.Body["findings"].([]any)
	if len(findings) != 1 || findings[0].(J)["thread_id"] != id {
		t.Fatalf("wrong source match: %v", findings)
	}
	read := reader.do("GET", path+"/"+id, nil)
	liveCheck(t, "read discussion", "KnowledgeDiscussion", 200, read)
	messages := read.Body["messages"].([]any)
	if len(messages) != 2 || messages[1].(J)["id"] != reply["id"] || read.Body["finding"].(J)["author_actor_id"] != writer.id {
		t.Fatal("missing observation author or subsequent correction")
	}
	reader.wantProblem(403, "forbidden", reader.do("POST", path, create, newKey()))

	f.grant(t, reader, "lab", "deny", "read")
	after := reader.must(200, reader.do("GET", path+"/"+id, nil)).Body
	if len(after["finding"].(J)["links"].([]any)) != 0 {
		t.Fatal("finding disclosed a reference after the reader lost access to its source")
	}
	reader.wantProblem(404, "not_found", reader.do("GET", path+"?"+filters.Encode(), nil))
}
