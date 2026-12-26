package middleware

import (
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/timchurchard/witter-writer/internal/storage"
)

// HeaderUserID is the request header carrying the dev user identity.
const HeaderUserID = "X-User-ID"

// DefaultUserID is used for GET/HEAD requests without the header.
const DefaultUserID = "default"

// DevAuth is the local-testing authenticator: the user is whoever X-User-ID
// says. It has NO authentication, so it only runs on loopback (enforced at
// startup) and defends the browser path with these rules:
//
//   - Every request other than GET/HEAD must carry X-User-ID. A cross-site
//     form post cannot set it, and a cross-origin fetch that does must pass a
//     CORS preflight, which this server never approves.
//   - Sec-Fetch-Site: cross-site is rejected, and an Origin header must match
//     Host.
//   - Host must be loopback (or listed in AllowedHosts), which stops DNS
//     rebinding from a hostile page reaching the local server.
type DevAuth struct {
	// AllowedHosts are extra host names (without port) accepted besides
	// localhost, 127.0.0.1 and ::1.
	AllowedHosts []string
}

// Authenticate implements Authenticator.
func (d DevAuth) Authenticate(r *http.Request) (string, error) {
	if !d.hostAllowed(r.Host) {
		return "", &HTTPError{http.StatusForbidden, "forbidden host"}
	}
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return "", &HTTPError{http.StatusForbidden, "cross-site request refused"}
	}
	if o := r.Header.Get("Origin"); o != "" && o != "null" {
		u, err := url.Parse(o)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			return "", &HTTPError{http.StatusForbidden, "cross-origin request refused"}
		}
	} else if o == "null" {
		return "", &HTTPError{http.StatusForbidden, "cross-origin request refused"}
	}

	id := r.Header.Get(HeaderUserID)
	if id == "" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			return "", &HTTPError{http.StatusBadRequest, "X-User-ID is required"}
		}
		id = DefaultUserID
	}
	if !storage.ValidUserID(id) {
		return "", &HTTPError{http.StatusBadRequest, "invalid " + HeaderUserID}
	}
	return id, nil
}

func (d DevAuth) hostAllowed(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	for _, a := range d.AllowedHosts {
		if strings.EqualFold(host, a) {
			return true
		}
	}
	return false
}
