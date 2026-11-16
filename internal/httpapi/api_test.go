package httpapi

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRejectInvalidRequests(t *testing.T) {
	handler := (&API{}).Handler() // Invalid requests must never touch the database.
	for _, tc := range []struct {
		name, method, path, body, contentType string
		status                                int
	}{
		{"missing filename", "POST", "/v1/videos", `{"source_key":"x"}`, "application/json", 400},
		{"unknown field", "POST", "/v1/videos", `{"original_filename":"x","source_key":"y","extra":true}`, "application/json", 400},
		{"trailing JSON", "POST", "/v1/videos", `{"original_filename":"x","source_key":"y"} {}`, "application/json", 400},
		{"content type", "POST", "/v1/videos", "{}", "text/plain", 415},
		{"oversized", "POST", "/v1/videos", `{"original_filename":"` + strings.Repeat("x", 9000) + `"}`, "application/json", 400},
		{"invalid UUID", "GET", "/v1/videos/not-a-uuid", "", "", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", tc.contentType)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("got %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
		})
	}
}
