package app

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestHealthz(t *testing.T) {
	db, err := OpenDB(filepath.Join(t.TempDir(), "viniplay.db"))
	if err != nil {
		t.Fatal(err)
	}
	a := &App{db: db}

	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok"`) {
		t.Fatalf("GET /healthz = %d %q, want 200 ok", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Set-Cookie") != "" {
		t.Fatal("/healthz must not open a session")
	}

	rec = httptest.NewRecorder()
	a.ServeHTTP(rec, httptest.NewRequest("HEAD", "/healthz", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD /healthz = %d with %d bytes, want 200 and no body", rec.Code, rec.Body.Len())
	}

	db.Close()
	rec = httptest.NewRecorder()
	a.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /healthz with a closed database = %d, want 503", rec.Code)
	}
}
