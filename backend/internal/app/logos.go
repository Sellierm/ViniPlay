package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

const logoRetryCooldownMs = 20 * 1000

// logoSyncState mirrors the exported logoSyncState object.
type logoSyncState struct {
	InProgress, CancelRequested                          bool
	Processed, Total, Updated, Matched, KeptSafe, Failed int
	LastCompletedAt                                      any
}

func (s *logoSyncState) fields() OM {
	return Obj("inProgress", s.InProgress, "cancelRequested", s.CancelRequested, "processed", s.Processed, "total", s.Total,
		"updated", s.Updated, "matched", s.Matched, "keptSafe", s.KeptSafe, "failed", s.Failed, "lastCompletedAt", s.LastCompletedAt)
}

// logoStore holds the logo download machinery (src/logos.js).
type logoStore struct {
	mu       sync.Mutex
	inFlight map[string]*logoCall
	slots    chan struct{}
	sync     logoSyncState
	posters  map[string]*logoCall
}

type logoCall struct {
	done   chan struct{}
	res    logoResult
	poster *posterResult
}

type logoResult struct {
	Success     bool
	Error       string
	Retryable   bool
	FileName    string
	ContentType string
	ContentHash string
	FileSize    int
}

func newLogoStore() *logoStore {
	return &logoStore{inFlight: map[string]*logoCall{}, posters: map[string]*logoCall{}, slots: make(chan struct{}, 3)}
}

var (
	reLogoNum      = regexp.MustCompile(`^(?:\[\s*\d+\s*\]|\(\s*\d+\s*\)|\d{1,4}\s*[-.:|])\s*`)
	reLogoTags     = regexp.MustCompile(`^(?:(?:\[[^\]]+\]|\([^)]+\))\s*)+`)
	reLogoPrefix   = regexp.MustCompile(`(?i)^(?:(?:4k|uhd|fhd|hd|sd|raw|hevc|vip|[a-z]{2,3})(?:[-_/\s](?:4k|uhd|fhd|hd|sd|raw|hevc|vip|[a-z]{2,3}))*\s*(?:\||:|\s-\s)\s*)+`)
	reLogoPlusP    = regexp.MustCompile(`\(\s*(\+\d+)\s*\)`)
	reLogoPlusB    = regexp.MustCompile(`\[\s*(\+\d+)\s*\]`)
	reLogoBrackets = regexp.MustCompile(`\[[^\]]*\]`)
	reLogoParens   = regexp.MustCompile(`\([^)]*\)`)
	reLogoQuality  = regexp.MustCompile(`(?i)\b(?:uhd|4k|fhd|fullhd|full\s*hd|hd|sd|hevc|h265|h\.265|h264|h\.264|raw|50fps|60fps|1080p|1080i|720p|2160p|backup|bk|bkp|alt|feed|low|lq|hq|vip|hdr|sdr|dvb|sat)\b`)
	reLogoCountry  = regexp.MustCompile(`(?i)\s+(?:[-|]\s*)?(?:it|ita|uk|us|usa|de|fr|es|pt|nl)$`)
	reLogoKeep     = regexp.MustCompile(`[^a-z0-9+]`)
)

// normalizeChannelNameForLogo mirrors the JS helper used for smart logo matching.
func normalizeChannelNameForLogo(name string) string {
	if name == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range norm.NFD.String(name) {
		if r >= 0x300 && r <= 0x36f {
			continue
		}
		b.WriteRune(r)
	}
	s := jsTrim(strings.ToLower(b.String()))
	s = reLogoNum.ReplaceAllString(s, "")
	s = reLogoTags.ReplaceAllString(s, "")
	s = reLogoPrefix.ReplaceAllString(s, "")
	s = reLogoPlusP.ReplaceAllString(s, " ${1} ")
	s = reLogoPlusB.ReplaceAllString(s, " ${1} ")
	s = reLogoBrackets.ReplaceAllString(s, " ")
	s = reLogoParens.ReplaceAllString(s, " ")
	s = reLogoQuality.ReplaceAllString(s, " ")
	s = reLogoCountry.ReplaceAllString(s, "")
	if cleaned := reLogoKeep.ReplaceAllString(s, ""); len(cleaned) >= 2 {
		return cleaned
	}
	return reLogoKeep.ReplaceAllString(strings.ToLower(name), "")
}

type imageFormat struct {
	Valid     bool
	Mime, Ext string
	Reason    string
}

// detectValidImageFormat checks magic bytes (PNG, JPEG, GIF, WebP, BMP, ICO, AVIF, SVG).
func detectValidImageFormat(b []byte, contentType string) imageFormat {
	if len(b) < 64 {
		return imageFormat{Reason: "Payload too small or empty"}
	}
	switch {
	case bytes.HasPrefix(b, []byte{0x89, 'P', 'N', 'G'}):
		return imageFormat{true, "image/png", ".png", ""}
	case bytes.HasPrefix(b, []byte{0xFF, 0xD8, 0xFF}):
		return imageFormat{true, "image/jpeg", ".jpg", ""}
	case bytes.HasPrefix(b, []byte("GIF8")):
		return imageFormat{true, "image/gif", ".gif", ""}
	case string(b[0:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return imageFormat{true, "image/webp", ".webp", ""}
	case b[0] == 'B' && b[1] == 'M' && len(b) > 100:
		return imageFormat{true, "image/bmp", ".bmp", ""}
	case b[0] == 0 && b[1] == 0 && (b[2] == 1 || b[2] == 2) && b[3] == 0:
		return imageFormat{true, "image/x-icon", ".ico", ""}
	}
	if len(b) > 12 && string(b[4:8]) == "ftyp" {
		switch string(b[8:12]) {
		case "avif", "avis", "mif1":
			return imageFormat{true, "image/avif", ".avif", ""}
		}
	}
	head := b
	if len(head) > 4096 {
		head = head[:4096]
	}
	hs := strings.ToLower(strings.TrimSpace(string(bytes.ToValidUTF8(head, []byte("�")))))
	if strings.Contains(hs, "<svg") && !strings.Contains(hs, "<!doctype html") && !strings.Contains(hs, "<html") {
		return imageFormat{true, "image/svg+xml", ".svg", ""}
	}
	if contentType == "" {
		contentType = "none"
	}
	return imageFormat{Reason: fmt.Sprintf("Unrecognized image magic bytes (Content-Type: %s)", contentType)}
}

var logoHTTP = &http.Transport{Proxy: http.ProxyFromEnvironment, MaxConnsPerHost: 4, MaxIdleConnsPerHost: 4}

const logoUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/122.0.0.0 Safari/537.36"

// fetchImageOnce downloads an image (max 5 redirects, 8 MB) and stores it content-addressed in dir.
func fetchImageOnce(rawURL, dir string, timeout time.Duration, accept string) logoResult {
	const maxBytes = 8 * 1024 * 1024
	client := &http.Client{Transport: logoHTTP, Timeout: timeout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return errors.New("Too many redirects")
		}
		return nil
	}}
	req, err := http.NewRequest("GET", rawURL, nil)
	if err != nil {
		return logoResult{Error: "Malformed URL"}
	}
	req.Header.Set("User-Agent", logoUA)
	req.Header.Set("Accept", accept)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := client.Do(req)
	if err != nil {
		var ue interface{ Timeout() bool }
		if errors.As(err, &ue) && ue.Timeout() {
			return logoResult{Error: "Logo request timed out", Retryable: true}
		}
		if strings.Contains(err.Error(), "Too many redirects") {
			return logoResult{Error: "Too many redirects"}
		}
		return logoResult{Error: err.Error(), Retryable: true}
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		retry := resp.StatusCode == 429 || resp.StatusCode == 408 || resp.StatusCode >= 500
		return logoResult{Error: fmt.Sprintf("HTTP %d", resp.StatusCode), Retryable: retry}
	}
	buf, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return logoResult{Error: "Incomplete HTTP response stream", Retryable: true}
	}
	if len(buf) > maxBytes {
		return logoResult{Error: "Logo exceeds maximum size limit"}
	}
	f := detectValidImageFormat(buf, resp.Header.Get("Content-Type"))
	if !f.Valid {
		return logoResult{Error: f.Reason}
	}
	sum := sha256.Sum256(buf)
	hash := hex.EncodeToString(sum[:])
	name := hash + f.Ext
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return logoResult{Error: "Disk write error: " + err.Error()}
	}
	if _, err := os.Stat(p); err != nil {
		tmp := fmt.Sprintf("%s.tmp.%d.%d.%s", p, os.Getpid(), time.Now().UnixMilli(), strconv.FormatInt(rand.Int63(), 36)[:4])
		if err := os.WriteFile(tmp, buf, 0o644); err != nil {
			return logoResult{Error: "Disk write error: " + err.Error()}
		}
		if err := os.Rename(tmp, p); err != nil {
			return logoResult{Error: "Disk write error: " + err.Error()}
		}
	}
	return logoResult{Success: true, FileName: name, ContentType: f.Mime, ContentHash: hash, FileSize: len(buf)}
}

const logoAccept = "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8"

// downloadAndValidateLogo dedupes concurrent downloads and retries transient failures (max 3 fetches in flight).
func (a *App) downloadAndValidateLogo(rawURL string, timeout time.Duration) logoResult {
	if !strings.HasPrefix(rawURL, "http") {
		return logoResult{Error: "Invalid URL"}
	}
	ls := a.logos
	ls.mu.Lock()
	if c, ok := ls.inFlight[rawURL]; ok {
		ls.mu.Unlock()
		<-c.done
		return c.res
	}
	c := &logoCall{done: make(chan struct{})}
	ls.inFlight[rawURL] = c
	ls.mu.Unlock()
	res := logoResult{Error: "Unknown error"}
	for attempt := 0; attempt <= 2; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*450) * time.Millisecond)
		}
		ls.slots <- struct{}{}
		res = fetchImageOnce(rawURL, a.cfg.LogosDir, timeout, logoAccept)
		go func() { time.Sleep(60 * time.Millisecond); <-ls.slots }()
		if res.Success || !res.Retryable {
			break
		}
	}
	c.res = res
	ls.mu.Lock()
	delete(ls.inFlight, rawURL)
	ls.mu.Unlock()
	close(c.done)
	return res
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func (a *App) logoFileExists(fileName any) bool {
	s, ok := fileName.(string)
	return ok && s != "" && fileExists(filepath.Join(a.cfg.LogosDir, s))
}

func validTvgID(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok && s != "" && !strings.HasPrefix(s, "no-tvg-id-")
}

func validNorm(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok && len(s) >= 2
}

// applySmartLogoMatchesInDB lends stored logos to channels with the same tvg-id or normalized name.
func (a *App) applySmartLogoMatchesInDB() int {
	_, smart := a.logoSettings.get()
	if !smart {
		_, _, _ = a.db.Run(`UPDATE channel_logos SET file_name = NULL, content_type = NULL, content_hash = NULL, file_size = 0, match_type = NULL WHERE match_type = 'smart'`)
		return 0
	}
	rows, err := a.db.All(`SELECT * FROM channel_logos`)
	if err != nil {
		return 0
	}
	byTvg, byNorm := map[string]OM{}, map[string]OM{}
	for _, r := range rows {
		if Truthy(r.Get("file_name")) && r.Get("match_type") != "smart" && a.logoFileExists(r.Get("file_name")) {
			if t, ok := validTvgID(r.Get("tvg_id")); ok {
				if _, dup := byTvg[t]; !dup {
					byTvg[t] = r
				}
			}
			if n, ok := validNorm(r.Get("normalized_name")); ok {
				if _, dup := byNorm[n]; !dup {
					byNorm[n] = r
				}
			}
		}
	}
	type upd struct {
		donor OM
		key   any
	}
	var updates []upd
	for _, r := range rows {
		if a.logoFileExists(r.Get("file_name")) {
			continue
		}
		var donor OM
		if t, ok := validTvgID(r.Get("tvg_id")); ok {
			donor = byTvg[t]
		}
		if donor == nil {
			if n, ok := validNorm(r.Get("normalized_name")); ok {
				donor = byNorm[n]
			}
		}
		if donor != nil {
			updates = append(updates, upd{donor, r.Get("channel_key")})
		}
	}
	if len(updates) > 0 {
		err := func() error {
			tx, err := a.db.Begin()
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback() }()
			for _, u := range updates {
				if _, _, err := tx.Run(`UPDATE channel_logos SET file_name = ?, content_type = ?, content_hash = ?, file_size = ?, match_type = 'smart', updated_at = CURRENT_TIMESTAMP WHERE channel_key = ?`,
					u.donor.Get("file_name"), u.donor.Get("content_type"), u.donor.Get("content_hash"), u.donor.Get("file_size"), u.key); err != nil {
					return err
				}
			}
			return tx.Commit()
		}()
		if err != nil {
			log.Printf("[LOGO_STORE] Error applying smart logo matches: %v", err)
		}
	}
	return len(updates)
}

var (
	reOrigLogo     = regexp.MustCompile(`vini-orig-logo="([^"]*)"`)
	reOrigLogoAttr = regexp.MustCompile(`vini-orig-logo="[^"]*"`)
	reTvgLogoAttr  = regexp.MustCompile(`tvg-logo="[^"]*"`)
)

func replaceFirst(re *regexp.Regexp, s, repl string) string {
	loc := re.FindStringIndex(s)
	if loc == nil {
		return s
	}
	return s[:loc[0]] + repl + s[loc[1]:]
}

// rewriteLiveM3ULogosFromStore points tvg-logo at /api/logos/channel/... (or the upstream URL
// when logos are not stored) and saves live_channels.m3u. input nil = read the file.
func (a *App) rewriteLiveM3ULogosFromStore(input *string) string {
	raw := ""
	if input != nil {
		raw = *input
	} else if b, err := os.ReadFile(a.cfg.LiveChannelsM3UPath); err == nil {
		raw = string(b)
	}
	if raw == "" {
		return ""
	}
	settings := a.getSettings()
	store, smart := a.logoSettings.get()
	fallbackV := "1"
	if Truthy(settings.Get("logoCacheClearedAt")) {
		s := JSString(settings.Get("logoCacheClearedAt"))
		if len(s) > 8 {
			s = s[len(s)-8:]
		}
		fallbackV = s
	}
	rows, err := a.db.All(`SELECT * FROM channel_logos`)
	if err != nil {
		log.Printf("[LOGO_STORE] Error rewriting M3U logos: %v", err)
		if input != nil {
			return *input
		}
		return ""
	}
	byKey := map[string]OM{}
	normOK, tvgOK := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		byKey[JSString(r.Get("channel_key"))] = r
		if Truthy(r.Get("file_name")) && (smart || r.Get("match_type") != "smart") && a.logoFileExists(r.Get("file_name")) {
			if n, ok := validNorm(r.Get("normalized_name")); ok {
				normOK[n] = true
			}
			if t, ok := validTvgID(r.Get("tvg_id")); ok {
				tvgOK[t] = true
			}
		}
	}
	lines := strings.Split(raw, "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, "#EXTINF:") {
			continue
		}
		key, _ := match1(reTvgID, line)
		orig, hasOrig := match1(reOrigLogo, line)
		cur, _ := match1(reTvgLogo, line)
		row := byKey[key]
		rawFromM3U := orig
		if !hasOrig {
			rawFromM3U = ""
			if !strings.HasPrefix(cur, "/api/logos/") {
				rawFromM3U = cur
			}
		}
		origLogo := rawFromM3U
		if row != nil && Truthy(row.Get("source_url")) {
			origLogo = JSString(row.Get("source_url"))
		}
		safe := strings.ReplaceAll(origLogo, `"`, "")
		if hasOrig {
			line = replaceFirst(reOrigLogoAttr, line, `vini-orig-logo="`+safe+`"`)
		} else {
			idAttr := `tvg-id="` + key + `"`
			if idx := strings.Index(line, idAttr); idx != -1 {
				p := idx + len(idAttr)
				line = line[:p] + ` vini-orig-logo="` + safe + `"` + line[p:]
			}
		}
		target := ""
		rowStr := func(k string) string {
			if row != nil && Truthy(row.Get(k)) {
				return JSString(row.Get(k))
			}
			return ""
		}
		if !store {
			target = origLogo
			if target == "" {
				target = rowStr("source_url")
			}
			if target == "" {
				target = rowStr("epg_icon_url")
			}
		} else {
			hasFile := row != nil && Truthy(row.Get("file_name")) && (smart || row.Get("match_type") != "smart") && a.logoFileExists(row.Get("file_name"))
			hasURL := origLogo != "" || rowStr("source_url") != "" || rowStr("epg_icon_url") != ""
			hasDonor := false
			if smart && row != nil {
				if t, ok := row.Get("tvg_id").(string); ok && t != "" && tvgOK[t] {
					hasDonor = true
				}
				if n, ok := row.Get("normalized_name").(string); ok && n != "" && normOK[n] {
					hasDonor = true
				}
			}
			if hasFile || hasURL || hasDonor {
				v := fallbackV
				if hasFile && Truthy(row.Get("content_hash")) {
					v = JSString(row.Get("content_hash"))[:10]
				}
				target = "/api/logos/channel/" + encodeURIComponent(key) + "?v=" + v
			}
		}
		if reTvgLogoAttr.MatchString(line) {
			line = replaceFirst(reTvgLogoAttr, line, `tvg-logo="`+target+`"`)
		} else {
			at := strings.IndexByte(line, ':') + 1
			if at == 0 {
				at = 8
			}
			line = line[:at] + ` tvg-logo="` + target + `"` + line[at:]
		}
		lines[i] = line
	}
	out := strings.Join(lines, "\n")
	if err := os.WriteFile(a.cfg.LiveChannelsM3UPath, []byte(out), 0o644); err != nil {
		log.Printf("[LOGO_STORE] Error rewriting M3U logos: %v", err)
		if input != nil {
			return *input
		}
		return ""
	}
	return out
}

func (a *App) pruneOrphanedLogoFiles() int {
	entries, err := os.ReadDir(a.cfg.LogosDir)
	if err != nil {
		return 0
	}
	rows, err := a.db.All(`SELECT DISTINCT file_name FROM channel_logos WHERE file_name IS NOT NULL AND file_name != ''`)
	if err != nil {
		log.Printf("[LOGO_STORE] Error pruning orphaned logo files: %v", err)
		return 0
	}
	active := map[string]bool{}
	for _, r := range rows {
		active[JSString(r.Get("file_name"))] = true
	}
	n := 0
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") || active[e.Name()] {
			continue
		}
		if os.Remove(filepath.Join(a.cfg.LogosDir, e.Name())) == nil {
			n++
		}
	}
	if n > 0 {
		log.Printf("[LOGO_STORE] Pruned %d replaced/orphaned logo file(s) from disk.", n)
	}
	return n
}

// refreshUpstreamChannelLogoUrls re-reads active sources to pick up changed upstream logo URLs.
func (a *App) refreshUpstreamChannelLogoUrls() map[string]bool {
	changed := map[string]bool{}
	settings := a.getSettings()
	var activeM3U, activeEPG []OM
	for _, s := range sourceList(settings, "m3uSources") {
		if Truthy(s.Get("isActive")) {
			activeM3U = append(activeM3U, s)
		}
	}
	if len(activeM3U) == 0 {
		return changed
	}
	for _, s := range sourceList(settings, "epgSources") {
		if Truthy(s.Get("isActive")) {
			activeEPG = append(activeEPG, s)
		}
	}
	icons := map[string]string{}
	for _, src := range activeEPG {
		p := filepath.Join(a.cfg.SourcesDir, "epg_"+JSString(src.Get("id"))+".xml")
		if src.Get("type") == "file" {
			p = JSString(src.Get("path"))
		}
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		err = parseXMLTV(f, func(id, icon string) {
			if strings.HasPrefix(icon, "http") {
				if _, ok := icons[id]; !ok {
					icons[id] = jsTrim(icon)
				}
			}
		}, func(*epgProgramme) {})
		f.Close()
		if err != nil {
			log.Printf("[LOGO_STORE] Warning reading cached EPG icons for %q: %v", JSString(src.Get("name")), err)
		}
	}
	fresh := map[string]channelMeta{}
	for _, src := range activeM3U {
		content, err := a.fetchSourceLiveContent(src, settings)
		if err != nil {
			log.Printf("[LOGO_STORE] Could not refresh upstream channel list for source %q during logo sync: %v", JSString(src.Get("name")), err)
			continue
		}
		if content == "" {
			continue
		}
		selected := stringList(src.Get("selectedGroups"))
		cur := ""
		for _, raw := range strings.Split(content, "\n") {
			line := jsTrim(raw)
			if strings.HasPrefix(line, "#EXTINF:") {
				cur = line
				continue
			}
			if !strings.HasPrefix(line, "http") || cur == "" {
				continue
			}
			group := "Uncategorized"
			if g, _ := match1(reGroupTitle, cur); g != "" {
				group = g
			}
			if len(selected) > 0 && !containsStr(selected, group) {
				cur = ""
				continue
			}
			id, _ := match1(reTvgID, cur)
			nm, _ := match1(reTvgName, cur)
			logo, _ := match1(reTvgLogo, cur)
			name := nm
			if name == "" {
				name = "Unknown"
				if ci := strings.LastIndexByte(cur, ','); ci != -1 {
					name = jsTrim(cur[ci+1:])
				}
			}
			tvg := id
			if tvg == "" {
				tvg = "no-tvg-id-" + reNonAlnum.ReplaceAllString(name, "")
			}
			key := JSString(src.Get("id")) + "_" + tvg
			fresh[key] = channelMeta{ChannelKey: key, TvgID: tvg, ChannelName: name, NormalizedName: normalizeChannelNameForLogo(name), SourceURL: jsTrim(logo), EpgIconURL: icons[tvg]}
			cur = ""
		}
	}
	if len(fresh) == 0 {
		return changed
	}
	rows, err := a.db.All(`SELECT * FROM channel_logos`)
	if err != nil {
		log.Printf("[LOGO_STORE] Error in refreshUpstreamChannelLogoUrls: %v", err)
		return changed
	}
	var updates [][3]string
	for _, r := range rows {
		f, ok := fresh[JSString(r.Get("channel_key"))]
		if !ok {
			continue
		}
		oldSrc, oldEpg := strOrEmpty(r.Get("source_url")), strOrEmpty(r.Get("epg_icon_url"))
		src, epg := oldSrc, oldEpg
		if strings.HasPrefix(f.SourceURL, "http") {
			src = f.SourceURL
		}
		if strings.HasPrefix(f.EpgIconURL, "http") {
			epg = f.EpgIconURL
		}
		if src != oldSrc || epg != oldEpg {
			changed[f.ChannelKey] = true
			updates = append(updates, [3]string{src, epg, f.ChannelKey})
		}
	}
	if len(updates) > 0 {
		err := func() error {
			tx, err := a.db.Begin()
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback() }()
			for _, u := range updates {
				if _, _, err := tx.Run(`UPDATE channel_logos SET source_url = ?, epg_icon_url = ?, updated_at = CURRENT_TIMESTAMP WHERE channel_key = ?`, u[0], u[1], u[2]); err != nil {
					return err
				}
			}
			return tx.Commit()
		}()
		if err != nil {
			log.Printf("[LOGO_STORE] Error updating refreshed upstream logo URLs: %v", err)
		} else {
			log.Printf("[LOGO_STORE] Refreshed upstream logo URLs from active sources: %d channel(s) have new logo URLs.", len(updates))
		}
	}
	return changed
}

// fetchSourceLiveContent returns the live M3U text of a source (file, URL or XC) and refreshes the raw cache.
func (a *App) fetchSourceLiveContent(src OM, settings OM) (string, error) {
	id := JSString(src.Get("id"))
	cache := filepath.Join(a.cfg.RawCacheDir, "raw_"+id+".m3u_cache")
	switch src.Get("type") {
	case "file":
		b, err := os.ReadFile(filepath.Join(a.cfg.SourcesDir, filepath.Base(JSString(src.Get("path")))))
		if err != nil {
			return "", nil
		}
		return string(b), nil
	case "url":
		b, err := fetchURL(JSString(src.Get("path")), nil)
		if err != nil {
			return "", err
		}
		_ = os.WriteFile(cache, b, 0o644)
		return string(b), nil
	case "xc":
		if !Truthy(src.Get("xc_data")) {
			return "", nil
		}
		server, user, pass, ext, err := xcCredentials(src)
		if err != nil {
			return "", err
		}
		if server == "" || user == "" || pass == "" {
			return "", nil
		}
		h := map[string]string{"User-Agent": activeUserAgent(settings)}
		base := fmt.Sprintf("%s/player_api.php?username=%s&password=%s&action=", server, user, pass)
		var cats any = []any{}
		if b, err := fetchURL(base+"get_live_categories", h); err == nil {
			if v, err := ParseJSON(b); err == nil {
				cats = v
			}
		}
		b, err := fetchURL(base+"get_live_streams", h)
		if err != nil {
			return "", err
		}
		streams, err := ParseJSON(b)
		if err != nil {
			return "", err
		}
		content, _ := xcLiveM3U(server, user, pass, ext, cats, streams)
		_ = os.WriteFile(cache, []byte(content), 0o644)
		return content, nil
	}
	return "", nil
}

// ensureChannelLogosSeededFromM3U adds rows for channels of live_channels.m3u and removes rows of gone channels.
func (a *App) ensureChannelLogosSeededFromM3U() {
	b, err := os.ReadFile(a.cfg.LiveChannelsM3UPath)
	if err != nil {
		return
	}
	rows, err := a.db.All(`SELECT channel_key FROM channel_logos`)
	if err != nil {
		return
	}
	existing := map[string]bool{}
	for _, r := range rows {
		existing[JSString(r.Get("channel_key"))] = true
	}
	active := map[string]bool{}
	var inserts [][]any
	for _, raw := range strings.Split(string(b), "\n") {
		line := jsTrim(raw)
		if !strings.HasPrefix(line, "#EXTINF:") {
			continue
		}
		key, _ := match1(reTvgID, line)
		if key == "" {
			continue
		}
		active[key] = true
		if existing[key] {
			continue
		}
		orig, hasOrig := match1(reOrigLogo, line)
		logo, hasLogo := match1(reTvgLogo, line)
		rawLogo := orig
		if !hasOrig {
			rawLogo = ""
			if hasLogo && !strings.HasPrefix(logo, "/api/logos/") {
				rawLogo = logo
			}
		}
		name, _ := match1(reTvgName, line)
		if name == "" {
			name = "Unknown"
			if ci := strings.LastIndexByte(line, ','); ci != -1 {
				name = jsTrim(line[ci+1:])
			}
		}
		tvg := key
		if us := strings.IndexByte(key, '_'); us != -1 {
			tvg = key[us+1:]
		}
		inserts = append(inserts, []any{key, key, tvg, normalizeChannelNameForLogo(name), name, rawLogo})
		existing[key] = true
	}
	var prune []string
	for _, r := range rows {
		if k := JSString(r.Get("channel_key")); !active[k] {
			prune = append(prune, k)
		}
	}
	if len(inserts) == 0 && len(prune) == 0 {
		return
	}
	err = func() error {
		tx, err := a.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		for _, p := range inserts {
			if _, _, err := tx.Run(`INSERT OR IGNORE INTO channel_logos (channel_key, channel_id, tvg_id, normalized_name, channel_name, source_url) VALUES (?, ?, ?, ?, ?, ?)`, p...); err != nil {
				return err
			}
		}
		for _, k := range prune {
			if _, _, err := tx.Run(`DELETE FROM channel_logos WHERE channel_key = ?`, k); err != nil {
				return err
			}
		}
		return tx.Commit()
	}()
	if err != nil {
		log.Printf("[LOGO_STORE] Error seeding/pruning channel_logos from M3U: %v", err)
	}
}

func (a *App) logoStatus(status string, extra ...any) OM {
	a.logos.mu.Lock()
	f := a.logos.sync.fields()
	a.logos.mu.Unlock()
	o := Obj("status", status)
	o = append(o, Obj(extra...)...)
	for _, kv := range f {
		o.Set(kv.K, kv.V)
	}
	return o
}

// syncChannelLogos mirrors syncChannelLogos({forceVerify, req, changedChannelKeys}).
func (a *App) syncChannelLogos(forceVerify bool, userID any, changed map[string]bool) OM {
	ls := a.logos
	ls.mu.Lock()
	if ls.sync.InProgress {
		ls.mu.Unlock()
		log.Println("[LOGO_STORE] Sync already in progress, skipping duplicate trigger.")
		o := Obj("alreadyRunning", true)
		for _, kv := range a.logoStatus("")[1:] {
			o.Set(kv.K, kv.V)
		}
		return o
	}
	settings := a.getSettings()
	if settings.Get("storeLogosInternally") == false && !forceVerify {
		ls.mu.Unlock()
		return Obj("skipped", true)
	}
	a.logoMu.Lock()
	a.recentFailedLogos = map[string]int64{}
	a.logoMu.Unlock()
	last := ls.sync.LastCompletedAt
	ls.sync = logoSyncState{InProgress: true, LastCompletedAt: last}
	ls.mu.Unlock()
	defer func() {
		ls.mu.Lock()
		ls.sync.InProgress = false
		ls.mu.Unlock()
	}()
	if changed == nil {
		changed = map[string]bool{}
	}

	a.ensureChannelLogosSeededFromM3U()
	if forceVerify {
		a.broadcastSseToAll("logo-sync-status", a.logoStatus("running"), true)
		for k := range a.refreshUpstreamChannelLogoUrls() {
			changed[k] = true
		}
	}
	rows, err := a.db.All(`SELECT * FROM channel_logos`)
	if err != nil {
		ls.mu.Lock()
		ls.sync.InProgress = false
		ls.mu.Unlock()
		log.Printf("[LOGO_STORE] Error during logo sync: %v", err)
		st := a.logoStatus("error", "error", err.Error())
		a.broadcastSseToAll("logo-sync-status", st, true)
		res := Obj("error", err.Error())
		for _, kv := range st[2:] {
			res.Set(kv.K, kv.V)
		}
		return res
	}
	preDownload := map[string]bool{}
	for _, s := range sourceList(settings, "m3uSources") {
		if Truthy(s.Get("isActive")) && s.Get("preDownloadLogos") != false {
			preDownload[JSString(s.Get("id"))] = true
		}
	}
	httpURL := func(v any) bool { s, ok := v.(string); return ok && strings.HasPrefix(s, "http") }
	var candidates []OM
	for _, r := range rows {
		if !httpURL(r.Get("source_url")) && !httpURL(r.Get("epg_icon_url")) {
			continue
		}
		key := JSString(r.Get("channel_key"))
		if forceVerify || changed[key] {
			candidates = append(candidates, r)
			continue
		}
		if us := strings.IndexByte(key, '_'); us > 0 && !preDownload[key[:us]] {
			continue
		}
		if Truthy(r.Get("file_name")) && r.Get("match_type") != "smart" && a.logoFileExists(r.Get("file_name")) {
			continue
		}
		candidates = append(candidates, r)
	}
	ls.mu.Lock()
	ls.sync.Total = len(candidates)
	ls.mu.Unlock()
	log.Printf("[LOGO_STORE] Starting logo sync (forceVerify=%v). Candidates: %d / %d channels.", forceVerify, len(candidates), len(rows))
	a.broadcastSseToAll("logo-sync-status", a.logoStatus("running"), true)

	var (
		next     int
		failMu   sync.Mutex
		failures = OM{}
		wg       sync.WaitGroup
	)
	cancelled := func() bool { ls.mu.Lock(); defer ls.mu.Unlock(); return ls.sync.CancelRequested }
	worker := func() {
		defer wg.Done()
		for {
			ls.mu.Lock()
			if next >= len(candidates) || ls.sync.CancelRequested {
				ls.mu.Unlock()
				return
			}
			row := candidates[next]
			next++
			ls.mu.Unlock()
			hadFile := a.logoFileExists(row.Get("file_name"))
			var res *logoResult
			matchType := "direct"
			if httpURL(row.Get("source_url")) {
				r := a.downloadAndValidateLogo(JSString(row.Get("source_url")), 12*time.Second)
				res = &r
			}
			if (res == nil || !res.Success) && httpURL(row.Get("epg_icon_url")) {
				r := a.downloadAndValidateLogo(JSString(row.Get("epg_icon_url")), 12*time.Second)
				res = &r
				matchType = "epg"
			}
			if cancelled() {
				return
			}
			updated, kept, failed := false, false, false
			if res != nil && res.Success {
				changedOrNew := !hadFile || row.Get("content_hash") != res.ContentHash || row.Get("match_type") == "smart"
				if changedOrNew || row.Get("file_name") != res.FileName || row.Get("match_type") != matchType {
					_, _, _ = a.db.Run(`UPDATE channel_logos SET file_name = ?, content_type = ?, content_hash = ?, file_size = ?, match_type = ?, updated_at = CURRENT_TIMESTAMP WHERE channel_key = ?`,
						res.FileName, res.ContentType, res.ContentHash, res.FileSize, matchType, row.Get("channel_key"))
				}
				updated, kept = changedOrNew, !changedOrNew
			} else if hadFile {
				kept = true
			} else {
				failed = true
				reason := "Unknown error"
				if res != nil && res.Error != "" {
					reason = res.Error
				}
				failMu.Lock()
				n, _ := failures.Get(reason).(int)
				failures.Set(reason, n+1)
				failMu.Unlock()
			}
			ls.mu.Lock()
			if updated {
				ls.sync.Updated++
			}
			if kept {
				ls.sync.KeptSafe++
			}
			if failed {
				ls.sync.Failed++
			}
			ls.sync.Processed++
			emit := ls.sync.Processed%10 == 0 || ls.sync.Processed == ls.sync.Total
			ls.mu.Unlock()
			if emit {
				a.broadcastSseToAll("logo-sync-status", a.logoStatus("running"), true)
			}
		}
	}
	n := 2
	if len(candidates) < 2 {
		n = 1
	}
	wg.Add(n)
	for i := 0; i < n; i++ {
		go worker()
	}
	wg.Wait()

	if !cancelled() {
		matched := a.applySmartLogoMatchesInDB()
		ls.mu.Lock()
		ls.sync.Matched = matched
		upd := ls.sync.Updated
		ls.mu.Unlock()
		a.pruneOrphanedLogoFiles()
		a.rewriteLiveM3ULogosFromStore(nil)
		if upd > 0 || matched > 0 || forceVerify {
			cur := a.getSettings()
			cur.Set("sourcesLastUpdated", nowISO())
			a.saveSettings(cur)
		}
	}
	ls.mu.Lock()
	ls.sync.InProgress = false
	ls.sync.LastCompletedAt = nowISO()
	s := ls.sync
	ls.mu.Unlock()
	summary := ""
	if len(failures) > 0 {
		var parts []string
		for _, kv := range failures {
			parts = append(parts, fmt.Sprintf("%s (%d)", kv.K, kv.V))
		}
		summary = " | Failure reasons: " + strings.Join(parts, ", ")
	}
	log.Printf("[LOGO_STORE] Logo sync complete: checked=%d, updated=%d, smartMatched=%d, keptSafe=%d, failed=%d%s", s.Processed, s.Updated, s.Matched, s.KeptSafe, s.Failed, summary)
	a.broadcastSseToAll("logo-sync-status", a.logoStatus("completed"), true)
	_ = userID
	return s.fields()
}

var _ = unicode.IsSpace
