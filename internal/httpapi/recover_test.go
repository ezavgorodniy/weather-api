package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ezavgorodniy/weather-api/internal/httpapi/openapi"
)

func TestRecoverTurnsPanicIntoJSONError(t *testing.T) {
	logOutput := &bytes.Buffer{}
	handler := Recover(slog.New(slog.NewJSONHandler(logOutput, nil)))(http.HandlerFunc(
		func(http.ResponseWriter, *http.Request) { panic("boom") }))

	responseRecorder := serve(handler, http.MethodGet, "/weather/London")

	if responseRecorder.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want %d", responseRecorder.Code, http.StatusInternalServerError)
	}
	var errorResponse openapi.ErrorResponse
	if err := json.NewDecoder(responseRecorder.Body).Decode(&errorResponse); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if errorResponse.Error.Code != openapi.InternalError {
		t.Errorf("error code = %q, want %q", errorResponse.Error.Code, openapi.InternalError)
	}
	if !strings.Contains(logOutput.String(), "handler panicked") ||
		!strings.Contains(logOutput.String(), "boom") ||
		!strings.Contains(logOutput.String(), "goroutine") {
		t.Errorf("log = %q, want the panic value and stack", logOutput.String())
	}
}

func TestRecoverPassesThroughNormalResponses(t *testing.T) {
	handler := Recover(slog.New(slog.DiscardHandler))(http.HandlerFunc(
		func(responseWriter http.ResponseWriter, _ *http.Request) {
			responseWriter.WriteHeader(http.StatusTeapot)
		}))

	if code := serve(handler, http.MethodGet, "/").Code; code != http.StatusTeapot {
		t.Errorf("status = %d, want %d", code, http.StatusTeapot)
	}
}

func TestRecoverRepanicsAbortHandler(t *testing.T) {
	handler := Recover(slog.New(slog.DiscardHandler))(http.HandlerFunc(
		func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))

	defer func() {
		recovered := recover()
		err, isError := recovered.(error)
		if !isError || !errors.Is(err, http.ErrAbortHandler) {
			t.Errorf("recovered %v, want http.ErrAbortHandler re-panicked", recovered)
		}
	}()
	serve(handler, http.MethodGet, "/")
}

func TestRecoverAbortsResponseAlreadyStarted(t *testing.T) {
	logOutput := &bytes.Buffer{}
	handler := Recover(slog.New(slog.NewJSONHandler(logOutput, nil)))(http.HandlerFunc(
		func(responseWriter http.ResponseWriter, _ *http.Request) {
			responseWriter.WriteHeader(http.StatusOK)
			_, _ = responseWriter.Write([]byte(`{"partial":`))
			panic("boom")
		}))

	defer func() {
		recovered := recover()
		err, isError := recovered.(error)
		if !isError || !errors.Is(err, http.ErrAbortHandler) {
			t.Errorf("recovered %v, want the connection aborted with http.ErrAbortHandler",
				recovered)
		}
		if !strings.Contains(logOutput.String(), `"response_started":true`) {
			t.Errorf("log = %q, want the panic logged as after the response started",
				logOutput.String())
		}
	}()
	serve(handler, http.MethodGet, "/")
}

func TestRecoverTrackerUnwraps(t *testing.T) {
	underlying := httptest.NewRecorder()
	tracker := &responseStartTracker{ResponseWriter: underlying}
	if tracker.Unwrap() != underlying {
		t.Error("Unwrap() did not return the wrapped writer")
	}
}
