# Proposal: `mcp-server`

## Problem

career-ops-saas can only be operated from its own web UI. A user who already
works inside an AI client (Claude, ChatGPT, an IDE agent) cannot ask it to add a
job, read an evaluation report, or update the tracker: the client has no way to
reach the API on the user's behalf.

The API surface an MCP server needs already exists (`/api/jobs`,
`/api/jobs/{id}/evaluate`, `/api/jobs/{id}/report`, `/api/applications`,
`/api/scan`, `/api/me/profile`). What is missing is the transport and, above all,
the authorization: today the only way to obtain a token is the browser Google
sign-in (`/auth/google` → `/auth/google/callback`), which returns an HS256 access
token (1h) and a rotating refresh token (7d) meant for the web app. An MCP client
cannot drive that flow, and remote MCP clients require OAuth 2.1 with PKCE and
client registration.

## Decision

Expose a remote MCP server (Streamable HTTP) from the Go API, and make the Go API
its own OAuth 2.1 authorization server for MCP clients. User identity is still
proven by the existing Google sign-in; the authorization server only adds the
consent step and issues MCP-specific tokens.

This follows the model already accepted in FactuFacil (ADR 0021: "the public MCP
server is its own OAuth authorization server"), with one simplification: here the
SaaS owns its users table, so there is no upstream credential to store. The
encrypted-credential half of ADR 0021 does not apply.

### Product model: MCP writes, web shows

MCP is the primary way to put data in and operate the system; the web app is
where the user looks at the result. Concretely:

- New capabilities are designed as MCP tools first. A web screen is added only
  when the result has to be looked at rather than talked about.
- Every tool result that has a matching screen returns its `url` (for example
  `save_evaluation` returns the report page, `list_applications` returns the
  tracker board at `/`). The AI client hands the link to the user.
- The link carries no credential. The web app keeps its own session; a user who
  is not signed in in the browser goes through Google sign-in once and then
  lands on the linked page.
- Sign-in stays Google. No email/password login is added: the tenant is the
  user, already isolated by RLS, and there is no password storage in the API
  today.

### Why inside `api/`

`CLAUDE.md` assigns auth and routing to the Go API and forbids the worker from
handling either. An MCP server is routing plus authorization, so it belongs in
the control plane. Tools call the existing domain `Servicer` interfaces directly;
no business logic is duplicated and none moves.

## Scope — capabilities delivered

1. **Authorization server** (`api/internal/mcpauth/`)
   - Discovery: OAuth Authorization Server Metadata (RFC 8414) and Protected
     Resource Metadata (RFC 9728).
   - Client registration through Client ID Metadata Documents, public clients
     only. Dynamic Client Registration (RFC 7591) is deferred: the 2026-07-28
     specification deprecates it (`design.md`, D4).
   - Authorization code flow with PKCE (S256 required). The authorize endpoint
     reuses the existing Google sign-in to identify the user, then shows a
     consent screen listing the requested scopes.
   - Token endpoint: access token 1h, refresh token rotated on every use, reuse
     of a rotated refresh token revokes the whole grant.
   - Revocation endpoint, and a "Connected apps" list in the web UI where the
     user can revoke a grant.

2. **Token separation.** MCP access tokens are not interchangeable with web
   tokens. The current `auth.Claims` carries no audience, so a web token and an
   MCP token would be indistinguishable to `middleware.Authenticator`. MCP tokens
   carry an audience bound to the MCP resource (RFC 8707) and are accepted only
   by the MCP endpoint; the `/api` group keeps rejecting them, and the MCP
   endpoint rejects web tokens.

3. **Storage.** New tables `oauth_clients`, `oauth_grants`, `oauth_codes`,
   `oauth_tokens`. Only hashes of codes and tokens are stored. Grant and token
   rows are tenant-scoped with RLS, same pattern as the existing tables.

4. **Scopes.** `career:read` and `career:write`. Each tool declares the scope it
   needs; a token without it gets an insufficient-scope error.

5. **MCP endpoint** (`api/internal/mcp/`), mounted at `/mcp`, behind a new
   authenticator that validates the MCP token and calls `middleware.SetUserID`,
   so RLS applies exactly as it does for the web.

6. **Tools.**

   | Tool | Scope | Backed by |
   |---|---|---|
   | `list_jobs`, `get_job` | read | `jobs` |
   | `get_report` | read | `evaluate` |
   | `get_evaluation_brief` | read | `evaluate`, `profile`, `jobs` |
   | `list_applications` | read | `tracker` |
   | `get_profile` | read | `profile` |
   | `list_companies` | read | `companies` |
   | `add_job` | write | `jobs` |
   | `save_evaluation` | write | `evaluate` |
   | `update_application` | write | `tracker` |
   | `trigger_scan` | write | `scan` |
   | `update_profile` | write | `profile` |

## Delivery order

1. Authorization server, token separation, storage, `/mcp` with the read tools.
2. Write tools, once the read path has run against real clients.

### Evaluation runs on the client's model

Over MCP the server does not call an LLM to evaluate. The user's AI client
already has a model, so it does the reasoning and the server stores the result:

1. `get_evaluation_brief(job_id)` returns the scoring rubric (the A-G block
   format the worker prompt uses today), the user's CV and profile, and the job
   text, marked as untrusted content.
2. The client's model writes the evaluation.
3. `save_evaluation(job_id, content_md, score)` validates the shape (score
   range, at least one recognised block, size limit), stores the report and
   returns its `url`. The row records that it came from a client and, when the
   client reports it, which model wrote it.

Consequences:

- Evaluation over MCP costs the server no LLM spend, so the 5-evaluation free
  limit (`freePlanEvalLimit`) does not apply to `save_evaluation`. The limit
  stays on the server-side path (`POST /api/jobs/{id}/evaluate`), which remains
  for web users without a client model.
- Scores written by different client models are not comparable with each other
  or with server-side scores. The report shows its origin.
- The rubric leaves the server. It is already public in the upstream CLI, so
  this is accepted.

`trigger_scan` still spends server money (scraping) and goes through the same
service as the web, with its existing input guards.

### Pricing direction

Flat monthly subscription; the paid plan covers what runs on the server. Free:
read-only MCP, a capped tracker, one CV template. Paid: write tools, scheduled
scans, all CV templates and PDF, the public CV/blog page. Exact caps and prices
are not decided, and there is no payment integration in the repository yet; it
is a separate change.

## Out of scope

- Personal access tokens / API keys. Considered and rejected as the primary
  mechanism: long-lived secrets pasted by hand, and not accepted by remote MCP
  connectors.
- A local stdio MCP server.
- Submitting applications. The product rule stays: nothing is sent to an
  employer without the user reviewing it.
- CV upload and PDF generation over MCP (binary transfer; revisit later).
- Changing the web sign-in or the existing web token format.

## Risks

- **Security surface.** This adds an internet-facing authorization server. A
  flaw in redirect URI validation, PKCE enforcement, or token audience checks
  exposes every tenant's data. Mitigations: exact-match redirect URIs, S256
  only, hashed tokens, audience checks tested in both directions, RLS as the
  last line of defense.
- **Client metadata fetch (SSRF).** Any HTTPS URL can present itself as a
  client, and the server fetches it. Mitigations: the fetch guards in
  `design.md` D4, the client name and redirect host on the consent screen,
  never auto-approve.
- **Prompt injection.** Job descriptions are untrusted text that the AI client
  will read through `get_job` / `get_report`. A hostile posting could try to
  steer the client into calling write tools. Mitigation: read and write are
  separate scopes, and the write tools ship second.
- **Maintenance.** The authorization server is our code to keep correct.

## Open questions

1. **SDK.** Checked against pkg.go.dev (`go-sdk/auth`, v1.9.1) on 2026-12-30:
   the official Go MCP SDK provides the resource-server half
   (`auth.RequireBearerToken`, `auth.TokenVerifier`,
   `auth.ProtectedResourceMetadataHandler`, `auth.TokenInfoFromContext`) and
   only client-side OAuth helpers. It ships no authorization server. So the
   authorize, token and revocation endpoints are ours. Resolved in `design.md`:
   D1 (handler and `req.Extra.TokenInfo`) and D2 (written in-house; none of the
   three libraries reviewed covers client metadata documents or RFC 8707, which
   is most of the work).
2. **Consent UI.** Resolved: rendered by `web/` (`design.md`, D5).
3. **Signing.** Resolved: opaque tokens looked up by hash (`design.md`, D3).
4. **Plan gating.** Direction: read tools on the free plan, write tools on the
   paid plan. Caps are open, and enforcement needs the payment change.
5. **Evaluation validation.** The block parser lives in the Node worker
   (`worker/domain/EvaluationParser.mjs`) and the API is Go. Either the API
   reimplements the shape check, or `save_evaluation` enqueues a worker job that
   parses and stores without calling an LLM.

## Verification

- Go unit tests per endpoint: PKCE mismatch, unknown redirect URI, expired and
  reused codes, refresh rotation and reuse detection, revoked grant.
- Token separation: a web token on `/mcp` and an MCP token on `/api/*` both
  return 401.
- pgTAP RLS tests for the new tables (`make test-rls`).
- Tenant isolation: user A's MCP token never returns user B's jobs.
- End-to-end with a real MCP client against a local stack.
