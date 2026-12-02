package httpapi

import (
	"net/http"

	"github.com/dustywusty/yak/internal/domain"
)

func (a *API) knowledgeRoutes() {
	const path = "/v1/boards/{board_id}/knowledge"
	a.mux.HandleFunc("GET "+path, a.authed(func(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
		q := r.URL.Query()
		for key, values := range q {
			switch key {
			case "tag":
			case "q", "channel", "target_kind", "target", "limit", "page_token":
				if len(values) != 1 {
					return domain.Validation("repeated knowledge query parameter %q", key)
				}
			default:
				return domain.Validation("unsupported knowledge query parameter %q", key)
			}
		}
		after, limit, err := pageArgs(r, a.S)
		if err != nil {
			return err
		}
		page, err := a.S.SearchKnowledge(r.Context(), p, r.PathValue("board_id"), domain.KnowledgeQuery{
			Query: q.Get("q"), Channel: q.Get("channel"), Tags: q["tag"], TargetKind: q.Get("target_kind"), Target: q.Get("target"),
		}, after, limit)
		if err != nil {
			return err
		}
		return writeJSON(w, http.StatusOK, page)
	}))
	a.mux.HandleFunc("GET "+path+"/{thread_id}", a.authed(func(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
		after, limit, err := pageArgs(r, a.S)
		if err != nil {
			return err
		}
		ctx, board, id := r.Context(), r.PathValue("board_id"), r.PathValue("thread_id")
		discussion, err := a.S.ReadKnowledge(ctx, p, board, id, after, limit)
		if err != nil {
			return err
		}
		return writeJSON(w, http.StatusOK, discussion)
	}))
	a.mux.HandleFunc("POST "+path, a.authed(func(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
		board := r.PathValue("board_id")
		var req domain.CreateKnowledgeRequest
		if err := decode(r, &req); err != nil {
			return err
		}
		i, err := idem(r, board)
		if err != nil {
			return err
		}
		result, err := a.S.CreateKnowledge(r.Context(), p, board, i, req)
		if err != nil {
			return err
		}
		return a.respond(w, r, p, board, result)
	}))
	a.mux.HandleFunc("POST "+path+"/{thread_id}/links", a.authed(func(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
		board := r.PathValue("board_id")
		var req struct {
			Links []domain.KnowledgeLink `json:"links"`
		}
		if err := decode(r, &req); err != nil {
			return err
		}
		i, err := idem(r, board)
		if err != nil {
			return err
		}
		result, err := a.S.AddKnowledgeLinks(r.Context(), p, board, r.PathValue("thread_id"), i, req.Links)
		if err != nil {
			return err
		}
		return a.respond(w, r, p, board, result)
	}))
}
