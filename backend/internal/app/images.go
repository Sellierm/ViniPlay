package app

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type proxyErr struct {
	status int
	msg    string
}

type posterResult struct {
	buf  []byte
	mime string
	err  *proxyErr
}

type posterCall struct {
	done chan struct{}
	res  posterResult
}

// fetchPoster downloads and validates an image for /api/image-proxy and stores it in the poster cache.
func (a *App) fetchPoster(imageURL, cacheFile, cacheMeta string) posterResult {
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return errors.New("Too many redirects")
		}
		req.Header.Set("Referer", req.URL.Scheme+"://"+req.URL.Host+"/")
		return nil
	}}
	u, err := url.Parse(imageURL)
	if err != nil {
		return posterResult{err: &proxyErr{400, "Invalid image URL"}}
	}
	if u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return posterResult{err: &proxyErr{500, "Failed to fetch image"}} // what Node's http.get failure yields
	}
	if !a.isConfiguredImage(u) {
		client.Transport = publicOnlyHTTP
	}
	req, _ := http.NewRequest("GET", imageURL, nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36")
	req.Header.Set("Accept", logoAccept)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Referer", u.Scheme+"://"+u.Host+"/")
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, errPrivateAddress) {
			log.Printf("[IMAGE_PROXY] Refused an image on a private address: %s", u.Host)
			return posterResult{err: &proxyErr{403, "Image host not allowed"}}
		}
		if strings.Contains(err.Error(), "Too many redirects") {
			return posterResult{err: &proxyErr{400, "Too many redirects"}}
		}
		return posterResult{err: &proxyErr{500, "Failed to fetch image"}}
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return posterResult{err: &proxyErr{resp.StatusCode, "Upstream image not found"}}
	}
	const maxBytes = 15 * 1024 * 1024
	buf, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return posterResult{err: &proxyErr{502, "Incomplete upstream image"}}
	}
	if len(buf) > maxBytes {
		return posterResult{err: &proxyErr{413, "Image too large"}}
	}
	f := detectValidImageFormat(buf, resp.Header.Get("Content-Type"))
	if !f.Valid {
		return posterResult{err: &proxyErr{400, "Invalid image payload"}}
	}
	if err := func() error {
		if err := os.MkdirAll(a.cfg.ImageCacheDir, 0o755); err != nil {
			return err
		}
		tmp := fmt.Sprintf("%s.tmp.%d.%d", cacheFile, os.Getpid(), nowMs())
		if err := os.WriteFile(tmp, buf, 0o644); err != nil {
			return err
		}
		if err := os.Rename(tmp, cacheFile); err != nil {
			return err
		}
		return os.WriteFile(cacheMeta, []byte(JSONStringifyIndent(Obj("url", imageURL, "contentType", f.Mime, "cachedAt", nowISO()))), 0o644)
	}(); err != nil {
		log.Printf("[IMAGE_PROXY] Failed to write image cache: %v", err)
	}
	return posterResult{buf: buf, mime: f.Mime}
}

func serveFileBody(c *Ctx, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	c.W.WriteHeader(200)
	_, err = io.Copy(c.W, f)
	return err
}

func dirStats(dir string, skip func(string) bool, count func(string) bool) (files int, size int64, names map[string]bool) {
	names = map[string]bool{}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") || (skip != nil && skip(e.Name())) {
			continue
		}
		if st, err := e.Info(); err == nil && st.Mode().IsRegular() {
			size += st.Size()
			if count == nil || count(e.Name()) {
				files++
			}
			names[e.Name()] = true
		}
	}
	return
}

func (a *App) registerImageRoutes() {
	posterMu := &a.logos.mu
	a.Handle("GET", "/api/image-proxy", func(c *Ctx) bool {
		if _, _, ok := a.streamIdentity(c); !ok {
			return false
		}
		imageURL, _ := c.Q("url")
		if imageURL == "" {
			return c.Send(400, "Missing url parameter")
		}
		if u, err := url.Parse(imageURL); err != nil || u.Scheme == "" {
			return c.Send(400, "Invalid URL")
		}
		sum := sha256.Sum256([]byte(imageURL))
		hash := hex.EncodeToString(sum[:])
		cacheFile := filepath.Join(a.cfg.ImageCacheDir, hash)
		cacheMeta := cacheFile + ".meta"
		if st, err := os.Stat(cacheFile); err == nil && fileExists(cacheMeta) {
			if st.Size() >= 64 {
				raw, _ := os.ReadFile(cacheMeta)
				if v, err := ParseJSON(raw); err == nil {
					meta, _ := v.(OM)
					ct := "image/jpeg"
					if Truthy(meta.Get("contentType")) {
						ct = JSString(meta.Get("contentType"))
					}
					setImageType(c.W.Header(), ct)
					c.W.Header().Set("Cache-Control", "public, max-age=2592000")
					c.W.Header().Set("X-Cache", "HIT")
					if err := serveFileBody(c, cacheFile); err != nil {
						log.Printf("[IMAGE_PROXY] Error reading cached file: %v", err)
						_ = os.Remove(cacheFile)
						_ = os.Remove(cacheMeta)
					}
					return false
				} else {
					log.Printf("[IMAGE_PROXY] Error reading cache metadata: %v", err)
				}
			} else {
				_ = os.Remove(cacheFile)
				_ = os.Remove(cacheMeta)
			}
		}
		posterMu.Lock()
		call, ok := a.logos.posters[hash]
		if !ok {
			call = &logoCall{done: make(chan struct{})}
			a.logos.posters[hash] = call
		}
		posterMu.Unlock()
		var res posterResult
		if !ok {
			res = a.fetchPoster(imageURL, cacheFile, cacheMeta)
			call.poster = &res
			posterMu.Lock()
			delete(a.logos.posters, hash)
			posterMu.Unlock()
			close(call.done)
		} else {
			<-call.done
			res = *call.poster
		}
		if res.err != nil {
			return c.Send(res.err.status, res.err.msg)
		}
		setImageType(c.W.Header(), res.mime)
		c.W.Header().Set("Cache-Control", "public, max-age=2592000")
		c.W.Header().Set("X-Cache", "MISS")
		c.W.Header().Set("Content-Length", itoa(int64(len(res.buf))))
		c.W.WriteHeader(200)
		_, _ = c.W.Write(res.buf)
		return false
	})

	a.Handle("GET", "/api/logos/channel/:channelId", func(c *Ctx) bool {
		if _, _, ok := a.streamIdentity(c); !ok {
			return false
		}
		key := c.Params["channelId"]
		store, smart := a.logoSettings.get()
		row, err := a.db.Get(`SELECT channel_key, channel_id, tvg_id, normalized_name, file_name, content_type, match_type, source_url, epg_icon_url
             FROM channel_logos WHERE channel_key = ? OR channel_id = ? LIMIT 1`, key, key)
		if err != nil {
			log.Printf("[LOGO_STORE] Error serving logo for %s: %v", key, err)
			return c.Send(500, "Internal server error")
		}
		notFound := func(msg string) bool {
			c.W.Header().Set("Cache-Control", "no-store")
			return c.Send(404, msg)
		}
		if !store {
			up := ""
			if row != nil {
				up = JSString(or(row.Get("source_url"), row.Get("epg_icon_url"), ""))
			}
			if strings.HasPrefix(up, "http") {
				return c.redirect(302, up)
			}
			return notFound("Internal logo store disabled and no upstream URL found")
		}
		serve := func(path, ct, match string) bool {
			if ct == "" {
				ct = "image/png"
			}
			setImageType(c.W.Header(), ct)
			c.W.Header().Set("Cache-Control", "public, max-age=604800")
			c.W.Header().Set("X-Logo-Match", match)
			_ = serveFileBody(c, path)
			return false
		}
		if row != nil && Truthy(row.Get("file_name")) && (smart || row.Get("match_type") != "smart") {
			p := filepath.Join(a.cfg.LogosDir, JSString(row.Get("file_name")))
			if st, err := os.Stat(p); err == nil && st.Size() >= 64 {
				return serve(p, strOrEmpty(row.Get("content_type")), JSString(strOr(row.Get("match_type"), "direct")))
			}
		}
		if row != nil {
			rowKey := strOrEmpty(row.Get("channel_key"))
			a.logoMu.Lock()
			last := a.recentFailedLogos[key]
			if last == 0 && rowKey != "" {
				last = a.recentFailedLogos[rowKey]
			}
			a.logoMu.Unlock()
			if last == 0 || nowMs()-last >= logoRetryCooldownMs {
				type cand struct{ url, match string }
				var cands []cand
				src, epg := strOrEmpty(row.Get("source_url")), strOrEmpty(row.Get("epg_icon_url"))
				if strings.HasPrefix(src, "http") {
					cands = append(cands, cand{src, "direct"})
				}
				if smart && strings.HasPrefix(epg, "http") && epg != src {
					cands = append(cands, cand{epg, "epg"})
				}
				for _, cd := range cands {
					dl := a.downloadAndValidateLogo(cd.url, 10*time.Second)
					if !dl.Success || dl.FileName == "" {
						continue
					}
					p := filepath.Join(a.cfg.LogosDir, dl.FileName)
					if !fileExists(p) {
						continue
					}
					if _, _, err := a.db.Run(`UPDATE channel_logos SET file_name = ?, content_type = ?, content_hash = ?, file_size = ?, match_type = ?, updated_at = CURRENT_TIMESTAMP WHERE channel_key = ?`,
						dl.FileName, dl.ContentType, dl.ContentHash, dl.FileSize, cd.match, row.Get("channel_key")); err != nil {
						log.Printf("[LOGO_STORE] On-demand DB update warning for %s: %v", rowKey, err)
					}
					tvg, norm := strOrEmpty(row.Get("tvg_id")), strOrEmpty(row.Get("normalized_name"))
					if smart && (tvg != "" || norm != "") {
						_, _, _ = a.db.Run(`UPDATE channel_logos SET file_name = ?, content_type = ?, content_hash = ?, file_size = ?, match_type = 'smart', updated_at = CURRENT_TIMESTAMP
                             WHERE (file_name IS NULL OR file_name = '') AND ((? != '' AND tvg_id = ?) OR (? != '' AND normalized_name = ?))`,
							dl.FileName, dl.ContentType, dl.ContentHash, dl.FileSize, tvg, tvg, norm, norm)
					}
					a.logoMu.Lock()
					delete(a.recentFailedLogos, key)
					delete(a.recentFailedLogos, rowKey)
					a.logoMu.Unlock()
					return serve(p, dl.ContentType, cd.match)
				}
				now := nowMs()
				a.logoMu.Lock()
				a.recentFailedLogos[key] = now
				if rowKey != "" {
					a.recentFailedLogos[rowKey] = now
				}
				a.logoMu.Unlock()
			}
		}
		return notFound("Logo not available")
	})

	a.Handle("GET", "/api/logos/stats", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		a.ensureChannelLogosSeededFromM3U()
		_, smart := a.logoSettings.get()
		files, size, names := dirStats(a.cfg.LogosDir, nil, nil)
		rows, err := a.db.All("SELECT file_name, match_type FROM channel_logos")
		if err != nil {
			log.Printf("[LOGO_STORE] Error getting logo & poster cache stats: %v", err)
			return c.JSON(500, Obj("error", "Failed to retrieve logo & poster cache statistics."))
		}
		stored, direct, smartN := 0, 0, 0
		for _, r := range rows {
			if fn, ok := r.Get("file_name").(string); ok && fn != "" && names[fn] {
				if r.Get("match_type") == "smart" {
					if smart {
						stored++
						smartN++
					}
				} else {
					stored++
					direct++
				}
			}
		}
		pFiles, pSize, _ := dirStats(a.cfg.ImageCacheDir, nil, func(n string) bool { return !strings.HasSuffix(n, ".meta") })
		return c.JSON(200, Obj("logos", Obj("fileCount", files, "totalSize", size, "totalChannels", len(rows), "storedChannels", stored,
			"directMatches", direct, "smartMatches", smartN, "missingLogos", max(0, len(rows)-stored), "syncState", a.logoStatus("")[1:]),
			"posters", Obj("fileCount", pFiles, "totalSize", pSize)))
	})

	a.Handle("POST", "/api/logos/sync", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		state := func() OM { return OM(a.logoStatus("")[1:]) }
		a.logos.mu.Lock()
		running := a.logos.sync.InProgress
		a.logos.mu.Unlock()
		if running {
			return c.JSON(200, Obj("success", true, "alreadyRunning", true, "runningInBackground", true, "syncState", state()))
		}
		a.ensureChannelLogosSeededFromM3U()
		done := make(chan OM, 1)
		uid := c.Session.Get("userId")
		go func() { done <- a.syncChannelLogos(true, uid, nil) }()
		select {
		case r := <-done:
			return c.JSON(200, Obj("success", true, "completed", true, "result", r, "syncState", state()))
		case <-time.After(3500 * time.Millisecond):
			return c.JSON(200, Obj("success", true, "runningInBackground", true, "syncState", state()))
		}
	})

	a.Handle("DELETE", "/api/logos/cache", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		a.logos.mu.Lock()
		running := a.logos.sync.InProgress
		if running {
			a.logos.sync.CancelRequested = true
		}
		a.logos.mu.Unlock()
		if running {
			time.Sleep(450 * time.Millisecond)
		}
		a.logoMu.Lock()
		a.recentFailedLogos = map[string]int64{}
		a.logoMu.Unlock()
		deleted := 0
		entries, _ := os.ReadDir(a.cfg.LogosDir)
		for _, e := range entries {
			if err := os.Remove(filepath.Join(a.cfg.LogosDir, e.Name())); err != nil {
				log.Printf("[LOGO_STORE] Failed to delete logo file %s: %v", e.Name(), err)
			} else if !strings.Contains(e.Name(), ".tmp") {
				deleted++
			}
		}
		a.logos.mu.Lock()
		a.logos.sync = logoSyncState{}
		a.logos.mu.Unlock()
		a.ensureChannelLogosSeededFromM3U()
		if _, _, err := a.db.Run(`UPDATE channel_logos SET file_name = NULL, content_type = NULL, content_hash = NULL, file_size = 0, match_type = NULL, updated_at = CURRENT_TIMESTAMP`); err != nil {
			log.Printf("[LOGO_STORE] Error clearing channel logo cache: %v", err)
			return c.JSON(500, Obj("error", "Failed to clear channel logo cache."))
		}
		s := a.getSettings()
		s.Set("logoCacheClearedAt", nowMs())
		s.Set("sourcesLastUpdated", nowISO())
		a.saveSettings(s)
		a.rewriteLiveM3ULogosFromStore(nil)
		log.Printf("[LOGO_STORE] Admin %s cleared %d stored channel logo files.", JSString(getUSession(c.Session, "username")), deleted)
		return c.JSON(200, Obj("success", true, "deletedFiles", deleted, "message", fmt.Sprintf("Cleared %d stored channel logo files.", deleted)))
	})

	a.Handle("DELETE", "/api/image-cache", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		deleted := 0
		entries, _ := os.ReadDir(a.cfg.ImageCacheDir)
		for _, e := range entries {
			if err := os.Remove(filepath.Join(a.cfg.ImageCacheDir, e.Name())); err != nil {
				log.Printf("[IMAGE_PROXY] Failed to delete cached poster file %s: %v", e.Name(), err)
			} else if !strings.HasSuffix(e.Name(), ".meta") && !strings.Contains(e.Name(), ".tmp") {
				deleted++
			}
		}
		at := nowMs()
		s := a.getSettings()
		s.Set("posterCacheClearedAt", at)
		a.saveSettings(s)
		log.Printf("[IMAGE_PROXY] Admin %s cleared %d cached VOD posters.", JSString(getUSession(c.Session, "username")), deleted)
		return c.JSON(200, Obj("success", true, "deletedFiles", deleted, "posterCacheClearedAt", at, "message", fmt.Sprintf("Cleared %d cached VOD poster images.", deleted)))
	})
}
