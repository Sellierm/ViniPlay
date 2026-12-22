package app

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"testing"
)

func TestIsPublicAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true,
		"127.0.0.1": false, "10.1.2.3": false, "172.19.0.1": false, "192.168.1.1": false, "169.254.169.254": false,
		"100.110.83.3": false, "0.0.0.0": false, "224.0.0.1": false, "::1": false, "::": false, "fe80::1": false,
		"fd7a:115c:a1e0::1": false, "::ffff:192.168.1.1": false, "64:ff9b::c0a8:101": false,
	} {
		if got := isPublicAddr(netip.MustParseAddr(addr)); got != want {
			t.Errorf("isPublicAddr(%s) = %v, want %v", addr, got, want)
		}
	}
}

func TestFetchPosterLimitsPrivateHosts(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 100)...)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png)
	}))
	defer srv.Close()
	fetch := func(a *App, u string) *proxyErr {
		f := filepath.Join(a.cfg.ImageCacheDir, "x")
		return a.fetchPoster(u, f, f+".meta").err
	}

	a := newTestApp(t, `{"streamProfiles":[],"m3uSources":[]}`)
	if err := fetch(a, srv.URL+"/a.png"); err == nil || err.status != 403 {
		t.Fatalf("private host: err = %+v, want 403", err)
	}
	if _, _, err := a.db.Run("INSERT INTO channel_logos (channel_key, source_url) VALUES ('k', ?)", srv.URL+"/logo.png"); err != nil {
		t.Fatal(err)
	}
	if err := fetch(a, srv.URL+"/logo.png"); err != nil {
		t.Fatalf("logo of a channel refused: %+v", err)
	}
	if err := fetch(a, srv.URL+"/other.png"); err == nil || err.status != 403 {
		t.Fatalf("other path on the logo's host: err = %+v, want 403", err)
	}

	b := newTestApp(t, `{"streamProfiles":[],"m3uSources":[{"id":"s","type":"url","path":"`+srv.URL+`/list.m3u","isActive":true}]}`)
	if err := fetch(b, srv.URL+"/any.png"); err != nil {
		t.Fatalf("host of a configured source refused: %+v", err)
	}
}

func TestSetImageTypeMakesSVGAnAttachment(t *testing.T) {
	h := http.Header{}
	setImageType(h, "image/svg+xml")
	if h.Get("Content-Disposition") == "" {
		t.Error("an SVG can be opened as a page")
	}
	h = http.Header{}
	setImageType(h, "image/png")
	if h.Get("Content-Disposition") != "" {
		t.Error("a PNG is served as an attachment")
	}
}
