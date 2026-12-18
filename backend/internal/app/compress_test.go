package app

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func gunzipT(t *testing.T, b []byte) string {
	t.Helper()
	zr, err := gzip.NewReader(strings.NewReader(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestAcceptsGzip(t *testing.T) {
	for header, want := range map[string]bool{
		"":                      false,
		"gzip":                  true,
		"gzip, deflate, br":     true,
		"br;q=1.0, GZIP;q=0.5":  true,
		"gzip;q=0":              false,
		"gzip; q=0.000":         false,
		"deflate, identity":     false,
		"x-gzip-not-really, br": false,
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Accept-Encoding", header)
		if got := acceptsGzip(r); got != want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", header, got, want)
		}
	}
}

func TestJSONGzip(t *testing.T) {
	big := strings.Repeat("programme ", 500)
	send := func(acceptEncoding string, v any) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/api/config", nil)
		if acceptEncoding != "" {
			r.Header.Set("Accept-Encoding", acceptEncoding)
		}
		c := &Ctx{R: r}
		c.W = &respWriter{ResponseWriter: rec, c: c}
		c.JSON(200, v)
		return rec
	}

	rec := send("gzip, br", Obj("epg", big))
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("large JSON with gzip accepted: Content-Encoding = %q, want gzip", rec.Header().Get("Content-Encoding"))
	}
	if rec.Header().Get("Content-Length") != itoa(int64(rec.Body.Len())) {
		t.Fatalf("Content-Length %s does not match the %d compressed bytes", rec.Header().Get("Content-Length"), rec.Body.Len())
	}
	if got := gunzipT(t, rec.Body.Bytes()); !strings.Contains(got, `"epg":"programme programme`) {
		t.Fatalf("decompressed body = %.60q…", got)
	}

	rec = send("", Obj("epg", big))
	if rec.Header().Get("Content-Encoding") != "" || !strings.HasPrefix(rec.Body.String(), `{"epg"`) {
		t.Fatal("JSON must stay plain when the client does not accept gzip")
	}
	if !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatal("a compressible response must carry Vary: Accept-Encoding")
	}

	rec = send("gzip", Obj("ok", true))
	if rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != `{"ok":true}` {
		t.Fatalf("small JSON must not be compressed, got %q", rec.Body.String())
	}
}

func TestStaticGzip(t *testing.T) {
	dir := t.TempDir()
	js := filepath.Join(dir, "main.js")
	content := strings.Repeat("console.log('viniplay');\n", 200)
	if err := os.WriteFile(js, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &App{}
	get := func(header map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/js/main.js", nil)
		for k, v := range header {
			r.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		a.serveStatic(rec, r, js, false)
		return rec
	}

	rec := get(map[string]string{"Accept-Encoding": "gzip"})
	if rec.Code != 200 || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("GET main.js = %d, Content-Encoding %q; want 200 gzip", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	if gunzipT(t, rec.Body.Bytes()) != content {
		t.Fatal("decompressed main.js differs from the file")
	}
	etag := rec.Header().Get("ETag")
	if !strings.HasSuffix(etag, `-gz"`) {
		t.Fatalf("the gzip variant needs its own ETag, got %q", etag)
	}

	rec = get(map[string]string{"Accept-Encoding": "gzip", "If-None-Match": etag})
	if rec.Code != http.StatusNotModified {
		t.Fatalf("revalidating with the gzip ETag = %d, want 304", rec.Code)
	}

	rec = get(map[string]string{"Accept-Encoding": "gzip", "Range": "bytes=0-9"})
	if rec.Code != http.StatusPartialContent || rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != content[:10] {
		t.Fatalf("a Range request must get plain bytes: %d %q", rec.Code, rec.Body.String())
	}

	rec = get(nil)
	if rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != content {
		t.Fatal("main.js must stay plain without Accept-Encoding: gzip")
	}
}
