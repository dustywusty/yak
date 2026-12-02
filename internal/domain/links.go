package domain

import (
	"context"
	"errors"
	"strings"
	"unicode"

	"github.com/dustywusty/yak/internal/authz"
	"github.com/dustywusty/yak/internal/ids"
	"github.com/dustywusty/yak/sdk/go/yak"
	"github.com/jackc/pgx/v5"
)

const boardLinkSelect = `SELECT l.id,t.id,task.id,t.title,c.path,l.url,l.relation,l.recipient,l.state,l.delivery,l.draft,l.evidence_url,l.sender_id,l.receipt_url,l.last_reply,l.replied_at,l.replied_by,l.revision,l.position
 FROM board_links l JOIN threads t ON t.id=l.thread_id AND t.board_id=l.board_id JOIN channels c ON c.id=t.channel_id LEFT JOIN tasks task ON task.thread_id=t.id` + liveRootJoin + " WHERE l.board_id=$1"

func scanBoardLink(row pgx.Row) (yak.BoardLink, int64, error) {
	var l yak.BoardLink
	var pos int64
	err := row.Scan(&l.ID, &l.ThreadID, &l.TaskID, &l.Title, &l.Channel, &l.URL, &l.Relation, &l.Recipient, &l.State, &l.Delivery, &l.Draft, &l.EvidenceURL, &l.SenderID, &l.ReceiptURL, &l.LastReply, &l.RepliedAt, &l.RepliedBy, &l.Revision, &pos)
	return l, pos, err
}

func (v knowledgeReader) boardLink(ctx context.Context, id string) (yak.BoardLink, error) {
	l, _, err := scanBoardLink(v.q.QueryRow(ctx, boardLinkSelect+" AND l.id=$2", v.boardID, id))
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !v.policy.Has(l.Channel, authz.Read)) {
		return l, NotFound("link")
	}
	return l, err
}

func (s *Service) GetBoardLink(ctx context.Context, p *Principal, board, id string) (*yak.BoardLink, error) {
	var l yak.BoardLink
	err := s.readKnowledge(ctx, p, board, func(v knowledgeReader) error {
		var err error
		l, err = v.boardLink(ctx, id)
		return err
	})
	return &l, err
}

func normalizeBoardURL(raw string) (string, error) {
	l, err := normalizeKnowledgeLink(KnowledgeLink{Kind: "url", Target: raw})
	return l.Target, err
}

func (s *Service) AddBoardLink(ctx context.Context, p *Principal, board string, i *Idem, in yak.NewLink) (*Result, error) {
	var err error
	in.URL, err = normalizeBoardURL(in.URL)
	if err != nil {
		return nil, err
	}
	if in.Relation == "" {
		in.Relation = "reference"
	}
	in.Recipient = strings.TrimSpace(in.Recipient)
	if !knowledgeTag.MatchString(in.Relation) || in.Item == "" || len(in.Recipient) > 256 || strings.ContainsFunc(in.Recipient, unicode.IsControl) {
		return nil, Validation("supply an item, a lowercase relation of at most 60 characters, and a recipient of at most 256 bytes")
	}
	if i != nil {
		i.Request = in
	}
	return s.boardMutation(ctx, p, board, i, func(b *btx) (*Result, error) {
		var thread, path string
		err := b.QueryRow(ctx, "SELECT t.id,c.path FROM threads t JOIN channels c ON c.id=t.channel_id"+liveRootJoin+" WHERE t.board_id=$1 AND t.id=COALESCE((SELECT thread_id FROM tasks WHERE board_id=$1 AND id=$2),$2)", board, in.Item).Scan(&thread, &path)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !b.policy.Has(path, authz.Read)) {
			return nil, NotFound("item")
		}
		if err != nil {
			return nil, err
		}
		if !b.policy.Has(path, authz.Post) {
			return nil, Forbidden("post required in %q", path)
		}
		state := "reference"
		if in.Recipient != "" {
			state = "waiting"
		}
		id := ids.New("lnk")
		inserted, err := b.Exec(ctx, `INSERT INTO board_links(id,board_id,thread_id,relation,url,recipient,state) VALUES($1,$2,$3,$4,$5,$6,$7)
  ON CONFLICT(board_id,thread_id,relation,url,recipient) DO NOTHING`, id, board, thread, in.Relation, in.URL, in.Recipient, state)
		if err != nil {
			return nil, err
		}
		status := 201
		if inserted.RowsAffected() == 0 {
			status = 200
			if err = b.QueryRow(ctx, "SELECT id FROM board_links WHERE board_id=$1 AND thread_id=$2 AND relation=$3 AND url=$4 AND recipient=$5", board, thread, in.Relation, in.URL, in.Recipient).Scan(&id); err != nil {
				return nil, err
			}
		} else if _, err = b.touchLinkedThread(thread); err != nil {
			return nil, err
		}
		l, err := b.knowledgeReader().boardLink(ctx, id)
		return &Result{Status: status, ResourceType: "board_link", ResourceID: id, Body: l}, err
	})
}

func (s *Service) UpdateBoardLink(ctx context.Context, p *Principal, board, id string, i *Idem, in yak.LinkUpdate) (*Result, error) {
	in.Reply = strings.TrimSpace(in.Reply)
	if in.Revision < 1 || (in.State != "waiting" && in.State != "replied") || (in.State == "replied" && in.Reply == "") || len(in.Reply) > 4096 || strings.IndexByte(in.Reply, 0) >= 0 {
		return nil, Validation("use the current revision and waiting or replied; closing requires a reply summary of at most 4096 bytes")
	}
	if i != nil {
		i.Request = in
	}
	return s.boardMutation(ctx, p, board, i, func(b *btx) (*Result, error) {
		l, err := b.knowledgeReader().boardLink(ctx, id)
		if err != nil {
			return nil, err
		}
		if !b.policy.Has(l.Channel, authz.Post) {
			return nil, Forbidden("post required in %q", l.Channel)
		}
		if l.Revision != in.Revision {
			return nil, revisionConflict(l.Revision, "link")
		}
		if l.Delivery != "" {
			return nil, Validation("use the reply workflow for a drafted answer")
		}
		if l.Recipient == "" {
			return nil, Validation("this reference has no follow-up recipient")
		}
		if in.Reply != "" {
			_, err = b.Exec(ctx, "UPDATE board_links SET state=$2,last_reply=$3,replied_at=$4,replied_by=$5,revision=revision+1 WHERE id=$1", id, in.State, in.Reply, b.now, p.ActorID)
		} else {
			_, err = b.Exec(ctx, "UPDATE board_links SET state=$2,revision=revision+1 WHERE id=$1", id, in.State)
		}
		if err != nil {
			return nil, err
		}
		if _, err = b.touchLinkedThread(l.ThreadID); err != nil {
			return nil, err
		}
		l, err = b.knowledgeReader().boardLink(ctx, id)
		return &Result{Status: 200, ResourceType: "board_link", ResourceID: id, Body: l}, err
	})
}

func (s *Service) ListBoardLinks(ctx context.Context, p *Principal, board string, in yak.LinkFilter, after int64, limit int) (*yak.LinkPage, error) {
	page := yak.LinkPage{Links: []yak.BoardLink{}}
	if in.State != "" && in.State != "reference" && in.State != "waiting" && in.State != "replied" {
		return nil, Validation("unknown link state")
	}
	if in.Delivery != "" && in.Delivery != "draft" && in.Delivery != "queued" && in.Delivery != "sending" && in.Delivery != "sent" {
		return nil, Validation("unknown delivery state")
	}
	if in.URL != "" {
		var err error
		in.URL, err = normalizeBoardURL(in.URL)
		if err != nil {
			return nil, err
		}
	}
	err := s.readKnowledge(ctx, p, board, func(v knowledgeReader) error {
		channels := []string{}
		for _, ch := range v.chans {
			if v.policy.Has(ch.Path, authz.Read) {
				channels = append(channels, ch.ID)
			}
		}
		if len(channels) == 0 {
			return nil
		}
		query := boardLinkSelect + ` AND t.channel_id = ANY($2::text[]) AND l.position>$3
 AND ($4='' OR l.state=$4) AND ($5='' OR l.url=$5) AND ($6='' OR l.relation=$6)
 AND ($7='' OR t.id=$7 OR task.id=$7)
 AND ($8='' OR l.recipient=$8) AND ($9='' OR l.delivery=$9) ORDER BY l.position LIMIT $10`
		rows, err := v.q.Query(ctx, query, board, channels, after, in.State, in.URL, in.Relation, in.Item, in.Recipient, in.Delivery, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		var last int64
		for rows.Next() {
			l, pos, err := scanBoardLink(rows)
			if err != nil {
				return err
			}
			if len(page.Links) == limit {
				token := encodePageToken(last)
				page.NextPageToken = &token
				break
			}
			page.Links = append(page.Links, l)
			last = pos
		}
		return rows.Err()
	})
	return &page, err
}
