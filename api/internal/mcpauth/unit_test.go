package mcpauth

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestS256_RFC7636Vector(t *testing.T) {
	// RFC 7636 Appendix B.
	require.Equal(t, "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM",
		s256("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"))
}

func TestNewSecret_IsUniqueAndHashedTo32Bytes(t *testing.T) {
	a, err := newSecret(accessPrefix)
	require.NoError(t, err)
	b, err := newSecret(accessPrefix)
	require.NoError(t, err)
	require.NotEqual(t, a, b)
	require.True(t, strings.HasPrefix(a, accessPrefix))
	require.Len(t, hashSecret(a), 32)
}

func TestParseScope(t *testing.T) {
	got, ok := parseScope("")
	require.True(t, ok)
	require.Equal(t, []string{ScopeRead}, got)

	got, ok = parseScope("career:write career:read career:write")
	require.True(t, ok)
	require.Equal(t, []string{ScopeWrite, ScopeRead}, got)

	_, ok = parseScope("career:read admin")
	require.False(t, ok)
}

func TestRedirectAllowed(t *testing.T) {
	registered := []string{"https://client.test/cb", "http://localhost/callback", "http://127.0.0.1/callback"}
	cases := []struct {
		uri  string
		want bool
	}{
		{"https://client.test/cb", true},
		{"https://client.test/cb?x=1", false},
		{"https://client.test/cb/", false},
		{"https://client.test:444/cb", false},
		{"https://evil.test/cb", false},
		{"http://client.test/cb", false},
		{"http://localhost:3118/callback", true},
		{"http://127.0.0.1:50000/callback", true},
		{"http://[::1]:3118/callback", false}, // not registered for this client
		{"http://localhost:3118/other", false},
		{"http://localhost.evil.test:3118/callback", false},
		{"https://localhost:3118/callback", false},
		{"https://client.test/cb#frag", false},
		{"https://user@client.test/cb", false},
		{"javascript:alert(1)", false},
		{"", false},
	}
	for _, c := range cases {
		require.Equal(t, c.want, redirectAllowed(registered, c.uri), c.uri)
	}
}

func TestRedirectAllowed_IPv6Loopback(t *testing.T) {
	registered := []string{"http://[::1]/callback"}
	require.True(t, validRedirectURI(registered[0]))
	require.True(t, redirectAllowed(registered, "http://[::1]:4000/callback"))
	require.False(t, redirectAllowed(registered, "http://localhost:4000/callback"))
	require.False(t, redirectAllowed(registered, "http://[::2]:4000/callback"))
}

func TestURILengthIsBounded(t *testing.T) {
	long := "https://client.test/" + strings.Repeat("a", maxURILength)
	require.False(t, validRedirectURI(long))
	require.False(t, validClientID(long))
}

func TestRedirectWith_KeepsExistingQuery(t *testing.T) {
	got := redirectWith("https://client.test/cb?a=1", map[string]string{"code": "x y", "state": ""})
	require.Equal(t, "https://client.test/cb?a=1&code=x+y", got)
}

func TestValidClientID(t *testing.T) {
	for uri, want := range map[string]bool{
		"https://client.test/oauth/meta.json": true,
		"https://client.test/":                false,
		"https://client.test":                 false,
		"http://client.test/meta":             false,
		"https://user:pw@client.test/meta":    false,
		"https://client.test/meta#f":          false,
		"client-123":                          false,
	} {
		require.Equal(t, want, validClientID(uri), uri)
	}
}

func TestPublicAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"93.184.216.34":    true,
		"2606:4700::1111":  true,
		"127.0.0.1":        false,
		"::1":              false,
		"10.1.2.3":         false,
		"172.16.0.1":       false,
		"192.168.1.1":      false,
		"169.254.169.254":  false, // cloud metadata
		"100.64.0.1":       false,
		"0.0.0.0":          false,
		"fd00::1":          false,
		"fe80::1":          false,
		"224.0.0.1":        false,
		"64:ff9b::a00:1":   false,
		"64:ff9b:1::a00:1": false,
		"2002:a00:1::1":    false, // 6to4 of 10.0.0.1
		"2001:0:a00:1::1":  false, // Teredo
		"198.18.0.1":       false,
		"255.255.255.255":  false,
	} {
		require.Equal(t, want, publicAddr(netip.MustParseAddr(addr)), addr)
	}
}

func TestCacheTTL(t *testing.T) {
	require.Equal(t, defaultCacheTTL, cacheTTL(""))
	require.Equal(t, 2*time.Hour, cacheTTL("public, max-age=7200"))
	require.Equal(t, minCacheTTL, cacheTTL("max-age=1"))
	require.Equal(t, maxCacheTTL, cacheTTL("max-age=99999999"))
	require.Equal(t, minCacheTTL, cacheTTL("no-store"))
}

// metadataServer serves a metadata document whose client_id is its own URL,
// unless a handler overrides the response.
func metadataServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, self string)) (*httptest.Server, *Fetcher) {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler(w, r, srv.URL+"/meta")
	}))
	t.Cleanup(srv.Close)
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}}
	// The test server listens on loopback, so these tests allow every address
	// and exercise the other guards; the address guard has its own test.
	return srv, newFetcher(func(netip.Addr) bool { return true }, tr)
}

func TestFetcher_ValidDocument(t *testing.T) {
	srv, f := metadataServer(t, func(w http.ResponseWriter, _ *http.Request, self string) {
		w.Header().Set("Cache-Control", "max-age=600")
		fmt.Fprintf(w, `{"client_id":%q,"client_name":" Test App ","redirect_uris":["https://client.test/cb"]}`, self)
	})
	md, ttl, err := f.Fetch(context.Background(), srv.URL+"/meta")
	require.NoError(t, err)
	require.Equal(t, "Test App", md.ClientName)
	require.Equal(t, []string{"https://client.test/cb"}, md.RedirectURIs)
	require.Equal(t, 10*time.Minute, ttl)
}

func TestFetcher_Refusals(t *testing.T) {
	cases := map[string]func(w http.ResponseWriter, r *http.Request, self string){
		"client_id mismatch": func(w http.ResponseWriter, _ *http.Request, _ string) {
			fmt.Fprint(w, `{"client_id":"https://other.test/meta","client_name":"x","redirect_uris":["https://client.test/cb"]}`)
		},
		"redirect is not followed": func(w http.ResponseWriter, r *http.Request, _ string) {
			http.Redirect(w, r, "https://internal.test/secret", http.StatusFound)
		},
		"non-200": func(w http.ResponseWriter, _ *http.Request, _ string) {
			w.WriteHeader(http.StatusNotFound)
		},
		"oversized body": func(w http.ResponseWriter, _ *http.Request, self string) {
			fmt.Fprintf(w, `{"client_id":%q,"client_name":"x","redirect_uris":["https://client.test/cb"],"pad":%q}`,
				self, strings.Repeat("a", maxMetadataBytes))
		},
		"not JSON": func(w http.ResponseWriter, _ *http.Request, _ string) {
			fmt.Fprint(w, "<html>")
		},
		"missing client_name": func(w http.ResponseWriter, _ *http.Request, self string) {
			fmt.Fprintf(w, `{"client_id":%q,"redirect_uris":["https://client.test/cb"]}`, self)
		},
		"no redirect URIs": func(w http.ResponseWriter, _ *http.Request, self string) {
			fmt.Fprintf(w, `{"client_id":%q,"client_name":"x","redirect_uris":[]}`, self)
		},
		"unsupported redirect URI": func(w http.ResponseWriter, _ *http.Request, self string) {
			fmt.Fprintf(w, `{"client_id":%q,"client_name":"x","redirect_uris":["http://client.test/cb"]}`, self)
		},
	}
	for name, handler := range cases {
		t.Run(name, func(t *testing.T) {
			srv, f := metadataServer(t, handler)
			_, _, err := f.Fetch(context.Background(), srv.URL+"/meta")
			require.ErrorIs(t, err, ErrClientMetadata)
		})
	}
}

func TestFetcher_RefusesNonHTTPSWithoutConnecting(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer srv.Close()
	_, _, err := NewFetcher().Fetch(context.Background(), srv.URL+"/meta")
	require.ErrorIs(t, err, ErrClientMetadata)
	require.False(t, called)
}

func TestFetcher_RefusesLoopbackAddress(t *testing.T) {
	called := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	// The production address guard, with the test server's certificate
	// trusted: the only thing left to stop the request is the address check.
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}}
	_, _, err := newFetcher(publicAddr, tr).Fetch(context.Background(), srv.URL+"/meta")
	require.ErrorIs(t, err, ErrClientMetadata)
	require.Contains(t, err.Error(), "address is not allowed")
	require.False(t, called, "the request must be refused before it reaches the server")
}
