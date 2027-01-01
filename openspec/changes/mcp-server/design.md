# Design: MCP server — M0 decisions

Status: D1–D6 are decided. On 2026-12-31 the owner delegated the technical
choices ("choose the best option") after reviewing the JWT alternative for D3.
D7 keeps its open part: free caps and prices are the owner's. Sources are listed
at the end; each decision says what was verified and what was not.

## D1 — SDK and transport (T-01)

Use `github.com/modelcontextprotocol/go-sdk` v1.9.1 (latest release, 2026-12-07).

```go
h := mcp.NewStreamableHTTPHandler(
    func(*http.Request) *mcp.Server { return server },
    &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true},
)
protected := auth.RequireBearerToken(verifier, &auth.RequireBearerTokenOptions{
    ResourceMetadataURL: publicURL + "/.well-known/oauth-protected-resource/mcp",
    Scopes:              []string{"career:read"},
})(h)
```

- `Stateless: true`: every tool is request/response and the server never calls
  the client. No `Mcp-Session-Id`, no session store, any API replica can serve
  any request. It matches the sessionless direction of the 2026-07-28 revision.
- A tool handler reads the caller from `req.Extra.TokenInfo` (`UserID`,
  `Scopes`). It is nil when the request carried no auth context, so the shared
  tool wrapper checks it and fails closed before calling `middleware.SetUserID`.
- The verifier returns an error that unwraps to `auth.ErrInvalidToken`; the
  middleware answers 401 with the `WWW-Authenticate` challenge.
- Write tools check `career:write` themselves and answer 403
  `insufficient_scope`, because the middleware option holds one scope list for
  the whole endpoint.

Verified in source on `main`: `RequestExtra.TokenInfo`, the copy from the HTTP
request context in `servePOST`, `StreamableHTTPOptions.Stateless` and
`JSONResponse`. Not verified at the v1.9.1 tag: T-16 starts with a compile-time
check of these names against the pinned version.

## D2 — Authorization server: written in-house, no OAuth library (T-02)

The authorization server is written on the standard library in
`api/internal/mcpauth/`.

| Library | Why not |
|---|---|
| `ory/fosite` | Newest version shown is v0.49.0 (2024-12). Docs read state no client registration, no RFC 8707, no RFC 8414. Large strategy/storage surface for one grant type. |
| `zitadel/oidc` | An OpenID Connect provider library. We need no ID tokens or signing keys; storage interfaces are undocumented on pkg.go.dev. |
| `go-oauth2/oauth2` v4 | Closest fit (PKCE S256, pluggable `TokenStore`, atomic single-use codes). Still leaves metadata, client ID metadata documents, `resource` binding and hashing to us, which is most of the work. |

What we own instead is small and fixed: `/oauth/authorize`, `/oauth/token`
(grants `authorization_code` and `refresh_token` only), two metadata documents
and the client metadata fetcher. Public clients only; no client secrets, no
`client_credentials`.

Trade-off: we own security-critical code. Mitigations are already in the task
list: M2 has its own commit and an independent review, and gets a test per
rule below. Fallback if the scope grows: adopt `go-oauth2/oauth2` v4 behind the
same package boundary.

Rules the implementation must hold:

- PKCE is mandatory, `S256` only. `plain` is rejected.
- Authorization codes: single use, 60 s lifetime, bound to client, redirect
  URI, code challenge, resource and user. Reuse revokes the grant.
- Redirect URIs match exactly. For `localhost` and `127.0.0.1` the port is
  ignored (Claude Code uses an ephemeral loopback port).
- `resource` is required on authorize and token requests and must equal the
  canonical MCP URL. The token row stores it and the verifier rejects any other
  value (RFC 8707 audience check).
- The authorization response carries `iss`, and metadata advertises
  `authorization_response_iss_parameter_supported: true` (RFC 9207).
- Token endpoint accepts `application/x-www-form-urlencoded` only and answers
  within the 10 s budget Claude allows.

## D3 — Token format (T-02)

Opaque tokens: 32 random bytes, base64url, with a short type prefix. Only the
SHA-256 hash is stored.

- Access token: 1 hour. Refresh token: 30 days, rotated on every use.
- Refresh reuse (a rotated token presented again) revokes the whole grant and
  answers `invalid_grant`.
- Revoking a grant in "Connected apps" takes effect on the next request,
  because every request is a lookup. This is the reason to prefer opaque tokens
  over a second JWT secret.
- Alternative considered: JWT access tokens. Rejected because the API is both
  issuer and verifier and every tool call already opens a database
  transaction, so skipping the token lookup saves nothing, while revocation
  would lag until expiry and a shared format with the web JWTs invites token
  confusion. Revisit if `/mcp` moves to a service without database access.
- MCP tokens live in `oauth_tokens` and are never accepted by
  `middleware.Authenticator`; web JWTs are never accepted by `/mcp`.

## D4 — Client registration: metadata documents first, DCR deferred

This changes the proposal, which relied on open Dynamic Client Registration.

- The 2026-07-28 specification deprecates DCR ("remains in the specification
  for at least twelve months") and makes Client ID Metadata Documents (CIMD)
  the method servers and clients should support.
- Claude supports both and prefers CIMD when the server advertises it; Claude
  Code discovers CIMD automatically.

Decision: the first release supports CIMD only and advertises
`client_id_metadata_document_supported: true`. The `client_id` is an HTTPS URL;
the server fetches it, checks that the document's `client_id` equals the URL,
and validates the request's redirect URI against the document.

Consequences:

- No registration endpoint, so the "open DCR" risk in the proposal goes away
  and `oauth_clients` becomes a cache of fetched documents, not a registry.
- New risk: the server fetches a URL chosen by the caller (SSRF). The fetcher
  allows HTTPS only, resolves the host and refuses private, loopback and
  link-local addresses, follows no redirects, caps the body at 64 KiB and the
  request at 5 s, and caches by HTTP cache headers.
- DCR is added later, behind a flag, only if a client we want to support has no
  CIMD. Which non-Claude clients need it was not checked.

Known client values (Claude): callback `https://claude.ai/api/mcp/auth_callback`
for hosted apps; `http://localhost/callback` and `http://127.0.0.1/callback`
for Claude Code.

## D5 — Consent screen lives in `web/` (T-03)

The API cannot identify the browser user: the web keeps its tokens in
`localStorage` (`web/lib/auth.ts`) and sends them as a Bearer header, and the
API renders no HTML. So:

1. `GET /oauth/authorize` (API) validates client, redirect URI, PKCE, scope and
   resource. On failure it shows an error and does not redirect. On success it
   stores the pending request (10 min) and redirects to
   `{WEB_ORIGIN}/oauth/consent?request=<id>`.
2. The consent page requires the web session. A signed-out user goes through
   Google sign-in and returns to the same URL (this is T-25, which moves ahead
   of M2).
3. The page calls `GET /api/oauth/requests/{id}` and shows the client name, the
   redirect host and the scopes in plain words.
4. Approve or deny is `POST /api/oauth/requests/{id}/decision` with the Bearer
   header. The API answers with the redirect URL (code or `access_denied`) and
   the page navigates to it.

The decision call needs the Bearer header, which a cross-site form cannot
send, so it is not exposed to CSRF. The pending request is bound to the first
user who opens it.

## D6 — `save_evaluation` validates in the API and stores through the worker (T-04b)

The block parser and the four writes of an evaluation (application, report,
usage, job status) live in the worker (`EvaluationParser.mjs`,
`PgEvaluationRepository.mjs`). Rewriting them in Go would create two parsers
that drift.

- The API checks what it can answer synchronously: the job belongs to the
  user, `score` is within 0–5, `content_md` is non-empty and under 64 KiB.
- It enqueues a `store-evaluation` job. The worker parses with the existing
  parser and saves with the existing repository, with two differences: it does
  not increment `usage`, and it records the origin (`client`) and the model
  name when the client reports one.
- The tool returns `url` (`/jobs/{id}`) at once; the page already handles a
  report that is not there yet.

Cost: a malformed evaluation is not rejected in the tool result. It is stored
with the existing parse-error marker, exactly as a malformed server-side
evaluation is today.

Needs a migration: an origin column on `reports`.

## D7 — Plan gating (T-04)

Direction agreed: read tools on the free plan, write tools on the paid plan.
The first release has read tools only, so it ships without gating. Gating is a
check on `users.plan` in the shared write-tool wrapper and lands with the
payment change. Free caps and prices are the owner's decision and stay open.

## Endpoints

| Path | Purpose |
|---|---|
| `POST /mcp` | MCP endpoint (Streamable HTTP, stateless) |
| `GET /.well-known/oauth-protected-resource/mcp` | Protected resource metadata; `resource` equals the URL users type into the client, path included |
| `GET /.well-known/oauth-authorization-server` | Authorization server metadata (RFC 8414) |
| `GET /oauth/authorize` | Starts authorization, redirects to the web consent page |
| `POST /oauth/token` | `authorization_code` and `refresh_token` grants |
| `GET /api/oauth/requests/{id}`, `POST .../decision` | Consent page backend (web JWT) |
| `GET/DELETE /api/me/connected-apps` | List and revoke grants (web JWT) |

Scopes: `career:read`, `career:write`. `offline_access` is not listed; the
authorization code grant always returns a refresh token.

## Found on the way, outside this change

`GoogleCallback` redirects to the web with the access and refresh tokens in the
query string (`api/internal/auth/handler.go`), so they reach browser history
and any proxy log. The OAuth flow added here does not use that path, but the
consent page depends on the same session. Worth its own fix.

## Sources

- MCP authorization specification, revision 2026-07-28, and its client
  registration page (modelcontextprotocol.io).
- Claude connector documentation: `claude.com/docs/connectors/building` and
  `.../building/authentication`; `code.claude.com/docs/en/mcp`.
- go-sdk: pkg.go.dev for `mcp` and `auth` (v1.9.1); `mcp/shared.go`,
  `mcp/streamable.go` and `examples/server/auth-middleware/main.go` on `main`.
- pkg.go.dev and READMEs of `ory/fosite`, `go-oauth2/oauth2`, `zitadel/oidc`.

Not verified: PKCE method wording in the specification (Claude always sends
`S256`), whether Claude sends `resource` on token requests, and which
non-Claude clients lack CIMD.
