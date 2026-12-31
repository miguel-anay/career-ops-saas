package mcpauth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/miguel-anay/career-ops-saas/api/internal/db"
	"github.com/miguel-anay/career-ops-saas/api/internal/middleware"
)

// ClientFetcher downloads a Client ID Metadata Document. *Fetcher is the real
// one; tests supply a stub so no network is involved.
type ClientFetcher interface {
	Fetch(ctx context.Context, clientID string) (*ClientMetadata, time.Duration, error)
}

// Handler serves the authorization server endpoints.
type Handler struct {
	cfg     Config
	store   *Store
	fetcher ClientFetcher
	logger  *slog.Logger
}

// NewHandler builds the handler. A nil logger discards.
func NewHandler(cfg Config, store *Store, fetcher ClientFetcher, logger *slog.Logger) *Handler {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Handler{cfg: cfg, store: store, fetcher: fetcher, logger: logger}
}

// internalError logs the cause of a failure the client only sees as a
// generic error. Token and code values never reach the log.
func (h *Handler) internalError(r *http.Request, op string, err error) {
	h.logger.ErrorContext(r.Context(), "mcpauth: internal error", "op", op, "error", err)
}

// RegisterPublicRoutes mounts the endpoints that carry no web session:
// discovery, authorize and token.
func (h *Handler) RegisterPublicRoutes(r chi.Router) {
	r.Get("/.well-known/oauth-authorization-server", h.ServerMetadata)
	r.Get("/.well-known/oauth-protected-resource", h.ResourceMetadata)
	r.Get("/.well-known/oauth-protected-resource/mcp", h.ResourceMetadata)
	r.Get("/oauth/authorize", h.Authorize)
	r.Post("/oauth/token", h.Token)
}

// RegisterWebRoutes mounts the endpoints behind the web session
// (middleware.Authenticator): the consent backend and connected apps.
func (h *Handler) RegisterWebRoutes(r chi.Router) {
	r.Get("/api/oauth/requests/{id}", h.GetRequest)
	r.Post("/api/oauth/requests/{id}/decision", h.Decide)
	r.Get("/api/me/connected-apps", h.ListConnectedApps)
	r.Delete("/api/me/connected-apps/{id}", h.RevokeConnectedApp)
}

// ResourceMetadataURL is the URL advertised in WWW-Authenticate challenges.
func (c Config) ResourceMetadataURL() string {
	return c.Issuer + "/.well-known/oauth-protected-resource/mcp"
}

// ServerMetadata serves RFC 8414 authorization server metadata.
func (h *Handler) ServerMetadata(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                         h.cfg.Issuer,
		"authorization_endpoint":                         h.cfg.Issuer + "/oauth/authorize",
		"token_endpoint":                                 h.cfg.Issuer + "/oauth/token",
		"response_types_supported":                       []string{"code"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"scopes_supported":                               SupportedScopes,
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
	})
}

// ResourceMetadata serves RFC 9728 protected resource metadata.
func (h *Handler) ResourceMetadata(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 h.cfg.Resource,
		"authorization_servers":    []string{h.cfg.Issuer},
		"scopes_supported":         SupportedScopes,
		"bearer_methods_supported": []string{"header"},
	})
}

// resolveClient returns the client's metadata from the cache or, when it is
// missing or stale, from the client's own URL.
func (h *Handler) resolveClient(ctx context.Context, clientID string) (*ClientMetadata, error) {
	if !validClientID(clientID) {
		return nil, errors.Join(ErrClientMetadata, errors.New("client_id must be an https URL with a path"))
	}
	if md, err := h.store.CachedClient(ctx, clientID); err != nil || md != nil {
		return md, err
	}
	md, ttl, err := h.fetcher.Fetch(ctx, clientID)
	if err != nil {
		return nil, err
	}
	if err := h.store.SaveClient(ctx, md, ttl); err != nil {
		return nil, err
	}
	return md, nil
}

// Authorize starts an authorization: GET /oauth/authorize.
//
// Until the client and its redirect URI are verified, errors are shown here
// and never redirected: sending an error to an unverified URI would turn this
// endpoint into an open redirector. After that, errors go back to the client.
func (h *Handler) Authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	clientID, redirectURI := q.Get("client_id"), q.Get("redirect_uri")

	client, err := h.resolveClient(r.Context(), clientID)
	if err != nil {
		if errors.Is(err, ErrClientMetadata) {
			http.Error(w, "This application could not be identified: "+err.Error(), http.StatusBadRequest)
			return
		}
		h.internalError(r, "authorize.resolve_client", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if !redirectAllowed(client.RedirectURIs, redirectURI) {
		http.Error(w, "The redirect URI is not registered for this application.", http.StatusBadRequest)
		return
	}

	fail := func(code, description string) {
		http.Redirect(w, r, redirectWith(redirectURI, map[string]string{
			"error": code, "error_description": description,
			"state": q.Get("state"), "iss": h.cfg.Issuer,
		}), http.StatusFound)
	}

	if q.Get("response_type") != "code" {
		fail("unsupported_response_type", "only response_type=code is supported")
		return
	}
	if q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" {
		fail("invalid_request", "PKCE with code_challenge_method=S256 is required")
		return
	}
	// An S256 challenge is 43 characters; RFC 7636 allows up to 128. state is
	// opaque to us and only echoed back, so it just needs a bound.
	if len(q.Get("code_challenge")) > 128 || len(q.Get("state")) > 512 {
		fail("invalid_request", "code_challenge or state is too long")
		return
	}
	if q.Get("resource") != h.cfg.Resource {
		fail("invalid_target", "resource must be "+h.cfg.Resource)
		return
	}
	scopes, ok := parseScope(q.Get("scope"))
	if !ok {
		fail("invalid_scope", "supported scopes: "+strings.Join(SupportedScopes, " "))
		return
	}

	id, err := h.store.CreateRequest(r.Context(), db.InsertOAuthRequestParams{
		ClientID:      clientID,
		RedirectUri:   redirectURI,
		Scope:         strings.Join(scopes, " "),
		State:         q.Get("state"),
		CodeChallenge: q.Get("code_challenge"),
		Resource:      h.cfg.Resource,
	})
	if err != nil {
		h.internalError(r, "authorize.create_request", err)
		fail("server_error", "could not start the authorization")
		return
	}
	http.Redirect(w, r, h.cfg.WebOrigin+"/oauth/consent?request="+url.QueryEscape(id.String()), http.StatusFound)
}

// requestAndUser reads the {id} path parameter and the web session user.
func requestAndUser(w http.ResponseWriter, r *http.Request) (uuid.UUID, uuid.UUID, bool) {
	userID, ok := middleware.GetUserID(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return uuid.Nil, uuid.Nil, false
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return uuid.Nil, uuid.Nil, false
	}
	return id, userID, true
}

// GetRequest returns what the consent page shows: GET /api/oauth/requests/{id}.
func (h *Handler) GetRequest(w http.ResponseWriter, r *http.Request) {
	id, userID, ok := requestAndUser(w, r)
	if !ok {
		return
	}
	req, clientName, err := h.store.OpenRequest(r.Context(), id, userID)
	if errors.Is(err, ErrRequestGone) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "this authorization request is no longer available"})
		return
	}
	if err != nil {
		h.internalError(r, "consent.open_request", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		return
	}
	host := ""
	if u, err := url.Parse(req.RedirectUri); err == nil {
		host = u.Host
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"client_name":   clientName,
		"client_id":     req.ClientID,
		"redirect_host": host,
		"scopes":        strings.Fields(req.Scope),
	})
}

// Decide records the user's answer: POST /api/oauth/requests/{id}/decision.
// It needs the web session's Bearer header, which a cross-site form cannot
// send, so it is not reachable by CSRF.
func (h *Handler) Decide(w http.ResponseWriter, r *http.Request) {
	id, userID, ok := requestAndUser(w, r)
	if !ok {
		return
	}
	// A pointer, so that a missing or misspelled field is a 400 and not a
	// silent, irreversible denial.
	var body struct {
		Approve *bool `json:"approve"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil || body.Approve == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": `body must be {"approve": true} or {"approve": false}`})
		return
	}

	var req db.OauthRequest
	var err error
	params := map[string]string{"iss": h.cfg.Issuer}
	if *body.Approve {
		var code string
		req, code, err = h.store.Approve(r.Context(), id, userID)
		params["code"] = code
	} else {
		req, err = h.store.Deny(r.Context(), id, userID)
		params["error"] = "access_denied"
	}
	if errors.Is(err, ErrRequestGone) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "this authorization request is no longer available"})
		return
	}
	if err != nil {
		h.internalError(r, "consent.decide", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		return
	}
	params["state"] = req.State
	writeJSON(w, http.StatusOK, map[string]string{"redirect_url": redirectWith(req.RedirectUri, params)})
}

// Token implements POST /oauth/token for public clients.
func (h *Handler) Token(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/x-www-form-urlencoded" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Content-Type must be application/x-www-form-urlencoded")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "malformed form body")
		return
	}
	f := r.PostForm

	// The grant is already bound to this server's only resource. A client
	// that omits the parameter here gets that resource; one that names
	// another is refused.
	resource := f.Get("resource")
	if resource == "" {
		resource = h.cfg.Resource
	}
	if resource != h.cfg.Resource {
		writeOAuthError(w, http.StatusBadRequest, "invalid_target", "resource must be "+h.cfg.Resource)
		return
	}
	if f.Get("client_id") == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "client_id is required")
		return
	}

	var pair *TokenPair
	var err error
	switch f.Get("grant_type") {
	case "authorization_code":
		if f.Get("code") == "" || f.Get("code_verifier") == "" {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request", "code and code_verifier are required")
			return
		}
		pair, err = h.store.ExchangeCode(r.Context(), f.Get("code"), f.Get("client_id"),
			f.Get("redirect_uri"), f.Get("code_verifier"), resource)
	case "refresh_token":
		if f.Get("refresh_token") == "" {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request", "refresh_token is required")
			return
		}
		pair, err = h.store.Refresh(r.Context(), f.Get("refresh_token"), f.Get("client_id"), resource)
	default:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "supported: authorization_code, refresh_token")
		return
	}
	if errors.Is(err, ErrInvalidGrant) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "the code or refresh token is invalid, expired or already used")
		return
	}
	if err != nil {
		h.internalError(r, "token."+f.Get("grant_type"), err)
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "could not issue tokens")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  pair.AccessToken,
		"token_type":    "Bearer",
		"expires_in":    int(h.cfg.AccessTTL.Seconds()),
		"refresh_token": pair.RefreshToken,
		"scope":         pair.Scope,
	})
}

// ListConnectedApps returns the user's active grants: GET /api/me/connected-apps.
func (h *Handler) ListConnectedApps(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.GetUserID(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	grants, err := h.store.ListGrants(r.Context(), userID)
	if err != nil {
		h.internalError(r, "connected_apps.list", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		return
	}
	type app struct {
		ID         uuid.UUID `json:"id"`
		ClientName string    `json:"client_name"`
		ClientID   string    `json:"client_id"`
		Scopes     []string  `json:"scopes"`
		CreatedAt  string    `json:"created_at"`
		LastUsedAt *string   `json:"last_used_at"`
	}
	out := make([]app, 0, len(grants))
	for _, g := range grants {
		a := app{ID: g.ID, ClientName: g.ClientName, ClientID: g.ClientID,
			Scopes: strings.Fields(g.Scope), CreatedAt: g.CreatedAt.UTC().Format(time.RFC3339)}
		if g.LastUsedAt.Valid {
			s := g.LastUsedAt.Time.UTC().Format(time.RFC3339)
			a.LastUsedAt = &s
		}
		out = append(out, a)
	}
	writeJSON(w, http.StatusOK, out)
}

// RevokeConnectedApp revokes a grant: DELETE /api/me/connected-apps/{id}.
func (h *Handler) RevokeConnectedApp(w http.ResponseWriter, r *http.Request) {
	id, userID, ok := requestAndUser(w, r)
	if !ok {
		return
	}
	revoked, err := h.store.RevokeGrant(r.Context(), userID, id)
	if err != nil {
		h.internalError(r, "connected_apps.revoke", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		return
	}
	if !revoked {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
