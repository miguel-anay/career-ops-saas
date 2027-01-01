package mcpauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/miguel-anay/career-ops-saas/api/internal/db"
	"github.com/miguel-anay/career-ops-saas/api/internal/middleware"
	"github.com/miguel-anay/career-ops-saas/api/internal/testsupport/rlsdb"
	"github.com/stretchr/testify/require"
)

const (
	testIssuer   = "https://api.test"
	testResource = "https://api.test/mcp"
	testWeb      = "https://web.test"
	testRedirect = "https://client.test/cb"
	testVerifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
)

// stubFetcher stands in for the network. Its zero value serves the default
// document for an hour; the fields override that.
type stubFetcher struct {
	err       error
	redirects []string
	ttl       time.Duration
	calls     *int
}

func (s stubFetcher) Fetch(_ context.Context, clientID string) (*ClientMetadata, time.Duration, error) {
	if s.calls != nil {
		*s.calls++
	}
	if s.err != nil {
		return nil, 0, s.err
	}
	redirects, ttl := s.redirects, s.ttl
	if redirects == nil {
		redirects = []string{testRedirect, "http://localhost/callback"}
	}
	if ttl == 0 {
		ttl = time.Hour
	}
	return &ClientMetadata{ClientID: clientID, ClientName: "Test Client", RedirectURIs: redirects}, ttl, nil
}

type env struct {
	t        *testing.T
	admin    *pgxpool.Pool
	store    *Store
	router   http.Handler
	clientID string
	userA    uuid.UUID
	userB    uuid.UUID
}

// newEnv wires the real handlers to a live database. The web session is
// simulated by an X-Test-User header in place of middleware.Authenticator.
func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	h := rlsdb.New(ctx, t)
	cfg := NewConfig(testIssuer, testWeb)
	store := NewStore(h.AppPool, cfg)
	handler := NewHandler(cfg, store, stubFetcher{}, nil)

	r := chi.NewRouter()
	handler.RegisterPublicRoutes(r)
	r.Group(func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if id, err := uuid.Parse(req.Header.Get("X-Test-User")); err == nil {
					req = req.WithContext(middleware.SetUserID(req.Context(), id))
				}
				next.ServeHTTP(w, req)
			})
		})
		handler.RegisterWebRoutes(r)
	})

	tag := uuid.NewString()
	return &env{
		t: t, admin: h.AdminPool, store: store, router: r,
		clientID: "https://client.test/meta/" + tag,
		userA:    h.SeedUser(ctx, t, "mcpauth-a-"+tag+"@test.invalid", "mcpauth-a-"+tag),
		userB:    h.SeedUser(ctx, t, "mcpauth-b-"+tag+"@test.invalid", "mcpauth-b-"+tag),
	}
}

func (e *env) do(method, target string, user uuid.UUID, body string, contentType string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if user != uuid.Nil {
		req.Header.Set("X-Test-User", user.String())
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func (e *env) authorizeParams() url.Values {
	return url.Values{
		"response_type":         {"code"},
		"client_id":             {e.clientID},
		"redirect_uri":          {testRedirect},
		"scope":                 {"career:read"},
		"state":                 {"st-123"},
		"code_challenge":        {s256(testVerifier)},
		"code_challenge_method": {"S256"},
		"resource":              {testResource},
	}
}

func (e *env) authorize(p url.Values) *httptest.ResponseRecorder {
	return e.do(http.MethodGet, "/oauth/authorize?"+p.Encode(), uuid.Nil, "", "")
}

// startRequest runs /oauth/authorize and returns the pending request id.
func (e *env) startRequest() string {
	e.t.Helper()
	rec := e.authorize(e.authorizeParams())
	require.Equal(e.t, http.StatusFound, rec.Code, rec.Body.String())
	loc, err := url.Parse(rec.Header().Get("Location"))
	require.NoError(e.t, err)
	require.Equal(e.t, "web.test", loc.Host)
	require.Equal(e.t, "/oauth/consent", loc.Path)
	return loc.Query().Get("request")
}

// approve opens and approves a request as user and returns the redirect query.
func (e *env) approve(id string, user uuid.UUID) url.Values {
	e.t.Helper()
	require.Equal(e.t, http.StatusOK, e.do(http.MethodGet, "/api/oauth/requests/"+id, user, "", "").Code)
	rec := e.do(http.MethodPost, "/api/oauth/requests/"+id+"/decision", user, `{"approve":true}`, "application/json")
	require.Equal(e.t, http.StatusOK, rec.Code, rec.Body.String())
	var out struct {
		RedirectURL string `json:"redirect_url"`
	}
	require.NoError(e.t, json.Unmarshal(rec.Body.Bytes(), &out))
	u, err := url.Parse(out.RedirectURL)
	require.NoError(e.t, err)
	require.Equal(e.t, "client.test", u.Host)
	return u.Query()
}

func (e *env) token(form url.Values) (int, map[string]any) {
	rec := e.do(http.MethodPost, "/oauth/token", uuid.Nil, form.Encode(), "application/x-www-form-urlencoded")
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (e *env) codeForm(code string) url.Values {
	return url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {testRedirect},
		"client_id":     {e.clientID},
		"code_verifier": {testVerifier},
		"resource":      {testResource},
	}
}

func (e *env) refreshForm(token string) url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}, "client_id": {e.clientID}}
}

// tokens runs the whole flow for user and returns (access, refresh).
func (e *env) tokens(user uuid.UUID) (string, string) {
	e.t.Helper()
	q := e.approve(e.startRequest(), user)
	status, out := e.token(e.codeForm(q.Get("code")))
	require.Equal(e.t, http.StatusOK, status, out)
	return out["access_token"].(string), out["refresh_token"].(string)
}

func (e *env) verifies(access string) bool {
	_, err := e.store.Verify(context.Background(), access)
	if err != nil {
		require.ErrorIs(e.t, err, ErrInvalidToken)
	}
	return err == nil
}

func TestFlow_AuthorizeConsentTokenVerify(t *testing.T) {
	e := newEnv(t)
	id := e.startRequest()

	rec := e.do(http.MethodGet, "/api/oauth/requests/"+id, e.userA, "", "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"client_name":"Test Client","client_id":"`+e.clientID+
		`","redirect_host":"client.test","scopes":["career:read"]}`, rec.Body.String())

	q := e.approve(id, e.userA)
	require.Equal(t, "st-123", q.Get("state"))
	require.Equal(t, testIssuer, q.Get("iss"))
	require.True(t, strings.HasPrefix(q.Get("code"), codePrefix))

	status, out := e.token(e.codeForm(q.Get("code")))
	require.Equal(t, http.StatusOK, status, out)
	require.Equal(t, "Bearer", out["token_type"])
	require.Equal(t, float64(3600), out["expires_in"])
	require.Equal(t, "career:read", out["scope"])

	p, err := e.store.Verify(context.Background(), out["access_token"].(string))
	require.NoError(t, err)
	require.Equal(t, e.userA, p.UserID)
	require.Equal(t, []string{"career:read"}, p.Scopes)
	require.Equal(t, e.clientID, p.ClientID)
}

func TestAuthorize_Rejections(t *testing.T) {
	e := newEnv(t)
	redirected := map[string]struct {
		mutate func(url.Values)
		code   string
	}{
		"plain PKCE":       {func(p url.Values) { p.Set("code_challenge_method", "plain") }, "invalid_request"},
		"no PKCE method":   {func(p url.Values) { p.Del("code_challenge_method") }, "invalid_request"},
		"no challenge":     {func(p url.Values) { p.Del("code_challenge") }, "invalid_request"},
		"missing resource": {func(p url.Values) { p.Del("resource") }, "invalid_target"},
		"other resource":   {func(p url.Values) { p.Set("resource", "https://api.test/other") }, "invalid_target"},
		"unknown scope":    {func(p url.Values) { p.Set("scope", "career:read admin") }, "invalid_scope"},
		"implicit flow":    {func(p url.Values) { p.Set("response_type", "token") }, "unsupported_response_type"},
	}
	for name, c := range redirected {
		t.Run(name, func(t *testing.T) {
			p := e.authorizeParams()
			c.mutate(p)
			rec := e.authorize(p)
			require.Equal(t, http.StatusFound, rec.Code)
			loc, err := url.Parse(rec.Header().Get("Location"))
			require.NoError(t, err)
			require.Equal(t, "client.test", loc.Host, "errors go back to the verified client")
			require.Equal(t, c.code, loc.Query().Get("error"))
			require.Equal(t, "st-123", loc.Query().Get("state"))
			require.Equal(t, testIssuer, loc.Query().Get("iss"))
		})
	}

	// Before the redirect URI is verified nothing is redirected.
	notRedirected := map[string]func(url.Values){
		"unregistered redirect": func(p url.Values) { p.Set("redirect_uri", "https://evil.test/cb") },
		"client_id not a URL":   func(p url.Values) { p.Set("client_id", "claude") },
		"http client_id":        func(p url.Values) { p.Set("client_id", "http://client.test/meta") },
	}
	for name, mutate := range notRedirected {
		t.Run(name, func(t *testing.T) {
			p := e.authorizeParams()
			mutate(p)
			rec := e.authorize(p)
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Empty(t, rec.Header().Get("Location"))
		})
	}
}

func TestAuthorize_LoopbackPortIsIgnored(t *testing.T) {
	e := newEnv(t)
	p := e.authorizeParams()
	p.Set("redirect_uri", "http://localhost:3118/callback")
	rec := e.authorize(p)
	require.Equal(t, http.StatusFound, rec.Code)
	require.True(t, strings.HasPrefix(rec.Header().Get("Location"), testWeb+"/oauth/consent"))
}

func TestAuthorize_UnfetchableClientIsNotRedirected(t *testing.T) {
	e := newEnv(t)
	cfg := NewConfig(testIssuer, testWeb)
	h := NewHandler(cfg, e.store, stubFetcher{err: errors.Join(ErrClientMetadata, errors.New("address is not public"))}, nil)
	r := chi.NewRouter()
	h.RegisterPublicRoutes(r)

	p := e.authorizeParams()
	p.Set("client_id", "https://unfetchable.test/meta/"+uuid.NewString())
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+p.Encode(), nil))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Empty(t, rec.Header().Get("Location"))
}

func TestConsent_RequestBelongsToFirstUser(t *testing.T) {
	e := newEnv(t)
	id := e.startRequest()

	// Deciding before the request was opened by anyone is refused.
	rec := e.do(http.MethodPost, "/api/oauth/requests/"+id+"/decision", e.userB, `{"approve":true}`, "application/json")
	require.Equal(t, http.StatusNotFound, rec.Code)

	require.Equal(t, http.StatusOK, e.do(http.MethodGet, "/api/oauth/requests/"+id, e.userA, "", "").Code)
	require.Equal(t, http.StatusNotFound, e.do(http.MethodGet, "/api/oauth/requests/"+id, e.userB, "", "").Code)
	rec = e.do(http.MethodPost, "/api/oauth/requests/"+id+"/decision", e.userB, `{"approve":true}`, "application/json")
	require.Equal(t, http.StatusNotFound, rec.Code)

	// No web session at all.
	require.Equal(t, http.StatusUnauthorized, e.do(http.MethodGet, "/api/oauth/requests/"+id, uuid.Nil, "", "").Code)

	// The owner can still decide, exactly once.
	e.approve(id, e.userA)
	rec = e.do(http.MethodPost, "/api/oauth/requests/"+id+"/decision", e.userA, `{"approve":true}`, "application/json")
	require.Equal(t, http.StatusNotFound, rec.Code)
}

func TestConsent_DecisionNeedsAnExplicitAnswer(t *testing.T) {
	e := newEnv(t)
	id := e.startRequest()
	require.Equal(t, http.StatusOK, e.do(http.MethodGet, "/api/oauth/requests/"+id, e.userA, "", "").Code)

	for _, body := range []string{`{}`, `{"aprove":true}`, `{"approve":null}`, `not json`} {
		rec := e.do(http.MethodPost, "/api/oauth/requests/"+id+"/decision", e.userA, body, "application/json")
		require.Equal(t, http.StatusBadRequest, rec.Code, body)
	}
	// None of those decided the request: it can still be approved.
	require.NotEmpty(t, e.approve(id, e.userA).Get("code"))
}

func TestConsent_ExpiredRequestIsGone(t *testing.T) {
	e := newEnv(t)
	id := e.startRequest()

	// The same request seen through a store whose requests are born expired.
	cfg := NewConfig(testIssuer, testWeb)
	cfg.RequestTTL = -time.Minute
	expired := NewStore(e.store.pool, cfg)
	p := e.authorizeParams()
	expiredID, err := expired.CreateRequest(context.Background(), db.InsertOAuthRequestParams{
		ClientID: e.clientID, RedirectUri: testRedirect, Scope: "career:read",
		CodeChallenge: p.Get("code_challenge"), Resource: testResource,
	})
	require.NoError(t, err)

	rec := e.do(http.MethodGet, "/api/oauth/requests/"+expiredID.String(), e.userA, "", "")
	require.Equal(t, http.StatusNotFound, rec.Code)
	rec = e.do(http.MethodPost, "/api/oauth/requests/"+expiredID.String()+"/decision", e.userA, `{"approve":true}`, "application/json")
	require.Equal(t, http.StatusNotFound, rec.Code)

	// The live one is unaffected.
	require.Equal(t, http.StatusOK, e.do(http.MethodGet, "/api/oauth/requests/"+id, e.userA, "", "").Code)
}

func TestAuthorize_StaleClientCacheIsRefetched(t *testing.T) {
	e := newEnv(t)
	cfg := NewConfig(testIssuer, testWeb)
	calls := 0
	authorize := func(f stubFetcher, redirect string) int {
		f.calls = &calls
		r := chi.NewRouter()
		NewHandler(cfg, e.store, f, nil).RegisterPublicRoutes(r)
		p := e.authorizeParams()
		p.Set("redirect_uri", redirect)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+p.Encode(), nil))
		return rec.Code
	}

	// First fetch caches the document for an hour: the second call is served
	// from the cache.
	require.Equal(t, http.StatusFound, authorize(stubFetcher{}, testRedirect))
	require.Equal(t, http.StatusFound, authorize(stubFetcher{}, testRedirect))
	require.Equal(t, 1, calls)

	// Once the cached row has expired, the document is fetched again, and a
	// redirect URI the client has since removed stops being accepted.
	require.NoError(t, e.store.SaveClient(context.Background(), &ClientMetadata{
		ClientID: e.clientID, ClientName: "Test Client", RedirectURIs: []string{testRedirect},
	}, -time.Minute))
	moved := stubFetcher{redirects: []string{"https://client.test/new-cb"}}
	require.Equal(t, http.StatusBadRequest, authorize(moved, testRedirect))
	require.Equal(t, 2, calls)
	require.Equal(t, http.StatusFound, authorize(moved, "https://client.test/new-cb"))
	require.Equal(t, 2, calls, "the refetched document is cached again")

	// A stale document is never used when the refetch fails.
	require.NoError(t, e.store.SaveClient(context.Background(), &ClientMetadata{
		ClientID: e.clientID, ClientName: "Test Client", RedirectURIs: []string{testRedirect},
	}, -time.Minute))
	down := stubFetcher{err: errors.Join(ErrClientMetadata, errors.New("unreachable"))}
	require.Equal(t, http.StatusBadRequest, authorize(down, testRedirect))
}

func TestAuthorize_OversizedParametersAreRefused(t *testing.T) {
	e := newEnv(t)
	for name, mutate := range map[string]func(url.Values){
		"state":          func(p url.Values) { p.Set("state", strings.Repeat("s", 513)) },
		"code_challenge": func(p url.Values) { p.Set("code_challenge", strings.Repeat("c", 129)) },
	} {
		t.Run(name, func(t *testing.T) {
			p := e.authorizeParams()
			mutate(p)
			rec := e.authorize(p)
			require.Equal(t, http.StatusFound, rec.Code)
			loc, _ := url.Parse(rec.Header().Get("Location"))
			require.Equal(t, "client.test", loc.Host)
			require.Equal(t, "invalid_request", loc.Query().Get("error"))
		})
	}
}

func TestConnectedApps_AbandonedAuthorizationIsNotListed(t *testing.T) {
	e := newEnv(t)
	// Approved, but the client never exchanged the code.
	e.approve(e.startRequest(), e.userA)
	grants, err := e.store.ListGrants(context.Background(), e.userA)
	require.NoError(t, err)
	require.Empty(t, grants)
}

func TestPurgeExpired_RemovesOnlyDeadRows(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	count := func(query string, args ...any) int {
		var n int
		require.NoError(t, e.admin.QueryRow(ctx, query, args...).Scan(&n))
		return n
	}

	// Live rows: a full token pair, a pending request and the cached client.
	access, _ := e.tokens(e.userA)
	liveRequest := e.startRequest()

	// Dead rows, all past the grace period: a second user's access and
	// refresh tokens and an unexchanged code pushed into the past, a request
	// that was never answered, and a client document unused for a month.
	deadAccess, _ := e.tokens(e.userB)
	require.NotEmpty(t, e.approve(e.startRequest(), e.userB).Get("code"))
	for _, stmt := range []string{
		`UPDATE oauth_tokens SET expires_at = now() - interval '2 hours' WHERE user_id = $1`,
		`UPDATE oauth_codes SET expires_at = now() - interval '2 hours' WHERE user_id = $1`,
	} {
		_, err := e.admin.Exec(ctx, stmt, e.userB)
		require.NoError(t, err)
	}
	deadRequest := e.startRequest()
	_, err := e.admin.Exec(ctx, `UPDATE oauth_requests SET expires_at = now() - interval '2 hours' WHERE id = $1`, deadRequest)
	require.NoError(t, err)
	deadClient := e.clientID + "-gone"
	require.NoError(t, e.store.SaveClient(ctx, &ClientMetadata{
		ClientID: deadClient, ClientName: "Gone", RedirectURIs: []string{testRedirect},
	}, -31*24*time.Hour))

	require.Equal(t, 2, count(`SELECT count(*) FROM oauth_tokens WHERE user_id = $1`, e.userB))
	require.Positive(t, count(`SELECT count(*) FROM oauth_codes WHERE user_id = $1`, e.userB))

	purged, err := e.store.PurgeExpired(ctx)
	require.NoError(t, err)
	require.GreaterOrEqual(t, purged, int64(5))

	require.Zero(t, count(`SELECT count(*) FROM oauth_tokens WHERE user_id = $1`, e.userB))
	require.Zero(t, count(`SELECT count(*) FROM oauth_codes WHERE user_id = $1`, e.userB))
	require.Zero(t, count(`SELECT count(*) FROM oauth_requests WHERE id = $1`, deadRequest))
	require.Zero(t, count(`SELECT count(*) FROM oauth_clients WHERE client_id = $1`, deadClient))
	require.False(t, e.verifies(deadAccess))

	require.True(t, e.verifies(access), "live tokens survive a purge")
	require.Equal(t, 2, count(`SELECT count(*) FROM oauth_tokens WHERE user_id = $1`, e.userA))
	require.Equal(t, 1, count(`SELECT count(*) FROM oauth_requests WHERE id = $1`, liveRequest))
	require.Equal(t, 1, count(`SELECT count(*) FROM oauth_clients WHERE client_id = $1`, e.clientID))
}

func TestConsent_Deny(t *testing.T) {
	e := newEnv(t)
	id := e.startRequest()
	require.Equal(t, http.StatusOK, e.do(http.MethodGet, "/api/oauth/requests/"+id, e.userA, "", "").Code)
	rec := e.do(http.MethodPost, "/api/oauth/requests/"+id+"/decision", e.userA, `{"approve":false}`, "application/json")
	require.Equal(t, http.StatusOK, rec.Code)
	var out struct {
		RedirectURL string `json:"redirect_url"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	u, _ := url.Parse(out.RedirectURL)
	require.Equal(t, "access_denied", u.Query().Get("error"))
	require.Empty(t, u.Query().Get("code"))
	require.Equal(t, "st-123", u.Query().Get("state"))

	grants, err := e.store.ListGrants(context.Background(), e.userA)
	require.NoError(t, err)
	require.Empty(t, grants, "denying creates no grant")
}

func TestToken_CodeIsSingleUseAndBound(t *testing.T) {
	e := newEnv(t)

	t.Run("wrong verifier, and the code is consumed by the attempt", func(t *testing.T) {
		code := e.approve(e.startRequest(), e.userA).Get("code")
		form := e.codeForm(code)
		form.Set("code_verifier", "not-the-verifier")
		status, out := e.token(form)
		require.Equal(t, http.StatusBadRequest, status)
		require.Equal(t, "invalid_grant", out["error"])
		status, out = e.token(e.codeForm(code))
		require.Equal(t, http.StatusBadRequest, status)
		require.Equal(t, "invalid_grant", out["error"])
	})

	t.Run("another client", func(t *testing.T) {
		form := e.codeForm(e.approve(e.startRequest(), e.userA).Get("code"))
		form.Set("client_id", "https://other.test/meta")
		status, out := e.token(form)
		require.Equal(t, http.StatusBadRequest, status)
		require.Equal(t, "invalid_grant", out["error"])
	})

	t.Run("another redirect URI", func(t *testing.T) {
		form := e.codeForm(e.approve(e.startRequest(), e.userA).Get("code"))
		form.Set("redirect_uri", "http://localhost/callback")
		status, out := e.token(form)
		require.Equal(t, http.StatusBadRequest, status)
		require.Equal(t, "invalid_grant", out["error"])
	})

	t.Run("second exchange revokes the tokens of the first", func(t *testing.T) {
		code := e.approve(e.startRequest(), e.userA).Get("code")
		status, out := e.token(e.codeForm(code))
		require.Equal(t, http.StatusOK, status)
		access := out["access_token"].(string)
		require.True(t, e.verifies(access))

		status, out = e.token(e.codeForm(code))
		require.Equal(t, http.StatusBadRequest, status)
		require.Equal(t, "invalid_grant", out["error"])
		require.False(t, e.verifies(access))
	})
}

func TestToken_RequestValidation(t *testing.T) {
	e := newEnv(t)
	code := e.approve(e.startRequest(), e.userA).Get("code")

	rec := e.do(http.MethodPost, "/oauth/token", uuid.Nil, `{"grant_type":"authorization_code"}`, "application/json")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "invalid_request")

	form := e.codeForm(code)
	form.Set("resource", "https://api.test/other")
	status, out := e.token(form)
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "invalid_target", out["error"])

	form = e.codeForm(code)
	form.Set("grant_type", "client_credentials")
	status, out = e.token(form)
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "unsupported_grant_type", out["error"])

	form = e.codeForm(code)
	form.Del("code_verifier")
	status, out = e.token(form)
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "invalid_request", out["error"])

	// None of the refused requests consumed the code. Without the resource
	// parameter the grant's own resource applies, and redirect_uri is
	// optional at the token endpoint (OAuth 2.1).
	form = e.codeForm(code)
	form.Del("resource")
	form.Del("redirect_uri")
	status, out = e.token(form)
	require.Equal(t, http.StatusOK, status, out)
}

func TestToken_RefreshRotatesAndDetectsReuse(t *testing.T) {
	e := newEnv(t)
	access1, refresh1 := e.tokens(e.userA)

	form := e.refreshForm(refresh1)
	form.Set("client_id", "https://other.test/meta")
	status, out := e.token(form)
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "invalid_grant", out["error"])

	status, out = e.token(e.refreshForm(refresh1))
	require.Equal(t, http.StatusOK, status, out)
	access2, refresh2 := out["access_token"].(string), out["refresh_token"].(string)
	require.NotEqual(t, refresh1, refresh2)
	require.False(t, e.verifies(access1), "the previous access token stops working")
	require.True(t, e.verifies(access2))

	// An access token is not a refresh token.
	status, _ = e.token(e.refreshForm(access2))
	require.Equal(t, http.StatusBadRequest, status)
	require.True(t, e.verifies(access2))

	// Replaying the rotated refresh token revokes the grant.
	status, out = e.token(e.refreshForm(refresh1))
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "invalid_grant", out["error"])
	require.False(t, e.verifies(access2))
	status, _ = e.token(e.refreshForm(refresh2))
	require.Equal(t, http.StatusBadRequest, status)
}

func TestVerify_RejectsWhatIsNotAnMCPAccessToken(t *testing.T) {
	e := newEnv(t)
	access, refresh := e.tokens(e.userA)
	require.True(t, e.verifies(access))

	for name, token := range map[string]string{
		"empty":         "",
		"refresh token": refresh,
		"web JWT shape": "eyJhbGciOiJIUzI1NiJ9.eyJ1c2VyX2lkIjoieCJ9.sig",
		"unknown":       accessPrefix + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"tampered":      access + "x",
	} {
		t.Run(name, func(t *testing.T) { require.False(t, e.verifies(token)) })
	}

	t.Run("token issued for another resource", func(t *testing.T) {
		other := NewStore(e.store.pool, NewConfig("https://elsewhere.test", testWeb))
		_, err := other.Verify(context.Background(), access)
		require.ErrorIs(t, err, ErrInvalidToken)
	})
}

func TestConnectedApps_ListAndRevoke(t *testing.T) {
	e := newEnv(t)
	access, refresh := e.tokens(e.userA)

	rec := e.do(http.MethodGet, "/api/me/connected-apps", e.userA, "", "")
	require.Equal(t, http.StatusOK, rec.Code)
	var apps []struct {
		ID         string   `json:"id"`
		ClientName string   `json:"client_name"`
		Scopes     []string `json:"scopes"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &apps))
	require.Len(t, apps, 1)
	require.Equal(t, "Test Client", apps[0].ClientName)
	require.Equal(t, []string{"career:read"}, apps[0].Scopes)

	rec = e.do(http.MethodGet, "/api/me/connected-apps", e.userB, "", "")
	require.JSONEq(t, `[]`, rec.Body.String(), "user B sees none of user A's apps")

	rec = e.do(http.MethodDelete, "/api/me/connected-apps/"+apps[0].ID, e.userB, "", "")
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.True(t, e.verifies(access), "user B cannot revoke user A's grant")

	rec = e.do(http.MethodDelete, "/api/me/connected-apps/"+apps[0].ID, e.userA, "", "")
	require.Equal(t, http.StatusNoContent, rec.Code)
	require.False(t, e.verifies(access), "revocation takes effect on the next request")
	status, _ := e.token(e.refreshForm(refresh))
	require.Equal(t, http.StatusBadRequest, status)

	rec = e.do(http.MethodGet, "/api/me/connected-apps", e.userA, "", "")
	require.JSONEq(t, `[]`, rec.Body.String())
}

func TestMetadata(t *testing.T) {
	cfg := NewConfig(testIssuer+"/", testWeb)
	h := NewHandler(cfg, nil, nil, nil)
	r := chi.NewRouter()
	h.RegisterPublicRoutes(r)

	get := func(path string) map[string]any {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, rec.Code)
		var out map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
		return out
	}

	as := get("/.well-known/oauth-authorization-server")
	require.Equal(t, testIssuer, as["issuer"])
	require.Equal(t, testIssuer+"/oauth/authorize", as["authorization_endpoint"])
	require.Equal(t, testIssuer+"/oauth/token", as["token_endpoint"])
	require.Equal(t, []any{"S256"}, as["code_challenge_methods_supported"])
	require.Equal(t, true, as["client_id_metadata_document_supported"])
	require.Equal(t, true, as["authorization_response_iss_parameter_supported"])
	require.NotContains(t, as, "registration_endpoint")

	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		pr := get(path)
		require.Equal(t, testResource, pr["resource"])
		require.Equal(t, []any{testIssuer}, pr["authorization_servers"])
	}
	require.Equal(t, testIssuer+"/.well-known/oauth-protected-resource/mcp", cfg.ResourceMetadataURL())
}
