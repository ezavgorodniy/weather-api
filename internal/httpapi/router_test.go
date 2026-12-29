package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthReturnsOK(t *testing.T) {
	responseRecorder := httptest.NewRecorder()
	NewRouter().ServeHTTP(responseRecorder, httptest.NewRequest(http.MethodGet, "/health", nil))

	if responseRecorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", responseRecorder.Code, http.StatusOK)
	}
	contentType := responseRecorder.Header().Get("Content-Type")
	if contentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", contentType)
	}

	var healthResponse HealthResponse
	if err := json.NewDecoder(responseRecorder.Body).Decode(&healthResponse); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if healthResponse.Status != healthStatusOK {
		t.Errorf("status field = %q, want %q", healthResponse.Status, healthStatusOK)
	}
}

func TestHealthRejectsWrongMethod(t *testing.T) {
	responseRecorder := httptest.NewRecorder()
	NewRouter().ServeHTTP(responseRecorder, httptest.NewRequest(http.MethodPost, "/health", nil))

	if responseRecorder.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want %d", responseRecorder.Code, http.StatusMethodNotAllowed)
	}
}

func TestUnknownRouteReturnsNotFound(t *testing.T) {
	responseRecorder := httptest.NewRecorder()
	NewRouter().ServeHTTP(responseRecorder, httptest.NewRequest(http.MethodGet, "/nope", nil))

	if responseRecorder.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d", responseRecorder.Code, http.StatusNotFound)
	}
}
