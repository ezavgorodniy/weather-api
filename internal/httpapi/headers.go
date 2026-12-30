package httpapi

import "net/http"

// Security headers. The API returns JSON, so by default nothing in a response may load,
// run, or be framed; the documentation page relaxes the policy for its own assets.
const (
	apiContentSecurityPolicy = "default-src 'none'; frame-ancestors 'none'"
	// documentationContentSecurityPolicy lets Swagger UI load its assets from this service,
	// fetch the specification, and try requests against this origin. Nothing else may load,
	// and inline scripts stay forbidden; the initializer is a file for that reason.
	documentationContentSecurityPolicy = "default-src 'none'; " +
		"script-src 'self'; " +
		"style-src 'self'; " +
		"img-src 'self' data:; " +
		"connect-src 'self'; " +
		"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
)

// SecurityHeaders is middleware that sets headers every response should carry: no MIME
// sniffing, no referrer sent onward, and a deny-all Content Security Policy that handlers
// serving HTML replace with their own.
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(responseWriter http.ResponseWriter, request *http.Request) {
		headers := responseWriter.Header()
		headers.Set("X-Content-Type-Options", "nosniff")
		headers.Set("Referrer-Policy", "no-referrer")
		headers.Set("Content-Security-Policy", apiContentSecurityPolicy)
		next.ServeHTTP(responseWriter, request)
	})
}
