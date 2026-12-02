package httpapi

import (
	"net/http"

	"github.com/dustywusty/yak/internal/domain"
	"github.com/dustywusty/yak/sdk/go/yak"
)

func (a *API) linkRoutes() {
	const path = "/v1/boards/{board_id}/links"
	a.mux.HandleFunc("GET "+path, a.authed(func(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
		q := r.URL.Query()
		for k, values := range q {
			switch k {
			case "state", "delivery", "recipient", "relation", "url", "item", "limit", "page_token":
			default:
				return domain.Validation("unknown link filter %q", k)
			}
			if len(values) != 1 {
				return domain.Validation("repeated filter %q", k)
			}
		}
		after, limit, err := pageArgs(r, a.S)
		if err != nil {
			return err
		}
		page, err := a.S.ListBoardLinks(r.Context(), p, r.PathValue("board_id"), yak.LinkFilter{Delivery: q.Get("delivery"), State: q.Get("state"), Recipient: q.Get("recipient"), Relation: q.Get("relation"), Item: q.Get("item"), URL: q.Get("url")}, after, limit)
		if err != nil {
			return err
		}
		return writeJSON(w, 200, page)
	}))
	write := a.authed(func(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
		board := r.PathValue("board_id")
		i, err := idem(r, board)
		if err != nil {
			return err
		}
		var res *domain.Result
		id := r.PathValue("link_id")
		if r.Pattern == "POST "+path+"/{link_id}/reply" {
			var in yak.ReplyAction
			if err := decode(r, &in); err != nil {
				return err
			}
			res, err = a.S.ActOnReply(r.Context(), p, board, id, i, in)
		} else if id != "" {
			var in yak.LinkUpdate
			if err := decode(r, &in); err != nil {
				return err
			}
			res, err = a.S.UpdateBoardLink(r.Context(), p, board, id, i, in)
		} else {
			var in yak.NewLink
			if err := decode(r, &in); err != nil {
				return err
			}
			res, err = a.S.AddBoardLink(r.Context(), p, board, i, in)
		}
		if err != nil {
			return err
		}
		return a.respond(w, r, p, board, res)
	})
	a.mux.HandleFunc("POST "+path, write)
	a.mux.HandleFunc("POST "+path+"/{link_id}", write)
	a.mux.HandleFunc("POST "+path+"/{link_id}/reply", write)
}
