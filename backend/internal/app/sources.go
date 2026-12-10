package app

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // EPG times in TZ even when the image has no zoneinfo
)

var (
	reGroupTitle = regexp.MustCompile(`group-title="([^"]*)"`)
	reTvgID      = regexp.MustCompile(`tvg-id="([^"]*)"`)
	reTvgIDAttr  = regexp.MustCompile(`tvg-id="[^"]*"`)
	reTvgName    = regexp.MustCompile(`tvg-name="([^"]*)"`)
	reTvgLogo    = regexp.MustCompile(`tvg-logo="([^"]*)"`)
	reTvgChno    = regexp.MustCompile(`tvg-chno="([^"]*)"`)
	reViniSource = regexp.MustCompile(`vini-source="([^"]*)"`)
	reNonAlnum   = regexp.MustCompile(`[^a-zA-Z0-9]`)
	reEpgTime    = regexp.MustCompile(`(\d{4})(\d{2})(\d{2})(\d{2})(\d{2})(\d{2})\s*(([+-])(\d{2})(\d{2}))?`)
)

// jsTrim mirrors String#trim (Unicode whitespace plus the BOM).
func jsTrim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return r == 0xFEFF || r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\v' || r == '\f' ||
			r == ' ' || r == ' ' || (r >= ' ' && r <= ' ') || r == ' ' || r == ' ' ||
			r == ' ' || r == ' ' || r == '　'
	})
}

func match1(re *regexp.Regexp, s string) (string, bool) {
	m := re.FindStringSubmatch(s)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// M3UChannel is one entry of the merged live playlist.
type M3UChannel struct {
	ID, Logo, Name, Group, Source, DisplayName, URL string
	Chno                                            any
}

// parseM3U mirrors parseM3U() in src/sources/process.js.
func parseM3U(data string) []M3UChannel {
	if data == "" {
		return nil
	}
	lines := strings.Split(data, "\n")
	var out []M3UChannel
	for i := 0; i < len(lines); i++ {
		line := jsTrim(lines[i])
		if !strings.HasPrefix(line, "#EXTINF:") || i+1 >= len(lines) {
			continue
		}
		next := jsTrim(lines[i+1])
		if next == "" || !(strings.HasPrefix(next, "http") || strings.HasPrefix(next, "rtp")) {
			continue
		}
		display := "Unknown"
		if ci := strings.LastIndexByte(line, ','); ci != -1 {
			display = jsTrim(line[ci+1:])
		}
		ch := M3UChannel{DisplayName: display, URL: next, Group: "Uncategorized", Source: "Default"}
		if v, ok := match1(reTvgID, line); ok {
			ch.ID = v
		} else {
			ch.ID = fmt.Sprintf("unknown-%v", rand.Float64())
		}
		ch.Logo, _ = match1(reTvgLogo, line)
		if v, ok := match1(reTvgName, line); ok {
			ch.Name = v
		} else {
			ch.Name = display
		}
		if v, ok := match1(reGroupTitle, line); ok {
			ch.Group = v
		}
		if v, ok := match1(reTvgChno, line); ok {
			ch.Chno = v
		}
		if v, ok := match1(reViniSource, line); ok {
			ch.Source = v
		}
		out = append(out, ch)
		i++
	}
	return out
}

// parseEpgTime mirrors parseEpgTime(timeStr, offsetHours) ("auto" = server time zone).
func parseEpgTime(s string, offset any) time.Time {
	if s == "" {
		return time.Now()
	}
	m := reEpgTime.FindStringSubmatch(s)
	if m == nil {
		log.Printf("[EPG_PARSE] Invalid time format encountered: %s", s)
		return time.Now()
	}
	n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
	if m[8] != "" && m[9] != "" && m[10] != "" {
		off := n(9)*60 + n(10)
		if m[8] == "-" {
			off = -off
		}
		return time.Date(n(1), time.Month(n(2)), n(3), n(4), n(5), n(6), 0, time.UTC).Add(-time.Duration(off) * time.Minute)
	}
	if offset == "auto" {
		return time.Date(n(1), time.Month(n(2)), n(3), n(4), n(5), n(6), 0, time.Local)
	}
	f, _ := JSNumber(offset)
	return time.Date(n(1), time.Month(n(2)), n(3), n(4), n(5), n(6), 0, time.UTC).Add(-time.Duration(f * float64(time.Hour)))
}

// epgProgramme is one <programme> of an XMLTV file.
type epgProgramme struct {
	Channel, Start, Stop, Title, Desc string
	hasTitle                          bool
}

// parseXMLTV streams an XMLTV document: channel icons and programmes.
func parseXMLTV(r io.Reader, onChannel func(id, icon string), onProgramme func(p *epgProgramme)) error {
	dec := xml.NewDecoder(r)
	dec.Strict = false
	dec.AutoClose = xml.HTMLAutoClose
	dec.Entity = xml.HTMLEntity
	dec.CharsetReader = func(charset string, in io.Reader) (io.Reader, error) { return in, nil }
	var (
		depth               int
		inChannel, inProg   bool
		chID, chIcon        string
		prog                *epgProgramme
		field               string // "title" or "desc" while inside the first one
		seenTitle, seenDesc bool
		text                strings.Builder
		sawRoot             bool
	)
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			if !sawRoot {
				return err
			}
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			sawRoot = true
			switch {
			case depth == 2 && t.Name.Local == "channel":
				inChannel, chID, chIcon = true, attr(t, "id"), ""
				chIcon = "\x00"
			case inChannel && depth == 3 && t.Name.Local == "icon" && chIcon == "\x00":
				chIcon = attr(t, "src")
			case depth == 2 && t.Name.Local == "programme":
				inProg = true
				prog = &epgProgramme{Channel: attr(t, "channel"), Start: attr(t, "start"), Stop: attr(t, "stop")}
				seenTitle, seenDesc = false, false
			case inProg && depth == 3 && t.Name.Local == "title" && !seenTitle:
				field = "title"
				text.Reset()
			case inProg && depth == 3 && t.Name.Local == "desc" && !seenDesc:
				field = "desc"
				text.Reset()
			}
		case xml.CharData:
			if field != "" {
				text.Write(t)
			}
		case xml.EndElement:
			switch {
			case inProg && depth == 3 && field == "title" && t.Name.Local == "title":
				prog.Title, prog.hasTitle, seenTitle, field = text.String(), true, true, ""
			case inProg && depth == 3 && field == "desc" && t.Name.Local == "desc":
				prog.Desc, seenDesc, field = text.String(), true, ""
			case inChannel && depth == 2:
				inChannel = false
				if chIcon == "\x00" {
					chIcon = ""
				}
				if chID != "" {
					onChannel(chID, chIcon)
				}
			case inProg && depth == 2:
				inProg = false
				onProgramme(prog)
			}
			depth--
		}
	}
	return nil
}

func attr(t xml.StartElement, name string) string {
	for _, a := range t.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// activeUserAgent returns the value of the active user agent (settings.activeUserAgentId).
func activeUserAgent(settings OM) string {
	if list, ok := settings.Get("userAgents").([]any); ok {
		for _, e := range list {
			if ua, ok := e.(OM); ok && ua.Get("id") == settings.Get("activeUserAgentId") {
				if v, ok := ua.Get("value").(string); ok && v != "" {
					return v
				}
			}
		}
	}
	return "VLC/3.0.20 (Linux; x86_64)"
}

// sourceRefs returns editable copies of the matching sources of settings[key]; commit writes
// them back (OM values must be stored again after keys are added).
func sourceRefs(settings OM, key string, keep func(OM) bool) ([]*OM, func()) {
	list, _ := settings.Get(key).([]any)
	var refs []*OM
	var idx []int
	for i, e := range list {
		if o, ok := e.(OM); ok && keep(o) {
			c := o
			refs = append(refs, &c)
			idx = append(idx, i)
		}
	}
	return refs, func() {
		for j, i := range idx {
			list[i] = *refs[j]
		}
	}
}

func sourceList(settings OM, key string) []OM {
	var out []OM
	if list, ok := settings.Get(key).([]any); ok {
		for _, e := range list {
			if o, ok := e.(OM); ok {
				out = append(out, o)
			}
		}
	}
	return out
}

func stringList(v any) []string {
	var out []string
	if list, ok := v.([]any); ok {
		for _, e := range list {
			out = append(out, JSString(e))
		}
	}
	return out
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// xcCredentials parses source.xc_data.
func xcCredentials(source OM) (server, user, pass, liveExt string, err error) {
	raw, ok := source.Get("xc_data").(string)
	if !ok || raw == "" {
		return "", "", "", "", errors.New("XC source is missing credential data (xc_data).")
	}
	v, perr := ParseJSON([]byte(raw))
	if perr != nil {
		return "", "", "", "", perr
	}
	info, _ := v.(OM)
	if Truthy(info.Get("server")) {
		server = JSString(info.Get("server"))
	}
	if Truthy(info.Get("username")) {
		user = JSString(info.Get("username"))
	}
	if Truthy(info.Get("password")) {
		pass = JSString(info.Get("password"))
	}
	liveExt = "ts"
	if info.Get("liveFormat") == "m3u8" {
		liveExt = "m3u8"
	}
	return server, user, pass, liveExt, nil
}

// xcLiveM3U builds the M3U text of an XC provider's live streams (shared with the logo refresher).
func xcLiveM3U(server, user, pass, liveExt string, categories, streams any) (string, int) {
	var b strings.Builder
	count := 0
	cats, _ := categories.([]any)
	list, _ := streams.([]any)
	for _, s := range list {
		st, ok := s.(OM)
		if !ok || st.Get("stream_type") != "live" {
			continue
		}
		count++
		streamURL := fmt.Sprintf("%s/live/%s/%s/%s.%s", server, user, pass, JSString(st.Get("stream_id")), liveExt)
		category := "Live"
		if cats != nil {
			for _, c := range cats {
				if co, ok := c.(OM); ok && LooseEq(co.Get("category_id"), st.Get("category_id")) {
					if Truthy(co.Get("category_name")) {
						category = JSString(co.Get("category_name"))
					}
					break
				}
			}
		}
		tvgID := st.Get("epg_channel_id")
		if !Truthy(tvgID) {
			tvgID = st.Get("stream_id")
		}
		icon := ""
		if Truthy(st.Get("stream_icon")) {
			icon = JSString(st.Get("stream_icon"))
		}
		name := JSString(st.Get("name"))
		fmt.Fprintf(&b, "#EXTINF:-1 tvg-id=\"%s\" tvg-name=\"%s\" tvg-logo=\"%s\" group-title=\"%s\",%s\n%s\n", JSString(tvgID), name, icon, category, name, streamURL)
	}
	return b.String(), count
}

type channelMeta struct {
	ChannelKey, TvgID, ChannelName, NormalizedName, SourceURL, EpgIconURL string
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

// processAndMergeSources mirrors src/sources/process.js: builds live_channels.m3u and epg.json.
// userID receives the progress events (nil for background runs).
func (a *App) processAndMergeSources(userID any) OM {
	status := func(msg, typ string) { a.sendProcessingStatus(userID, msg, typ) }
	log.Println("[PROCESS] Starting to process and merge all active sources.")
	status("Starting to process sources...", "info")
	settings := a.getSettings()

	var merged strings.Builder
	merged.WriteString("#EXTM3U\n")
	liveIDs := map[string]bool{}
	var metaOrder []string
	meta := map[string]*channelMeta{}
	epgIcons := map[string]string{}

	isActive := func(s OM) bool { return Truthy(s.Get("isActive")) }
	activeM3U, commitM3U := sourceRefs(settings, "m3uSources", isActive)
	activeEPG, commitEPG := sourceRefs(settings, "epgSources", isActive)
	defer commitEPG()
	defer commitM3U()
	if len(activeM3U) == 0 {
		log.Println("[PROCESS] No active M3U sources found.")
		status("No active M3U sources found.", "info")
	}

	for _, source := range activeM3U {
		name, id, typ := JSString(source.Get("name")), JSString(source.Get("id")), JSString(source.Get("type"))
		log.Printf("[M3U] Processing source: %q (ID: %s, Type: %s, Path: %s)", name, id, typ, JSString(source.Get("path")))
		status(fmt.Sprintf("Processing M3U source: %q...", name), "info")
		selectedGroups := stringList(source.Get("selectedGroups"))
		if len(selectedGroups) > 0 {
			status(fmt.Sprintf(" -> Applying group filter. %d groups selected.", len(selectedGroups)), "info")
		}
		staleReason := ""
		err := func() error {
			content := ""
			pathForLog := JSString(source.Get("path"))
			cachePath := filepath.Join(a.cfg.RawCacheDir, "raw_"+id+".m3u_cache")
			switch typ {
			case "file":
				p := filepath.Join(a.cfg.SourcesDir, filepath.Base(JSString(source.Get("path"))))
				data, err := os.ReadFile(p)
				if err != nil {
					status(fmt.Sprintf("Error: File not found for source %q. Skipping.", name), "error")
					source.Set("status", "Error")
					source.Set("statusMessage", "File not found.")
					return errSkip
				}
				content, pathForLog = string(data), p
			case "url":
				status(" -> Fetching content from URL...", "info")
				data, ferr := fetchURL(JSString(source.Get("path")), nil)
				if ferr != nil {
					cached, cerr := os.ReadFile(cachePath)
					if cerr != nil {
						return ferr
					}
					data, staleReason = cached, ferr.Error()
					log.Printf("[M3U] Fetch failed for %q (%s). Using last downloaded copy.", name, staleReason)
					status(fmt.Sprintf(" -> Warning: download failed (%s). Using the last downloaded copy.", staleReason), "error")
				}
				content = string(data)
				if staleReason == "" {
					if err := os.WriteFile(cachePath, data, 0o644); err != nil {
						log.Printf("[PROCESS_CACHE] Failed to write raw cache for source %q (URL): %v", name, err)
						source.Delete("cachedRawPath")
					} else {
						source.Set("cachedRawPath", cachePath)
					}
				}
				status(" -> Successfully fetched M3U content.", "info")
			case "xc":
				server, user, pass, liveExt, err := xcCredentials(*source)
				if err != nil {
					return err
				}
				if server == "" || user == "" || pass == "" {
					return errors.New("XC source is missing server, username, or password.")
				}
				headers := map[string]string{"User-Agent": activeUserAgent(settings)}
				base := fmt.Sprintf("%s/player_api.php?username=%s&password=%s&action=", server, user, pass)
				pathForLog = base + "get_live_streams"
				func() {
					status(" -> Fetching live categories from XC server...", "info")
					catData, err := fetchURL(base+"get_live_categories", headers)
					var cats, streams any
					if err == nil {
						cats, err = ParseJSON(catData)
					}
					if err == nil {
						status(" -> Fetching live streams from XC server...", "info")
						var sd []byte
						sd, err = fetchURL(base+"get_live_streams", headers)
						if err == nil {
							streams, err = ParseJSON(sd)
						}
					}
					if err != nil {
						log.Printf("[XC Live] Error fetching live streams for %q: %v", name, err)
						status(fmt.Sprintf(" -> Warning: Could not fetch live streams: %v", err), "warning")
						return
					}
					m3u, n := xcLiveM3U(server, user, pass, liveExt, cats, streams)
					if n > 0 {
						content += "\n" + m3u
						status(fmt.Sprintf(" -> Added %d live streams to content.", n), "info")
					} else {
						status(" -> No live streams found with stream_type = 'live'.", "info")
					}
				}()
				if err := os.WriteFile(cachePath, []byte(content), 0o644); err != nil {
					source.Delete("cachedRawPath")
				} else {
					source.Set("cachedRawPath", cachePath)
				}
				status(" -> Successfully fetched M3U content from XC server.", "info")
			}

			if typ == "file" || typ == "url" {
				status(fmt.Sprintf(" -> Triggering VOD content processing for M3U source %q...", name), "info")
				a.processM3UVod(content, *source, status)
			}

			count := 0
			currentExtInf := ""
			for _, raw := range strings.Split(content, "\n") {
				line := jsTrim(raw)
				if strings.HasPrefix(line, "#EXTINF:") {
					currentExtInf = line
					continue
				}
				if !strings.HasPrefix(line, "http") || currentExtInf == "" {
					continue
				}
				group := "Uncategorized"
				if g, ok := match1(reGroupTitle, currentExtInf); ok && g != "" {
					group = g
				}
				if len(selectedGroups) > 0 && !containsStr(selectedGroups, group) {
					currentExtInf = ""
					continue
				}
				count++
				processed := currentExtInf
				idVal, hasID := match1(reTvgID, currentExtInf)
				nameVal, _ := match1(reTvgName, currentExtInf)
				logo, _ := match1(reTvgLogo, currentExtInf)
				logo = jsTrim(logo)
				chName := nameVal
				if chName == "" {
					chName = "Unknown"
					if ci := strings.LastIndexByte(currentExtInf, ','); ci != -1 {
						chName = jsTrim(currentExtInf[ci+1:])
					}
				}
				tvgID := idVal
				if tvgID == "" {
					tvgID = "no-tvg-id-" + reNonAlnum.ReplaceAllString(chName, "")
				}
				uid := id + "_" + tvgID
				idAttr := `tvg-id="` + uid + `"`
				if hasID {
					loc := reTvgIDAttr.FindStringIndex(processed)
					processed = processed[:loc[0]] + idAttr + processed[loc[1]:]
				} else {
					end := strings.IndexByte(processed, ':') + 1
					processed = processed[:end] + " " + idAttr + processed[end:]
				}
				end := strings.Index(processed, idAttr) + len(idAttr)
				processed = processed[:end] + fmt.Sprintf(` vini-source="%s" vini-orig-logo="%s"`, name, strings.ReplaceAll(logo, `"`, "")) + processed[end:]
				merged.WriteString(processed + "\n" + line + "\n")
				liveIDs[uid] = true
				if _, ok := meta[uid]; !ok {
					metaOrder = append(metaOrder, uid)
				}
				meta[uid] = &channelMeta{ChannelKey: uid, TvgID: tvgID, ChannelName: chName, NormalizedName: normalizeChannelNameForLogo(chName), SourceURL: logo}
				currentExtInf = ""
			}
			source.Set("status", "Success")
			source.Set("statusMessage", fmt.Sprintf("Processed %d Live channels.", count))
			if staleReason != "" {
				source.Set("status", "Warning")
				source.Set("statusMessage", fmt.Sprintf("Download failed (%s). Using last downloaded copy: %d Live channels.", truncate(staleReason, 80), count))
			}
			log.Printf("[M3U] Source %q processed successfully from %s.", name, pathForLog)
			status(fmt.Sprintf(" -> Processed %d Live channels from %q.", count, name), "info")
			if typ == "xc" {
				status(fmt.Sprintf(" -> Triggering VOD content refresh for XC source %q...", name), "info")
				a.refreshVodContent(*source, settings, status)
			}
			return nil
		}()
		if err == errSkip {
			continue
		}
		if err != nil {
			msg := fmt.Sprintf("Failed to process source %q from %s: %v", name, JSString(source.Get("path")), err)
			log.Printf("[M3U] %s", msg)
			status("Error: "+msg, "error")
			source.Set("status", "Error")
			source.Set("statusMessage", fmt.Sprintf("Processing failed: %s...", truncate(err.Error(), 100)))
		}
		source.Set("lastUpdated", nowISO())
	}

	// --- EPG ---
	programs := map[string][]OM{}
	var programOrder []string
	var tzOffset any = 0.0
	if settings.Get("timezoneOffset") == "auto" {
		tzOffset = "auto"
	} else if f, ok := JSNumber(settings.Get("timezoneOffset")); ok {
		tzOffset = f
	}
	if len(activeEPG) == 0 {
		log.Println("[PROCESS] No active EPG sources found.")
		status("No active EPG sources found.", "info")
	}
	for _, source := range activeEPG {
		name, id, typ := JSString(source.Get("name")), JSString(source.Get("id")), JSString(source.Get("type"))
		log.Printf("[EPG] Processing source: %q (ID: %s, Type: %s, Path: %s)", name, id, typ, JSString(source.Get("path")))
		status(fmt.Sprintf("Processing EPG source: %q...", name), "info")
		isXcEpg := Truthy(source.Get("isXcEpg"))
		staleReason := ""
		err := func() error {
			var xmlData []byte
			epgFile := filepath.Join(a.cfg.SourcesDir, "epg_"+id+".xml")
			switch typ {
			case "file":
				data, err := os.ReadFile(JSString(source.Get("path")))
				if err != nil {
					status(fmt.Sprintf("Error: File not found for source %q. Skipping.", name), "error")
					source.Set("status", "Error")
					source.Set("statusMessage", "File not found.")
					return errSkip
				}
				xmlData = data
			case "url":
				status(" -> Fetching content from URL...", "info")
				p := JSString(source.Get("path"))
				data, err := fetchURL(p, nil)
				if err == nil && strings.HasSuffix(p, ".gz") {
					data, err = gunzip(data)
					if err == nil {
						status(" -> Successfully fetched and decompressed EPG content.", "info")
					}
				} else if err == nil {
					status(" -> Successfully fetched EPG content.", "info")
				}
				if err != nil {
					cached, cerr := os.ReadFile(epgFile)
					if cerr != nil {
						return err
					}
					data, staleReason = cached, err.Error()
					log.Printf("[EPG] Fetch failed for %q (%s). Using last downloaded copy.", name, staleReason)
					status(fmt.Sprintf(" -> Warning: download failed (%s). Using the last downloaded EPG.", staleReason), "error")
				} else if werr := os.WriteFile(epgFile, data, 0o644); werr != nil {
					log.Printf("[EPG] Error saving EPG file from URL for %q: %v", name, werr)
				}
				xmlData = data
			}
			programCount, added := 0, 0
			err := parseXMLTV(strings.NewReader(string(xmlData)), func(chID, icon string) {
				if icon != "" && strings.HasPrefix(icon, "http") {
					if _, ok := epgIcons[chID]; !ok {
						epgIcons[chID] = jsTrim(icon)
					}
				}
			}, func(p *epgProgramme) {
				if p.Channel == "" {
					return
				}
				programCount++
				start, stop := parseEpgTime(p.Start, tzOffset), parseEpgTime(p.Stop, tzOffset)
				title := "No Title"
				if p.hasTitle && p.Title != "" {
					title = p.Title
				}
				entry := Obj("start", isoTime(start), "stop", isoTime(stop), "title", jsTrim(title), "desc", jsTrim(p.Desc))
				for _, m3u := range activeM3U {
					uid := JSString(m3u.Get("id")) + "_" + p.Channel
					if !liveIDs[uid] {
						continue
					}
					if _, ok := programs[uid]; !ok {
						programOrder = append(programOrder, uid)
					}
					added++
					programs[uid] = append(programs[uid], entry)
				}
			})
			if err != nil {
				return err
			}
			if programCount == 0 {
				status(fmt.Sprintf("Warning: No programs found in %q.", name), "info")
			}
			if !isXcEpg {
				source.Set("status", "Success")
				source.Set("statusMessage", fmt.Sprintf("Processed %d programs, added %d to live guide.", programCount, added))
				if staleReason != "" {
					source.Set("status", "Warning")
					source.Set("statusMessage", fmt.Sprintf("Download failed (%s). Using last downloaded EPG: %d programs.", truncate(staleReason, 80), programCount))
				}
				log.Printf("[EPG] Source %q processed successfully from %s.", name, JSString(source.Get("path")))
			}
			status(fmt.Sprintf(" -> Processed %d programs, added %d to live guide from %q.", programCount, added, name), "info")
			return nil
		}()
		if err == errSkip {
			continue
		}
		if err != nil {
			msg := fmt.Sprintf("Failed to process source %q from %s: %v", name, JSString(source.Get("path")), err)
			log.Printf("[EPG] %s", msg)
			status("Error: "+msg, "error")
			if !isXcEpg {
				source.Set("status", "Error")
				source.Set("statusMessage", fmt.Sprintf("Processing failed: %s...", truncate(err.Error(), 100)))
			}
		}
		if !isXcEpg {
			source.Set("lastUpdated", nowISO())
		}
	}

	// --- logo store sync + live M3U ---
	mergedM3U := merged.String()
	for _, k := range metaOrder {
		if icon, ok := epgIcons[meta[k].TvgID]; ok && meta[k].TvgID != "" {
			meta[k].EpgIconURL = icon
		}
	}
	changed, err := a.syncLogoRowsFromChannels(settings, metaOrder, meta)
	if err == nil {
		a.applySmartLogoMatchesInDB()
		mergedM3U = a.rewriteLiveM3ULogosFromStore(&mergedM3U)
		log.Printf("[M3U] Merged LIVE CHANNELS content saved to %s.", a.cfg.LiveChannelsM3UPath)
		status("Successfully merged all live channels and linked stored logos.", "success")
		if settings.Get("storeLogosInternally") != false {
			go a.syncChannelLogos(false, userID, changed)
		}
	} else {
		log.Printf("[PROCESS] Error syncing logos or writing LIVE M3U file: %v", err)
		_ = os.WriteFile(a.cfg.LiveChannelsM3UPath, []byte(mergedM3U), 0o644)
		status("Error writing live channels file: "+err.Error(), "error")
	}

	epg := make(OM, 0, len(programOrder))
	for _, k := range programOrder {
		list := programs[k]
		sort.SliceStable(list, func(i, j int) bool {
			return JSString(list[i].Get("start")) < JSString(list[j].Get("start"))
		})
		items := make([]any, len(list))
		for i, p := range list {
			items[i] = p
		}
		epg = append(epg, KV{k, items})
	}
	if err := os.WriteFile(a.cfg.LiveEPGJSONPath, []byte(JSONStringify(epg)), 0o644); err != nil {
		log.Printf("[EPG] Error writing merged EPG JSON file: %v", err)
		status("Error writing merged EPG JSON file: "+err.Error(), "error")
	} else {
		log.Printf("[EPG] Merged EPG JSON content saved to %s.", a.cfg.LiveEPGJSONPath)
		status("Successfully merged all EPG data for live channels.", "success")
	}
	settings.Set("sourcesLastUpdated", nowISO())
	log.Printf("[PROCESS] Finished processing. New 'sourcesLastUpdated' timestamp: %s", JSString(settings.Get("sourcesLastUpdated")))
	status("All sources processed successfully!", "final_success")
	return settings
}

var errSkip = errors.New("skip")

// syncLogoRowsFromChannels upserts channel_logos rows for the merged live channels and prunes
// rows of removed channels (keeping rows of sources that failed this time).
func (a *App) syncLogoRowsFromChannels(settings OM, order []string, meta map[string]*channelMeta) (map[string]bool, error) {
	a.logoMu.Lock()
	a.recentFailedLogos = map[string]int64{}
	a.logoMu.Unlock()
	changed := map[string]bool{}
	rows, err := a.db.All("SELECT * FROM channel_logos")
	if err != nil {
		return changed, err
	}
	existing := map[string]OM{}
	for _, r := range rows {
		existing[JSString(r.Get("channel_key"))] = r
	}
	var failedPrefixes []string
	for _, s := range sourceList(settings, "m3uSources") {
		if Truthy(s.Get("isActive")) && s.Get("status") == "Error" && Truthy(s.Get("id")) {
			failedPrefixes = append(failedPrefixes, JSString(s.Get("id"))+"_")
		}
	}
	tx, err := a.db.Begin()
	if err != nil {
		return changed, err
	}
	defer func() { _ = tx.Rollback() }()
	for _, k := range order {
		m := meta[k]
		row, ok := existing[k]
		if !ok {
			if _, err := tx.Exec(`INSERT INTO channel_logos (channel_key, channel_id, tvg_id, normalized_name, channel_name, source_url, epg_icon_url) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				k, k, m.TvgID, m.NormalizedName, m.ChannelName, m.SourceURL, m.EpgIconURL); err != nil {
				return changed, err
			}
			if m.SourceURL != "" || m.EpgIconURL != "" {
				changed[k] = true
			}
			continue
		}
		oldSrc, oldEpg := strOrEmpty(row.Get("source_url")), strOrEmpty(row.Get("epg_icon_url"))
		src, epg := m.SourceURL, m.EpgIconURL
		if src == "" {
			src = oldSrc
		}
		if epg == "" {
			epg = oldEpg
		}
		if (m.SourceURL != "" && m.SourceURL != JSStringOrNil(row.Get("source_url"))) || (m.EpgIconURL != "" && m.EpgIconURL != JSStringOrNil(row.Get("epg_icon_url"))) {
			changed[k] = true
		}
		if _, err := tx.Exec(`UPDATE channel_logos SET tvg_id = ?, normalized_name = ?, channel_name = ?, source_url = ?, epg_icon_url = ? WHERE channel_key = ?`,
			m.TvgID, m.NormalizedName, m.ChannelName, src, epg, k); err != nil {
			return changed, err
		}
	}
	for _, r := range rows {
		k := JSString(r.Get("channel_key"))
		if _, ok := meta[k]; ok {
			continue
		}
		keep := false
		for _, p := range failedPrefixes {
			if strings.HasPrefix(k, p) {
				keep = true
			}
		}
		if !keep {
			if _, err := tx.Exec(`DELETE FROM channel_logos WHERE channel_key = ?`, k); err != nil {
				return changed, err
			}
		}
	}
	return changed, tx.Commit()
}

func strOrEmpty(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// JSStringOrNil returns the string value, or a sentinel that never equals a real string.
func JSStringOrNil(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return "\x00<nil>"
}
