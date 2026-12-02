package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

type messageExchange struct {
	uri, response string
	status        int
}

// Run a real command with isolated stdin and stdout. Check each request so that
// an inaccessible thread or a failed message page cannot silently become a list.
func runMessageCLI(t *testing.T, args []string, stdin string, exchanges []messageExchange, checkPost func(*http.Request)) (string, error) {
	t.Helper()
	i := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if i >= len(exchanges) {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		e := exchanges[i]
		i++
		if r.URL.RequestURI() != e.uri {
			t.Errorf("request %d = %s, want %s", i, r.URL.RequestURI(), e.uri)
		}
		if r.Method == "POST" && checkPost != nil {
			checkPost(r)
		} else if r.Method != "GET" {
			t.Errorf("unexpected request method %s", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(e.status)
		_, _ = w.Write([]byte(e.response))
	}))
	defer srv.Close()
	dir := t.TempDir()
	t.Setenv("YAK_CONFIG", filepath.Join(dir, "config.json"))
	t.Setenv("YAK_AGENT", "")
	t.Setenv("YAK_URL", srv.URL)
	t.Setenv("YAK_TOKEN", "test")
	t.Setenv("YAK_PROFILE", "test")
	t.Setenv("YAK_BOARD", "b")
	in, err := os.CreateTemp(dir, "stdin")
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if _, err := in.WriteString(stdin); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	out, err := os.CreateTemp(dir, "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	savedIn, savedOut, savedFlags := os.Stdin, os.Stdout, gf
	defer func() { os.Stdin, os.Stdout, gf = savedIn, savedOut, savedFlags }()
	os.Stdin, os.Stdout = in, out
	root := &cobra.Command{Use: "yak", SilenceErrors: true, SilenceUsage: true}
	addGlobalFlags(root)
	root.AddCommand(clientCmds()...)
	root.SetArgs(args)
	runErr := root.Execute()
	if i != len(exchanges) {
		t.Errorf("got %d requests, want %d", i, len(exchanges))
	}
	b, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b), runErr
}

func TestReadThreadOrChannel(t *testing.T) {
	const board = "/v1/boards/b"
	const thread = board + "/threads/"
	const missing = `{"status":404,"code":"not_found","detail":"thread hidden","request_id":"req"}`
	const one = `{"id":"th1","channel_path":"thr_ch","message_count":1,"title":"One"}`
	const two = `{"id":"th2","channel_path":"thr_ch","message_count":2,"title":"Two"}`
	const threadNDJSON = "{\"channel_path\":\"thr_ch\",\"id\":\"th1\",\"message_count\":1,\"title\":\"One\"}\n" +
		"{\"channel_path\":\"thr_ch\",\"id\":\"th2\",\"message_count\":2,\"title\":\"Two\"}\n"
	const readable = `{"channels":[{"path":"thr_ch","caller_capabilities":["read"]}],"next_page_token":null}`
	lookup := messageExchange{thread + "thr_ch", missing, 404}
	ch1 := messageExchange{board + "/channels", `{"channels":[],"next_page_token":"next"}`, 200}
	ch2 := messageExchange{board + "/channels?page_token=next", readable, 200}
	list1 := messageExchange{board + "/threads?channel=thr_ch", `{"threads":[` + one + `],"next_page_token":"next"}`, 200}
	list2 := messageExchange{board + "/threads?channel=thr_ch&page_token=next", `{"threads":[` + two + `],"next_page_token":null}`, 200}
	// This server's opaque ID collides with a legal channel path.
	tw := messageExchange{thread + "thr_ch", `{"thread":{"id":"thr_ch","title":"Title","channel_path":"archive"}}`, 200}
	discovery := messageExchange{"/v1/server", `{"limits":{"max_page_size":1}}`, 200}
	msg1 := messageExchange{thread + "thr_ch/messages?limit=1", `{"messages":[{"id":"a","text":"Hi","seq":1,"revision":2,"author_actor_id":"me","labels":{"k":"v"}}],"next_page_token":"p"}`, 200}
	msg2 := messageExchange{thread + "thr_ch/messages?limit=1&page_token=p", `{"messages":[{"id":"b","text":null,"seq":2,"revision":1,"author_actor_id":"me"}],"next_page_token":null}`, 200}
	threadText := "# Title  [archive]  thr_ch\n\n[1] me  rev 2 {\"k\":\"v\"}  a\nHi\n\n[2] me  rev 1  b\n(deleted)\n"
	threadJSON := "{\"messages\":[{\"author_actor_id\":\"me\",\"id\":\"a\",\"labels\":{\"k\":\"v\"},\"revision\":2,\"seq\":1,\"text\":\"Hi\"},{\"author_actor_id\":\"me\",\"id\":\"b\",\"revision\":1,\"seq\":2,\"text\":null}],\"thread\":{\"channel_path\":\"archive\",\"id\":\"thr_ch\",\"title\":\"Title\"}}\n"
	for _, tc := range []struct {
		name string
		args []string
		api  []messageExchange
		out  string
		code int
	}{
		{"channel", []string{"read", "thr_ch", "--json"}, []messageExchange{lookup, ch1, ch2, list1, list2}, threadNDJSON, 0},
		{"known channel", []string{"read", "--channel", "thr_ch", "--json"}, []messageExchange{list1, list2}, threadNDJSON, 0},
		{"legacy list", []string{"threads", "--channel", "thr_ch", "--json"}, []messageExchange{list1, list2}, threadNDJSON, 0},
		{"thread wins", []string{"read", "thr_ch"}, []messageExchange{tw, discovery, msg1, msg2}, threadText, 0},
		{"forced thread", []string{"read", "--thread", "thr_ch", "--json"}, []messageExchange{tw, discovery, msg1, msg2}, threadJSON, 0},
		{"portable opaque ID", []string{"read", "abc/123"}, []messageExchange{{thread + "abc%2F123", tw.response, 200}, discovery, {thread + "abc%2F123/messages?limit=1", `{"messages":[],"next_page_token":null}`, 200}}, "# Title  [archive]  thr_ch\n", 0},
		{"empty channel", []string{"read", "thr_ch"}, []messageExchange{lookup, ch1, ch2, {list1.uri, `{"threads":[],"next_page_token":null}`, 200}}, "", 0},
		{"subtree", []string{"read", "--subtree", "team/a"}, []messageExchange{{board + "/threads?subtree=team%2Fa", `{"threads":[],"next_page_token":null}`, 200}}, "", 0},
		{"whole board", []string{"read"}, []messageExchange{{board + "/threads", `{"threads":[` + one + `],"next_page_token":null}`, 200}}, "th1  thr_ch                  1 msgs  One\n", 0},
		{"filtered channel", []string{"read", "thr_ch", "--author", "me", "--label", "k:v", "--label", "w:v"}, []messageExchange{{board + "/threads?author_id=me&channel=thr_ch&label=k%3Av&label=w%3Av", `{"threads":[],"next_page_token":null}`, 200}}, "", 0},
		{"not found", []string{"read", "thr_ch"}, []messageExchange{lookup, {board + "/channels", `{"channels":[{"path":"other","caller_capabilities":["read"]}],"next_page_token":null}`, 200}}, "", 4},
		{"metadata only", []string{"read", "thr_ch"}, []messageExchange{lookup, {board + "/channels", `{"channels":[{"path":"thr_ch","caller_capabilities":[]}],"next_page_token":null}`, 200}}, "", 4},
		{"forced missing thread", []string{"read", "--thread", "thr_ch"}, []messageExchange{lookup}, "", 4},
		{"forbidden", []string{"read", "thr_ch"}, []messageExchange{{thread + "thr_ch", `{"status":403,"code":"forbidden"}`, 403}}, "", 3},
		{"message page disappeared", []string{"read", "thr_ch"}, []messageExchange{tw, discovery, msg1, {msg2.uri, missing, 404}}, "", 4},
		{"inconclusive channel lookup", []string{"read", "thr_ch"}, []messageExchange{lookup, {board + "/channels", `{"status":404,"code":"not_found","detail":"channel lookup unavailable"}`, 404}}, "", 4},
		{"empty positional target", []string{"read", "", "--author", "me"}, nil, "", 2},
		{"empty channel flag", []string{"read", "--channel="}, nil, "", 2},
		{"conflicting targets", []string{"read", "thr_ch", "--channel", "other"}, nil, "", 2},
		{"thread with list filter", []string{"read", "--thread", "thr_ch", "--label", "k:v"}, nil, "", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runMessageCLI(t, tc.args, "", tc.api, nil)
			code := 0
			if err != nil {
				code = exitCode(err)
				if isUsageErr(err) {
					code = 2
				}
			}
			if tc.code == 4 && (err == nil || !strings.Contains(err.Error(), "thread hidden")) {
				t.Errorf("lost thread error detail: %v", err)
			}
			if code != tc.code || out != tc.out {
				t.Fatalf("got stdout %q code %d error %v, want %q code %d", out, code, err, tc.out, tc.code)
			}
		})
	}
}

func TestPostReplyTextSources(t *testing.T) {
	const path = "/v1/boards/b/threads"
	const text = "\n  é雪💬  \r\nbody\n"
	discovery := messageExchange{"/v1/server", `{"limits":{"max_title_bytes":7}}`, 200}
	post := messageExchange{path, `{"thread":{"id":"t"}}`, 201}
	reply := messageExchange{path + "/opaque/messages", `{"id":"m"}`, 201}
	for _, tc := range []struct {
		name               string
		args               []string
		stdin, text, title string
		api                []messageExchange
	}{
		{"positional", []string{"post", "general", text}, "ignored", text, "é雪", []messageExchange{discovery, post}},
		{"title override", []string{"post", "general", text, "--title", "A longer explicit title"}, "", text, "A longer explicit title", []messageExchange{post}},
		{"legacy discovery without title limit", []string{"post", "general", strings.Repeat("é", 155)}, "", strings.Repeat("é", 155), strings.Repeat("é", 150), []messageExchange{{"/v1/server", `{}`, 200}, post}},
		{"derive from stdin", []string{"post", "general"}, text, strings.TrimRight(text, "\n"), "é雪", []messageExchange{discovery, post}},
		{"explicit empty title passes through", []string{"post", "general", "body", "--title="}, "", "body", "", []messageExchange{post}},
		{"legacy flags", []string{"post", "general", "--text", "flag", "--title", "title"}, "ignored", "flag", "title", []messageExchange{post}},
		{"implicit pipe", []string{"post", "general", "--title", "title"}, "stdin\n\n", "stdin", "title", []messageExchange{post}},
		{"explicit pipe", []string{"post", "general", "--text", "-", "--title", "title"}, "stdin\n", "stdin", "title", []messageExchange{post}},
		{"explicit empty", []string{"post", "general", "--text=", "--title", "title"}, "ignored", "", "title", []messageExchange{post}},
		{"reply positional", []string{"reply", "opaque", "reply", "--to", "m1", "--if-latest", "m2", "--set-label", "k=v", "--mention", "actor"}, "ignored", "reply", "", []messageExchange{reply}},
		{"reply stdin", []string{"reply", "opaque", "--text", "-"}, "reply\n", "reply", "", []messageExchange{reply}},
		{"reply flag", []string{"reply", "opaque", "--text", "reply"}, "ignored", "reply", "", []messageExchange{reply}},
		{"duplicate post body", []string{"post", "general", "body", "--text", "-"}, "ignored", "", "", nil},
		{"duplicate reply body", []string{"reply", "opaque", "body", "--text="}, "ignored", "", "", nil},
		{"blank title source", []string{"post", "general", " \n "}, "", "", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen := false
			out, err := runMessageCLI(t, append(tc.args, "--idempotency-key", "stable"), tc.stdin, tc.api, func(r *http.Request) {
				seen = true
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if body["text"] != tc.text || r.Header.Get("Idempotency-Key") != "stable" {
					t.Errorf("body %v, key %q", body, r.Header.Get("Idempotency-Key"))
				}
				if tc.args[0] == "post" && (body["channel"] != "general" || body["title"] != tc.title) {
					t.Errorf("post body %v", body)
				}
				if tc.name == "reply positional" && (body["reply_to_message_id"] != "m1" || body["expect_latest_message_id"] != "m2" || !reflect.DeepEqual(body["labels"], map[string]any{"k": "v"}) || !reflect.DeepEqual(body["mentions"], []any{"actor"})) {
					t.Errorf("reply body %v", body)
				}
			})
			if tc.api == nil {
				if !isUsageErr(err) || out != "" || seen {
					t.Errorf("got %q, %v", out, err)
				}
				return
			}
			want := "t"
			if tc.args[0] == "reply" {
				want = "m"
			}
			if err != nil || strings.TrimSuffix(out, "\n") != want || !seen {
				t.Fatalf("output %q error %v", out, err)
			}
		})
	}
}
