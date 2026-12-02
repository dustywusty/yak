package domain

import (
	"cmp"
	"context"
	"net"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dustywusty/yak/internal/authz"
)

const maxKnowledgeLinks = 64

type KnowledgeLink struct {
	Kind   string `json:"kind"`
	Target string `json:"target"`
	Title  string `json:"title,omitempty"`
}

func normalizeKnowledgeLink(l KnowledgeLink) (KnowledgeLink, error) {
	l.Kind = strings.ToLower(strings.TrimSpace(l.Kind))
	l.Target = strings.TrimSpace(l.Target)
	if l.Title != "" {
		return l, Validation("link titles are set by the server")
	}
	if l.Target == "" || len(l.Target) > 2048 || !utf8.ValidString(l.Target) || strings.ContainsFunc(l.Target, unicode.IsControl) {
		return l, Validation("link target must be 1..2048 bytes of UTF-8 without control characters")
	}
	switch l.Kind {
	case "task", "thread", "message", "finding":
	case "channel":
		if err := authz.ValidatePath(l.Target); err != nil {
			return l, Validation("channel target: %s", err)
		}
	case "url":
		u, err := url.Parse(l.Target)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || strings.Contains(l.Target, "\\") || strings.ContainsFunc(l.Target, unicode.IsSpace) {
			return l, Validation("source must be an absolute HTTP(S) URL without credentials")
		}
		// yak up prints a one-use sign-in URL before opening the board.
		// Pasting that URL as evidence would distribute its bearer secret.
		if strings.HasPrefix(u.Fragment, "local=") && (strings.EqualFold(u.Hostname(), "localhost") || strings.HasSuffix(strings.ToLower(strings.TrimSuffix(u.Hostname(), ".")), ".localhost") || net.ParseIP(u.Hostname()).IsLoopback()) {
			return l, Validation("open the board first, then copy the link to the finding, task or post")
		}
		u.Host = strings.ToLower(u.Host)
		if (u.Scheme == "https" && u.Port() == "443") || (u.Scheme == "http" && u.Port() == "80") {
			host, _, err := net.SplitHostPort(u.Host)
			if err != nil {
				return l, Validation("invalid URL host")
			}
			u.Host = host
			if strings.Contains(host, ":") {
				u.Host = "[" + host + "]"
			}
		}
		l.Target = u.String()
		if len(l.Target) > 2048 {
			return l, Validation("encoded URL exceeds 2048 bytes")
		}
	default:
		return l, Validation("unknown knowledge link kind %q", l.Kind)
	}
	return l, nil
}

func normalizeKnowledgeLinks(input []KnowledgeLink) ([]KnowledgeLink, error) {
	if len(input) > maxKnowledgeLinks {
		return nil, E(413, "limit_exceeded", "at most %d links per request", maxKnowledgeLinks)
	}
	out := make([]KnowledgeLink, 0, len(input))
	for _, link := range input {
		normalized, err := normalizeKnowledgeLink(link)
		if err != nil {
			return nil, err
		}
		out = append(out, normalized)
	}
	slices.SortFunc(out, func(a, b KnowledgeLink) int {
		if n := cmp.Compare(a.Kind, b.Kind); n != 0 {
			return n
		}
		return cmp.Compare(a.Target, b.Target)
	})
	return slices.Compact(out), nil
}

// resolveLinks checks each distinct target once for a whole page. Both write
// validation and read projection use the same board-scoped, live target lookup.
// Titles are obtained from the containing thread (including for message links).
func (v knowledgeReader) resolveLinks(ctx context.Context, links []KnowledgeLink) (map[KnowledgeLink]KnowledgeLink, error) {
	visible := make(map[KnowledgeLink]KnowledgeLink, len(links))
	groups := map[string][]string{}
	for _, l := range links {
		switch l.Kind {
		case "url":
			visible[l] = l
		case "channel":
			if ch, ok := v.chans[l.Target]; ok && v.policy.Has(ch.Path, authz.Read) {
				visible[l] = KnowledgeLink{Kind: l.Kind, Target: l.Target, Title: ch.Path}
			}
		default:
			groups[l.Kind] = append(groups[l.Kind], l.Target)
		}
	}
	for kind, targets := range groups {
		idColumn := "t.id"
		joins := ""
		switch kind {
		case "task":
			joins = " JOIN tasks tk ON tk.thread_id=t.id"
			idColumn = "tk.id"
		case "message":
			joins = " JOIN messages m ON m.thread_id=t.id AND m.deleted_at IS NULL"
			idColumn = "m.id"
		case "finding":
			joins = knowledgeLabelJoin
		}
		sql := "SELECT " + idColumn + ", t.title, c.path FROM threads t" + liveRootJoin + joins +
			" JOIN channels c ON c.id=t.channel_id WHERE t.board_id=$1 AND " + idColumn + " = ANY($2::text[])"
		rows, err := v.q.Query(ctx, sql, v.boardID, sortedUnique(targets))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			l := KnowledgeLink{Kind: kind}
			var path string
			if err := rows.Scan(&l.Target, &l.Title, &path); err != nil {
				rows.Close()
				return nil, err
			}
			if v.policy.Has(path, authz.Read) {
				visible[KnowledgeLink{Kind: kind, Target: l.Target}] = l
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return visible, nil
}

// attachLinks never copies unverified target IDs into wire resources or events.
func (v knowledgeReader) attachLinks(ctx context.Context, findings []KnowledgeFinding) error {
	if len(findings) == 0 {
		return nil
	}
	ids := make([]string, 0, len(findings))
	byID := make(map[string]*KnowledgeFinding, len(findings))
	for i := range findings {
		f := &findings[i]
		ids = append(ids, f.ThreadID)
		byID[f.ThreadID] = f
	}
	rows, err := v.q.Query(ctx, `SELECT thread_id, kind, target FROM knowledge_links
		WHERE board_id=$1 AND thread_id = ANY($2::text[]) ORDER BY thread_id, kind, target`, v.boardID, ids)
	if err != nil {
		return err
	}
	var links []KnowledgeLink
	var sources []string
	for rows.Next() {
		var source string
		var l KnowledgeLink
		if err := rows.Scan(&source, &l.Kind, &l.Target); err != nil {
			rows.Close()
			return err
		}
		links = append(links, l)
		sources = append(sources, source)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	visible, err := v.resolveLinks(ctx, links)
	if err != nil {
		return err
	}
	for i, l := range links {
		if verified, ok := visible[l]; ok {
			f := byID[sources[i]]
			f.Links = append(f.Links, verified)
		}
	}
	return nil
}

func (b *btx) storeKnowledgeLinks(reader knowledgeReader, id string, links []KnowledgeLink) (bool, error) {
	if len(links) == 0 {
		return false, nil
	}
	visible, err := reader.resolveLinks(b.ctx, links)
	if err != nil {
		return false, err
	}
	changed := false
	for _, l := range links {
		if (l.Kind == "thread" || l.Kind == "finding") && l.Target == id {
			return false, Validation("a finding cannot link to itself")
		}
		if _, ok := visible[l]; !ok {
			return false, NotFound("link target")
		}
		tag, err := b.Exec(b.ctx, `INSERT INTO knowledge_links(board_id,thread_id,kind,target) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, b.board.ID, id, l.Kind, l.Target)
		if err != nil {
			return false, err
		}
		changed = changed || tag.RowsAffected() > 0
	}
	if changed {
		var n int
		if err := b.QueryRow(b.ctx, "SELECT count(*) FROM knowledge_links WHERE board_id=$1 AND thread_id=$2", b.board.ID, id).Scan(&n); err != nil {
			return false, err
		}
		if n > maxKnowledgeLinks {
			return false, E(413, "limit_exceeded", "at most %d links per finding", maxKnowledgeLinks)
		}
	}
	return changed, nil
}
