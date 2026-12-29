package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
)

// Recover is middleware that turns a handler panic into a logged error and a JSON 500, rather
// than net/http's default of dropping the connection. The service's own code returns errors
// instead of panicking; this guards against bugs and misbehaving dependencies.
func Recover(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(responseWriter http.ResponseWriter, request *http.Request) {
			defer func() {
				recovered := recover()
				if recovered == nil {
					return
				}
				// ErrAbortHandler is net/http's way to abort a response on purpose.
				if err, isError := recovered.(error); isError && errors.Is(err, http.ErrAbortHandler) {
					panic(recovered)
				}
				logger.ErrorContext(request.Context(), "handler panicked",
					slog.Any("panic", recovered),
					slog.String("stack", string(debug.Stack())))
				writeJSON(responseWriter, http.StatusInternalServerError, ErrorResponse{
					Error: ErrorDetail{Code: ErrorCodeInternal, Message: "internal error"},
				})
			}()
			next.ServeHTTP(responseWriter, request)
		})
	}
}
