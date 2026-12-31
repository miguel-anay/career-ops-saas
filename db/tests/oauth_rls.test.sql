-- Run locally: make test-rls
-- Run manually as app_user (a superuser bypasses RLS and would make these
-- assertions false positives):
--   PGPASSWORD=app_pw pg_prove -U app_user -d careerops db/tests/oauth_rls.test.sql
-- Requires: pgTAP + db/migrations/009_oauth.sql applied.
--
-- Covers openspec/changes/mcp-server/spec.md R12-R16 at the storage layer:
-- tenant isolation of grants/codes/tokens, single-use codes, refresh rotation
-- with reuse detection, and immediate revocation.

BEGIN;
SELECT plan(39);

CREATE FUNCTION pg_temp.h(t text) RETURNS bytea LANGUAGE sql AS
  $$ SELECT sha256(convert_to(t, 'UTF8')) $$;

-- Creates a grant plus a 60 s code for the current tenant; returns the grant id.
CREATE FUNCTION pg_temp.seed(p_code text, p_ttl interval DEFAULT '60 seconds')
RETURNS uuid LANGUAGE plpgsql AS $$
DECLARE
  v_user  uuid := current_setting('app.current_user_id')::uuid;
  v_grant uuid;
BEGIN
  INSERT INTO oauth_grants (user_id, client_id, client_name, scope, resource)
  VALUES (v_user, 'https://client.test/meta', 'Test client', 'career:read', 'https://api.test/mcp')
  RETURNING id INTO v_grant;
  INSERT INTO oauth_codes (code_hash, grant_id, user_id, client_id, redirect_uri, code_challenge, expires_at)
  VALUES (pg_temp.h(p_code), v_grant, v_user, 'https://client.test/meta',
          'https://client.test/cb', 'challenge', now() + p_ttl);
  RETURN v_grant;
END;
$$;

CREATE FUNCTION pg_temp.exchange(p_code text, p_tag text,
  p_client text DEFAULT 'https://client.test/meta',
  p_redirect text DEFAULT 'https://client.test/cb',
  p_challenge text DEFAULT 'challenge',
  p_resource text DEFAULT 'https://api.test/mcp',
  p_access_ttl interval DEFAULT '1 hour',
  p_refresh_ttl interval DEFAULT '30 days')
RETURNS text LANGUAGE sql AS $$
  SELECT status FROM oauth_exchange_code(pg_temp.h(p_code), p_client, p_redirect,
    p_challenge, p_resource, pg_temp.h('access-' || p_tag), pg_temp.h('refresh-' || p_tag),
    p_access_ttl, p_refresh_ttl)
$$;

CREATE FUNCTION pg_temp.rotate(p_old text, p_new text,
  p_client text DEFAULT 'https://client.test/meta')
RETURNS text LANGUAGE sql AS $$
  SELECT status FROM oauth_rotate_refresh(pg_temp.h('refresh-' || p_old), p_client,
    'https://api.test/mcp', pg_temp.h('access-' || p_new), pg_temp.h('refresh-' || p_new),
    interval '1 hour', interval '30 days')
$$;

CREATE FUNCTION pg_temp.live(p_tag text) RETURNS int LANGUAGE sql AS $$
  SELECT count(*)::int FROM oauth_verify_access_token(pg_temp.h('access-' || p_tag))
$$;

DO $$
DECLARE
  v_a users;
  v_b users;
BEGIN
  SELECT * INTO v_a FROM auth_upsert_user('oauth-itest-a@test.invalid', 'oauth_itest_google_a', NULL);
  SELECT * INTO v_b FROM auth_upsert_user('oauth-itest-b@test.invalid', 'oauth_itest_google_b', NULL);
  PERFORM set_config('test.user_a', v_a.id::text, false);
  PERFORM set_config('test.user_b', v_b.id::text, false);
  PERFORM set_config('app.current_user_id', v_a.id::text, false);
  PERFORM set_config('test.grant_1', pg_temp.seed('code-1')::text, false);
END;
$$;

-- RLS is enabled and forced on the three tenant tables.
SELECT ok((SELECT relrowsecurity AND relforcerowsecurity FROM pg_class WHERE relname = 'oauth_grants'),
  'RLS enabled and forced on oauth_grants');
SELECT ok((SELECT relrowsecurity AND relforcerowsecurity FROM pg_class WHERE relname = 'oauth_codes'),
  'RLS enabled and forced on oauth_codes');
SELECT ok((SELECT relrowsecurity AND relforcerowsecurity FROM pg_class WHERE relname = 'oauth_tokens'),
  'RLS enabled and forced on oauth_tokens');

-- R12: a code is exchanged once.
SELECT is(pg_temp.exchange('code-1', 't1'), 'ok', 'first exchange of a valid code succeeds');
SELECT is(pg_temp.live('t1'), 1, 'issued access token verifies');
SELECT is((SELECT count(*)::int FROM oauth_verify_access_token(pg_temp.h('refresh-t1'))), 0,
  'a refresh token is not accepted as an access token');
SELECT is((SELECT count(*)::int FROM oauth_verify_access_token(pg_temp.h('unknown'))), 0,
  'an unknown token does not verify');
SELECT is((SELECT user_id::text FROM oauth_verify_access_token(pg_temp.h('access-t1'))),
  current_setting('test.user_a'), 'verification returns the grant owner');

-- Tenant isolation: user B sees none of user A's rows and cannot write them.
SELECT set_config('app.current_user_id', current_setting('test.user_b'), false);
SELECT is((SELECT count(*)::int FROM oauth_grants), 0, 'user B sees no grants of user A');
SELECT is((SELECT count(*)::int FROM oauth_codes), 0, 'user B sees no codes of user A');
SELECT is((SELECT count(*)::int FROM oauth_tokens), 0, 'user B sees no tokens of user A');
SELECT throws_ok(
  format($q$INSERT INTO oauth_grants (user_id, client_id, client_name, scope, resource)
            VALUES (%L, 'c', 'n', 's', 'r')$q$, current_setting('test.user_a')),
  '42501', NULL, 'user B cannot insert a grant for user A');
SELECT is(oauth_revoke_grant(current_setting('test.grant_1')::uuid), false,
  'user B cannot revoke a grant of user A');
SELECT is(pg_temp.live('t1'), 1, 'the token of user A still verifies after that attempt');

-- A tenant session cannot mint or alter tokens directly.
SELECT set_config('app.current_user_id', current_setting('test.user_a'), false);
SELECT throws_ok(
  format($q$INSERT INTO oauth_tokens (token_hash, grant_id, user_id, kind, expires_at)
            VALUES (sha256('x'), %L, %L, 'access', now() + interval '1 hour')$q$,
         current_setting('test.grant_1'), current_setting('test.user_a')),
  '42501', NULL, 'a tenant session cannot insert tokens');
SELECT throws_ok($q$UPDATE oauth_tokens SET expires_at = now() + interval '10 years'$q$,
  '42501', NULL, 'a tenant session cannot extend tokens');
SELECT is((SELECT count(*)::int FROM oauth_tokens), 2, 'the owner can list their own tokens');

-- R14: refresh rotation, then reuse of the rotated token revokes the grant.
SELECT is(pg_temp.rotate('t1', 't2', 'https://other.test/meta'), 'invalid',
  'another client cannot use the refresh token');
SELECT is(pg_temp.rotate('t1', 't2'), 'ok', 'refresh returns a new pair');
SELECT is(pg_temp.live('t1'), 0, 'the previous access token stops verifying');
SELECT is(pg_temp.live('t2'), 1, 'the new access token verifies');
SELECT is(pg_temp.rotate('t1', 't3'), 'reused', 'a rotated refresh token is detected as reuse');
SELECT is(pg_temp.live('t2'), 0, 'reuse revokes the grant: its access token stops verifying');
SELECT is(pg_temp.rotate('t2', 't4'), 'invalid', 'the revoked grant cannot be refreshed');

-- R12: second exchange of a used code is reuse.
SELECT is(pg_temp.exchange('code-1', 't5'), 'reused', 'a used code cannot be exchanged again');

-- R12: every binding of the code is checked, and a failed attempt consumes it.
SELECT pg_temp.seed('code-pkce');
SELECT is(pg_temp.exchange('code-pkce', 'p1', p_challenge => 'other'), 'invalid', 'PKCE mismatch is rejected');
SELECT is(pg_temp.exchange('code-pkce', 'p2'), 'reused', 'the code is consumed by the failed attempt');
SELECT pg_temp.seed('code-redirect');
SELECT is(pg_temp.exchange('code-redirect', 'r1', p_redirect => 'https://evil.test/cb'), 'invalid',
  'redirect URI mismatch is rejected');
SELECT pg_temp.seed('code-resource');
SELECT is(pg_temp.exchange('code-resource', 'x1', p_resource => 'https://api.test/other'), 'invalid',
  'resource mismatch is rejected');
SELECT pg_temp.seed('code-expired', interval '-1 second');
SELECT is(pg_temp.exchange('code-expired', 'e1'), 'invalid', 'an expired code is rejected');
SELECT is(pg_temp.exchange('code-unknown', 'u1'), 'invalid', 'an unknown code is rejected');

-- OAuth 2.1: redirect_uri may be omitted at the token endpoint.
SELECT pg_temp.seed('code-noredirect');
SELECT is(pg_temp.exchange('code-noredirect', 'n1', p_redirect => NULL), 'ok',
  'the redirect URI is optional at the token endpoint');

-- Expiry of tokens, not only of codes.
SELECT pg_temp.seed('code-shortaccess');
SELECT is(pg_temp.exchange('code-shortaccess', 'sa', p_access_ttl => interval '-1 second'), 'ok',
  'a pair with an already-expired access token can be issued for the test');
SELECT is(pg_temp.live('sa'), 0, 'an expired access token does not verify');
SELECT pg_temp.seed('code-shortrefresh');
SELECT is(pg_temp.exchange('code-shortrefresh', 'sr', p_refresh_ttl => interval '-1 second'), 'ok',
  'a pair with an already-expired refresh token can be issued for the test');
SELECT is(pg_temp.rotate('sr', 'sr2'), 'invalid', 'an expired refresh token cannot be used');
SELECT is(pg_temp.live('sr'), 1, 'an expired refresh token is not treated as reuse: the grant survives');

-- R16: revocation by the owner takes effect at once.
SELECT set_config('test.grant_2', pg_temp.seed('code-2')::text, false);
-- Wrapped in DO: a bare SELECT would print "ok", which TAP reads as a test.
DO $$ BEGIN PERFORM pg_temp.exchange('code-2', 'v1'); END $$;
SELECT is(oauth_revoke_grant(current_setting('test.grant_2')::uuid), true, 'the owner can revoke a grant');
SELECT is(pg_temp.live('v1'), 0, 'a revoked grant stops verifying on the next request');

SELECT * FROM finish();
ROLLBACK;
