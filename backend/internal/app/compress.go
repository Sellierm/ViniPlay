package app

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Below this size gzip saves too little to be worth the CPU and the extra header.
const gzipMinSize = 1024

// acceptsGzip reports whether the client accepts a gzip-encoded response.
func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		for _, p := range strings.Split(params, ";") {
			k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
			if strings.EqualFold(k, "q") {
				if q, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && q == 0 {
					return false // "gzip;q=0" refuses gzip
				}
			}
		}
		return true
	}
	return false
}

func gzipBytes(b []byte) []byte {
	var buf bytes.Buffer
	buf.Grow(len(b) / 4)
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	_, _ = zw.Write(b)
	_ = zw.Close()
	return buf.Bytes()
}

// maybeGzip returns b gzip-compressed, and sets the matching headers, when the client accepts gzip and b is
// large enough; otherwise it returns b unchanged. Call it before setting Content-Length.
func maybeGzip(w http.ResponseWriter, r *http.Request, b []byte) []byte {
	if r == nil || len(b) < gzipMinSize {
		return b
	}
	w.Header().Add("Vary", "Accept-Encoding")
	if !acceptsGzip(r) {
		return b
	}
	w.Header().Set("Content-Encoding", "gzip")
	return gzipBytes(b)
}

// compressibleStatic lists the static file types served gzip-compressed.
func compressibleStatic(lowerName string) bool {
	for _, ext := range []string{".js", ".css", ".html", ".json", ".svg", ".map", ".webmanifest", ".txt"} {
		if strings.HasSuffix(lowerName, ext) {
			return true
		}
	}
	return false
}

// staticGzipCache keeps the gzip form of static files, keyed by path; an entry is reused while the file's size
// and modification time are unchanged.
var staticGzipCache = struct {
	sync.Mutex
	m map[string]staticGzipEntry
}{m: map[string]staticGzipEntry{}}

type staticGzipEntry struct {
	size    int64
	modTime time.Time
	gz      []byte
}

func cachedStaticGzip(file string, size int64, modTime time.Time, read func() ([]byte, error)) ([]byte, error) {
	staticGzipCache.Lock()
	e, ok := staticGzipCache.m[file]
	staticGzipCache.Unlock()
	if ok && e.size == size && e.modTime.Equal(modTime) {
		return e.gz, nil
	}
	b, err := read()
	if err != nil {
		return nil, err
	}
	gz := gzipBytes(b)
	staticGzipCache.Lock()
	staticGzipCache.m[file] = staticGzipEntry{size: size, modTime: modTime, gz: gz}
	staticGzipCache.Unlock()
	return gz, nil
}
