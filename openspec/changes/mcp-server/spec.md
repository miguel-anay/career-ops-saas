# Spec: `mcp-server`

Requirements for the first release (M1–M4) and the write tools (M5). Each
requirement is testable; the decision behind it is in `design.md`.

## Discovery

- **R1.** `GET /.well-known/oauth-protected-resource/mcp` returns metadata whose
  `resource` equals the public MCP URL, path included, and whose
  `authorization_servers` has exactly one entry.
- **R2.** `GET /.well-known/oauth-authorization-server` returns the authorize
  and token endpoints, `code_challenge_methods_supported: ["S256"]`,
  `client_id_metadata_document_supported: true`,
  `authorization_response_iss_parameter_supported: true` and
  `scopes_supported: ["career:read", "career:write"]`. It has no
  `registration_endpoint`.
- **R3.** A request to `/mcp` without a valid token gets 401 with
  `WWW-Authenticate: Bearer resource_metadata="<R1 URL>", scope="career:read"`.

## Clients

- **R4.** A `client_id` is accepted only if it is an HTTPS URL with a path whose
  fetched document names the same `client_id` and lists the requested redirect
  URI.
- **R5.** The fetcher refuses non-HTTPS URLs, hosts that resolve to private,
  loopback or link-local addresses, redirects, bodies over 64 KiB and responses
  slower than 5 s. Each refusal is an authorization error shown to the user,
  never a redirect.
- **R6.** Redirect URIs match exactly, except that the port is ignored for
  `localhost` and `127.0.0.1`.

## Authorization

- **R7.** `/oauth/authorize` rejects a request without `code_challenge`, with a
  method other than `S256`, without `resource`, or with a `resource` other than
  the MCP URL.
- **R8.** A valid request is stored for 10 minutes and the browser is sent to
  the web consent page. A signed-out user signs in with Google and returns to
  the same consent page.
- **R9.** The consent page shows the client name, the redirect host and each
  requested scope in plain words. Nothing is granted without an explicit
  approval, on every authorization (no remembered consent).
- **R10.** The decision endpoint requires the web session's Bearer token and
  binds the pending request to that user. A second user cannot decide it.
- **R11.** Approval redirects with `code`, `state` and `iss`; denial redirects
  with `error=access_denied`.

## Tokens

- **R12.** A code is exchanged once, within 60 s, by the same client and
  redirect URI, with the matching `code_verifier` and `resource`. A second
  exchange fails and revokes the grant.
- **R13.** The token response carries an opaque access token (1 h) and an
  opaque refresh token (30 d). Only SHA-256 hashes are stored.
- **R14.** Using a refresh token returns a new pair and invalidates the old
  refresh token. Presenting an invalidated refresh token revokes the grant and
  returns `invalid_grant`.
- **R15.** A web JWT on `/mcp` returns 401. An MCP token on any `/api/*` route
  returns 401. An MCP token issued for another `resource` returns 401.
- **R16.** Revoking a grant in "Connected apps" makes its access token fail on
  the next request.

## MCP endpoint

- **R17.** `/mcp` is stateless Streamable HTTP: no `Mcp-Session-Id`, GET and
  DELETE return 405.
- **R18.** Every tool runs with the token's user as the RLS tenant. User A's
  token never returns user B's rows, for every tool.
- **R19.** A tool whose scope the token lacks returns 403 `insufficient_scope`
  naming the scope.
- **R20.** A request whose token info is missing inside a tool handler fails
  closed; no query runs.

## Read tools (first release)

- **R21.** `list_jobs`, `get_job`, `get_report`, `list_applications`,
  `get_profile` and `list_companies` return the same data as their web
  endpoints for the same user.
- **R22.** Every result with a matching screen includes `url`, built from the
  configured web origin, with no token or other credential in it.
- **R23.** Text that came from a job posting is returned in a field marked as
  untrusted content, separate from fields the system wrote.

## Connected apps (web)

- **R24.** `configuracion` lists the user's grants with client name, scopes and
  last use, and can revoke each one.
- **R25.** Opening a deep link while signed out returns to that page after
  sign-in.

## Write tools (M5)

- **R26.** `add_job`, `update_application`, `update_profile`, `trigger_scan`
  and `submit_cv` (the CV as markdown or plain text) require `career:write`
  and go through the same services and input guards as the web.
- **R27.** `get_evaluation_brief(job_id)` returns the rubric, the user's CV and
  profile, and the job text marked untrusted. It fails with the web's existing
  errors when the CV or the job content is missing. It is read-only and needs
  `career:read`.
- **R28.** `save_evaluation(job_id, content_md, score, model?)` requires
  `career:write` and rejects a job that is not the user's, a score outside
  0–5, empty content and content over 64 KiB. Otherwise it enqueues storage
  and returns the report `url`. The declared score becomes the application
  score.
- **R29.** A stored client evaluation records origin `client` and the reported
  model name, does not increment `usage`, and is shown with its origin on the
  report page. The server-side evaluate endpoint keeps its free limit.
- **R30.** Tool descriptions say which tools change data and which spend server
  resources.

## Operations (M6)

- **R31.** `/mcp`, `/oauth/authorize` and `/oauth/token` are rate limited per
  client and per user.
- **R32.** Each tool call is logged with user, client, tool and outcome, never
  with token values or tool arguments that hold CV or job text.

## Not in this change

Dynamic client registration, API keys, stdio transport, submitting
applications, CV upload or PDF over MCP, plan enforcement and payments,
changing how the web signs in.
