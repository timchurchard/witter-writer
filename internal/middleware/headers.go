package middleware

import "net/http"

// CSP builds the Content-Security-Policy. connectExtra lists extra hosts the
// page may call; it is host only, no scheme.
func CSP(connectExtra ...string) string {
	connect := "'self'"
	for _, h := range connectExtra {
		if h != "" {
			connect += " https://" + h
		}
	}
	return "default-src 'self'; connect-src " + connect +
		"; media-src 'self' blob:; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'"
}

// SecurityHeaders sets the baseline response headers on every response. API
// responses are never cached.
func SecurityHeaders(csp string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Content-Security-Policy", csp)
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("Permissions-Policy", "microphone=(self)")
			h.Set("X-Frame-Options", "DENY")
			if len(r.URL.Path) >= 5 && r.URL.Path[:5] == "/api/" {
				h.Set("Cache-Control", "no-store")
			}
			next.ServeHTTP(w, r)
		})
	}
}
