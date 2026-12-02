package domain

import (
	"context"
	"github.com/dustywusty/yak/internal/authz"
	"github.com/dustywusty/yak/sdk/go/yak"
	"strings"
)

// A delivery belongs to one exact source message. Reserving it at a specific
// revision prevents two coordinators from sending the same queued answer.
func (s *Service) ActOnReply(ctx context.Context, p *Principal, board, id string, i *Idem, in yak.ReplyAction) (*Result, error) {
	in.Text = strings.TrimSpace(in.Text)
	if len(in.Text) > 4096 || strings.IndexByte(in.Text, 0) >= 0 || in.Revision < 1 {
		return nil, Validation("supply the current revision and at most 4096 bytes of reply text")
	}
	var err error
	if in.EvidenceURL != "" {
		in.EvidenceURL, err = normalizeBoardURL(in.EvidenceURL)
		if err != nil {
			return nil, err
		}
	}
	if in.ReceiptURL != "" {
		in.ReceiptURL, err = normalizeBoardURL(in.ReceiptURL)
		if err != nil {
			return nil, err
		}
	}
	if i != nil {
		i.Request = in
	}
	result, err := s.boardMutation(ctx, p, board, i, func(b *btx) (*Result, error) {
		l, err := b.knowledgeReader().boardLink(ctx, id)
		if err != nil {
			return nil, err
		}
		if !b.policy.Has(l.Channel, authz.Post) || !b.policy.Has(l.Channel, authz.TaskManage) {
			return nil, Forbidden("posting and task management required for outgoing replies")
		}
		if l.Revision != in.Revision {
			return nil, revisionConflict(l.Revision, "link")
		}
		if l.State != "waiting" || l.Recipient == "" {
			return nil, Validation("outgoing replies require an open follow-up with a recipient")
		}
		if in.Action != "confirm" && in.ReceiptURL != "" {
			return nil, Validation("a receipt belongs to a confirmed send")
		}
		switch in.Action {
		case "draft", "verify", "queue":
			if l.Delivery != "" && l.Delivery != "draft" {
				return nil, Validation("the answer is already queued or reserved")
			}
			if in.Action == "queue" && l.Delivery != "draft" {
				return nil, Validation("only a reviewed draft can be queued")
			}
			if in.Action != "queue" && !in.DirectAsk {
				return nil, Validation("verify that the source is a direct ask before drafting or queuing an answer")
			}
			if in.Action != "queue" && in.Text == "" {
				return nil, Validation("supply the exact proposed answer")
			}
			if in.Action == "verify" && in.EvidenceURL == "" {
				return nil, Validation("automatic answers require a verified evidence URL")
			}
			if in.Text != "" {
				l.Draft = in.Text
			}
			if in.Action != "queue" || in.EvidenceURL != "" {
				l.EvidenceURL = in.EvidenceURL
			}
			l.Delivery = "draft"
			if in.Action != "draft" {
				l.Delivery = "queued"
			}
		case "take", "release", "confirm":
			if in.DirectAsk || in.Text != "" || in.EvidenceURL != "" {
				return nil, Validation("a sender must use the reserved answer without changes")
			}
			switch in.Action {
			case "take":
				if l.Delivery != "queued" {
					return nil, Validation("only a queued answer can be reserved")
				}
				l.Delivery = "sending"
				l.SenderID = &p.ActorID
			case "release":
				if l.Delivery != "queued" && l.Delivery != "sending" {
					return nil, Validation("only queued or reserved answers can return to review")
				}
				if l.Delivery == "sending" && (l.SenderID == nil || *l.SenderID != p.ActorID) {
					return nil, Forbidden("only the reserving sender can release this answer")
				}
				l.Delivery = "draft"
				l.SenderID = nil
			case "confirm":
				if l.Delivery != "sending" || l.SenderID == nil || *l.SenderID != p.ActorID || in.ReceiptURL == "" {
					return nil, Validation("confirm your reserved answer with the external reply permalink")
				}
				l.Delivery = "sent"
				l.State = "replied"
				l.LastReply = l.Draft
				l.ReceiptURL = in.ReceiptURL
				l.RepliedBy = &p.ActorID
				l.RepliedAt = &b.now
			}
		default:
			return nil, Validation("unknown reply action")
		}
		_, err = b.Exec(ctx, `UPDATE board_links SET state=$2,delivery=$3,draft=$4,evidence_url=$5,sender_id=$6,receipt_url=$7,last_reply=$8,replied_by=$9,replied_at=$10,revision=revision+1 WHERE id=$1`, id, l.State, l.Delivery, l.Draft, l.EvidenceURL, l.SenderID, l.ReceiptURL, l.LastReply, l.RepliedBy, l.RepliedAt)
		if err != nil {
			return nil, err
		}
		if _, err = b.touchLinkedThread(l.ThreadID); err != nil {
			return nil, err
		}
		l, err = b.knowledgeReader().boardLink(ctx, id)
		return &Result{Status: 200, ResourceType: "board_link", ResourceID: id, Body: l}, err
	})
	// An idempotent replay normally returns the current projection. A stale
	// reservation receipt must never authorize a new or different send.
	if err == nil && result.Replayed && in.Action == "take" {
		var current yak.BoardLink
		e := s.readKnowledge(ctx, p, board, func(v knowledgeReader) error {
			var e error
			current, e = v.boardLink(ctx, id)
			if e == nil && (!v.policy.Has(current.Channel, authz.Post) || !v.policy.Has(current.Channel, authz.TaskManage)) {
				return Forbidden("posting and task management required for outgoing replies")
			}
			return e
		})
		if e != nil {
			return nil, e
		}
		if current.Delivery != "sending" || current.SenderID == nil || *current.SenderID != p.ActorID || current.Revision != in.Revision+1 {
			return nil, revisionConflict(current.Revision, "link")
		}
		result.Body = current
	}
	return result, err
}
