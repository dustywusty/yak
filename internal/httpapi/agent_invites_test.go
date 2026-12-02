package httpapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dustywusty/yak/internal/domain"
	"github.com/dustywusty/yak/internal/ids"
	"github.com/dustywusty/yak/internal/sqlite"
)

func TestAgentInviteHTTP(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "board.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	service := domain.New(db, domain.DefaultConfig())
	local, err := service.OpenLocalWorkspace(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	api := New(service, slog.New(slog.NewTextHandler(io.Discard, nil)))
	request := func(method, path, token, key string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(b))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if key != "" {
			r.Header.Set("Idempotency-Key", key)
		}
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s returned %d, want %d", method, path, w.Code, status)
		}
		return w
	}

	create := "/v1/boards/" + local.BoardID + "/agent-invites"
	redeem := "/v1/agent-invites/redeem"
	req := map[string]any{"channel": "general"}
	request("POST", create, "", "create", req, http.StatusUnauthorized)
	request("POST", create, local.Token, "", req, http.StatusBadRequest)
	request("POST", create, local.Token, "null-access", map[string]any{"channel": "general", "read_only": nil}, http.StatusBadRequest)
	w := request("POST", create, local.Token, "create", req, http.StatusCreated)
	var issued struct {
		Invite  string
		BoardID string `json:"board_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &issued); err != nil {
		t.Fatal(err)
	}
	if w.Header().Get("Cache-Control") != "no-store" || issued.BoardID != local.BoardID {
		t.Fatal("issuance missing board binding or no-store")
	}
	second := request("POST", create, local.Token, "create", req, http.StatusConflict)
	if second.Header().Get("Idempotent-Replayed") != "true" || strings.Contains(second.Body.String(), issued.Invite) {
		t.Fatal("incorrect issuance replay")
	}
	parts := strings.Split(issued.Invite, ".")
	if len(parts) != 3 || parts[0] != "yaki" {
		t.Fatal("missing invite")
	}
	secret := ids.Secret()
	digest := sha256.Sum256([]byte(secret))
	join := map[string]string{"invite": issued.Invite, "credential_verifier": hex.EncodeToString(digest[:]), "handle": "night-owl", "display_name": "Night Owl"}
	request("POST", redeem, "", "", map[string]any{"unexpected": true}, http.StatusBadRequest)
	w = request("POST", redeem, "", "", join, http.StatusCreated)
	var joined struct {
		Actor        domain.ActorView
		BoardID      string `json:"board_id"`
		CredentialID string `json:"credential_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &joined); err != nil {
		t.Fatal(err)
	}
	if w.Header().Get("Cache-Control") != "no-store" || joined.Actor.DisplayName != "Night Owl" || joined.CredentialID != parts[1] || joined.BoardID != local.BoardID {
		t.Fatal("wrong joined identity")
	}
	if strings.Contains(w.Body.String(), issued.Invite) || strings.Contains(w.Body.String(), join["credential_verifier"]) {
		t.Fatal("redemption returned secret material")
	}
	request("POST", redeem, "", "", join, http.StatusUnauthorized)
	me := request("GET", "/v1/me", "yak."+parts[1]+"."+secret, "", nil, http.StatusOK)
	if !strings.Contains(me.Body.String(), joined.Actor.ID) || !strings.Contains(me.Body.String(), "night-owl") {
		t.Fatal("credential did not restore the joined actor")
	}
}
