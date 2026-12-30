package observability

import (
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/trace"
)

// RequestIDHeader carries the request ID in requests and responses.
const RequestIDHeader = "X-Request-ID"

// maxRequestIDLength caps a caller-supplied request ID, so a client cannot bloat every log
// line for its request.
const maxRequestIDLength = 128

// maxLoggedPathBytes caps the request path in the access log. Real paths are short; a client
// sending a megabyte-long one should not get a megabyte-long log line.
const maxLoggedPathBytes = 256

// truncationMarker ends a value cut to fit a limit, so a reader knows it is incomplete.
const truncationMarker = "...[truncated]"

// Log attribute keys shared by every log line.
const (
	logKeyTraceID   = "trace_id"
	logKeySpanID    = "span_id"
	logKeyRequestID = "request_id"
)

// requestIDContextKey is the context key for the request ID.
type requestIDContextKey struct{}

// upstreamTimeContextKey is the context key for the request's upstreamTime.
type upstreamTimeContextKey struct{}

// upstreamTime totals the upstream calls made while serving one request, so the access log
// can show how much of the request was spent waiting on Open-Meteo. Calls can be made from
// more than one goroutine, so it is safe for concurrent use.
type upstreamTime struct {
	calls       atomic.Int64
	nanoseconds atomic.Int64
}

// add records one call that took duration.
func (timing *upstreamTime) add(duration time.Duration) {
	timing.calls.Add(1)
	timing.nanoseconds.Add(int64(duration))
}

// NewLogger returns a JSON logger writing to output at level and above. Every record logged
// with a context gains trace_id, span_id, and request_id when the context has them.
func NewLogger(output io.Writer, level slog.Level) *slog.Logger {
	jsonHandler := slog.NewJSONHandler(output, &slog.HandlerOptions{Level: level})
	return slog.New(&correlationHandler{next: jsonHandler})
}

// correlationHandler adds trace and request correlation attributes from the context.
type correlationHandler struct {
	next slog.Handler
}

var _ slog.Handler = (*correlationHandler)(nil)

func (handler *correlationHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return handler.next.Enabled(ctx, level)
}

func (handler *correlationHandler) Handle(ctx context.Context, record slog.Record) error {
	if spanContext := trace.SpanContextFromContext(ctx); spanContext.IsValid() {
		record.AddAttrs(
			slog.String(logKeyTraceID, spanContext.TraceID().String()),
			slog.String(logKeySpanID, spanContext.SpanID().String()),
		)
	}
	if requestID, found := RequestIDFromContext(ctx); found {
		record.AddAttrs(slog.String(logKeyRequestID, requestID))
	}
	return handler.next.Handle(ctx, record)
}

func (handler *correlationHandler) WithAttrs(attributes []slog.Attr) slog.Handler {
	return &correlationHandler{next: handler.next.WithAttrs(attributes)}
}

func (handler *correlationHandler) WithGroup(name string) slog.Handler {
	return &correlationHandler{next: handler.next.WithGroup(name)}
}

// RequestIDFromContext returns the request ID stored by RequestID.
func RequestIDFromContext(ctx context.Context) (string, bool) {
	requestID, found := ctx.Value(requestIDContextKey{}).(string)
	return requestID, found
}

// RequestID is middleware that gives every request an ID: the caller's X-Request-ID when it
// is safe to log, otherwise the trace ID, otherwise a random one. The ID is stored in the
// request context and echoed in the response header so callers can quote it.
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(responseWriter http.ResponseWriter, request *http.Request) {
		requestID := request.Header.Get(RequestIDHeader)
		if !isSafeRequestID(requestID) {
			requestID = generatedRequestID(request.Context())
		}
		responseWriter.Header().Set(RequestIDHeader, requestID)
		ctx := context.WithValue(request.Context(), requestIDContextKey{}, requestID)
		next.ServeHTTP(responseWriter, request.WithContext(ctx))
	})
}

// isSafeRequestID accepts 1 to maxRequestIDLength letters, digits, '-', '_', and '.', which
// rules out log injection through the header.
func isSafeRequestID(requestID string) bool {
	if requestID == "" || len(requestID) > maxRequestIDLength {
		return false
	}
	for _, character := range requestID {
		isAllowed := character >= 'a' && character <= 'z' ||
			character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' ||
			character == '-' || character == '_' || character == '.'
		if !isAllowed {
			return false
		}
	}
	return true
}

// generatedRequestID reuses the trace ID so logs and traces share one identifier.
func generatedRequestID(ctx context.Context) string {
	if spanContext := trace.SpanContextFromContext(ctx); spanContext.HasTraceID() {
		return spanContext.TraceID().String()
	}
	return rand.Text()
}

// statusRecorder captures the status code a handler writes.
type statusRecorder struct {
	http.ResponseWriter

	statusCode int
}

func (recorder *statusRecorder) WriteHeader(statusCode int) {
	if recorder.statusCode == 0 {
		recorder.statusCode = statusCode
	}
	recorder.ResponseWriter.WriteHeader(statusCode)
}

func (recorder *statusRecorder) Write(data []byte) (int, error) {
	if recorder.statusCode == 0 {
		recorder.statusCode = http.StatusOK
	}
	return recorder.ResponseWriter.Write(data)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (recorder *statusRecorder) Unwrap() http.ResponseWriter {
	return recorder.ResponseWriter
}

// AccessLog is middleware that logs one line per application request with its route pattern,
// status, and duration, and the number and total duration of the upstream calls made for it.
// Server errors log at Error, everything else at Info. Probe and scrape requests are not
// logged.
func AccessLog(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(responseWriter http.ResponseWriter, request *http.Request) {
			if !isApplicationRequest(request) {
				next.ServeHTTP(responseWriter, request)
				return
			}

			startedAt := time.Now()
			timing := &upstreamTime{}
			request = request.WithContext(
				context.WithValue(request.Context(), upstreamTimeContextKey{}, timing))
			recorder := &statusRecorder{ResponseWriter: responseWriter}
			next.ServeHTTP(recorder, request)

			statusCode := recorder.statusCode
			if statusCode == 0 {
				statusCode = http.StatusOK
			}
			level := slog.LevelInfo
			if statusCode >= http.StatusInternalServerError {
				level = slog.LevelError
			}
			// The mux sets request.Pattern while dispatching, so it is known here.
			logger.LogAttrs(request.Context(), level, "request",
				slog.String("method", request.Method),
				slog.String("path", truncate(request.URL.Path, maxLoggedPathBytes)),
				slog.String("route", request.Pattern),
				slog.Int("status", statusCode),
				durationMilliseconds(time.Since(startedAt)),
				slog.Int64("upstream_calls", timing.calls.Load()),
				slog.Float64("upstream_duration_ms", milliseconds(
					time.Duration(timing.nanoseconds.Load()))),
			)
		})
	}
}

// loggingTransport logs every upstream call.
type loggingTransport struct {
	next   http.RoundTripper
	logger *slog.Logger
}

var _ http.RoundTripper = (*loggingTransport)(nil)

// NewLoggingTransport wraps next so every upstream call is logged with its duration: failures
// and 5xx responses at Warn, everything else at Info. Each call also counts towards the
// upstream time of the request it serves, when AccessLog is tracking one. The query string is
// left out because it repeats the location already in the access log.
func NewLoggingTransport(next http.RoundTripper, logger *slog.Logger) http.RoundTripper {
	return &loggingTransport{next: next, logger: logger}
}

func (transport *loggingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	startedAt := time.Now()
	response, err := transport.next.RoundTrip(request)
	elapsed := time.Since(startedAt)
	if timing, found := request.Context().Value(upstreamTimeContextKey{}).(*upstreamTime); found {
		timing.add(elapsed)
	}

	attributes := []slog.Attr{
		slog.String("method", request.Method),
		slog.String("host", request.URL.Host),
		slog.String("path", request.URL.Path),
		durationMilliseconds(elapsed),
	}
	if err != nil {
		transport.logger.LogAttrs(request.Context(), slog.LevelWarn, "upstream request failed",
			append(attributes, slog.String("error", err.Error()))...)
		return nil, err
	}

	level := slog.LevelInfo
	if response.StatusCode >= http.StatusInternalServerError {
		level = slog.LevelWarn
	}
	transport.logger.LogAttrs(request.Context(), level, "upstream request",
		append(attributes, slog.Int("status", response.StatusCode))...)
	return response, nil
}

// durationMilliseconds logs a duration as fractional milliseconds. slog's JSON handler would
// otherwise write integer nanoseconds, which are hard to read.
func durationMilliseconds(duration time.Duration) slog.Attr {
	return slog.Float64("duration_ms", milliseconds(duration))
}

// milliseconds converts duration to fractional milliseconds.
func milliseconds(duration time.Duration) float64 {
	return float64(duration) / float64(time.Millisecond)
}

// truncate shortens value to at most maxBytes bytes plus truncationMarker. A rune cut in half
// is left to the JSON handler, which replaces invalid UTF-8.
func truncate(value string, maxBytes int) string {
	if len(value) <= maxBytes {
		return value
	}
	return value[:maxBytes] + truncationMarker
}
