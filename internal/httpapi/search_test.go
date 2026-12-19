package httpapi

import (
	"net/url"
	"strings"
	"testing"
)

func TestListSearchHTTP(t *testing.T) {
	base, do := localBoardHTTP(t)
	task := func(key, title string) string {
		res := do("POST", base+"/tasks", key, map[string]any{"thread": map[string]any{"channel": "general", "title": title, "text": "brief"}}, 201)
		return res["id"].(string)
	}
	cache := task("t1", "Fix cache eviction")
	task("t2", "Write release notes")
	tasks := do("GET", base+"/tasks?q="+url.QueryEscape("CACHE fix"), "", nil, 200)["items"].([]any)
	if len(tasks) != 1 || tasks[0].(map[string]any)["id"] != cache {
		t.Fatalf("task search: %v", tasks)
	}
	threads := do("GET", base+"/threads?q=release", "", nil, 200)["threads"].([]any)
	if len(threads) != 1 || threads[0].(map[string]any)["title"] != "Write release notes" {
		t.Fatalf("thread search: %v", threads)
	}
	long := url.QueryEscape(strings.Repeat("x", 1025))
	do("GET", base+"/tasks?q="+long, "", nil, 400)
	do("GET", base+"/threads?q="+long, "", nil, 400)

	caps := do("GET", "/v1/server", "", nil, 200)["capabilities"].([]any)
	for _, want := range []string{"yak.tasks.search", "yak.threads.search"} {
		found := false
		for _, c := range caps {
			found = found || c == want
		}
		if !found {
			t.Fatalf("discovery lacks %s: %v", want, caps)
		}
	}
}
