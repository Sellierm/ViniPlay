package app

// /api/config carries the whole guide (tens of MB of JSON, a few MB gzipped) and every page load
// asks for it. A response is identified by an ETag computed from its inputs without reading the
// guide: the size and mtime of the data files, the merged settings and the user's permissions.
// A client that already holds that version gets 304 Not Modified; another client with the same
// inputs gets the gzipped body from a small in-memory cache instead of a fresh parse, encode and
// compress.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

const configCacheEntries = 4

// configStartNonce changes the ETags at every start, so that a new server version never answers
// 304 to a body built by an older one.
var configStartNonce = time.Now().UnixNano()

type configCacheEntry struct {
	etag string
	gz   []byte
}

type configCache struct {
	mu      sync.Mutex
	entries []configCacheEntry // most recent first
}

func (cc *configCache) get(etag string) []byte {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	for i, e := range cc.entries {
		if e.etag == etag {
			copy(cc.entries[1:i+1], cc.entries[:i])
			cc.entries[0] = e
			return e.gz
		}
	}
	return nil
}

func (cc *configCache) put(etag string, gz []byte) {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	for i, e := range cc.entries {
		if e.etag == etag {
			cc.entries = append(cc.entries[:i], cc.entries[i+1:]...)
			break
		}
	}
	cc.entries = append([]configCacheEntry{{etag, gz}}, cc.entries...)
	if len(cc.entries) > configCacheEntries {
		cc.entries = cc.entries[:configCacheEntries]
	}
}

// configETag fingerprints everything a /api/config response is built from.
func configETag(files []string, merged, allowed OM) string {
	h := sha256.New()
	fmt.Fprintf(h, "v1 %d\n", configStartNonce)
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			fmt.Fprintf(h, "%s %d %d\n", f, st.Size(), st.ModTime().UnixNano())
		} else {
			fmt.Fprintf(h, "%s -\n", f)
		}
	}
	h.Write([]byte(JSONStringify(merged)))
	h.Write([]byte{0})
	if allowed != nil {
		h.Write([]byte(JSONStringify(allowed)))
	}
	return `W/"` + hex.EncodeToString(h.Sum(nil)[:12]) + `"`
}

// etagMatches implements If-None-Match (weak comparison, list or "*").
func etagMatches(header, etag string) bool {
	if header == "" {
		return false
	}
	if strings.TrimSpace(header) == "*" {
		return true
	}
	want := strings.TrimPrefix(etag, "W/")
	for _, part := range strings.Split(header, ",") {
		if strings.TrimPrefix(strings.TrimSpace(part), "W/") == want {
			return true
		}
	}
	return false
}

// sendGzippedJSON writes an already gzip-compressed JSON body.
func (c *Ctx) sendGzippedJSON(code int, gz []byte) bool {
	h := c.W.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Add("Vary", "Accept-Encoding")
	h.Set("Content-Encoding", "gzip")
	h.Set("Content-Length", itoa(int64(len(gz))))
	c.W.WriteHeader(code)
	_, _ = c.W.Write(gz)
	return false
}
