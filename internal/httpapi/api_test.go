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
		{"removed registration", "POST", "/v1/videos", "{}", "application/json", 404},
		{"content type", "POST", "/v1/uploads", "{}", "application/json", 415},
		{"missing file", "POST", "/v1/uploads", "--x--\r\n", "multipart/form-data; boundary=x", 400},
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
