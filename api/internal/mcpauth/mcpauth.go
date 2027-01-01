// Package mcpauth is the OAuth 2.1 authorization server for the MCP endpoint
// (openspec/changes/mcp-server/design.md, D2-D5).
//
// It issues opaque tokens that are valid only for the MCP resource. They are
// a different format from the web JWTs, live in their own tables, and are
// never accepted by middleware.Authenticator.
package mcpauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

const (
	ScopeRead  = "career:read"
	ScopeWrite = "career:write"

	accessPrefix  = "cop_at_"
	refreshPrefix = "cop_rt_"
	codePrefix    = "cop_ac_"
)

// SupportedScopes is the closed set of scopes this server grants.
var SupportedScopes = []string{ScopeRead, ScopeWrite}

// Config holds the public identity of the authorization server and the
// lifetimes of what it issues.
type Config struct {
	// Issuer is the public base URL of the API, without a trailing slash.
	Issuer string
	// Resource is the canonical MCP URL, exactly as users type it into a
	// client. Tokens are bound to it (RFC 8707).
	Resource string
	// WebOrigin is where the consent page lives.
	WebOrigin string

	AccessTTL  time.Duration
	RefreshTTL time.Duration
	CodeTTL    time.Duration
	RequestTTL time.Duration
}

// NewConfig returns the configuration for an API served at publicURL.
func NewConfig(publicURL, webOrigin string) Config {
	issuer := strings.TrimRight(publicURL, "/")
	return Config{
		Issuer:     issuer,
		Resource:   issuer + "/mcp",
		WebOrigin:  strings.TrimRight(webOrigin, "/"),
		AccessTTL:  time.Hour,
		RefreshTTL: 30 * 24 * time.Hour,
		CodeTTL:    60 * time.Second,
		RequestTTL: 10 * time.Minute,
	}
}

// newSecret returns prefix plus 32 random bytes, base64url encoded.
func newSecret(prefix string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// hashSecret is what gets stored: the secret itself never reaches the database.
func hashSecret(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// s256 derives the PKCE code challenge from a code verifier (RFC 7636 §4.2).
func s256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// parseScope splits a space-separated scope string and checks every entry
// against SupportedScopes. An empty request means read access only.
func parseScope(raw string) ([]string, bool) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return []string{ScopeRead}, true
	}
	seen := map[string]bool{}
	var out []string
	for _, f := range fields {
		if f != ScopeRead && f != ScopeWrite {
			return nil, false
		}
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeOAuthError writes an RFC 6749 §5.2 error body.
func writeOAuthError(w http.ResponseWriter, status int, code, description string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": description})
}
