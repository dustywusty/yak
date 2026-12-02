package domain

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/dustywusty/yak/internal/authz"
	"github.com/dustywusty/yak/internal/events"
)

type CreateKnowledgeRequest struct {
	Channel string          `json:"channel"`
	Title   string          `json:"title"`
	Summary string          `json:"summary"`
	Tags    []string        `json:"tags"`
	Links   []KnowledgeLink `json:"links"`
}

type KnowledgeFinding struct {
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

type KnowledgeQuery struct {
	Query, Channel     string
	Tags               []string
	TargetKind, Target string
}

type KnowledgePage struct {
	Findings      []KnowledgeFinding `json:"findings"`
	NextPageToken *string            `json:"next_page_token"`
}

var knowledgeTag = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,59}$`)

func normalizeKnowledgeTags(tags []string) ([]string, error) {
	if len(tags) > 32 {
		return nil, E(413, "limit_exceeded", "at most 32 tags per request")
	}
	out := make([]string, 0, len(tags))
	for _, s := range tags {
		s = strings.ToLower(strings.TrimSpace(s))
		if !knowledgeTag.MatchString(s) {
			return nil, Validation("tag must match [a-z0-9][a-z0-9_-]{0,59}")
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// A single database snapshot binds policy, root labels, message content and
// link visibility to one point in time on either backend.
type knowledgeReader struct {
	q       querier
	boardID string
	chans   map[string]channelRow
	policy  *authz.Policy
}

func (s *Service) readKnowledge(ctx context.Context, p *Principal, boardID string, read func(knowledgeReader) error) error {
	return pgx.BeginTxFunc(ctx, s.DB, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		view, err := s.viewBoard(ctx, tx, p, boardID)
		if err != nil {
			return err
		}
		return read(knowledgeReader{tx, boardID, view.chans, view.policy})
	})
}

func (b *btx) knowledgeReader() knowledgeReader {
	return knowledgeReader{b, b.board.ID, b.chans, b.policy}
}

const liveRootJoin = " JOIN messages root ON root.id=t.root_message_id AND root.deleted_at IS NULL"
const knowledgeLabelJoin = " JOIN message_labels classification ON classification.message_id=t.root_message_id AND classification.key='kind' AND classification.value='knowledge'"
const findingSQL = `SELECT t.id,t.board_id,c.path,t.title,root.text,root.author_actor_id,t.created_at,t.updated_at,root.edited_at,t.created_position,
	COALESCE((SELECT jsonb_object_agg(key, value) FROM message_labels WHERE message_id=t.root_message_id), '{}'::jsonb)
	FROM threads t JOIN channels c ON c.id=t.channel_id` + liveRootJoin + knowledgeLabelJoin + " WHERE t.board_id=$1"

func scanFinding(row pgx.Row) (KnowledgeFinding, int64, error) {
	f := KnowledgeFinding{Tags: []string{}, Links: []KnowledgeLink{}}
	var labels map[string]string
	var edited *time.Time
	var pos int64
	err := row.Scan(&f.ThreadID, &f.BoardID, &f.ChannelPath, &f.Title, &f.Summary, &f.AuthorActorID, &f.CreatedAt, &f.UpdatedAt, &edited, &pos, &labels)
	if err != nil {
		return f, 0, err
	}
	if edited != nil && edited.After(f.UpdatedAt) {
		f.UpdatedAt = *edited
	}
	for k, v := range labels {
		if tag, ok := strings.CutPrefix(k, "tag."); ok && v == "1" && knowledgeTag.MatchString(tag) {
			f.Tags = append(f.Tags, tag)
		}
	}
	slices.Sort(f.Tags)
	return f, pos, nil
}

func (v knowledgeReader) finding(ctx context.Context, id string) (KnowledgeFinding, error) {
	f, _, err := scanFinding(v.q.QueryRow(ctx, findingSQL+" AND t.id=$2", v.boardID, id))
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !v.policy.Has(f.ChannelPath, authz.Read)) {
		return f, NotFound("finding")
	}
	return f, err
}

func (v knowledgeReader) project(ctx context.Context, f KnowledgeFinding) (KnowledgeFinding, error) {
	findings := []KnowledgeFinding{f}
	err := v.attachLinks(ctx, findings)
	return findings[0], err
}

func (s *Service) GetKnowledge(ctx context.Context, p *Principal, boardID, id string) (*KnowledgeFinding, error) {
	var finding KnowledgeFinding
	err := s.readKnowledge(ctx, p, boardID, func(v knowledgeReader) error {
		f, err := v.finding(ctx, id)
		if err != nil {
			return err
		}
		finding, err = v.project(ctx, f)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &finding, nil
}

type KnowledgeDiscussion struct {
	Finding       KnowledgeFinding `json:"finding"`
	Messages      []MessageView    `json:"messages"`
	NextPageToken *string          `json:"next_page_token"`
}

func (s *Service) ReadKnowledge(ctx context.Context, p *Principal, boardID, id string, after int64, limit int) (*KnowledgeDiscussion, error) {
	if after < 0 || limit < 1 || limit > s.Cfg.MaxPageSize {
		return nil, Validation("invalid knowledge page size or position")
	}
	var discussion KnowledgeDiscussion
	err := s.readKnowledge(ctx, p, boardID, func(v knowledgeReader) error {
		f, err := v.finding(ctx, id)
		if err != nil {
			return err
		}
		discussion.Finding, err = v.project(ctx, f)
		if err != nil {
			return err
		}
		messages, err := listMessagePage(ctx, v.q, v.chans, id, after, limit)
		if err != nil {
			return err
		}
		discussion.Messages = messages.Messages
		discussion.NextPageToken = messages.NextPageToken
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &discussion, nil
}

func (s *Service) CreateKnowledge(ctx context.Context, p *Principal, boardID string, idem *Idem, req CreateKnowledgeRequest) (*Result, error) {
	if err := authz.ValidatePath(req.Channel); err != nil {
		return nil, Validation("channel: %s", err)
	}
	if strings.ContainsRune(req.Title, 0) || strings.ContainsRune(req.Summary, 0) {
		return nil, Validation("title and summary cannot contain NUL")
	}
	if err := validName(req.Title, s.Cfg.MaxTitleBytes); err != nil {
		return nil, err
	}
	if err := s.validateText(req.Summary); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Summary) == "" {
		return nil, Validation("summary is required")
	}
	var err error
	req.Tags, err = normalizeKnowledgeTags(req.Tags)
	if err != nil {
		return nil, err
	}
	labels := map[string]string{"kind": "knowledge"}
	for _, tag := range req.Tags {
		labels["tag."+tag] = "1"
	}
	if _, err := s.normalizeLabels(labels); err != nil {
		return nil, err
	}
	req.Links, err = normalizeKnowledgeLinks(req.Links)
	if err != nil {
		return nil, err
	}
	if idem != nil {
		idem.Request = req
	}
	return s.boardMutation(ctx, p, boardID, idem, func(b *btx) (*Result, error) {
		ch, err := b.channelForPost(req.Channel)
		if err != nil {
			return nil, err
		}
		body, err := b.insertThread(ch, CreateThreadRequest{Channel: req.Channel, Title: req.Title, Text: req.Summary, Labels: labels}, "", "")
		if err != nil {
			return nil, err
		}
		v := b.knowledgeReader()
		if _, err := b.storeKnowledgeLinks(v, body.Thread.ID, req.Links); err != nil {
			return nil, err
		}
		f := KnowledgeFinding{
			ThreadID: body.Thread.ID, BoardID: boardID, ChannelPath: ch.Path,
			Title: req.Title, Summary: req.Summary, Tags: req.Tags, AuthorActorID: p.ActorID,
			CreatedAt: b.now, UpdatedAt: b.now, Links: []KnowledgeLink{},
		}
		f, err = v.project(ctx, f)
		if err != nil {
			return nil, err
		}
		return &Result{Status: 201, ResourceType: "knowledge", ResourceID: f.ThreadID, Body: f}, nil
	})
}

func (s *Service) AddKnowledgeLinks(ctx context.Context, p *Principal, boardID, id string, idem *Idem, links []KnowledgeLink) (*Result, error) {
	links, err := normalizeKnowledgeLinks(links)
	if err != nil {
		return nil, err
	}
	if len(links) == 0 {
		return nil, Validation("at least one link is required")
	}
	if idem != nil {
		idem.Request = links
	}
	return s.boardMutation(ctx, p, boardID, idem, func(b *btx) (*Result, error) {
		v := b.knowledgeReader()
		f, err := v.finding(ctx, id)
		if err != nil {
			return nil, err
		}
		if !b.policy.Has(f.ChannelPath, authz.Post) {
			return nil, Forbidden("post required in %q", f.ChannelPath)
		}
		changed, err := b.storeKnowledgeLinks(v, id, links)
		if err != nil {
			return nil, err
		}
		if changed {
			t, err := b.touchLinkedThread(id)
			if err != nil {
				return nil, err
			}
			f.UpdatedAt = t.UpdatedAt
		}
		f, err = v.project(ctx, f)
		if err != nil {
			return nil, err
		}
		return &Result{Status: 200, ResourceType: "knowledge", ResourceID: id, Body: f}, nil
	})
}

func (s *Service) SearchKnowledge(ctx context.Context, p *Principal, boardID string, q KnowledgeQuery, after int64, limit int) (*KnowledgePage, error) {
	if len(q.Query) > 1024 || !utf8.ValidString(q.Query) {
		return nil, Validation("q must be valid UTF-8 of at most 1024 bytes")
	}
	if after < 0 || limit < 1 || limit > s.Cfg.MaxPageSize {
		return nil, Validation("invalid knowledge page size or position")
	}
	if q.Channel != "" {
		if err := authz.ValidatePath(q.Channel); err != nil {
			return nil, Validation("channel: %s", err)
		}
	}
	var err error
	q.Tags, err = normalizeKnowledgeTags(q.Tags)
	if err != nil {
		return nil, err
	}
	if (q.TargetKind == "") != (q.Target == "") {
		return nil, Validation("target_kind and target must be used together")
	}
	var target KnowledgeLink
	if q.TargetKind != "" {
		target, err = normalizeKnowledgeLink(KnowledgeLink{Kind: q.TargetKind, Target: q.Target})
		if err != nil {
			return nil, err
		}
	}
	page := KnowledgePage{Findings: []KnowledgeFinding{}}
	err = s.readKnowledge(ctx, p, boardID, func(v knowledgeReader) error {
		if target.Kind != "" {
			visible, err := v.resolveLinks(ctx, []KnowledgeLink{target})
			if err != nil {
				return err
			}
			if _, ok := visible[target]; !ok {
				return NotFound("link target")
			}
		}
		ids := []string{}
		for _, ch := range v.chans {
			if (q.Channel == "" || ch.Path == q.Channel) && v.policy.Has(ch.Path, authz.Read) {
				ids = append(ids, ch.ID)
			}
		}
		if len(ids) == 0 {
			return nil
		}
		return v.search(ctx, q, ids, target, after, limit, &page)
	})
	if err != nil {
		return nil, err
	}
	return &page, nil
}

func (v knowledgeReader) search(ctx context.Context, q KnowledgeQuery, channels []string, target KnowledgeLink, after int64, limit int, page *KnowledgePage) error {
	sql := findingSQL + " AND t.channel_id = ANY($2::text[]) AND t.created_position>$3"
	args := []any{v.boardID, channels, after}
	if target.Kind != "" {
		sql += " AND EXISTS (SELECT 1 FROM knowledge_links l WHERE l.board_id=t.board_id AND l.thread_id=t.id AND l.kind=$4 AND l.target=$5)"
		args = append(args, target.Kind, target.Target)
	}
	for _, tag := range q.Tags {
		args = append(args, "tag."+tag)
		sql += fmt.Sprintf(" AND EXISTS (SELECT 1 FROM message_labels l WHERE l.message_id=t.root_message_id AND l.key=$%d AND l.value='1')", len(args))
	}
	// Filter words in Go for identical Unicode lowercase behavior on both
	// backends. Bound every database fetch when matches are far apart.
	words := strings.Fields(strings.ToLower(q.Query))
	batchSize := limit + 1
	if len(words) > 0 {
		batchSize = max(batchSize, 64)
	}
	args = append(args, batchSize)
	sql += fmt.Sprintf(" ORDER BY t.created_position LIMIT $%d", len(args))
	var lastMatch, lastExamined int64
	remaining := 512
	for {
		fetch := min(batchSize, remaining)
		args[len(args)-1] = fetch
		rows, err := v.q.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		scanned := 0
		for rows.Next() {
			f, pos, err := scanFinding(rows)
			if err != nil {
				rows.Close()
				return err
			}
			scanned++
			lastExamined = pos
			if !matchesKnowledge(f, words) {
				continue
			}
			if len(page.Findings) == limit {
				token := encodePageToken(lastMatch)
				page.NextPageToken = &token
				break
			}
			page.Findings = append(page.Findings, f)
			lastMatch = pos
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if scanned < fetch || page.NextPageToken != nil {
			break
		}
		remaining -= scanned
		if remaining == 0 {
			token := encodePageToken(lastExamined)
			page.NextPageToken = &token
			break
		}
		args[2] = lastExamined
	}
	return v.attachLinks(ctx, page.Findings)
}

func matchesKnowledge(f KnowledgeFinding, words []string) bool {
	if len(words) == 0 {
		return true
	}
	text := strings.ToLower(f.Title + " " + f.Summary + " " + strings.Join(f.Tags, " "))
	for _, word := range words {
		if !strings.Contains(text, word) {
			return false
		}
	}
	return true
}

func (b *btx) touchLinkedThread(id string) (*ThreadView, error) {
	if _, err := b.Exec(b.ctx, "UPDATE threads SET revision=revision+1,updated_at=$2 WHERE id=$1", id, b.now); err != nil {
		return nil, err
	}
	t, err := loadThread(b.ctx, b, b.board.ID, id, b.chans, false)
	if err != nil {
		return nil, err
	}
	if _, err := b.emit(PendingEvent{
		Type: "thread.updated", ChannelID: t.ChannelID, ThreadID: id,
		ResourceType: "thread", ResourceID: id, Revision: t.Revision,
		Payload: map[string]any{"thread": t},
		Facets:  []events.Facet{{ThreadScope: true, ChannelPath: t.ChannelPath, ThreadID: id, RootLabels: t.Labels}},
	}); err != nil {
		return nil, err
	}
	return &t, nil
}
