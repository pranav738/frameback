package httpapi

import (
	"net/http"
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

func TestRecordingPageServesEmbeddedAssets(t *testing.T) {
	handler := (&API{}).Handler()
	page := httptest.NewRecorder()
	handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/recordings/recording-id", nil))
	if page.Code != http.StatusOK || page.Header().Get("Content-Type") != "text/html; charset=utf-8" || page.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("page response: status=%d headers=%v", page.Code, page.Header())
	}
	for _, want := range []string{"/assets/app.css", "/assets/hls.min.js", "/assets/app.js", "<video id=\"player\" controls playsinline"} {
		if !strings.Contains(page.Body.String(), want) {
			t.Errorf("page does not include %q", want)
		}
	}
	for _, asset := range []string{"app.css", "app.js", "hls.min.js", "HLS-LICENSE.txt", "VENDOR-NOTICE.txt"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/assets/"+asset, nil))
		if w.Code != http.StatusOK || w.Body.Len() == 0 {
			t.Errorf("asset %s: status=%d bytes=%d", asset, w.Code, w.Body.Len())
		}
	}
}
