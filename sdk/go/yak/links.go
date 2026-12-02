package yak

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"time"
)

const LinksCapability = "yak.links"

// NewLink attaches an external destination to a thread or its task.
type NewLink struct {
	Item      string `json:"item" jsonschema:"Thread or task ID on this board"`
	URL       string `json:"url" jsonschema:"Permanent HTTP or HTTPS address of the destination"`
	Relation  string `json:"relation,omitempty" jsonschema:"Free-form relation such as conversation or evidence; defaults to reference"`
	Recipient string `json:"recipient,omitempty" jsonschema:"Person or group awaiting a reply"`
}
type BoardLink struct {
	Delivery    string     `json:"delivery"`
	Draft       string     `json:"draft"`
	EvidenceURL string     `json:"evidence_url"`
	SenderID    *string    `json:"sender_id"`
	ReceiptURL  string     `json:"receipt_url"`
	TaskID      *string    `json:"task_id"`
	ID          string     `json:"id"`
	ThreadID    string     `json:"thread_id"`
	Title       string     `json:"title"`
	Channel     string     `json:"channel"`
	URL         string     `json:"url"`
	Relation    string     `json:"relation"`
	Recipient   string     `json:"recipient"`
	State       string     `json:"state"`
	LastReply   string     `json:"last_reply"`
	RepliedAt   *time.Time `json:"replied_at"`
	RepliedBy   *string    `json:"replied_by"`
	Revision    int64      `json:"revision"`
}
type LinkFilter struct {
	Delivery  string `json:"delivery,omitempty" jsonschema:"draft, queued, sending or sent"`
	Recipient string `json:"recipient,omitempty" jsonschema:"Exact person or group as stored on the link"`
	Item      string `json:"item,omitempty"`
	State     string `json:"state,omitempty" jsonschema:"waiting, replied, or reference"`
	URL       string `json:"url,omitempty"`
	Relation  string `json:"relation,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	PageToken string `json:"page_token,omitempty"`
}
type LinkPage struct {
	Links         []BoardLink `json:"links"`
	NextPageToken *string     `json:"next_page_token"`
}
type LinkUpdate struct {
	State    string `json:"state" jsonschema:"waiting for further follow-up, or replied to close"`
	Reply    string `json:"reply,omitempty" jsonschema:"Summary of a reply actually sent externally; omit when reopening"`
	Revision int64  `json:"revision" jsonschema:"Current link revision from list_links"`
}

func (c *Client) ListLinks(ctx context.Context, board string, in LinkFilter) (*LinkPage, error) {
	q := url.Values{}
	for k, v := range map[string]string{"delivery": in.Delivery, "item": in.Item, "url": in.URL, "state": in.State, "recipient": in.Recipient, "relation": in.Relation, "page_token": in.PageToken} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if in.Limit != 0 {
		q.Set("limit", strconv.Itoa(in.Limit))
	}
	var out LinkPage
	_, err := c.Do(ctx, Request{Method: "GET", Path: BoardPath(board, "/links"), Query: q}, &out)
	return &out, err
}
func (c *Client) AddLink(ctx context.Context, board string, in NewLink, key string) (*BoardLink, error) {
	return c.writeBoardLink(ctx, BoardPath(board, "/links"), in, key)
}
func (c *Client) UpdateLink(ctx context.Context, board, id string, in LinkUpdate, key string) (*BoardLink, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("supply a link ID")
	}
	return c.writeBoardLink(ctx, BoardPath(board, "/links/"+url.PathEscape(id)), in, key)
}
func (c *Client) writeBoardLink(ctx context.Context, path string, body any, key string) (*BoardLink, error) {
	if !knowledgeKey.MatchString(key) {
		return nil, errors.New("supply a visible ASCII idempotency key of 1 to 255 characters")
	}
	var out BoardLink
	_, err := c.Do(ctx, Request{Method: "POST", Path: path, Body: body, IdempotencyKey: key}, &out)
	return &out, err
}

// ReplyAction changes the delivery of one direct answer. Yak stores the text and receipt.
// The external coordinator verifies the source and delivers the reserved text.
type ReplyAction struct {
	Action      string `json:"action" jsonschema:"draft, queue, verify, take, release or confirm"`
	Revision    int64  `json:"revision" jsonschema:"Current board link revision"`
	Text        string `json:"text,omitempty" jsonschema:"Exact proposed answer for draft, queue or verify"`
	DirectAsk   bool   `json:"direct_ask,omitempty" jsonschema:"Confirmed from the original message that the requester directly asked the coordinator or its owner"`
	EvidenceURL string `json:"evidence_url,omitempty" jsonschema:"Evidence for this answer; required for automatic verification"`
	ReceiptURL  string `json:"receipt_url,omitempty" jsonschema:"Permalink to the actual outgoing message when confirming delivery"`
}

func (c *Client) ActOnReply(ctx context.Context, board, id string, in ReplyAction, key string) (*BoardLink, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("supply a link ID")
	}
	return c.writeBoardLink(ctx, BoardPath(board, "/links/"+url.PathEscape(id)+"/reply"), in, key)
}
