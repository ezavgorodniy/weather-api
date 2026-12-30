package observability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/trace"
)

// logRecords decodes every JSON line in output.
func logRecords(t *testing.T, output *bytes.Buffer) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(output.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line %q is not JSON: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

// contextWithSpan returns a context carrying a fixed, valid span context.
func contextWithSpan(t *testing.T) context.Context {
	t.Helper()
	traceID, err := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	if err != nil {
		t.Fatalf("trace ID: %v", err)
	}
	spanID, err := trace.SpanIDFromHex("00f067aa0ba902b7")
	if err != nil {
		t.Fatalf("span ID: %v", err)
	}
	return trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(
		trace.SpanContextConfig{TraceID: traceID, SpanID: spanID}))
}

func TestLoggerAddsCorrelationIDs(t *testing.T) {
	output := &bytes.Buffer{}
	logger := NewLogger(output, slog.LevelInfo).With("component", "test").WithGroup("details")

	ctx := context.WithValue(contextWithSpan(t), requestIDContextKey{}, "request-1")
	logger.InfoContext(ctx, "hello", "key", "value")
	logger.InfoContext(context.Background(), "uncorrelated")
	logger.DebugContext(ctx, "below level")

	records := logRecords(t, output)
	if len(records) != 2 {
		t.Fatalf("got %d records, want 2 (debug is below the level)", len(records))
	}
	correlated := records[0]
	if correlated["component"] != "test" {
		t.Errorf("record %v lost the attribute added by With", correlated)
	}
	details, isGroup := correlated["details"].(map[string]any)
	if !isGroup || details["key"] != "value" ||
		details[logKeyTraceID] != "4bf92f3577b34da6a3ce929d0e0e4736" ||
		details[logKeySpanID] != "00f067aa0ba902b7" || details[logKeyRequestID] != "request-1" {
		t.Errorf("record %v, want key, trace, span, and request IDs in the group", correlated)
	}
	if _, found := records[1][logKeyTraceID]; found {
		t.Errorf("record %v has a trace ID without a span in the context", records[1])
	}
}

func TestRequestIDKeepsSafeCallerID(t *testing.T) {
	var seenRequestID string
	handler := RequestID(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		seenRequestID, _ = RequestIDFromContext(request.Context())
	}))

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set(RequestIDHeader, "caller-ID_1.2")
	responseRecorder := httptest.NewRecorder()
	handler.ServeHTTP(responseRecorder, request)

	if seenRequestID != "caller-ID_1.2" {
		t.Errorf("context request ID = %q, want the caller's", seenRequestID)
	}
	if echoed := responseRecorder.Header().Get(RequestIDHeader); echoed != "caller-ID_1.2" {
		t.Errorf("response header = %q, want the caller's ID", echoed)
	}
}

func TestRequestIDReplacesUnsafeCallerID(t *testing.T) {
	unsafeIDs := map[string]string{
		"empty":          "",
		"too long":       strings.Repeat("a", maxRequestIDLength+1),
		"log injection":  "id\n{\"level\":\"ERROR\"}",
		"space":          "two words",
		"non-ASCII":      "idé",
		"maximum length": strings.Repeat("a", maxRequestIDLength),
	}
	for name, callerID := range unsafeIDs {
		t.Run(name, func(t *testing.T) {
			var seenRequestID string
			handler := RequestID(http.HandlerFunc(
				func(_ http.ResponseWriter, request *http.Request) {
					seenRequestID, _ = RequestIDFromContext(request.Context())
				}))
			request := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(contextWithSpan(t))
			request.Header.Set(RequestIDHeader, callerID)
			handler.ServeHTTP(httptest.NewRecorder(), request)

			wantRequestID := "4bf92f3577b34da6a3ce929d0e0e4736"
			if name == "maximum length" {
				wantRequestID = callerID
			}
			if seenRequestID != wantRequestID {
				t.Errorf("request ID = %q, want %q", seenRequestID, wantRequestID)
			}
		})
	}
}

func TestRequestIDGeneratesRandomIDWithoutTrace(t *testing.T) {
	seenRequestIDs := make(map[string]bool)
	handler := RequestID(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		requestID, _ := RequestIDFromContext(request.Context())
		seenRequestIDs[requestID] = true
	}))
	for range 2 {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}
	if len(seenRequestIDs) != 2 {
		t.Errorf("generated IDs %v, want two distinct IDs", seenRequestIDs)
	}
}

func TestAccessLogRecordsRequests(t *testing.T) {
	testCases := []struct {
		name       string
		handler    http.HandlerFunc
		wantStatus float64
		wantLevel  string
	}{
		{
			name: "explicit status",
			handler: func(responseWriter http.ResponseWriter, _ *http.Request) {
				responseWriter.WriteHeader(http.StatusNotFound)
				responseWriter.WriteHeader(http.StatusOK) // ignored by net/http and the log
			},
			wantStatus: http.StatusNotFound,
			wantLevel:  "INFO",
		},
		{
			name: "implicit 200 from Write",
			handler: func(responseWriter http.ResponseWriter, _ *http.Request) {
				_, _ = responseWriter.Write([]byte("ok"))
			},
			wantStatus: http.StatusOK,
			wantLevel:  "INFO",
		},
		{
			name:       "nothing written",
			handler:    func(http.ResponseWriter, *http.Request) {},
			wantStatus: http.StatusOK,
			wantLevel:  "INFO",
		},
		{
			name: "server error",
			handler: func(responseWriter http.ResponseWriter, _ *http.Request) {
				responseWriter.WriteHeader(http.StatusBadGateway)
			},
			wantStatus: http.StatusBadGateway,
			wantLevel:  "ERROR",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			output := &bytes.Buffer{}
			router := http.NewServeMux()
			router.Handle("GET /items/{id}", testCase.handler)
			AccessLog(NewLogger(output, slog.LevelInfo))(router).ServeHTTP(
				httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/items/7", nil))

			records := logRecords(t, output)
			if len(records) != 1 {
				t.Fatalf("got %d records, want 1", len(records))
			}
			record := records[0]
			if _, isNumber := record["duration_ms"].(float64); !isNumber {
				t.Errorf("record %v has no numeric duration_ms", record)
			}
			if record["route"] != "GET /items/{id}" || record["path"] != "/items/7" ||
				record["status"] != testCase.wantStatus || record["level"] != testCase.wantLevel {
				t.Errorf("record = %v, want route, path, status %v, level %s",
					record, testCase.wantStatus, testCase.wantLevel)
			}
		})
	}
}

func TestAccessLogSkipsProbes(t *testing.T) {
	output := &bytes.Buffer{}
	handlerCalled := false
	handler := AccessLog(NewLogger(output, slog.LevelInfo))(http.HandlerFunc(
		func(http.ResponseWriter, *http.Request) { handlerCalled = true }))

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/health", nil))

	if !handlerCalled || output.Len() != 0 {
		t.Errorf("handler called = %v, log = %q; want the handler run and nothing logged",
			handlerCalled, output.String())
	}
}

func TestStatusRecorderUnwraps(t *testing.T) {
	underlying := httptest.NewRecorder()
	recorder := &statusRecorder{ResponseWriter: underlying}
	if recorder.Unwrap() != underlying {
		t.Error("Unwrap() did not return the wrapped writer")
	}
}

func TestLoggingTransportLevels(t *testing.T) {
	testCases := []struct {
		name      string
		transport roundTripperFunc
		wantLevel string
		wantError bool
	}{
		{
			name:      "success",
			transport: respondWith(http.StatusOK),
			wantLevel: "DEBUG",
		},
		{
			name:      "server error",
			transport: respondWith(http.StatusServiceUnavailable),
			wantLevel: "WARN",
		},
		{
			name: "transport error",
			transport: func(*http.Request) (*http.Response, error) {
				return nil, errors.New("connection refused")
			},
			wantLevel: "WARN",
			wantError: true,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			output := &bytes.Buffer{}
			transport := NewLoggingTransport(testCase.transport, NewLogger(output, slog.LevelDebug))

			request := httptest.NewRequest(http.MethodGet, "https://upstream.test/v1/search?name=x", nil)
			response, err := transport.RoundTrip(request)
			if (err != nil) != testCase.wantError {
				t.Fatalf("RoundTrip() error = %v, want error %v", err, testCase.wantError)
			}
			if response != nil {
				_ = response.Body.Close()
			}

			records := logRecords(t, output)
			if len(records) != 1 || records[0]["level"] != testCase.wantLevel ||
				records[0]["host"] != "upstream.test" || records[0]["path"] != "/v1/search" {
				t.Errorf("records = %v, want one %s record for upstream.test/v1/search",
					records, testCase.wantLevel)
			}
			if strings.Contains(output.String(), "name=x") {
				t.Error("log contains the query string")
			}
		})
	}
}

// roundTripperFunc adapts a function to http.RoundTripper.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (roundTrip roundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func respondWith(statusCode int) roundTripperFunc {
	return func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: statusCode, Body: http.NoBody}, nil
	}
}

func TestAccessLogTruncatesLongPaths(t *testing.T) {
	output := &bytes.Buffer{}
	handler := AccessLog(NewLogger(output, slog.LevelInfo))(http.NotFoundHandler())
	longPath := "/weather/" + strings.Repeat("a", 4*maxLoggedPathBytes)
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, longPath, nil))

	records := logRecords(t, output)
	path, _ := records[0]["path"].(string)
	if len(path) != maxLoggedPathBytes+len(truncationMarker) ||
		!strings.HasSuffix(path, truncationMarker) {
		t.Errorf("logged path is %d bytes, want %d ending in %q",
			len(path), maxLoggedPathBytes+len(truncationMarker), truncationMarker)
	}
}
