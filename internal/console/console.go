// Package console serves the runvm HTTP control panel: a single-page console
// behind session-cookie login, plus the MCP debug page.
//
// The console is an HTTP-side addition and never replaces the MCP transport.
// Its debug page dispatches against the in-process MCP server (not the /mcp
// HTTP endpoint). Every tool has a call entry, but a state-changing tool
// (write/upload/open/close/hook/stub/eval/call) must carry an explicit
// confirm=true before the proxy forwards it: the frontend shows a confirm
// dialog and sends the flag, and the backend refuses a missing flag, so a
// direct API caller cannot fire a write tool by accident. The console's own
// state-changing surface is the edit/upload/flags UI and the session-close
// endpoint; everything else changes runvm state through the MCP transport.
package console

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/dolfly/runvm/internal/document"
	"github.com/dolfly/runvm/internal/mcp"
	"github.com/dolfly/runvm/internal/namespace"
	"github.com/dolfly/runvm/internal/resources"
	"github.com/dolfly/runvm/internal/stream"
)

//go:embed static
var staticFS embed.FS

// cookieName is the session cookie the console hands out on login.
const cookieName = "runvm_console"

// liveViewerCookie binds a one-time live-view token to the browser that first
// opened it, so a reload of the same page works while a second browser (or a
// shared URL) is refused.
const liveViewerCookie = "runvm_live_viewer"

// sessionTTL bounds how long a login stays valid without re-authentication.
const sessionTTL = 24 * time.Hour

// maxDebugBody bounds a debug-page request; a tools/call may carry a whole JS
// file, so it matches the MCP transport's own limit.
const maxDebugBody = 16 << 20

// Options configures the console handler.
type Options struct {
	// MCP is the already-built /mcp and /healthz handler (with its Bearer
	// token auth, if any). The console forwards those paths untouched.
	MCP http.Handler
	// Server is the in-process MCP server the debug page dispatches against.
	Server *mcp.Server
	// Store is the writable resource store behind runvm://files/. It may be
	// nil, in which case edit/upload answer with a clear error.
	Store *resources.Store
	// Status returns the live backend/session snapshot (runvm_status data).
	Status func() (map[string]any, error)
	// Flags returns the runvm://system/flags document (GET /api/flags). It may
	// be nil, in which case the flags endpoints answer 503.
	Flags func() (map[string]any, error)
	// SetFlag applies a runtime-editable flag change (PUT /api/flags). It may
	// be nil, in which case the write endpoint answers 503.
	SetFlag func(name string, value json.RawMessage) (map[string]any, error)
	// CloseSession closes one live session (backend + id) and records it in the
	// reclaim history with the given reason (POST /api/sessions/close). It may
	// be nil, in which case the endpoint answers 503.
	CloseSession func(backend, session, reason string) error
	// Live is the live-view hub: one-time token URLs + WebRTC streams of an h5
	// session's WebView. It may be nil, in which case the /v/ and /api/live
	// endpoints answer 404/503.
	Live *stream.Hub
	// Username and Password are the console login credentials. The caller is
	// responsible for generating a password when none is configured; no
	// default password may be baked in.
	Username string
	Password string
}

// Handler is the console. It owns the cookie sessions and the read-only debug
// gate.
type Handler struct {
	mcpHandler http.Handler
	server     *mcp.Server
	store      *resources.Store
	status     func() (map[string]any, error)
	flags      func() (map[string]any, error)
	setFlag    func(name string, value json.RawMessage) (map[string]any, error)
	closeSess  func(backend, session, reason string) error
	live       *stream.Hub
	username   string
	password   string
	sessions   *sessionStore
}

// New builds the console handler.
func New(o Options) http.Handler {
	h := &Handler{
		mcpHandler: o.MCP,
		server:     o.Server,
		store:      o.Store,
		status:     o.Status,
		flags:      o.Flags,
		setFlag:    o.SetFlag,
		closeSess:  o.CloseSession,
		live:       o.Live,
		username:   o.Username,
		password:   o.Password,
		sessions:   newSessionStore(),
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp", "/healthz":
			// The MCP transport and its health check keep their existing
			// behavior, including Bearer-token auth.
			if h.mcpHandler != nil {
				h.mcpHandler.ServeHTTP(w, r)
				return
			}
			http.NotFound(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v/") {
			// One-time live-view URLs are not behind the console login: the
			// random token is the credential. The token itself is single-use and
			// viewer-cookie bound.
			h.serveLive(w, r)
			return
		}
		h.serve(w, r)
	})
}

func (h *Handler) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/login":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h.handleLogin(w, r)
	case "/api/logout":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h.handleLogout(w, r)
	default:
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if !h.authorized(r) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			h.handleAPI(w, r)
			return
		}
		// Anything else is the SPA: the built dist tree, with index.html as
		// the fallback for the per-page routes (§6.3) so a refresh or a shared
		// deep link does not land on a 404.
		h.serveSPA(w, r)
	}
}

// serveSPA serves the embedded Vite build. The embed filesystem has no parent
// directory and no symlinks, so nothing can traverse out of it; the path is
// still cleaned and traversal is refused explicitly rather than left to
// ReadFile's error. Requests that resolve to a real file are served with their
// content type; extension-less paths (the SPA routes) fall back to index.html.
func (h *Handler) serveSPA(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name, ok := cleanStaticPath(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if data, err := staticFS.ReadFile("static/dist/" + name); err == nil {
		writeStatic(w, r, name, data)
		return
	}
	// Not a real file. A missing hashed asset (it has an extension) is a real
	// 404; an extension-less path is an SPA route, so serve the shell.
	if strings.Contains(path.Base(name), ".") {
		http.NotFound(w, r)
		return
	}
	data, err := staticFS.ReadFile("static/dist/index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	writeStatic(w, r, "index.html", data)
}

// cleanStaticPath maps a request path to a name inside the embedded dist tree.
// It rejects anything that could escape the tree: absolute paths, "..",
// backslashes and NUL bytes.
func cleanStaticPath(p string) (string, bool) {
	p = strings.TrimPrefix(p, "/")
	if p == "" {
		return "index.html", true
	}
	if strings.ContainsAny(p, "\\\x00") {
		return "", false
	}
	clean := path.Clean(p)
	if clean != p || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", false
	}
	return clean, true
}

// writeStatic writes one embedded asset with a content type derived from its
// extension, falling back to octet-stream for anything unknown.
func writeStatic(w http.ResponseWriter, r *http.Request, name string, data []byte) {
	ct := mime.TypeByExtension(path.Ext(name))
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	// The shell must never be cached stale (the login page and the live data
	// are behind it); hashed assets are immutable by filename but keeping a
	// single no-cache policy is simpler and correct for a local console.
	w.Header().Set("Cache-Control", "no-cache")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(data)
}

func (h *Handler) handleAPI(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/api/status" && r.Method == http.MethodGet:
		h.handleStatus(w, r)
	case r.URL.Path == "/api/resources" && r.Method == http.MethodGet:
		h.handleResourcesList(w, r)
	case r.URL.Path == "/api/resources/read" && r.Method == http.MethodGet:
		h.handleResourceRead(w, r)
	case r.URL.Path == "/api/resources/file" && r.Method == http.MethodPut:
		h.handleResourceWrite(w, r)
	case r.URL.Path == "/api/upload" && r.Method == http.MethodPost:
		h.handleUpload(w, r)
	case r.URL.Path == "/api/resources/mkdir" && r.Method == http.MethodPost:
		h.handleMkdir(w, r)
	case r.URL.Path == "/api/resources/rename" && r.Method == http.MethodPost:
		h.handleResourceRename(w, r)
	case r.URL.Path == "/api/resources/delete" && r.Method == http.MethodPost:
		h.handleResourceDelete(w, r)
	case r.URL.Path == "/api/resources/copy" && r.Method == http.MethodPost:
		h.handleResourceCopy(w, r)
	case r.URL.Path == "/api/resources/move" && r.Method == http.MethodPost:
		h.handleResourceMove(w, r)
	case r.URL.Path == "/api/archive/list" && r.Method == http.MethodGet:
		h.handleArchiveList(w, r)
	case r.URL.Path == "/api/archive/read" && r.Method == http.MethodGet:
		h.handleArchiveRead(w, r)
	case r.URL.Path == "/api/archive/extract" && r.Method == http.MethodPost:
		h.handleArchiveExtract(w, r)
	case r.URL.Path == "/api/document/preview" && r.Method == http.MethodGet:
		h.handleDocumentPreview(w, r)
	case r.URL.Path == "/api/document/read" && r.Method == http.MethodGet:
		h.handleDocumentRead(w, r)
	case r.URL.Path == "/api/document/save" && r.Method == http.MethodPut:
		h.handleDocumentSave(w, r)
	case r.URL.Path == "/api/debug/catalog" && r.Method == http.MethodGet:
		h.handleDebugCatalog(w, r)
	case r.URL.Path == "/api/debug/lint" && r.Method == http.MethodGet:
		h.handleDebugLint(w, r)
	case r.URL.Path == "/api/debug" && r.Method == http.MethodPost:
		h.handleDebug(w, r)
	case r.URL.Path == "/api/flags" && r.Method == http.MethodGet:
		h.handleFlagsList(w, r)
	case r.URL.Path == "/api/flags" && r.Method == http.MethodPut:
		h.handleFlagSet(w, r)
	case r.URL.Path == "/api/sessions/close" && r.Method == http.MethodPost:
		h.handleSessionsClose(w, r)
	case r.URL.Path == "/api/live/create" && r.Method == http.MethodPost:
		h.handleLiveCreate(w, r)
	case r.URL.Path == "/api/live/revoke" && r.Method == http.MethodPost:
		h.handleLiveRevoke(w, r)
	case r.URL.Path == "/api/live/audit" && r.Method == http.MethodGet:
		h.handleLiveAudit(w, r)
	default:
		http.NotFound(w, r)
	}
}

// --- auth -----------------------------------------------------------------

func (h *Handler) authorized(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	if err != nil || c.Value == "" {
		return false
	}
	return h.sessions.valid(c.Value)
}

func (h *Handler) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	userOK := subtle.ConstantTimeCompare([]byte(req.Username), []byte(h.username)) == 1
	passOK := subtle.ConstantTimeCompare([]byte(req.Password), []byte(h.password)) == 1
	if !userOK || !passOK {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	token := h.sessions.create()
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(sessionTTL / time.Second),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil && c.Value != "" {
		h.sessions.revoke(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type sessionStore struct {
	mu     sync.Mutex
	tokens map[string]time.Time
}

func newSessionStore() *sessionStore {
	return &sessionStore{tokens: map[string]time.Time{}}
}

func (s *sessionStore) create() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand is not expected to fail
	}
	t := hex.EncodeToString(b[:])
	s.mu.Lock()
	s.tokens[t] = time.Now().Add(sessionTTL)
	s.mu.Unlock()
	return t
}

func (s *sessionStore) valid(t string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.tokens[t]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(s.tokens, t)
		return false
	}
	return true
}

func (s *sessionStore) revoke(t string) {
	s.mu.Lock()
	delete(s.tokens, t)
	s.mu.Unlock()
}

// randomID returns a fresh random hex identifier for a live-view cookie.
func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand is not expected to fail
	}
	return hex.EncodeToString(b[:])
}

// --- status / resources ----------------------------------------------------

func (h *Handler) handleStatus(w http.ResponseWriter, r *http.Request) {
	if h.status == nil {
		http.Error(w, "status unavailable", http.StatusServiceUnavailable)
		return
	}
	st, err := h.status()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// handleFlagsList serves the runvm://system/flags document for the flags
// page. It is the same live list the MCP resource returns, so the console and
// the client can never disagree about a flag's value or boundary.
func (h *Handler) handleFlagsList(w http.ResponseWriter, r *http.Request) {
	if h.flags == nil {
		http.Error(w, "flags unavailable", http.StatusServiceUnavailable)
		return
	}
	out, err := h.flags()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleFlagSet applies one runtime flag change. Only runtime-mutable flags
// are accepted: a restart-required or locked flag (policy gate, credentials)
// is refused with 400, so the console write path can never bypass the
// security boundary the design document draws.
func (h *Handler) handleFlagSet(w http.ResponseWriter, r *http.Request) {
	if h.setFlag == nil {
		http.Error(w, "flags are not configurable here", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Name  string          `json:"name"`
		Value json.RawMessage `json:"value"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.Name == "" || len(req.Value) == 0 {
		http.Error(w, "missing name or value", http.StatusBadRequest)
		return
	}
	flag, err := h.setFlag(req.Name, req.Value)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "flag": flag})
}

// handleSessionsClose closes the requested live sessions one by one. It is the
// console's session-close write path: the console login is the auth boundary
// (same cookie gate as every /api/ endpoint), and the frontend must confirm
// before calling it, so a state change is never silent. Each item is closed
// through the same teardown the close tools use, and a per-item error is
// returned for sessions that are already gone or unknown, so a batch close
// reports exactly which ones failed rather than failing wholesale.
func (h *Handler) handleSessionsClose(w http.ResponseWriter, r *http.Request) {
	if h.closeSess == nil {
		http.Error(w, "session close is not available here", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Sessions []struct {
			Backend string `json:"backend"`
			Session string `json:"session"`
		} `json:"sessions"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if len(req.Sessions) == 0 {
		http.Error(w, "missing sessions", http.StatusBadRequest)
		return
	}
	type result struct {
		Backend string `json:"backend"`
		Session string `json:"session"`
		Error   string `json:"error,omitempty"`
	}
	results := make([]result, 0, len(req.Sessions))
	closed := 0
	for _, s := range req.Sessions {
		item := result{Backend: s.Backend, Session: s.Session}
		if err := h.closeSess(s.Backend, s.Session, "console"); err != nil {
			item.Error = err.Error()
		} else {
			closed++
		}
		results = append(results, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"closed": closed, "results": results})
}

// --- live view -------------------------------------------------------------

// serveLive routes the /v/<token> tree: the viewer page and the signaling
// endpoint. Everything else under /v/ is a 404.
func (h *Handler) serveLive(w http.ResponseWriter, r *http.Request) {
	if h.live == nil {
		http.NotFound(w, r)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/v/")
	if rest == "" {
		http.NotFound(w, r)
		return
	}
	token := rest
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		token = rest[:i]
	}
	switch rest {
	case token:
		h.handleLiveViewer(w, r, token)
	case token + "/signal":
		h.handleLiveSignal(w, r, token)
	default:
		http.NotFound(w, r)
	}
}

// viewerID returns the live-view cookie value for this request, issuing a new
// one when absent. The cookie is scoped to /v/ so it never touches the console
// session or the MCP endpoint.
func (h *Handler) viewerID(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(liveViewerCookie); err == nil && c.Value != "" {
		return c.Value
	}
	v := randomID()
	http.SetCookie(w, &http.Cookie{
		Name:     liveViewerCookie,
		Value:    v,
		Path:     "/v/",
		MaxAge:   3600,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	return v
}

// handleLiveViewer serves the viewer page after the one-time token exchange.
// A refresh by the already-bound viewer still works; a different browser (or a
// shared URL) is refused and audited.
func (h *Handler) handleLiveViewer(w http.ResponseWriter, r *http.Request, token string) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	viewer := h.viewerID(w, r)
	if _, err := h.live.Consume(token, viewer); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	data, err := staticFS.ReadFile("static/viewer.html")
	if err != nil {
		http.Error(w, "viewer unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

// handleLiveSignal runs the offer/answer exchange for a bound viewer.
func (h *Handler) handleLiveSignal(w http.ResponseWriter, r *http.Request, token string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	viewer := h.viewerID(w, r)
	var req struct {
		SDP string `json:"sdp"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.SDP == "" {
		http.Error(w, "missing sdp", http.StatusBadRequest)
		return
	}
	answer, err := h.live.Signal(token, viewer, []byte(req.SDP))
	if err != nil {
		http.Error(w, err.Error(), liveErrorStatus(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sdp": string(answer)})
}

// liveErrorStatus maps the stream package's sentinel errors to HTTP codes so
// the viewer page can show a precise reason.
func liveErrorStatus(err error) int {
	switch {
	case errors.Is(err, stream.ErrNoCompatibleCodec):
		return http.StatusNotAcceptable
	case errors.Is(err, stream.ErrEncoderUnavailable):
		return http.StatusServiceUnavailable
	case errors.Is(err, stream.ErrNoSuchToken),
		errors.Is(err, stream.ErrTokenUsed),
		errors.Is(err, stream.ErrTokenExpired),
		errors.Is(err, stream.ErrTokenRevoked):
		return http.StatusForbidden
	default:
		return http.StatusInternalServerError
	}
}

// handleLiveCreate mints a one-time live-view link for an h5 session.
func (h *Handler) handleLiveCreate(w http.ResponseWriter, r *http.Request) {
	if h.live == nil {
		http.Error(w, "live view is not available here", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Target string `json:"target"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.Target == "" {
		http.Error(w, "missing target", http.StatusBadRequest)
		return
	}
	tok, err := h.live.Create(req.Target, h.username)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"url":        "/v/" + tok.Value,
		"token":      tok.Value,
		"target":     tok.Target,
		"expires_at": tok.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

// handleLiveRevoke revokes a token and tears its stream down.
func (h *Handler) handleLiveRevoke(w http.ResponseWriter, r *http.Request) {
	if h.live == nil {
		http.Error(w, "live view is not available here", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.Token == "" {
		http.Error(w, "missing token", http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": h.live.Revoke(req.Token, h.username)})
}

// handleLiveAudit returns the audit ring (who/when/which target/result).
func (h *Handler) handleLiveAudit(w http.ResponseWriter, r *http.Request) {
	if h.live == nil {
		http.Error(w, "live view is not available here", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": h.live.Audit()})
}

// handleResourcesList lists every resource the MCP server exposes, marking the
// writable runvm://user/ entries and attaching the structured sha256 and
// modification time the file-info view and status bar need. The MCP catalog
// only carries uri/name/description/mimeType/size, so those two fields come
// straight from the store's own listing.
//
// The list is the namespace-consolidated catalog: user/ is writable, resources/
// (business output) is browsable but read-only, agent/ and system/ are
// read-only. For user/ entries the `name` field is rewritten to the path under
// the resources root (the console file browser treats `name` as the path); for
// resources/ entries it is the path under the artifact root.
func (h *Handler) handleResourcesList(w http.ResponseWriter, r *http.Request) {
	result, rerr := h.dispatch(r.Context(), "resources/list", nil)
	if rerr != nil {
		http.Error(w, rerr.Message, http.StatusInternalServerError)
		return
	}

	// Index the store's files by name once, so the console can fill in sha256
	// and mod_time without hashing per entry. Directories are collected
	// separately and appended as browse-only entries below.
	fileMeta := map[string]resources.Meta{}
	dirNames := make([]string, 0)
	if h.store != nil {
		if metas, err := h.store.List(); err == nil {
			for _, m := range metas {
				if m.Dir {
					dirNames = append(dirNames, m.Name)
					continue
				}
				fileMeta[m.Name] = m
			}
		}
	}

	resourcesRaw, _ := result["resources"].([]any)
	out := make([]map[string]any, 0, len(resourcesRaw))
	for _, item := range resourcesRaw {
		entry, _ := item.(map[string]any)
		if entry == nil {
			continue
		}
		uri, _ := entry["uri"].(string)
		entry["writable"] = false
		if parts, kind, ok := namespace.Resolve(uri); ok {
			switch kind {
			case namespace.KindUser:
				entry["writable"] = true
				entry["name"] = parts.Rest
				if m, ok := fileMeta[parts.Rest]; ok {
					entry["sha256"] = m.Sha256
					entry["mod_time"] = m.ModTime.UTC().Format(time.RFC3339)
				}
			case namespace.KindResource:
				entry["name"] = parts.Rest
			}
		}
		out = append(out, entry)
	}
	// Directories (created by Mkdir, possibly empty) are not MCP resources, so
	// they do not appear in the resources/list result above. Surface them as
	// browse-only entries so the file manager tree and list show them even when
	// they contain no files.
	for _, name := range dirNames {
		out = append(out, map[string]any{
			"uri":      namespace.CanonicalURI(namespace.HeadUser, name),
			"name":     name,
			"dir":      true,
			"writable": true,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"resources":  out,
		"namespaces": namespaceGroups(out),
	})
}

// namespaceGroups builds the four-category tree the console sidebar renders:
// user/ and resources/ are file trees, agent/ and system/ are read-only groups
// whose children are the fixed resource URIs. Descriptions are pulled from the
// live catalog, so a child is described even before it has data.
func namespaceGroups(resources []map[string]any) []map[string]any {
	descByURI := map[string]string{}
	for _, e := range resources {
		uri, _ := e["uri"].(string)
		if d, _ := e["description"].(string); d != "" && descByURI[uri] == "" {
			descByURI[uri] = d
		}
	}
	out := make([]map[string]any, 0, len(namespace.Heads()))
	for _, g := range namespace.Overview() {
		entry := map[string]any{
			"name":     g.Name,
			"kind":     g.Kind,
			"writable": g.Writable,
		}
		if g.Kind == "readonly" {
			children := make([]map[string]any, 0, len(g.Children))
			for _, c := range g.Children {
				uri := namespace.CanonicalURI(g.Name, c)
				children = append(children, map[string]any{
					"uri":         uri,
					"name":        c,
					"description": descByURI[uri],
					"mimeType":    "application/json",
					"writable":    false,
					"namespace":   g.Name,
				})
			}
			entry["children"] = children
		}
		out = append(out, entry)
	}
	return out
}

// handleResourceRead fetches one resource's contents by URI, reusing the MCP
// resources/read semantics: text resources come back as text, binaries as a
// base64 blob.
func (h *Handler) handleResourceRead(w http.ResponseWriter, r *http.Request) {
	uri := r.URL.Query().Get("uri")
	if uri == "" {
		http.Error(w, "missing uri", http.StatusBadRequest)
		return
	}
	result, rerr := h.dispatch(r.Context(), "resources/read", map[string]any{"uri": uri})
	if rerr != nil {
		http.Error(w, rerr.Message, http.StatusInternalServerError)
		return
	}
	contents, _ := result["contents"].([]any)
	if len(contents) == 0 {
		http.Error(w, "resource has no content", http.StatusInternalServerError)
		return
	}
	entry, _ := contents[0].(map[string]any)
	out := map[string]any{"uri": uri, "mimeType": entry["mimeType"]}
	if text, ok := entry["text"].(string); ok {
		out["text"] = text
	}
	if blob, ok := entry["blob"].(string); ok {
		out["blob"] = blob
	}
	writeJSON(w, http.StatusOK, out)
}

// handleResourceWrite saves edited text into a writable resource. This is the
// same internal write path runvm_write wraps, so a resources/read right after
// returns the new content.
func (h *Handler) handleResourceWrite(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		http.Error(w, "resource store is not configured; set RUNVM_RESOURCES_DIR and restart", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, h.limit()+1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.Name == "" {
		http.Error(w, "missing name", http.StatusBadRequest)
		return
	}
	meta, err := h.store.Write(req.Name, []byte(req.Content))
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, resources.ErrTooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		http.Error(w, err.Error(), status)
		return
	}
	writeJSON(w, http.StatusOK, meta)
}

// handleUpload accepts a multipart file upload and stores it through the same
// resources.Store.Upload path the runvm_upload tool uses, so the validation
// and size cap are identical.
func (h *Handler) handleUpload(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		http.Error(w, "resource store is not configured; set RUNVM_RESOURCES_DIR and restart", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseMultipartForm(h.limit() + (1 << 20)); err != nil {
		http.Error(w, "bad upload: "+err.Error(), http.StatusBadRequest)
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "missing file field", http.StatusBadRequest)
		return
	}
	defer file.Close()
	target := r.FormValue("target")
	if target == "" {
		target = header.Filename
	}

	// Stage the upload to a temp file so the store's own streaming copy,
	// sha256 and size-cap logic runs exactly as it does for runvm_upload.
	tmp, err := os.CreateTemp("", "runvm-console-upload-*")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := io.Copy(tmp, io.LimitReader(file, h.limit()+1)); err != nil {
		tmp.Close()
		http.Error(w, "read upload: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := tmp.Close(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	meta, err := h.store.Upload(tmpName, target)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, resources.ErrTooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		http.Error(w, err.Error(), status)
		return
	}
	writeJSON(w, http.StatusOK, meta)
}

// handleMkdir creates a directory (and any missing parents) in the writable
// user store. name is a store-relative path like "a/b/c".
func (h *Handler) handleMkdir(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		http.Error(w, "resource store is not configured; set RUNVM_RESOURCES_DIR and restart", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		http.Error(w, "missing name", http.StatusBadRequest)
		return
	}
	if err := h.store.Mkdir(req.Name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": req.Name})
}

// resourceOpRequest is the shared request shape for the rename/move/copy
// endpoints: a source store-relative path and a destination store-relative
// path. Delete only carries Name.
type resourceOpRequest struct {
	Name string `json:"name"`
	Dest string `json:"dest"`
}

func (h *Handler) decodeResourceOp(w http.ResponseWriter, r *http.Request) (resourceOpRequest, bool) {
	if h.store == nil {
		http.Error(w, "resource store is not configured; set RUNVM_RESOURCES_DIR and restart", http.StatusServiceUnavailable)
		return resourceOpRequest{}, false
	}
	var req resourceOpRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return resourceOpRequest{}, false
	}
	if strings.TrimSpace(req.Name) == "" {
		http.Error(w, "missing name", http.StatusBadRequest)
		return resourceOpRequest{}, false
	}
	return req, true
}

// handleResourceRename renames (moves) a user-store entry. It is the console's
// rename and cut/paste write path, backed by the same Store.Rename the MCP
// tools reuse.
func (h *Handler) handleResourceRename(w http.ResponseWriter, r *http.Request) {
	req, ok := h.decodeResourceOp(w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(req.Dest) == "" {
		http.Error(w, "missing dest", http.StatusBadRequest)
		return
	}
	if err := h.store.Rename(req.Name, req.Dest); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": req.Name, "dest": req.Dest})
}

// handleResourceMove is the cut/paste alias of rename: same validation, same
// store primitive.
func (h *Handler) handleResourceMove(w http.ResponseWriter, r *http.Request) {
	h.handleResourceRename(w, r)
}

// handleResourceDelete removes a file or directory from the user store.
func (h *Handler) handleResourceDelete(w http.ResponseWriter, r *http.Request) {
	req, ok := h.decodeResourceOp(w, r)
	if !ok {
		return
	}
	if err := h.store.Delete(req.Name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": req.Name})
}

// handleResourceCopy duplicates a file or directory within the user store.
func (h *Handler) handleResourceCopy(w http.ResponseWriter, r *http.Request) {
	req, ok := h.decodeResourceOp(w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(req.Dest) == "" {
		http.Error(w, "missing dest", http.StatusBadRequest)
		return
	}
	if err := h.store.Copy(req.Name, req.Dest); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": req.Name, "dest": req.Dest})
}

// handleArchiveList returns the members of an archive file in the user store.
func (h *Handler) handleArchiveList(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		http.Error(w, "resource store is not configured; set RUNVM_RESOURCES_DIR and restart", http.StatusServiceUnavailable)
		return
	}
	name := r.URL.Query().Get("name")
	if name == "" {
		http.Error(w, "missing name", http.StatusBadRequest)
		return
	}
	entries, err := h.store.ArchiveList(name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

// handleArchiveRead returns one archive member's decompressed contents, as
// text when it is UTF-8 and as a base64 blob otherwise.
func (h *Handler) handleArchiveRead(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		http.Error(w, "resource store is not configured; set RUNVM_RESOURCES_DIR and restart", http.StatusServiceUnavailable)
		return
	}
	name := r.URL.Query().Get("name")
	entry := r.URL.Query().Get("entry")
	if name == "" || entry == "" {
		http.Error(w, "missing name or entry", http.StatusBadRequest)
		return
	}
	data, err := h.store.ArchiveRead(name, entry)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	out := map[string]any{
		"name":     entry,
		"size":     len(data),
		"mimeType": resources.DetectMime(entry, data),
	}
	if resources.IsText(data) {
		out["text"] = string(data)
	} else {
		out["blob"] = base64.StdEncoding.EncodeToString(data)
	}
	writeJSON(w, http.StatusOK, out)
}

// handleArchiveExtract unpacks an archive into a directory of the user store.
func (h *Handler) handleArchiveExtract(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		http.Error(w, "resource store is not configured; set RUNVM_RESOURCES_DIR and restart", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Name string `json:"name"`
		Dest string `json:"dest"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.Name == "" {
		http.Error(w, "missing name", http.StatusBadRequest)
		return
	}
	n, err := h.store.ArchiveExtract(req.Name, req.Dest)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"extracted": n})
}

// limit returns the store's per-file cap for request-body bounding.
func (h *Handler) limit() int64 {
	if h.store == nil {
		return resources.DefaultMaxSize
	}
	if m := h.store.MaxSize(); m > 0 {
		return m
	}
	return resources.DefaultMaxSize
}

// --- document preview / edit ----------------------------------------------

// handleDocumentPreview converts a docx/xlsx/pptx in the user store to an HTML
// fragment for the file browser's preview column. pdf is not converted here:
// the frontend embeds the raw bytes in the browser's own PDF viewer.
func (h *Handler) handleDocumentPreview(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		http.Error(w, "resource store is not configured; set RUNVM_RESOURCES_DIR and restart", http.StatusServiceUnavailable)
		return
	}
	name := r.URL.Query().Get("name")
	kind, ok := document.KindFromName(name)
	if !ok {
		http.Error(w, "unsupported document kind", http.StatusBadRequest)
		return
	}
	data, err := h.store.Read(name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	html, err := document.Preview(kind, data)
	if err != nil {
		writeDocErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"kind": string(kind), "html": html})
}

// handleDocumentRead returns the editable payload for a docx (paragraphs) or
// xlsx (cell grid). pptx and pdf are read-only and answered with 400.
func (h *Handler) handleDocumentRead(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		http.Error(w, "resource store is not configured; set RUNVM_RESOURCES_DIR and restart", http.StatusServiceUnavailable)
		return
	}
	name := r.URL.Query().Get("name")
	kind, ok := document.KindFromName(name)
	if !ok {
		http.Error(w, "unsupported document kind", http.StatusBadRequest)
		return
	}
	if !kind.Editable() {
		http.Error(w, string(kind)+" is read-only", http.StatusBadRequest)
		return
	}
	data, err := h.store.Read(name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	out := map[string]any{"kind": string(kind)}
	switch kind {
	case document.KindDocx:
		paras, err := document.DocxParagraphs(data)
		if err != nil {
			writeDocErr(w, err)
			return
		}
		out["paragraphs"] = paras
	case document.KindXlsx:
		grid, err := document.XlsxGrid(data)
		if err != nil {
			writeDocErr(w, err)
			return
		}
		out["grid"] = grid
	}
	writeJSON(w, http.StatusOK, out)
}

// handleDocumentSave applies a lightweight edit to a docx (paragraph text) or
// xlsx (cell grid) and writes the rewritten package back through the store.
// The kind is derived from the filename, not trusted from the client.
func (h *Handler) handleDocumentSave(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		http.Error(w, "resource store is not configured; set RUNVM_RESOURCES_DIR and restart", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Name       string     `json:"name"`
		Paragraphs []string   `json:"paragraphs"`
		Grid       [][]string `json:"grid"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, h.limit()+1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	kind, ok := document.KindFromName(req.Name)
	if !ok {
		http.Error(w, "unsupported document kind", http.StatusBadRequest)
		return
	}
	if !kind.Editable() {
		http.Error(w, string(kind)+" is read-only", http.StatusBadRequest)
		return
	}
	// The edit payload must match the kind derived from the filename: a docx
	// save must carry paragraphs, an xlsx save must carry a grid. Otherwise a
	// mismatched body (e.g. {paragraphs} against an .xlsx) would silently wipe
	// the sheet.
	switch kind {
	case document.KindDocx:
		if req.Paragraphs == nil {
			http.Error(w, "missing paragraphs for docx", http.StatusBadRequest)
			return
		}
	case document.KindXlsx:
		if req.Grid == nil {
			http.Error(w, "missing grid for xlsx", http.StatusBadRequest)
			return
		}
	}
	original, err := h.store.Read(req.Name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var rewritten []byte
	switch kind {
	case document.KindDocx:
		rewritten, err = document.DocxWriteParagraphs(original, req.Paragraphs)
	case document.KindXlsx:
		rewritten, err = document.XlsxWriteGrid(original, req.Grid)
	}
	if err != nil {
		writeDocErr(w, err)
		return
	}
	meta, err := h.store.Write(req.Name, rewritten)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, resources.ErrTooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		http.Error(w, err.Error(), status)
		return
	}
	writeJSON(w, http.StatusOK, meta)
}

// writeDocErr maps a document package error to an HTTP status: oversized
// documents are 413, everything else is a 400 with the message in the body.
func writeDocErr(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	if errors.Is(err, document.ErrTooLarge) {
		status = http.StatusRequestEntityTooLarge
	}
	http.Error(w, err.Error(), status)
}

// --- debug page ------------------------------------------------------------

// debugMethods are the JSON-RPC methods the debug page may send. Every tool
// is now callable; the gate is per-call: a state-changing tool needs an
// explicit confirm=true (see checkDebug).
var debugMethods = map[string]bool{
	"initialize":     true,
	"ping":           true,
	"tools/list":     true,
	"tools/call":     true,
	"resources/list": true,
	"resources/read": true,
	"prompts/list":   true,
	"prompts/get":    true,
}

// resourceKinds are the runvm:// resource URI families the debug page explains.
// There are five: two fixed virtual resources, the writable file store, and the
// two per-session artifact families.
var resourceKinds = []map[string]any{
	{"uri": "runvm://status", "writable": false, "description": "后端、限制、活跃会话 (JSON)"},
	{"uri": "runvm://tools", "writable": false, "description": "工具目录与 input schema (JSON)"},
	{"uri": "runvm://files/<path>", "writable": true, "description": "可写资源：文本走 text、二进制走 blob，上传或写入后才出现"},
	{"uri": "runvm://screenshot/<session>", "writable": false, "description": "最近一次截图 (PNG)，截过才存在"},
	{"uri": "runvm://pdf/<session>", "writable": false, "description": "最近一次 PDF 导出，导出过才存在"},
}

func (h *Handler) handleDebugCatalog(w http.ResponseWriter, r *http.Request) {
	if h.server == nil {
		http.Error(w, "MCP server unavailable", http.StatusServiceUnavailable)
		return
	}
	tools := make([]map[string]any, 0, len(h.server.Tools()))
	for _, t := range h.server.Tools() {
		tools = append(tools, map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"inputSchema": t.InputSchema,
			"callable":    true,
			"mutating":    t.Mutates(),
		})
	}

	// The connection info is the server's own initialize answer, negotiated
	// against the newest protocol revision the console speaks. serverInfo, the
	// negotiated version and the actually-present capabilities therefore all
	// come from internal/mcp's initialize logic rather than being re-derived
	// here (and drifting from what a real client would see).
	initialize, rerr := h.dispatch(r.Context(), "initialize", map[string]any{"protocolVersion": mcp.ProtocolVersion})
	if rerr != nil {
		http.Error(w, rerr.Message, http.StatusInternalServerError)
		return
	}

	prompts, rerr := h.dispatch(r.Context(), "prompts/list", nil)
	if rerr != nil {
		http.Error(w, rerr.Message, http.StatusInternalServerError)
		return
	}
	resourcesList, rerr := h.dispatch(r.Context(), "resources/list", nil)
	if rerr != nil {
		http.Error(w, rerr.Message, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tools":          tools,
		"resources":      resourcesList["resources"],
		"resource_kinds": resourceKindsWithPresence(resourcesList["resources"]),
		"prompts":        prompts["prompts"],
		"initialize":     initialize,
	})
}

// resourceKindsWithPresence marks each of the five URI families with whether
// the live catalog currently has an entry of that kind, so the debug page can
// show "5 resource kinds" without pretending empty kinds have entries.
func resourceKindsWithPresence(live any) []map[string]any {
	uris := map[string]bool{}
	if list, ok := live.([]any); ok {
		for _, item := range list {
			if entry, ok := item.(map[string]any); ok {
				if uri, ok := entry["uri"].(string); ok {
					uris[uri] = true
				}
			}
		}
	}
	out := make([]map[string]any, 0, len(resourceKinds))
	for _, kind := range resourceKinds {
		entry := make(map[string]any, len(kind)+1)
		for k, v := range kind {
			entry[k] = v
		}
		entry["present"] = kindPresent(kind["uri"].(string), uris)
		out = append(out, entry)
	}
	return out
}

func kindPresent(template string, uris map[string]bool) bool {
	if i := strings.IndexByte(template, '<'); i >= 0 {
		// Parameterised kinds (runvm://files/<path>, .../screenshot/<session>)
		// are present when any live URI carries that prefix.
		prefix := template[:i]
		for uri := range uris {
			if strings.HasPrefix(uri, prefix) {
				return true
			}
		}
		return false
	}
	return uris[template]
}

func (h *Handler) handleDebugLint(w http.ResponseWriter, r *http.Request) {
	if h.server == nil {
		http.Error(w, "MCP server unavailable", http.StatusServiceUnavailable)
		return
	}
	infos := make([]ToolInfo, 0, len(h.server.Tools()))
	for _, t := range h.server.Tools() {
		infos = append(infos, ToolInfo{Name: t.Name, InputSchema: t.InputSchema})
	}
	issues := LintTools(infos)
	if issues == nil {
		issues = []SchemaLintIssue{}
	}
	errorsCount, warningsCount := 0, 0
	for _, i := range issues {
		if i.Severity == "error" {
			errorsCount++
		} else {
			warningsCount++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"issues":   issues,
		"errors":   errorsCount,
		"warnings": warningsCount,
	})
}

// handleDebug proxies one JSON-RPC request to the in-process server and echoes
// both the raw request and the raw response, which is the debug page's whole
// value: the exact wire bytes, not a summary.
func (h *Handler) handleDebug(w http.ResponseWriter, r *http.Request) {
	if h.server == nil {
		http.Error(w, "MCP server unavailable", http.StatusServiceUnavailable)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxDebugBody))
	if err != nil {
		http.Error(w, "read body: "+err.Error(), http.StatusBadRequest)
		return
	}
	raw := json.RawMessage(body)
	if !json.Valid(raw) {
		// Echo the raw bytes as a string, not as json.RawMessage: a RawMessage
		// holding invalid JSON makes the whole debug response unencodable.
		writeDebug(w, string(raw), &mcp.Response{
			JSONRPC: mcp.JSONRPCVersion,
			Error:   &mcp.RPCError{Code: mcp.CodeParseError, Message: "invalid JSON"},
		})
		return
	}

	var req struct {
		mcp.Request
		Confirm bool `json:"confirm"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeDebug(w, raw, &mcp.Response{
			JSONRPC: mcp.JSONRPCVersion,
			Error:   &mcp.RPCError{Code: mcp.CodeInvalidRequest, Message: err.Error()},
		})
		return
	}
	if rerr := h.checkDebug(&req.Request, req.Confirm); rerr != nil {
		writeDebug(w, raw, &mcp.Response{JSONRPC: mcp.JSONRPCVersion, ID: req.ID, Error: rerr})
		return
	}
	writeDebug(w, raw, h.server.Call(r.Context(), raw))
}

// checkDebug enforces the methods the debug page may send and the
// confirmation a state-changing tools/call must carry. Unknown tools pass
// through so the server answers with its own "unknown tool" error.
func (h *Handler) checkDebug(req *mcp.Request, confirmed bool) *mcp.RPCError {
	if !debugMethods[req.Method] {
		return &mcp.RPCError{
			Code:    mcp.CodeMethodNotFound,
			Message: fmt.Sprintf("debug page: method %q is not allowed", req.Method),
		}
	}
	if req.Method != "tools/call" {
		return nil
	}
	var p struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return &mcp.RPCError{Code: mcp.CodeInvalidParams, Message: "tools/call params: " + err.Error()}
	}
	if t := h.server.Tool(p.Name); t != nil && t.Mutates() && !confirmed {
		return &mcp.RPCError{
			Code:    mcp.CodeInvalidParams,
			Message: fmt.Sprintf("tool %q changes runvm state: set confirm=true to call it", p.Name),
		}
	}
	return nil
}

func writeDebug(w http.ResponseWriter, req any, resp *mcp.Response) {
	writeJSON(w, http.StatusOK, map[string]any{"request": req, "response": resp})
}

// --- helpers ---------------------------------------------------------------

// dispatch sends one JSON-RPC request to the in-process server and returns the
// normalized result object (or a protocol error).
func (h *Handler) dispatch(ctx context.Context, method string, params any) (map[string]any, *mcp.RPCError) {
	if h.server == nil {
		return nil, &mcp.RPCError{Code: mcp.CodeInternalError, Message: "MCP server unavailable"}
	}
	msg, err := json.Marshal(map[string]any{"jsonrpc": mcp.JSONRPCVersion, "id": 1, "method": method, "params": params})
	if err != nil {
		return nil, &mcp.RPCError{Code: mcp.CodeInternalError, Message: err.Error()}
	}
	resp := h.server.Call(ctx, msg)
	if resp.Error != nil {
		return nil, resp.Error
	}
	result, err := normalize(resp.Result)
	if err != nil {
		return nil, &mcp.RPCError{Code: mcp.CodeInternalError, Message: err.Error()}
	}
	return result, nil
}

// normalize round-trips a dispatch result through JSON so callers always see
// map[string]any and []any rather than the concrete catalog types.
func normalize(v any) (map[string]any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	// Marshal to a buffer first so a serialization failure never commits a
	// status header and then leaves a half-written (or empty) body behind.
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "encode response: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}
