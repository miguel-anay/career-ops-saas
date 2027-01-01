package mcpauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ClientMetadata is the part of a Client ID Metadata Document this server uses.
type ClientMetadata struct {
	ClientID     string   `json:"client_id"`
	ClientName   string   `json:"client_name"`
	RedirectURIs []string `json:"redirect_uris"`
}

// ErrClientMetadata is returned for every reason a client metadata document
// cannot be used. The wrapped message is safe to show to the user.
var ErrClientMetadata = errors.New("client metadata")

const (
	maxMetadataBytes = 64 << 10
	fetchTimeout     = 5 * time.Second
	minCacheTTL      = 5 * time.Minute
	maxCacheTTL      = 24 * time.Hour
	defaultCacheTTL  = time.Hour
)

// Fetcher downloads Client ID Metadata Documents. The URL is chosen by whoever
// starts an authorization, so every request is treated as hostile: HTTPS only,
// no redirects, a size cap, a time cap, and a check of the address actually
// connected to, which also covers a hostname that resolves to an internal IP.
type Fetcher struct {
	client *http.Client
}

// NewFetcher returns a Fetcher that refuses non-public addresses.
func NewFetcher() *Fetcher {
	return newFetcher(publicAddr, nil)
}

func newFetcher(allow func(netip.Addr) bool, base *http.Transport) *Fetcher {
	dialer := &net.Dialer{
		Timeout: fetchTimeout,
		// Control runs after DNS resolution, on the literal address about to
		// be connected, so a rebinding hostname cannot slip past it.
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("%w: unparseable address", ErrClientMetadata)
			}
			if !allow(ap.Addr().Unmap()) {
				return fmt.Errorf("%w: address is not public", ErrClientMetadata)
			}
			return nil
		},
	}
	tr := &http.Transport{}
	if base != nil {
		tr = base.Clone()
	}
	tr.Proxy = nil // a proxy would connect on our behalf and bypass Control
	// One request per client document, to hosts chosen by callers: keeping
	// those connections open would only accumulate idle sockets.
	tr.DisableKeepAlives = true
	tr.DialContext = dialer.DialContext
	tr.ResponseHeaderTimeout = fetchTimeout
	return &Fetcher{client: &http.Client{
		Transport: tr,
		Timeout:   fetchTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// publicAddr reports whether ip is a globally routable unicast address.
func publicAddr(ip netip.Addr) bool {
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() ||
		ip.IsInterfaceLocalMulticast() {
		return false
	}
	for _, block := range nonPublicBlocks {
		if block.Contains(ip) {
			return false
		}
	}
	return true
}

var nonPublicBlocks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	// IPv6 transition prefixes that embed or route to an IPv4 address.
	netip.MustParsePrefix("64:ff9b::/96"),   // NAT64
	netip.MustParsePrefix("64:ff9b:1::/48"), // local-use NAT64
	netip.MustParsePrefix("2002::/16"),      // 6to4
	netip.MustParsePrefix("2001::/32"),      // Teredo
}

// validClientID reports whether id has the shape of a Client ID Metadata
// Document URL: https, a host, a path component, no credentials or fragment.
func validClientID(id string) bool {
	u, err := url.Parse(id)
	if err != nil {
		return false
	}
	return len(id) <= maxURILength && u.Scheme == "https" && u.Host != "" && u.User == nil &&
		u.Fragment == "" && u.Path != "" && u.Path != "/"
}

// Fetch downloads and validates the document at clientID. It returns the
// metadata and how long it may be cached.
func (f *Fetcher) Fetch(ctx context.Context, clientID string) (*ClientMetadata, time.Duration, error) {
	if !validClientID(clientID) {
		return nil, 0, fmt.Errorf("%w: client_id must be an https URL with a path", ErrClientMetadata)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, clientID, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: invalid URL", ErrClientMetadata)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := f.client.Do(req)
	if err != nil {
		if errors.Is(err, ErrClientMetadata) {
			return nil, 0, fmt.Errorf("%w: the client's address is not allowed", ErrClientMetadata)
		}
		return nil, 0, fmt.Errorf("%w: could not fetch the client metadata document", ErrClientMetadata)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("%w: metadata document answered HTTP %d", ErrClientMetadata, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes+1))
	if err != nil {
		return nil, 0, fmt.Errorf("%w: could not read the client metadata document", ErrClientMetadata)
	}
	if len(body) > maxMetadataBytes {
		return nil, 0, fmt.Errorf("%w: metadata document is too large", ErrClientMetadata)
	}

	var md ClientMetadata
	if err := json.Unmarshal(body, &md); err != nil {
		return nil, 0, fmt.Errorf("%w: metadata document is not valid JSON", ErrClientMetadata)
	}
	if md.ClientID != clientID {
		return nil, 0, fmt.Errorf("%w: client_id in the document does not match its URL", ErrClientMetadata)
	}
	md.ClientName = strings.TrimSpace(md.ClientName)
	if md.ClientName == "" || len(md.ClientName) > 200 {
		return nil, 0, fmt.Errorf("%w: client_name is missing or too long", ErrClientMetadata)
	}
	if len(md.RedirectURIs) == 0 || len(md.RedirectURIs) > 20 {
		return nil, 0, fmt.Errorf("%w: redirect_uris is missing or too long", ErrClientMetadata)
	}
	for _, r := range md.RedirectURIs {
		if !validRedirectURI(r) {
			return nil, 0, fmt.Errorf("%w: unsupported redirect URI in the document", ErrClientMetadata)
		}
	}
	return &md, cacheTTL(resp.Header.Get("Cache-Control")), nil
}

// cacheTTL reads max-age from a Cache-Control header, clamped to
// [minCacheTTL, maxCacheTTL]. no-store and no-cache get the minimum.
func cacheTTL(header string) time.Duration {
	ttl := defaultCacheTTL
	for _, part := range strings.Split(header, ",") {
		part = strings.ToLower(strings.TrimSpace(part))
		switch {
		case part == "no-store" || part == "no-cache":
			return minCacheTTL
		case strings.HasPrefix(part, "max-age="):
			if n, err := strconv.Atoi(strings.TrimPrefix(part, "max-age=")); err == nil {
				ttl = time.Duration(n) * time.Second
			}
		}
	}
	return min(max(ttl, minCacheTTL), maxCacheTTL)
}
