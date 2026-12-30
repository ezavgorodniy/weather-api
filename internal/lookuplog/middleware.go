package lookuplog

import (
	"bytes"
	"context"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/trace"
)

// Enqueuer accepts entries for storage without blocking. Queue satisfies it.
type Enqueuer interface {
	Enqueue(ctx context.Context, entry Entry)
}

// RequestIDFunc returns the request ID stored in a request context, if any.
type RequestIDFunc func(ctx context.Context) (string, bool)

// Middleware records every response to route, the ServeMux pattern of the weather lookup,
// and hands it to queue. It must run inside the middleware that sets the request ID and
// trace, and outside the mux, which sets the pattern while dispatching.
//
// locationPathValue is the route's wildcard naming the location.
func Middleware(
	queue Enqueuer, route, locationPathValue string, requestID RequestIDFunc,
) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(responseWriter http.ResponseWriter, request *http.Request) {
			startedAt := time.Now()
			capture := &responseCapture{ResponseWriter: responseWriter}
			next.ServeHTTP(capture, request)

			if request.Pattern != route {
				return
			}
			entry := Entry{
				RequestedAt:   startedAt.UTC(),
				LocationQuery: request.PathValue(locationPathValue),
				StatusCode:    capture.statusCode(),
				Duration:      time.Since(startedAt),
				ResponseBody:  capture.body.Bytes(),
			}
			entry.RequestID, _ = requestID(request.Context())
			if spanContext := trace.SpanContextFromContext(request.Context()); spanContext.HasTraceID() {
				entry.TraceID = spanContext.TraceID().String()
				entry.SpanContext = spanContext
			}
			queue.Enqueue(request.Context(), entry)
		})
	}
}

// responseCapture copies the status and up to one byte more than the storable body size, so
// an oversized body is detected without being held in full.
type responseCapture struct {
	http.ResponseWriter

	status int
	body   bytes.Buffer
}

func (capture *responseCapture) WriteHeader(statusCode int) {
	if capture.status == 0 {
		capture.status = statusCode
	}
	capture.ResponseWriter.WriteHeader(statusCode)
}

func (capture *responseCapture) Write(data []byte) (int, error) {
	if capture.status == 0 {
		capture.status = http.StatusOK
	}
	if room := maxResponseBodyBytes + 1 - capture.body.Len(); room > 0 {
		capture.body.Write(data[:min(len(data), room)])
	}
	return capture.ResponseWriter.Write(data)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (capture *responseCapture) Unwrap() http.ResponseWriter {
	return capture.ResponseWriter
}

// statusCode is the status sent, which is 200 when the handler wrote nothing explicit.
func (capture *responseCapture) statusCode() int {
	if capture.status == 0 {
		return http.StatusOK
	}
	return capture.status
}
