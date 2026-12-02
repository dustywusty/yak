package httpapi

import (
	"net/http"

	"github.com/dustywusty/yak/internal/domain"
)

// EnableLocalDirectory mounts the directory only on the embedded yak up API.
func (a *API) EnableLocalDirectory(workspace *domain.LocalWorkspace) {
	const path = "/local/directory"
	a.mux.HandleFunc("GET "+path, a.authed(func(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
		projects, err := a.S.LocalDirectory(r.Context(), workspace, p)
		if err != nil {
			return err
		}
		return writeJSON(w, http.StatusOK, map[string]any{"boards": projects})
	}))
	a.mux.HandleFunc("POST "+path, a.authed(func(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
		key, err := idem(r, "server")
		if err != nil {
			return err
		}
		var req domain.DirectoryCreateRequest
		if err := decode(r, &req); err != nil {
			return err
		}
		res, err := a.S.CreateDirectoryBoard(r.Context(), workspace, p, key, req)
		if err != nil {
			return err
		}
		if res.Replayed {
			w.Header().Set("Idempotent-Replayed", "true")
		}
		return writeJSON(w, res.Status, res.Body)
	}))
	a.mux.HandleFunc("POST "+path+"/{board}/join", a.authed(func(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
		if err := decode(r, &struct{}{}); err != nil {
			return err
		}
		project, err := a.S.JoinDirectoryBoard(r.Context(), workspace, p, r.PathValue("board"))
		if err != nil {
			return err
		}
		return writeJSON(w, http.StatusOK, project)
	}))
	a.mux.HandleFunc("POST "+path+"/{board}/access", a.authed(func(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
		w.Header().Set("Cache-Control", "no-store")
		if err := decode(r, &struct{}{}); err != nil {
			return err
		}
		issued, err := a.S.DirectoryBoardAccess(r.Context(), workspace, p, r.PathValue("board"))
		if err != nil {
			return err
		}
		return writeJSON(w, http.StatusOK, issued)
	}))
}
