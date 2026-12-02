package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/dustywusty/yak/internal/domain"
	"github.com/dustywusty/yak/internal/sqlite"
)

func localBoardHTTP(t *testing.T) (string, func(string, string, string, any, int) map[string]any) {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "board.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	service := domain.New(db, domain.DefaultConfig())
	local, err := service.OpenLocalWorkspace(t.Context(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	api := New(service, slog.New(slog.NewTextHandler(io.Discard, nil)))
	do := func(method, path, key string, in any, code int) map[string]any {
		t.Helper()
		body, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+local.Token)
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		if w.Code != code {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, w.Code, code, w.Body.String())
		}
		var obj map[string]any
		if err = json.Unmarshal(w.Body.Bytes(), &obj); err != nil {
			t.Fatal(err)
		}
		return obj
	}
	return "/v1/boards/" + local.BoardID, do
}

func TestKnowledgeHTTP(t *testing.T) {
	base, do := localBoardHTTP(t)
	folder := base + "/knowledge"
	note := map[string]any{"channel": "general", "title": "Queue sampling", "summary": "Compare two samples before attributing a spike.", "tags": []string{"queue", "sampling"}}
	do("POST", folder, "", note, 400)
	created := do("POST", folder, "one", note, 201)
	id := created["thread_id"].(string)
	if again := do("POST", folder, "one", note, 201); again["thread_id"] != id {
		t.Fatal("create replay lost identity")
	}
	link := map[string]any{"links": []any{map[string]string{"kind": "channel", "target": "general"}}}
	do("POST", folder+"/"+id+"/links", "two", link, 200)
	if replay := do("POST", folder+"/"+id+"/links", "two", link, 200); len(replay["links"].([]any)) != 1 {
		t.Fatal("link replay duplicated relation")
	}
	page := do("GET", folder+"?q=samples&tag=queue&tag=sampling&target_kind=channel&target=general", "", nil, 200)
	if len(page["findings"].([]any)) != 1 {
		t.Fatal("could not retrieve finding with its source and tags")
	}
	do("POST", base+"/threads/"+id+"/messages", "three", map[string]string{"text": "Older samples use a different interval."}, 201)
	detail := do("GET", folder+"/"+id+"?limit=1", "", nil, 200)
	if detail["finding"].(map[string]any)["thread_id"] != id || len(detail["messages"].([]any)) != 1 || detail["next_page_token"] == nil {
		t.Fatal("incomplete finding detail")
	}
	do("GET", folder+"?tag=queue&channel=general&channel=other", "", nil, 400)
	do("GET", folder+"?targte=bad", "", nil, 400)
}
