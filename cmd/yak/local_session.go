package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	viewerassets "github.com/dustywusty/yak/examples/viewer/static"
	"github.com/dustywusty/yak/internal/domain"
	"github.com/dustywusty/yak/internal/httpapi"
	"github.com/dustywusty/yak/internal/ids"
)

type localServer struct {
	svc                      *domain.Service
	workspace                *domain.LocalWorkspace
	host, secret, cookieName string
	log                      *slog.Logger
	mu                       sync.Mutex
	links, sessions          map[string]time.Time
}

func localSignature(secret, challenge string) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(challenge))
	return hex.EncodeToString(h.Sum(nil))
}

func pruneExpired(m map[string]time.Time, now time.Time) {
	for k, exp := range m {
		if !exp.After(now) {
			delete(m, k)
		}
	}
}

func (s *localServer) launchKey() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	pruneExpired(s.links, now)
	k := ids.Secret()
	s.links[k] = now.Add(10 * time.Minute)
	return k
}

func localJSON(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(data)
}

func (s *localServer) handler() http.Handler {
	mux := http.NewServeMux()
	api := httpapi.New(s.svc, s.log)
	api.EnableLocalDirectory(s.workspace)
	for _, path := range []string{"/v1/", "/readyz", "/healthz", "/local/directory", "/local/directory/"} {
		mux.Handle(path, api)
	}
	mux.HandleFunc("GET /viewer-config", func(w http.ResponseWriter, r *http.Request) {
		localJSON(w, map[string]bool{"local": true, "operator": true})
	})
	mux.HandleFunc("GET /local/probe", func(w http.ResponseWriter, r *http.Request) {
		challenge := r.URL.Query().Get("nonce")
		if !localNoncePattern.MatchString(challenge) {
			http.Error(w, "invalid challenge", 400)
			return
		}
		response := map[string]string{"proof": localSignature(s.secret, challenge)}
		if r.URL.Query().Get("sidebar") == "1" {
			if state, ok := r.Context().Value(sidebarContextKey{}).(*sidebarChallenge); ok {
				response["challenge"] = state.begin()
			}
		}
		localJSON(w, response)
	})
	mux.HandleFunc("POST /local/sidebar-session", s.issueSidebarSession)
	mux.HandleFunc("POST /local/open", func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.secret)) != 1 {
			http.Error(w, "unauthorized", 401)
			return
		}
		localJSON(w, map[string]string{"key": s.launchKey()})
	})
	mux.HandleFunc("POST /local/session", s.exchange)
	mux.HandleFunc("DELETE /local/session", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		if c, err := r.Cookie(s.cookieName); err == nil {
			delete(s.sessions, c.Value)
		}
		s.mu.Unlock()
		http.SetCookie(w, s.cookie("", -1))
		w.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("/", viewerassets.Handler())
	_, port, _ := net.SplitHostPort(s.host)
	localhost := net.JoinHostPort("localhost", port)
	alias := net.JoinHostPort(boardHost, port)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if port == "80" && (host == strings.TrimSuffix(s.host, ":80") || host == "localhost" || host == boardHost) {
			host += ":80"
		}
		validHost := host == s.host || host == localhost || host == alias
		if addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && addr.String() != s.host {
			_, localPort, _ := net.SplitHostPort(addr.String())
			// Extra listeners only serve the board's hostname. The launchd
			// bridge forwards port 80 to the private Unix socket.
			if addr.Network() == "unix" || localPort == "80" {
				validHost = r.Host == boardHost || r.Host == boardHost+":80"
			} else {
				validHost = r.Host == alias
			}
		}
		if !validHost || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+r.Host) {
			http.Error(w, "use the local Yak address printed by yak up", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

func (s *localServer) cookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: s.cookieName, Value: value, Path: "/local/session", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: maxAge}
}

func (s *localServer) exchange(w http.ResponseWriter, r *http.Request) {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var input struct {
		Key string `json:"key"`
	}
	if media != "application/json" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&input) != nil {
		http.Error(w, "send a JSON object", 400)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	pruneExpired(s.sessions, now)
	pruneExpired(s.links, now)
	cookie, err := r.Cookie(s.cookieName)
	if input.Key != "" {
		if _, ok := s.links[input.Key]; !ok {
			http.Error(w, "launch link expired or already used", 401)
			return
		}
	} else if err != nil || !s.sessions[cookie.Value].After(now) {
		http.Error(w, "run yak up to open this board", 401)
		return
	}
	credential, err := s.svc.LocalBrowserCredential(r.Context(), s.workspace)
	if err != nil {
		s.log.Error("issue local browser credential", "err", err)
		http.Error(w, "could not start browser session", 500)
		return
	}
	if input.Key != "" {
		delete(s.links, input.Key)
		value := ids.Secret()
		s.sessions[value] = now.Add(24 * time.Hour)
		http.SetCookie(w, s.cookie(value, 86400))
	}
	localJSON(w, map[string]any{"board_id": s.workspace.BoardID, "board_ids": credential.Credential.BoardIDs, "token": credential.Token})
}
