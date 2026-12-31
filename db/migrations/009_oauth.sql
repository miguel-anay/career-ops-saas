-- Migration 009: OAuth 2.1 authorization server storage for the MCP endpoint
-- (openspec/changes/mcp-server, design.md D2-D5).
--
-- Tenant data (grants, codes, tokens) has RLS forced from day one. Two tables
-- hold no tenant data and have no tenant policy:
--   - oauth_clients:  cache of fetched Client ID Metadata Documents.
--   - oauth_requests: a pending authorization, created before the user is
--                     known and bound to the first user who opens it.
-- Codes and tokens are stored as SHA-256 hashes only (bytea, 32 bytes).
--
-- The token endpoint and the /mcp verifier run before a tenant is known, so
-- they go through the SECURITY DEFINER functions at the end of this file, the
-- same way auth_upsert_user serves the Google callback.
--
-- Deployment assumption, shared with auth_upsert_user: the role that owns
-- these tables and functions is a superuser or has BYPASSRLS. FORCE ROW LEVEL
-- SECURITY applies policies to a plain owner too, and the functions would then
-- see no rows and reject every token (it fails closed).

CREATE TABLE oauth_clients (
  client_id     text        PRIMARY KEY,
  client_name   text        NOT NULL,
  redirect_uris jsonb       NOT NULL CHECK (jsonb_typeof(redirect_uris) = 'array'),
  fetched_at    timestamptz NOT NULL DEFAULT now(),
  expires_at    timestamptz NOT NULL
);

CREATE TABLE oauth_requests (
  id             uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
  client_id      text        NOT NULL REFERENCES oauth_clients(client_id) ON DELETE CASCADE,
  redirect_uri   text        NOT NULL,
  scope          text        NOT NULL,
  state          text        NOT NULL DEFAULT '',
  code_challenge text        NOT NULL,
  resource       text        NOT NULL,
  user_id        uuid        REFERENCES users(id) ON DELETE CASCADE,
  created_at     timestamptz NOT NULL DEFAULT now(),
  expires_at     timestamptz NOT NULL,
  decided_at     timestamptz
);
CREATE INDEX idx_oauth_requests_expires ON oauth_requests(expires_at);

CREATE TABLE oauth_grants (
  id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id      uuid        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  client_id    text        NOT NULL,
  client_name  text        NOT NULL,
  scope        text        NOT NULL,
  resource     text        NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now(),
  last_used_at timestamptz,
  revoked_at   timestamptz
);
CREATE INDEX idx_oauth_grants_user ON oauth_grants(user_id, created_at DESC);

CREATE TABLE oauth_codes (
  code_hash      bytea       PRIMARY KEY CHECK (octet_length(code_hash) = 32),
  grant_id       uuid        NOT NULL REFERENCES oauth_grants(id) ON DELETE CASCADE,
  user_id        uuid        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  client_id      text        NOT NULL,
  redirect_uri   text        NOT NULL,
  code_challenge text        NOT NULL,
  created_at     timestamptz NOT NULL DEFAULT now(),
  expires_at     timestamptz NOT NULL,
  used_at        timestamptz
);

CREATE TABLE oauth_tokens (
  token_hash bytea       PRIMARY KEY CHECK (octet_length(token_hash) = 32),
  grant_id   uuid        NOT NULL REFERENCES oauth_grants(id) ON DELETE CASCADE,
  user_id    uuid        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  kind       text        NOT NULL CHECK (kind IN ('access','refresh')),
  created_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz NOT NULL,
  -- Set when a refresh token has been exchanged for a new pair. A rotated
  -- token presented again is reuse and revokes the grant.
  rotated_at timestamptz
);
CREATE INDEX idx_oauth_tokens_grant ON oauth_tokens(grant_id);

ALTER TABLE oauth_grants ENABLE ROW LEVEL SECURITY;
ALTER TABLE oauth_grants FORCE  ROW LEVEL SECURITY;
ALTER TABLE oauth_codes  ENABLE ROW LEVEL SECURITY;
ALTER TABLE oauth_codes  FORCE  ROW LEVEL SECURITY;
ALTER TABLE oauth_tokens ENABLE ROW LEVEL SECURITY;
ALTER TABLE oauth_tokens FORCE  ROW LEVEL SECURITY;

CREATE POLICY tenant_oauth_grants ON oauth_grants
  USING      (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid)
  WITH CHECK (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);

CREATE POLICY tenant_oauth_codes ON oauth_codes
  USING      (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid)
  WITH CHECK (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);

CREATE POLICY tenant_oauth_tokens ON oauth_tokens
  USING      (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid)
  WITH CHECK (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);

-- Start from nothing: 001 grants app_user every privilege on ALL tables, so
-- re-running it after this migration (as `make test-rls` does) would hand a
-- tenant session write access to tokens. Re-running this file takes it back.
REVOKE ALL ON oauth_clients, oauth_requests, oauth_grants, oauth_codes, oauth_tokens FROM app_user;
GRANT SELECT, INSERT, UPDATE, DELETE ON oauth_clients, oauth_requests TO app_user;
GRANT SELECT, INSERT, UPDATE         ON oauth_grants                  TO app_user;
GRANT SELECT, INSERT                 ON oauth_codes                   TO app_user;
-- Tokens are written only by the SECURITY DEFINER functions below. A tenant
-- session may read its own rows (connected-apps screen) and nothing else.
GRANT SELECT                         ON oauth_tokens                  TO app_user;

-- ---------------------------------------------------------------------------
-- SECURITY DEFINER functions. Each runs as the table owner, so RLS is not
-- evaluated; each is keyed by a 256-bit secret hash the caller must present.
-- search_path is pinned so a caller cannot shadow the tables.
-- ---------------------------------------------------------------------------

-- oauth_exchange_code — the authorization_code grant, atomically.
-- Status: ok | invalid (unknown code, or client / redirect URI / PKCE /
-- expiry failed) | reused (code already exchanged; the grant is revoked).
-- Any failed attempt on a known code consumes it. p_redirect_uri may be NULL:
-- OAuth 2.1 no longer requires it at the token endpoint, so it is compared
-- only when the client sends it (PKCE is what binds the code to the client).
CREATE OR REPLACE FUNCTION oauth_exchange_code(
  p_code_hash      bytea,
  p_client_id      text,
  p_redirect_uri   text,
  p_code_challenge text,
  p_resource       text,
  p_access_hash    bytea,
  p_refresh_hash   bytea,
  p_access_ttl     interval,
  p_refresh_ttl    interval
) RETURNS TABLE (status text, user_id uuid, grant_id uuid, scope text)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  v_code  oauth_codes;
  v_grant oauth_grants;
BEGIN
  SELECT * INTO v_code FROM oauth_codes c WHERE c.code_hash = p_code_hash FOR UPDATE;
  IF NOT FOUND THEN
    RETURN QUERY SELECT 'invalid'::text, NULL::uuid, NULL::uuid, NULL::text;
    RETURN;
  END IF;

  IF v_code.used_at IS NOT NULL THEN
    UPDATE oauth_grants g SET revoked_at = now()
      WHERE g.id = v_code.grant_id AND g.revoked_at IS NULL;
    DELETE FROM oauth_tokens t WHERE t.grant_id = v_code.grant_id;
    RETURN QUERY SELECT 'reused'::text, NULL::uuid, NULL::uuid, NULL::text;
    RETURN;
  END IF;

  UPDATE oauth_codes c SET used_at = now() WHERE c.code_hash = p_code_hash;

  SELECT * INTO v_grant FROM oauth_grants g WHERE g.id = v_code.grant_id;

  IF v_code.expires_at <= now()
     OR v_code.client_id      <> p_client_id
     OR (p_redirect_uri IS NOT NULL AND v_code.redirect_uri <> p_redirect_uri)
     OR v_code.code_challenge <> p_code_challenge
     OR v_grant.resource      <> p_resource
     OR v_grant.revoked_at IS NOT NULL THEN
    RETURN QUERY SELECT 'invalid'::text, NULL::uuid, NULL::uuid, NULL::text;
    RETURN;
  END IF;

  INSERT INTO oauth_tokens (token_hash, grant_id, user_id, kind, expires_at) VALUES
    (p_access_hash,  v_grant.id, v_grant.user_id, 'access',  now() + p_access_ttl),
    (p_refresh_hash, v_grant.id, v_grant.user_id, 'refresh', now() + p_refresh_ttl);

  RETURN QUERY SELECT 'ok'::text, v_grant.user_id, v_grant.id, v_grant.scope;
END;
$$;

-- oauth_rotate_refresh — the refresh_token grant, atomically.
-- Status: ok | invalid (unknown, expired, wrong client or resource, grant
-- revoked) | reused (a rotated token presented again; the grant is revoked).
CREATE OR REPLACE FUNCTION oauth_rotate_refresh(
  p_refresh_hash     bytea,
  p_client_id        text,
  p_resource         text,
  p_new_access_hash  bytea,
  p_new_refresh_hash bytea,
  p_access_ttl       interval,
  p_refresh_ttl      interval
) RETURNS TABLE (status text, user_id uuid, grant_id uuid, scope text)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  v_token oauth_tokens;
  v_grant oauth_grants;
BEGIN
  -- Lock order is grant, then token, everywhere (see oauth_revoke_grant), so
  -- a refresh racing a revocation waits instead of deadlocking.
  SELECT g.* INTO v_grant FROM oauth_grants g
    WHERE g.id = (SELECT t.grant_id FROM oauth_tokens t
                   WHERE t.token_hash = p_refresh_hash AND t.kind = 'refresh')
    FOR UPDATE;
  IF NOT FOUND THEN
    RETURN QUERY SELECT 'invalid'::text, NULL::uuid, NULL::uuid, NULL::text;
    RETURN;
  END IF;

  SELECT * INTO v_token FROM oauth_tokens t
    WHERE t.token_hash = p_refresh_hash AND t.kind = 'refresh' FOR UPDATE;
  IF NOT FOUND THEN
    -- Deleted by a revocation that held the grant lock before us.
    RETURN QUERY SELECT 'invalid'::text, NULL::uuid, NULL::uuid, NULL::text;
    RETURN;
  END IF;

  IF v_token.rotated_at IS NOT NULL THEN
    UPDATE oauth_grants g SET revoked_at = now()
      WHERE g.id = v_grant.id AND g.revoked_at IS NULL;
    DELETE FROM oauth_tokens t WHERE t.grant_id = v_grant.id AND t.rotated_at IS NULL;
    RETURN QUERY SELECT 'reused'::text, NULL::uuid, NULL::uuid, NULL::text;
    RETURN;
  END IF;

  IF v_token.expires_at <= now()
     OR v_grant.revoked_at IS NOT NULL
     OR v_grant.client_id <> p_client_id
     OR v_grant.resource  <> p_resource THEN
    RETURN QUERY SELECT 'invalid'::text, NULL::uuid, NULL::uuid, NULL::text;
    RETURN;
  END IF;

  -- Keep the rotated refresh row so a later replay is detected as reuse;
  -- the access tokens of the previous pair stop working now.
  UPDATE oauth_tokens t SET rotated_at = now() WHERE t.token_hash = p_refresh_hash;
  DELETE FROM oauth_tokens t WHERE t.grant_id = v_grant.id AND t.kind = 'access';

  INSERT INTO oauth_tokens (token_hash, grant_id, user_id, kind, expires_at) VALUES
    (p_new_access_hash,  v_grant.id, v_grant.user_id, 'access',  now() + p_access_ttl),
    (p_new_refresh_hash, v_grant.id, v_grant.user_id, 'refresh', now() + p_refresh_ttl);

  RETURN QUERY SELECT 'ok'::text, v_grant.user_id, v_grant.id, v_grant.scope;
END;
$$;

-- oauth_verify_access_token — used by the /mcp verifier on every request.
-- Returns one row for a live access token of a live grant, none otherwise.
-- last_used_at is refreshed at most once a minute to keep the write rare.
CREATE OR REPLACE FUNCTION oauth_verify_access_token(p_token_hash bytea)
RETURNS TABLE (user_id uuid, grant_id uuid, client_id text, scope text,
               resource text, expires_at timestamptz)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  v_grant_id uuid;
BEGIN
  SELECT t.grant_id INTO v_grant_id
    FROM oauth_tokens t JOIN oauth_grants g ON g.id = t.grant_id
    WHERE t.token_hash = p_token_hash AND t.kind = 'access'
      AND t.expires_at > now() AND g.revoked_at IS NULL;
  IF NOT FOUND THEN
    RETURN;
  END IF;

  UPDATE oauth_grants g SET last_used_at = now()
    WHERE g.id = v_grant_id
      AND (g.last_used_at IS NULL OR g.last_used_at < now() - interval '1 minute');

  RETURN QUERY
    SELECT g.user_id, g.id, g.client_id, g.scope, g.resource, t.expires_at
      FROM oauth_tokens t JOIN oauth_grants g ON g.id = t.grant_id
      WHERE t.token_hash = p_token_hash;
END;
$$;

-- oauth_revoke_grant — revokes one of the caller's own grants and deletes its
-- tokens. Tenant sessions cannot write oauth_tokens, so revocation goes
-- through here. The owner is read from app.current_user_id, the same setting
-- the RLS policies use, so the function cannot be pointed at another tenant.
CREATE OR REPLACE FUNCTION oauth_revoke_grant(p_grant_id uuid)
RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  v_user_id uuid := NULLIF(current_setting('app.current_user_id', true), '')::uuid;
BEGIN
  IF v_user_id IS NULL THEN
    RETURN false;
  END IF;
  UPDATE oauth_grants g SET revoked_at = now()
    WHERE g.id = p_grant_id AND g.user_id = v_user_id AND g.revoked_at IS NULL;
  IF NOT FOUND THEN
    RETURN false;
  END IF;
  DELETE FROM oauth_tokens t WHERE t.grant_id = p_grant_id;
  RETURN true;
END;
$$;

-- oauth_purge_expired — housekeeping, run periodically by the API. Removes
-- what can no longer be used: expired pending requests, expired codes, and
-- expired tokens. A rotated refresh token is kept until it expires so that a
-- replay is still detected as reuse.
CREATE OR REPLACE FUNCTION oauth_purge_expired()
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  v_total bigint := 0;
  v_n     bigint;
BEGIN
  DELETE FROM oauth_requests WHERE expires_at < now() - interval '1 hour';
  GET DIAGNOSTICS v_n = ROW_COUNT; v_total := v_total + v_n;
  DELETE FROM oauth_codes WHERE expires_at < now() - interval '1 hour';
  GET DIAGNOSTICS v_n = ROW_COUNT; v_total := v_total + v_n;
  DELETE FROM oauth_tokens WHERE expires_at < now() - interval '1 hour';
  GET DIAGNOSTICS v_n = ROW_COUNT; v_total := v_total + v_n;
  DELETE FROM oauth_clients WHERE expires_at < now() - interval '30 days';
  GET DIAGNOSTICS v_n = ROW_COUNT; v_total := v_total + v_n;
  RETURN v_total;
END;
$$;

REVOKE ALL ON FUNCTION oauth_exchange_code(bytea, text, text, text, text, bytea, bytea, interval, interval) FROM PUBLIC;
REVOKE ALL ON FUNCTION oauth_rotate_refresh(bytea, text, text, bytea, bytea, interval, interval) FROM PUBLIC;
REVOKE ALL ON FUNCTION oauth_verify_access_token(bytea) FROM PUBLIC;
REVOKE ALL ON FUNCTION oauth_revoke_grant(uuid) FROM PUBLIC;
REVOKE ALL ON FUNCTION oauth_purge_expired() FROM PUBLIC;

GRANT EXECUTE ON FUNCTION oauth_exchange_code(bytea, text, text, text, text, bytea, bytea, interval, interval) TO app_user;
GRANT EXECUTE ON FUNCTION oauth_rotate_refresh(bytea, text, text, bytea, bytea, interval, interval) TO app_user;
GRANT EXECUTE ON FUNCTION oauth_verify_access_token(bytea) TO app_user;
GRANT EXECUTE ON FUNCTION oauth_revoke_grant(uuid) TO app_user;
GRANT EXECUTE ON FUNCTION oauth_purge_expired() TO app_user;
