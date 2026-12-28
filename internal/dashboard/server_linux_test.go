package dashboard

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBoundary(t *testing.T) {
	const host = "127.0.0.1:1234"
	h := handler(nil, host, "secret", "test")
	for _, tc := range []struct {
		method, path, host, origin, auth, body string
		status                                 int
	}{
		{"GET", "/", host, "", "", "", 200},
		{"GET", "/api/state", host, "", "", "", 401},
		{"GET", "/api/state", "elsewhere.test", "", "Bearer secret", "", 403},
		{"POST", "/api/stop", host, "https://elsewhere.test", "Bearer secret", "{}", 403},
		{"POST", "/api/stop", host, "", "Bearer wrong", "{}", 401},
		{"POST", "/api/run", host, "", "Bearer secret", `{"unknown":"key"}`, 400},
		{"POST", "/api/run", host, "", "Bearer secret", `{}{}`, 400},
		{"GET", "/api/missing", host, "", "Bearer secret", "", 404},
	} {
		r := httptest.NewRequest(tc.method, "http://"+tc.host+tc.path, strings.NewReader(tc.body))
		r.Header.Set("Authorization", tc.auth)
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status || strings.Contains(w.Body.String(), "secret") {
			t.Errorf("%s %s: got %d want %d", tc.method, tc.path, w.Code, tc.status)
		}
	}
}
