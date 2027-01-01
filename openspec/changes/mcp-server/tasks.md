# Tasks: `mcp-server`

Plan for the proposal in this folder. MCP is the primary input channel; the web
app is the view. Each milestone ends with something that can be run and checked.

Test-first applies to every task that changes behavior: write the failing test,
then the code. Runners: `make test-go`, `make test-rls`, `make test-web`.

## M0 — Design decisions (no code)

Decisions are written in `design.md` (D1–D7); requirements in `spec.md`.

- [x] T-01: SDK handler and how a tool reads `TokenInfo` → D1.
- [x] T-02: OAuth library and token format → D2 (in-house, no library), D3
      (opaque, hashed).
- [x] T-03: Consent screen location → D5 (`web/`).
- [x] T-04: Plan gating → D7 (read free, write paid; caps open, enforcement
      waits for the payment change).
- [x] T-04b: Where `save_evaluation` validates → D6 (guards in the API, parse
      and store in the worker).
- [x] T-04c: Client registration → D4 (client ID metadata documents; DCR
      deferred, deprecated in the 2026-07-28 specification).
- [x] T-05: D1–D6 decided (owner delegated the technical choices, 2026-12-31);
      `spec.md` written. Open in D7: free caps and prices.

## M1 — Storage

- [ ] T-06: Migration for `oauth_clients` (cache of fetched client metadata
      documents), `oauth_requests` (pending authorizations, 10 min),
      `oauth_grants`, `oauth_codes`, `oauth_tokens`. Codes and tokens stored as
      hashes only; tokens carry the `resource` they were issued for.
- [ ] T-07: RLS policies for grant and token rows; pgTAP tests proving user A
      cannot read user B's grants.
- [ ] T-08: sqlc queries in `db/queries/oauth.sql`; regenerate.

## M2 — Authorization server (`api/internal/mcpauth/`)

- [x] T-09: Discovery endpoints: authorization server metadata (RFC 8414) and
      protected resource metadata (RFC 9728).
- [x] T-10: Client ID metadata document fetcher with SSRF guards (HTTPS only,
      no private/loopback/link-local addresses, no redirects, 64 KiB, 5 s),
      `client_id` equals the URL, cache by HTTP headers. Tests for each guard.
- [x] T-11: Authorize endpoint: PKCE S256 required, `resource` required and
      equal to the MCP URL, exact-match redirect URIs (loopback port ignored),
      stores the pending request and redirects to the web consent page.
- [x] T-12: Consent: `GET /api/oauth/requests/{id}` and `POST .../decision`
      (web JWT), and the `web/` page listing client name, redirect host and
      scopes. Depends on T-25.
- [x] T-13: Token endpoint: code exchange, 1h access token, refresh rotation,
      reuse of a rotated refresh token revokes the grant.
- [x] T-14: Revocation: `DELETE /api/me/connected-apps/{id}` (web session). A
      client-facing RFC 7009 `/oauth/revoke` endpoint is not built; add it if a
      client needs to sign itself out.
- [x] T-15: Tests: PKCE mismatch, `plain` rejected, unknown redirect URI,
      wrong or missing `resource`, expired code, reused code, refresh reuse,
      revoked grant, token for another resource rejected by `/mcp`.

## M3 — MCP endpoint with read tools (`api/internal/mcp/`)

- [x] T-16: Pin go-sdk v1.9.1 and confirm at that tag the names D1 relies on
      (`StreamableHTTPOptions.Stateless`, `JSONResponse`,
      `RequestExtra.TokenInfo`). Mount `/mcp` stateless behind
      `auth.RequireBearerToken` with an MCP-token authenticator that calls
      `middleware.SetUserID`, so RLS applies as it does for the web.
- [x] T-17: Token separation tests: a web token on `/mcp` returns 401; an MCP
      token on `/api/*` returns 401.
- [x] T-18: Scope check per tool (`career:read`, `career:write`).
- [x] T-19: Read tools: `list_jobs`, `get_job`, `get_report`,
      `list_applications`, `get_profile`, `list_companies`.
- [x] T-20: Every read tool result includes the `url` of its web screen, built
      from the configured web origin. No credential in the URL.
- [x] T-21: Tenant isolation test: user A's MCP token never returns user B's
      data.
- [ ] T-22 (partial): End-to-end against a local stack with a real MCP client.
      Done: the SDK's own client against the endpoint in-process, and a smoke
      run of the built binary. Not done: Claude itself, which needs the API on
      a public HTTPS URL.

**First release ends here.** Read-only, so a hostile job posting cannot make the
client change anything.

## M4 — Connected apps in the web

- [x] T-23: `GET /api/me/connected-apps` and `DELETE /api/me/connected-apps/{id}`.
- [x] T-24: "Connected apps" section in `configuracion`: list grants, revoke.
- [x] T-25: Deep links survive sign-in: an unauthenticated visit to a linked
      page returns to that page after Google sign-in. Runs before T-12, which
      needs it for the consent page.

## M5 — Write tools

- [x] T-26: `add_job`, `update_application`, `update_profile`. (`c38c132`)
- [x] T-27: `get_evaluation_brief` (rubric, CV, profile, job text marked
      untrusted) and `save_evaluation` (validates shape, stores the report with
      its origin, returns `url`). No server LLM call; tests prove
      `save_evaluation` does not consume the free evaluation limit and that the
      server-side evaluate endpoint still does. Per D6: `store-evaluation`
      worker job reusing the existing parser and repository, plus a migration
      for the report origin. (`31d27a9`, `c38c132`, worker and web commits)
- [x] T-27b: `trigger_scan`. Same service as the web, input guards unchanged.
      (`c38c132`)
- [x] T-28: Tool descriptions state which tools spend money or change data.
      (`c38c132`)
- [x] T-29: CV input over MCP as text (markdown), feeding the existing
      ingestion: `submit_cv`. (`c38c132`)

## M6 — Operations

- [ ] T-30: Rate limits on `/mcp` and the OAuth endpoints.
- [ ] T-30b: Dynamic client registration behind a flag, only if a client we
      want to support has no client ID metadata document.
- [ ] T-31: Audit log of tool calls per user and client.
- [ ] T-32: Update `README.md`, `ONBOARDING.md` and `CLAUDE.md` (new packages,
      env vars, how to connect a client).

## Later, separate changes

- Structured CV and public profile API (so `blog-cv` reads from the SaaS).
- Site templates and blog drafts from article digests.
- Reasoning modes from the CLI (`contacto`, `deep`, `interview-prep`,
  `ofertas`) as MCP prompts over the read tools, not as new screens.

## Order and dependencies

M0 → M1 → M2 → M3 is strictly sequential. M4 can run alongside M3. M5 starts
only after M3 has been used against real clients. M2 and M3 touch auth and
permissions: each gets its own commit and an independent review.
- L8 (2026-12-31): M2 API done in `api/internal/mcpauth/`. Route: inline.
  52 tests pass with `TEST_DATABASE_URL` set (the flow tests skip without it).
  Mutation checks: accepting `plain` PKCE, skipping the audience check, the
  redirect check or the address guard each fail a test. The first version of
  the address-guard test passed without the guard (TLS failed first); fixed.
  The token-prefix check is defence in depth only: removing it changes no
  observable behaviour, since an unknown hash is rejected anyway.
  Deviation from R12: the token endpoint accepts a request without `resource`
  and applies the grant's own, because whether Claude sends it there is
  unverified; a different `resource` is refused.
  New optional env var `PUBLIC_URL` (defaults to `http://localhost:<PORT>`).
- L9 (2026-12-31): native review of M1+M2 (lenses risk, resilience,
  reliability), consent granted by the owner. Outcome: approved, 19 advisory
  findings, none blocking. Fixed in `1a2db45`: no cleanup of expired rows,
  lock order in refresh rotation, silent 500s, default-deny on a malformed
  consent body, unbounded client-supplied strings, idle connections in the
  fetcher, IPv6 loopback, redirect_uri required at the token endpoint, IPv6
  transition prefixes, orphan grants listed, untested expiry and stale-cache
  paths, flow tests only reachable by hand (`make test-go-db`). Not changed,
  by decision: a lost refresh response forces re-authorization (reuse
  detection is required); a stale client document is never used when its
  refetch fails (fail closed). Open, needs the owner: rate limiting is still
  M6, and the SECURITY DEFINER functions assume the table owner bypasses RLS
  (same assumption as the existing `auth_upsert_user`).
- L10 (2026-12-31): M3 done in `api/internal/mcpserver/`. Route: inline.
  16 tests; removing the endpoint scope, the per-tool scope check or the
  untrusted posting field each fails a test. Deviation from R19: a tool whose
  scope is missing answers with a tool error naming the scope, not HTTP 403,
  because the scope is known only after the JSON-RPC body is read. The
  endpoint itself requires `career:read` and answers 403 without it.
- L11 (2026-12-31): M4 done in `web/`. Route: inline. Consent page at
  `/oauth/consent` (T-12 web half), "Aplicaciones conectadas" in
  `configuracion` (T-24), and return-to-page after sign-in via
  `lib/return-to.ts` (T-25), which accepts same-origin paths only. Web suite:
  17 files, 90 tests. `tsc` reports one error that predates this work
  (`EmailIngestButtons.test.tsx`). Not checked in a browser: no Google
  credentials are available to this session, so the sign-in round trip was
  exercised only through component tests.
- L12 (2026-12-31): native review of `1a2db45..8066559` (lenses risk,
  resilience, reliability), consent granted by the owner. Outcome: approved,
  12 advisory findings. Two were defects, fixed with a failing test first:
  `get_profile` failed output validation for any profile with data (the
  field was a `json.RawMessage` map, which the SDK declares as arrays), and
  the SDK's loopback Host guard answered 403 to every request arriving
  through a reverse proxy on the same host. Also fixed: tool failures are
  now logged with tool and user, server instructions mark all job and
  company text as third-party, `make test-go-db` refuses to run without
  `TEST_DATABASE_URL`, exact 401/403 per rejected token, purge and
  session-expiry tests. Not changed: `oauth_purge_expired` and the lock
  order live in migration 009 itself, which is correct only because 009 has
  never been applied outside this branch; a database that already ran an
  earlier 009 must re-apply `db/oauth_functions.sql`. Purge is unbatched
  (fine at this size, revisit in M6).
- L13 (2026-12-31): PR #70 opened. CI `rls-tests` failed 3 assertions that
  passed locally: `make test-rls` re-runs every migration, and 001's
  `GRANT ... ON ALL TABLES` gave `app_user` write access to `oauth_tokens`
  after 009 had run. Reproduced in a throwaway database; 009 now revokes
  everything on the OAuth tables before granting, so re-running in order
  restores the intended privileges.
- L14 (2026-12-31): PR #70 merged. M5 done on `feat/71-mcp-write-tools`
  (issue #71) at the owner's request, ahead of the "M3 used against real
  clients" condition above: no real client has connected yet, so the write
  tools are as unproven against one as the read tools. Route: inline.
  - `get_evaluation_brief` needs `career:read`, not `career:write`: it only
    reads what `get_job` and `get_profile` already return, plus the rubric.
  - The rubric is the worker's static system prompt, copied to
    `api/internal/evaluate/rubric.md`; `TestRubric_MatchesTheWorkersPrompt`
    fails when the two drift.
  - `save_evaluation` takes the client's declared score as the application
    score, also when the text cannot be split into blocks.
  - The CV emptiness and size guards moved from the web handler into
    `cv.Service.EnqueueIngest`, so the MCP tool gets them; the handler keeps
    its own, so the web's responses are unchanged.
  - Found by the real-database test of `store-evaluation`: the worker
    repository built the application row from the payload, and row-level
    security on `applications` only checks its own `user_id`, so a payload
    naming another user's job created a cross-tenant application that then
    blocked the owner's evaluation. The row is now selected from the user's
    own job. This also hardens the existing `evaluate-job`.
  - Deploy step: the `store-evaluation` queue has to be registered once per
    environment with `make pgboss-install`; until then `save_evaluation`
    answers "internal error".
  - Open: a token granted `career:write` alone cannot call `/mcp`, whose
    endpoint requires `career:read`. Plan gating (D7) is still not built.
  - Checks: `go test ./...` with `TEST_DATABASE_URL` all `ok`; worker
    `npm test` 236 passed, plus `store-evaluation-real-db` 3 passed against
    Postgres; web `vitest` 96 passed; the 7 pgTAP suites pass after
    re-running every migration in order.
- L15 (2027-01-01): independent verification and native review (lenses risk,
  reliability; approved and acknowledged) of the M5 commits.
  - Fixed: `ErrInvalidURL` had changed the error text of `POST /api/jobs`;
    `add_job` trimmed the URL where the web does not; `save_evaluation`,
    `update_application` and `update_profile` were annotated as
    non-destructive although they replace what the user had.
  - Deploy order: apply migration 010 before the new worker runs. The shared
    repository writes `reports.origin` for every evaluation, so against an
    unmigrated database the existing `evaluate-job` would delete the old
    report and fail to insert the new one.
  - Left for later, not defects of this change: `save` is several statements
    without a transaction, so two jobs for one posting can interleave
    (pre-existing; `store-evaluation` makes it easier to hit);
    `save_evaluation` has no per-user cap (M6, rate limits); the rubric drift
    test skips when the worker sources are absent; the model-name limit is
    100 runes in the API and 100 UTF-16 units in the worker.

