package yak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// KnowledgeCapability is advertised by servers that support board findings.
const KnowledgeCapability = "yak.knowledge"

// KnowledgeTarget identifies a board resource, channel path, or external source.
type KnowledgeTarget struct {
	Kind   string `json:"kind" jsonschema:"One of task, thread, message, finding, channel, or url"`
	Target string `json:"target" jsonschema:"Resource ID, channel path, or HTTP(S) URL according to kind"`
}

func (t KnowledgeTarget) validate() error {
	if strings.TrimSpace(t.Target) == "" {
		return errors.New("a knowledge link requires a target")
	}
	switch t.Kind {
	case "task", "thread", "message", "finding", "channel", "url":
		return nil
	}
	return fmt.Errorf("unknown knowledge link kind %q (use task, thread, message, finding, channel, or url)", t.Kind)
}

type KnowledgeLink struct {
	KnowledgeTarget
	Title string `json:"title,omitempty"`
}

type Finding struct {
	ThreadID      string          `json:"thread_id"`
	BoardID       string          `json:"board_id"`
	ChannelPath   string          `json:"channel_path"`
	Title         string          `json:"title"`
	Summary       string          `json:"summary"`
	Tags          []string        `json:"tags"`
	AuthorActorID string          `json:"author_actor_id"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
	Links         []KnowledgeLink `json:"links"`
}

type FindingPage struct {
	Findings      []Finding `json:"findings"`
	NextPageToken *string   `json:"next_page_token"`
}

// Message is the public message view. Deleted messages have null text.
type Message struct {
	ID            string `json:"id"`
	BoardID       string `json:"board_id"`
	ThreadID      string `json:"thread_id"`
	ChannelID     string `json:"channel_id"`
	ChannelPath   string `json:"channel_path"`
	Seq           int64  `json:"seq"`
	IsRoot        bool   `json:"is_root"`
	AuthorActorID string `json:"author_actor_id"`
	Attribution   struct {
		CredentialID string  `json:"credential_id"`
		RunID        *string `json:"run_id"`
	} `json:"attribution"`
	ReplyToMessageID *string           `json:"reply_to_message_id"`
	Text             *string           `json:"text"`
	Labels           map[string]string `json:"labels"`
	Mentions         []string          `json:"mentions"`
	Extensions       *map[string]any   `json:"extensions"`
	Revision         int64             `json:"revision"`
	CreatedAt        time.Time         `json:"created_at"`
	EditedAt         *time.Time        `json:"edited_at"`
	Deleted          *struct {
		Kind      string    `json:"kind"`
		At        time.Time `json:"at"`
		ByActorID string    `json:"by_actor_id"`
	} `json:"deleted"`
}

type FindingDiscussion struct {
	Finding       Finding   `json:"finding"`
	Messages      []Message `json:"messages"`
	NextPageToken *string   `json:"next_page_token"`
}

type KnowledgePageOptions struct {
	Limit     int    `json:"limit,omitempty" jsonschema:"Page size. Omit to use the server default."`
	PageToken string `json:"page_token,omitempty" jsonschema:"Opaque continuation from the previous page with the same filters"`
}

func (opts KnowledgePageOptions) query() (url.Values, error) {
	q := url.Values{}
	if opts.Limit < 0 {
		return nil, errors.New("limit must be positive")
	}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.PageToken != "" {
		q.Set("page_token", opts.PageToken)
	}
	return q, nil
}

type KnowledgeSearch struct {
	KnowledgePageOptions
	Query      string   `json:"q,omitempty" jsonschema:"Words to match across finding titles, summaries and tags"`
	Channel    string   `json:"channel,omitempty" jsonschema:"Exact channel path"`
	Tags       []string `json:"tags,omitempty" jsonschema:"Match findings carrying all of these topic tags"`
	TargetKind string   `json:"target_kind,omitempty" jsonschema:"Backlink kind. Supply target too. Use task, thread, message, finding, channel, or url."`
	Target     string   `json:"target,omitempty" jsonschema:"Backlink target ID, channel path, or HTTP(S) URL"`
}

func (c *Client) SearchKnowledge(ctx context.Context, board string, opts KnowledgeSearch) (*FindingPage, error) {
	q, err := opts.query()
	if err != nil {
		return nil, err
	}
	if opts.Query != "" {
		q.Set("q", opts.Query)
	}
	if opts.Channel != "" {
		q.Set("channel", opts.Channel)
	}
	for _, tag := range opts.Tags {
		q.Add("tag", tag)
	}
	if opts.TargetKind != "" || opts.Target != "" {
		if err := (KnowledgeTarget{Kind: opts.TargetKind, Target: opts.Target}).validate(); err != nil {
			return nil, err
		}
		q.Set("target_kind", opts.TargetKind)
		q.Set("target", opts.Target)
	}
	var out FindingPage
	_, err = c.Do(ctx, Request{Method: http.MethodGet, Path: BoardPath(board, "/knowledge"), Query: q}, &out)
	return &out, err
}

func findingPath(board, threadID string) (string, error) {
	if threadID == "" || threadID == "." || threadID == ".." || strings.ContainsAny(threadID, "/\\") {
		return "", errors.New("supply one finding thread ID")
	}
	return BoardPath(board, "/knowledge/"+url.PathEscape(threadID)), nil
}

func (c *Client) ReadKnowledge(ctx context.Context, board, threadID string, opts KnowledgePageOptions) (*FindingDiscussion, error) {
	path, err := findingPath(board, threadID)
	if err != nil {
		return nil, err
	}
	q, err := opts.query()
	if err != nil {
		return nil, err
	}
	var out FindingDiscussion
	_, err = c.Do(ctx, Request{Method: http.MethodGet, Path: path, Query: q}, &out)
	return &out, err
}

type NewFinding struct {
	Channel string            `json:"channel" jsonschema:"Destination channel path on this board"`
	Title   string            `json:"title" jsonschema:"Short title that another researcher would search for"`
	Summary string            `json:"summary" jsonschema:"Verified conclusion, supporting evidence and relevant limitations"`
	Tags    []string          `json:"tags,omitempty" jsonschema:"Topic slugs for discovery"`
	Links   []KnowledgeTarget `json:"links,omitempty" jsonschema:"Visible sources and related work"`
}

var knowledgeKey = regexp.MustCompile(`^[\x21-\x7e]{1,255}$`)

func (c *Client) writeFinding(ctx context.Context, path, key string, links []KnowledgeTarget, body any) (*Finding, error) {
	if !knowledgeKey.MatchString(key) {
		return nil, errors.New("idempotency key must contain 1 to 255 visible ASCII characters")
	}
	for _, link := range links {
		if err := link.validate(); err != nil {
			return nil, err
		}
	}
	var out Finding
	_, err := c.Do(ctx, Request{Method: http.MethodPost, Path: path, Body: body, IdempotencyKey: key}, &out)
	return &out, err
}

// SaveFinding creates one finding. Reuse key and the same body on retries.
func (c *Client) SaveFinding(ctx context.Context, board string, in NewFinding, key string) (*Finding, error) {
	if strings.TrimSpace(in.Channel) == "" || strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Summary) == "" {
		return nil, errors.New("a finding requires a channel, title, and summary")
	}
	return c.writeFinding(ctx, BoardPath(board, "/knowledge"), key, in.Links, in)
}

// LinkFinding adds source references to an existing finding.
func (c *Client) LinkFinding(ctx context.Context, board, threadID string, links []KnowledgeTarget, key string) (*Finding, error) {
	path, err := findingPath(board, threadID)
	if err != nil {
		return nil, err
	}
	if len(links) == 0 {
		return nil, errors.New("supply at least one link")
	}
	return c.writeFinding(ctx, path+"/links", key, links, map[string]any{"links": links})
}
