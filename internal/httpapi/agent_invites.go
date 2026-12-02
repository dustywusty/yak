package httpapi

import (
	"encoding/json"
	"net/http"

	"github.com/dustywusty/yak/internal/domain"
)

func (a *API) agentInviteRoutes() {
	a.mux.HandleFunc("POST /v1/boards/{board_id}/agent-invites", a.authed(func(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
		w.Header().Set("Cache-Control", "no-store")
		boardID := r.PathValue("board_id")
		key, err := idem(r, boardID)
		if err != nil {
			return err
		}
		var wire struct {
			Channel  string          `json:"channel"`
			ReadOnly json.RawMessage `json:"read_only"`
		}
		if err := decode(r, &wire); err != nil {
			return err
		}
		req := domain.CreateAgentInviteRequest{Channel: wire.Channel}
		switch string(wire.ReadOnly) {
		case "", "false":
		case "true":
			req.ReadOnly = true
		default:
			return domain.Validation("read_only must be a boolean")
		}
		out, err := a.S.CreateAgentInvite(r.Context(), p, boardID, key, req)
		if err != nil {
			return err
		}
		if out.Replayed {
			w.Header().Set("Idempotent-Replayed", "true")
			return domain.E(http.StatusConflict, "invite_unavailable", "the invite secret was returned on first issue; create a new invite if you lost the file")
		}
		return writeJSON(w, out.Status, out.Body)
	}))

	a.mux.HandleFunc("POST /v1/agent-invites/redeem", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var req domain.RedeemAgentInviteRequest
		if err := decode(r, &req); err != nil {
			a.problem(w, r, err)
			return
		}
		joined, err := a.S.RedeemAgentInvite(r.Context(), req)
		if err != nil {
			a.problem(w, r, err)
			return
		}
		if err := writeJSON(w, http.StatusCreated, joined); err != nil {
			a.Log.Warn("agent join response interrupted", "request_id", r.Context().Value(requestIDKey))
		}
	})
}
