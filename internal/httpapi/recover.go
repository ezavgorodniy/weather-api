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
//
// When the handler had already started its response, a 500 can no longer be sent: writing one
// would append an error to a partial body the client might accept as complete. The connection
// is aborted instead, so the client sees a failed request.
func Recover(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(responseWriter http.ResponseWriter, request *http.Request) {
			tracker := &responseStartTracker{ResponseWriter: responseWriter}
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
					slog.Bool("response_started", tracker.started),
					slog.String("stack", string(debug.Stack())))
				if tracker.started {
					panic(http.ErrAbortHandler)
				}
				writeJSON(responseWriter, http.StatusInternalServerError, internalErrorResponse())
			}()
			next.ServeHTTP(tracker, request)
		})
	}
}

// responseStartTracker records whether a handler has started its response.
type responseStartTracker struct {
	http.ResponseWriter

	started bool
}

func (tracker *responseStartTracker) WriteHeader(statusCode int) {
	tracker.started = true
	tracker.ResponseWriter.WriteHeader(statusCode)
}

func (tracker *responseStartTracker) Write(data []byte) (int, error) {
	tracker.started = true
	return tracker.ResponseWriter.Write(data)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (tracker *responseStartTracker) Unwrap() http.ResponseWriter {
	return tracker.ResponseWriter
}
