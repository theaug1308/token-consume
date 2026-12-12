//go:build !native && !cli

package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLocalAPIKeyPrivacy(t *testing.T) {
	t.Setenv("SOL_API_KEY", "")
	t.Setenv("XINGCHI_API_KEY", "")
	a := application{runner: &runner{local: defaults()}, keys: []string{"fixture-key"}, host: "127.0.0.1:8765"}
	for _, tc := range []struct {
		method, path, origin string
		code                 int
	}{
		{"GET", "/api/bootstrap", "", 200},
		{"GET", "/.local-settings.json", "", 404},
		{"GET", "/api/state", "https://example.test", 403},
		{"POST", "/api/stop", "", 403},
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, "http://"+a.host+tc.path, nil)
		req.Header.Set("Origin", tc.origin)
		a.ServeHTTP(w, req)
		if w.Code != tc.code || strings.Contains(w.Body.String(), "fixture-key") {
			t.Errorf("%s %s: got %d", tc.method, tc.path, w.Code)
		}
	}
}
