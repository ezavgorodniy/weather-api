package httpapi

import "net/http"

// OperationalPaths are the paths for operators rather than API clients: metrics and probes.
// With a separate admin listener they are served only there.
func OperationalPaths() []string {
	return []string{"/metrics", "/livez", "/health", "/ready"}
}

// OnlyPaths serves requests for paths through next and answers 404 for every other path, so
// one router can back a listener that exposes part of it.
func OnlyPaths(next http.Handler, paths []string) http.Handler {
	return filterPaths(next, paths, true)
}

// ExceptPaths answers 404 for paths and serves every other path through next.
func ExceptPaths(next http.Handler, paths []string) http.Handler {
	return filterPaths(next, paths, false)
}

// filterPaths serves a request when membership of its path in paths equals serveMembers.
func filterPaths(next http.Handler, paths []string, serveMembers bool) http.Handler {
	pathSet := make(map[string]bool, len(paths))
	for _, path := range paths {
		pathSet[path] = true
	}
	return http.HandlerFunc(func(responseWriter http.ResponseWriter, request *http.Request) {
		if pathSet[request.URL.Path] != serveMembers {
			http.NotFound(responseWriter, request)
			return
		}
		next.ServeHTTP(responseWriter, request)
	})
}
