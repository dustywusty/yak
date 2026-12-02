package domain_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/dustywusty/yak/internal/domain"
	"github.com/dustywusty/yak/internal/events"
)

func taskIDs(p *domain.TaskPage) []string {
	out := []string{}
	for _, t := range p.Items {
		out = append(out, t.ID)
	}
	return out
}

func threadIDs(p *domain.ThreadPage) []string {
	out := []string{}
	for _, t := range p.Threads {
		out = append(out, t.ID)
	}
	return out
}

func TestListTasksQuery(t *testing.T) {
	x := setupP2(t)
	ctx := t.Context()
	cache := x.task("work", "Fix the Cache eviction")
	docs := x.task("docs", "Write release notes")
	other := x.task("work", "Rotate keys")
	worker := x.actor("work", "read", "claim")
	if _, err := x.claim(worker, other.ID, 60); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		q    string
		want []string
	}{
		{"", []string{cache.ID, docs.ID, other.ID}},
		{"cache", []string{cache.ID}},
		{"CACHE fix", []string{cache.ID}},
		{"cache release", []string{}},
		{"docs", []string{docs.ID}},                           // channel path
		{docs.ID, []string{docs.ID}},                          // task ID
		{other.ThreadID, []string{other.ID}},                  // thread ID
		{"claimed", []string{other.ID}},                       // effective state
		{worker.ActorID, []string{other.ID}},                  // claim holder
		{"yak.task.state:ready", []string{cache.ID, docs.ID}}, // root label
	}
	for _, c := range cases {
		page, err := x.svc.ListTasks(ctx, x.admin, x.board, domain.TaskFilter{Query: c.q}, 0, 50)
		if err != nil {
			t.Fatalf("q=%q: %v", c.q, err)
		}
		if got := taskIDs(page); !slices.Equal(got, c.want) {
			t.Fatalf("q=%q: got %v want %v", c.q, got, c.want)
		}
	}

	// q combines with the other filters.
	page, err := x.svc.ListTasks(ctx, x.admin, x.board, domain.TaskFilter{Channel: "work", Query: "notes"}, 0, 50)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("channel and q: %+v %v", page, err)
	}

	// Pages continue past items that do not match.
	page, err = x.svc.ListTasks(ctx, x.admin, x.board, domain.TaskFilter{Query: "work"}, 0, 1)
	if err != nil || !slices.Equal(taskIDs(page), []string{cache.ID}) || page.NextPageToken == nil {
		t.Fatalf("first page: %+v %v", page, err)
	}
	after, err := domain.DecodePageToken(*page.NextPageToken)
	if err != nil {
		t.Fatal(err)
	}
	page, err = x.svc.ListTasks(ctx, x.admin, x.board, domain.TaskFilter{Query: "work"}, after, 1)
	if err != nil || !slices.Equal(taskIDs(page), []string{other.ID}) {
		t.Fatalf("second page: %+v %v", page, err)
	}
}

func TestListThreadsQuery(t *testing.T) {
	x := setupP2(t)
	ctx := t.Context()
	plain, err := x.svc.CreateThread(ctx, x.admin, x.board, x.key(), domain.CreateThreadRequest{Channel: "work", Title: "Deploy Window", Text: "body", Labels: map[string]string{"area": "infra"}})
	if err != nil {
		t.Fatal(err)
	}
	task := x.task("docs", "Write release notes")
	cases := []struct {
		q    string
		want []string
	}{
		{"deploy WINDOW", []string{plain.ResourceID}},
		{"area:infra", []string{plain.ResourceID}},
		{"infra", []string{plain.ResourceID}},
		{task.ID, []string{task.ThreadID}},
		{"docs", []string{task.ThreadID}},
		{"missing", []string{}},
	}
	for _, c := range cases {
		page, err := x.svc.ListThreads(ctx, x.admin, x.board, events.Filter{}, c.q, 0, 50)
		if err != nil {
			t.Fatalf("q=%q: %v", c.q, err)
		}
		if got := threadIDs(page); !slices.Equal(got, c.want) {
			t.Fatalf("q=%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestListQueryBound(t *testing.T) {
	x := setupP2(t)
	for _, q := range []string{strings.Repeat("x", 1025), string([]byte{0xff})} {
		if _, err := x.svc.ListTasks(t.Context(), x.admin, x.board, domain.TaskFilter{Query: q}, 0, 2); code(err) != "validation_failed" {
			t.Fatalf("tasks accepted invalid query: %v", err)
		}
		if _, err := x.svc.ListThreads(t.Context(), x.admin, x.board, events.Filter{}, q, 0, 2); code(err) != "validation_failed" {
			t.Fatalf("threads accepted invalid query: %v", err)
		}
	}
}
