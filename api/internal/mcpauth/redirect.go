package mcpauth

import (
	"net/url"
)

// validRedirectURI reports whether uri is acceptable as a registered redirect
// URI: absolute, without fragment or credentials, and either https or http on
// a loopback host (native clients).
func validRedirectURI(uri string) bool {
	u, err := url.Parse(uri)
	if err != nil || u.Host == "" || u.Fragment != "" || u.User != nil {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		return isLoopbackHost(u.Hostname())
	default:
		return false
	}
}

func isLoopbackHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1"
}

// redirectAllowed reports whether requested matches one of the registered
// redirect URIs. The match is exact, except that the port is ignored for
// http://localhost and http://127.0.0.1, because native clients listen on an
// ephemeral port (RFC 8252 §7.3).
func redirectAllowed(registered []string, requested string) bool {
	if !validRedirectURI(requested) {
		return false
	}
	req, _ := url.Parse(requested)
	for _, r := range registered {
		if r == requested {
			return true
		}
		reg, err := url.Parse(r)
		if err != nil {
			continue
		}
		if reg.Scheme == "http" && req.Scheme == "http" &&
			isLoopbackHost(reg.Hostname()) && reg.Hostname() == req.Hostname() &&
			reg.EscapedPath() == req.EscapedPath() && reg.RawQuery == req.RawQuery {
			return true
		}
	}
	return false
}

// redirectWith appends params to a redirect URI, keeping its existing query.
func redirectWith(redirectURI string, params map[string]string) string {
	u, err := url.Parse(redirectURI)
	if err != nil {
		return redirectURI
	}
	q := u.Query()
	for k, v := range params {
		if v != "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}
