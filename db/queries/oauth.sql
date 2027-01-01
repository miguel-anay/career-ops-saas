-- name: UpsertOAuthClient :one
INSERT INTO oauth_clients (client_id, client_name, redirect_uris, expires_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (client_id) DO UPDATE
  SET client_name   = EXCLUDED.client_name,
      redirect_uris = EXCLUDED.redirect_uris,
      fetched_at    = now(),
      expires_at    = EXCLUDED.expires_at
RETURNING *;

-- name: GetOAuthClient :one
SELECT * FROM oauth_clients
WHERE client_id = $1;

-- name: InsertOAuthRequest :one
INSERT INTO oauth_requests (
  client_id, redirect_uri, scope, state, code_challenge, resource, expires_at
) VALUES (
  $1, $2, $3, $4, $5, $6, $7
) RETURNING *;

-- name: GetOAuthRequest :one
SELECT * FROM oauth_requests
WHERE id = $1;

-- name: BindOAuthRequestUser :execrows
-- Binds a pending request to the first user who opens it. A request already
-- bound to another user, expired or decided is left untouched (0 rows).
UPDATE oauth_requests
SET user_id = $2
WHERE id = $1
  AND (user_id IS NULL OR user_id = $2)
  AND decided_at IS NULL
  AND expires_at > now();

-- name: DecideOAuthRequest :execrows
-- Marks a request decided exactly once, and only by the user it is bound to.
UPDATE oauth_requests
SET decided_at = now()
WHERE id = $1
  AND user_id = $2
  AND decided_at IS NULL
  AND expires_at > now();

-- name: InsertOAuthGrant :one
INSERT INTO oauth_grants (user_id, client_id, client_name, scope, resource)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: InsertOAuthCode :exec
INSERT INTO oauth_codes (
  code_hash, grant_id, user_id, client_id, redirect_uri, code_challenge, expires_at
) VALUES (
  $1, $2, $3, $4, $5, $6, $7
);

-- name: ListActiveOAuthGrantsByUser :many
-- A grant whose code was never exchanged has no tokens and connects nothing,
-- so it is not listed.
SELECT g.* FROM oauth_grants g
WHERE g.user_id = $1 AND g.revoked_at IS NULL
  AND EXISTS (SELECT 1 FROM oauth_tokens t WHERE t.grant_id = g.id)
ORDER BY g.created_at DESC;
