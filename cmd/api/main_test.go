package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The hosted demo's password gate guards the app and the console; health checks and the API pass
// through, since the API refuses anyone without a token anyway.
func TestThePasswordGateGuardsTheAppAndConsole(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	gate := withPasswordGate(ok, "correct horse")
	for _, tc := range []struct {
		path, password string
		want           int
	}{
		{"/app/", "", http.StatusUnauthorized},
		{"/demo/", "wrong", http.StatusUnauthorized},
		{"/", "", http.StatusUnauthorized},
		{"/app/cases/x", "correct horse", http.StatusOK},
		{"/health", "", http.StatusOK},
		{"/cases", "", http.StatusOK},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		if tc.password != "" {
			r.SetBasicAuth("demo", tc.password)
		}
		w := httptest.NewRecorder()
		gate.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s with %q: %d, want %d", tc.path, tc.password, w.Code, tc.want)
		}
	}
}
