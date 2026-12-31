package mcpauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/miguel-anay/career-ops-saas/api/internal/db"
	"github.com/miguel-anay/career-ops-saas/api/internal/platform"
)

var (
	// ErrRequestGone covers a pending authorization that does not exist, has
	// expired, was already decided, or belongs to another user. They are
	// indistinguishable on purpose.
	ErrRequestGone = errors.New("authorization request not available")
	// ErrInvalidGrant is the OAuth invalid_grant condition.
	ErrInvalidGrant = errors.New("invalid grant")
	// ErrInvalidToken is returned by Verify for any token that must not be
	// accepted.
	ErrInvalidToken = errors.New("invalid token")
)

// Principal is the verified caller of an MCP request.
type Principal struct {
	UserID    uuid.UUID
	GrantID   uuid.UUID
	ClientID  string
	Scopes    []string
	ExpiresAt time.Time
}

// TokenPair is what the token endpoint returns.
type TokenPair struct {
	AccessToken  string
	RefreshToken string
	Scope        string
}

// Store is the persistence of the authorization server.
type Store struct {
	pool *pgxpool.Pool
	cfg  Config
}

func NewStore(pool *pgxpool.Pool, cfg Config) *Store {
	return &Store{pool: pool, cfg: cfg}
}

func (s *Store) queries() *db.Queries { return platform.PoolQueries(s.pool) }

// CachedClient returns the cached metadata of a client, or nil when there is
// none or it has expired.
func (s *Store) CachedClient(ctx context.Context, clientID string) (*ClientMetadata, error) {
	row, err := s.queries().GetOAuthClient(ctx, clientID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get oauth client: %w", err)
	}
	if !row.ExpiresAt.After(time.Now()) {
		return nil, nil
	}
	md := &ClientMetadata{ClientID: row.ClientID, ClientName: row.ClientName}
	if err := json.Unmarshal(row.RedirectUris, &md.RedirectURIs); err != nil {
		return nil, fmt.Errorf("decode cached redirect uris: %w", err)
	}
	return md, nil
}

func (s *Store) SaveClient(ctx context.Context, md *ClientMetadata, ttl time.Duration) error {
	uris, err := json.Marshal(md.RedirectURIs)
	if err != nil {
		return err
	}
	_, err = s.queries().UpsertOAuthClient(ctx, db.UpsertOAuthClientParams{
		ClientID:     md.ClientID,
		ClientName:   md.ClientName,
		RedirectUris: uris,
		ExpiresAt:    time.Now().Add(ttl),
	})
	if err != nil {
		return fmt.Errorf("upsert oauth client: %w", err)
	}
	return nil
}

// CreateRequest stores a validated authorization request and returns its id.
func (s *Store) CreateRequest(ctx context.Context, p db.InsertOAuthRequestParams) (uuid.UUID, error) {
	p.ExpiresAt = time.Now().Add(s.cfg.RequestTTL)
	row, err := s.queries().InsertOAuthRequest(ctx, p)
	if err != nil {
		return uuid.Nil, fmt.Errorf("insert oauth request: %w", err)
	}
	return row.ID, nil
}

// OpenRequest binds a pending request to userID (the first user to open it
// keeps it) and returns it with the client's display name.
func (s *Store) OpenRequest(ctx context.Context, id, userID uuid.UUID) (db.OauthRequest, string, error) {
	q := s.queries()
	n, err := q.BindOAuthRequestUser(ctx, db.BindOAuthRequestUserParams{
		ID:     id,
		UserID: uuid.NullUUID{UUID: userID, Valid: true},
	})
	if err != nil {
		return db.OauthRequest{}, "", fmt.Errorf("bind oauth request: %w", err)
	}
	if n == 0 {
		return db.OauthRequest{}, "", ErrRequestGone
	}
	req, err := q.GetOAuthRequest(ctx, id)
	if err != nil {
		return db.OauthRequest{}, "", fmt.Errorf("get oauth request: %w", err)
	}
	client, err := q.GetOAuthClient(ctx, req.ClientID)
	if err != nil {
		return db.OauthRequest{}, "", fmt.Errorf("get oauth client: %w", err)
	}
	return req, client.ClientName, nil
}

// Deny marks a request decided without granting anything and returns it.
func (s *Store) Deny(ctx context.Context, id, userID uuid.UUID) (db.OauthRequest, error) {
	q := s.queries()
	n, err := q.DecideOAuthRequest(ctx, db.DecideOAuthRequestParams{
		ID:     id,
		UserID: uuid.NullUUID{UUID: userID, Valid: true},
	})
	if err != nil {
		return db.OauthRequest{}, fmt.Errorf("decide oauth request: %w", err)
	}
	if n == 0 {
		return db.OauthRequest{}, ErrRequestGone
	}
	return q.GetOAuthRequest(ctx, id)
}

// Approve marks a request decided, creates the grant and a single-use
// authorization code, all in one tenant transaction. It returns the request
// and the code to hand back to the client.
func (s *Store) Approve(ctx context.Context, id, userID uuid.UUID) (db.OauthRequest, string, error) {
	code, err := newSecret(codePrefix)
	if err != nil {
		return db.OauthRequest{}, "", err
	}
	var req db.OauthRequest
	err = platform.WithTenantTx(ctx, s.pool, userID, func(q *db.Queries) error {
		n, err := q.DecideOAuthRequest(ctx, db.DecideOAuthRequestParams{
			ID:     id,
			UserID: uuid.NullUUID{UUID: userID, Valid: true},
		})
		if err != nil {
			return fmt.Errorf("decide oauth request: %w", err)
		}
		if n == 0 {
			return ErrRequestGone
		}
		if req, err = q.GetOAuthRequest(ctx, id); err != nil {
			return fmt.Errorf("get oauth request: %w", err)
		}
		client, err := q.GetOAuthClient(ctx, req.ClientID)
		if err != nil {
			return fmt.Errorf("get oauth client: %w", err)
		}
		grant, err := q.InsertOAuthGrant(ctx, db.InsertOAuthGrantParams{
			UserID:     userID,
			ClientID:   req.ClientID,
			ClientName: client.ClientName,
			Scope:      req.Scope,
			Resource:   req.Resource,
		})
		if err != nil {
			return fmt.Errorf("insert oauth grant: %w", err)
		}
		return q.InsertOAuthCode(ctx, db.InsertOAuthCodeParams{
			CodeHash:      hashSecret(code),
			GrantID:       grant.ID,
			UserID:        userID,
			ClientID:      req.ClientID,
			RedirectUri:   req.RedirectUri,
			CodeChallenge: req.CodeChallenge,
			ExpiresAt:     time.Now().Add(s.cfg.CodeTTL),
		})
	})
	if err != nil {
		return db.OauthRequest{}, "", err
	}
	return req, code, nil
}

// issue runs one of the SECURITY DEFINER grant functions with a fresh token
// pair and maps its status. Both functions return (status, user, grant, scope).
func (s *Store) issue(ctx context.Context, query string, args ...any) (*TokenPair, error) {
	access, err := newSecret(accessPrefix)
	if err != nil {
		return nil, err
	}
	refresh, err := newSecret(refreshPrefix)
	if err != nil {
		return nil, err
	}
	args = append(args, hashSecret(access), hashSecret(refresh),
		s.cfg.AccessTTL.Seconds(), s.cfg.RefreshTTL.Seconds())

	var status string
	var userID, grantID *uuid.UUID
	var scope *string
	if err := s.pool.QueryRow(ctx, query, args...).Scan(&status, &userID, &grantID, &scope); err != nil {
		return nil, fmt.Errorf("oauth grant function: %w", err)
	}
	if status != "ok" || scope == nil {
		return nil, ErrInvalidGrant
	}
	return &TokenPair{AccessToken: access, RefreshToken: refresh, Scope: *scope}, nil
}

// ExchangeCode implements the authorization_code grant.
//
// redirectURI may be empty: OAuth 2.1 no longer requires it at the token
// endpoint, and it is compared only when the client sends it.
func (s *Store) ExchangeCode(ctx context.Context, code, clientID, redirectURI, verifier, resource string) (*TokenPair, error) {
	var redirect *string
	if redirectURI != "" {
		redirect = &redirectURI
	}
	return s.issue(ctx,
		`SELECT status, user_id, grant_id, scope FROM oauth_exchange_code(
		   $1, $2, $3, $4, $5, $6, $7,
		   make_interval(secs => $8::double precision),
		   make_interval(secs => $9::double precision))`,
		hashSecret(code), clientID, redirect, s256(verifier), resource)
}

// Refresh implements the refresh_token grant with rotation.
func (s *Store) Refresh(ctx context.Context, refreshToken, clientID, resource string) (*TokenPair, error) {
	return s.issue(ctx,
		`SELECT status, user_id, grant_id, scope FROM oauth_rotate_refresh(
		   $1, $2, $3, $4, $5,
		   make_interval(secs => $6::double precision),
		   make_interval(secs => $7::double precision))`,
		hashSecret(refreshToken), clientID, resource)
}

// Verify resolves an access token to its Principal. It accepts only tokens of
// this server's format that were issued for this server's resource.
func (s *Store) Verify(ctx context.Context, token string) (*Principal, error) {
	if !strings.HasPrefix(token, accessPrefix) {
		return nil, ErrInvalidToken
	}
	var p Principal
	var scope, resource string
	err := s.pool.QueryRow(ctx,
		`SELECT user_id, grant_id, client_id, scope, resource, expires_at
		   FROM oauth_verify_access_token($1)`, hashSecret(token),
	).Scan(&p.UserID, &p.GrantID, &p.ClientID, &scope, &resource, &p.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrInvalidToken
	}
	if err != nil {
		return nil, fmt.Errorf("verify access token: %w", err)
	}
	if resource != s.cfg.Resource {
		return nil, ErrInvalidToken
	}
	p.Scopes = strings.Fields(scope)
	return &p, nil
}

// PurgeExpired deletes pending requests, codes, tokens and cached client
// documents that can no longer be used. It returns how many rows went.
func (s *Store) PurgeExpired(ctx context.Context) (int64, error) {
	var n int64
	if err := s.pool.QueryRow(ctx, "SELECT oauth_purge_expired()").Scan(&n); err != nil {
		return 0, fmt.Errorf("purge expired oauth rows: %w", err)
	}
	return n, nil
}

// ListGrants returns the user's active grants, newest first.
func (s *Store) ListGrants(ctx context.Context, userID uuid.UUID) ([]db.OauthGrant, error) {
	var grants []db.OauthGrant
	err := platform.WithTenantTx(ctx, s.pool, userID, func(q *db.Queries) error {
		var err error
		grants, err = q.ListActiveOAuthGrantsByUser(ctx, userID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list oauth grants: %w", err)
	}
	return grants, nil
}

// RevokeGrant revokes one of the user's own grants and deletes its tokens. It
// reports false when the grant is not the user's or is already revoked.
func (s *Store) RevokeGrant(ctx context.Context, userID, grantID uuid.UUID) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin revoke tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "SELECT set_config('app.current_user_id', $1, true)", userID.String()); err != nil {
		return false, fmt.Errorf("set tenant user: %w", err)
	}
	var revoked bool
	if err := tx.QueryRow(ctx, "SELECT oauth_revoke_grant($1)", grantID).Scan(&revoked); err != nil {
		return false, fmt.Errorf("revoke grant: %w", err)
	}
	return revoked, tx.Commit(ctx)
}
