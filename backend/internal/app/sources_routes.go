package app

import (
	"fmt"
	"io"
	"log"
	"mime"
	"os"
	"path/filepath"
	"strings"
)

// multipartBody parses a multipart/form-data request like multer.single(field): text fields
// become the body, the file is saved in dir as <field>-<ms><ext>. Returns "" when no file came.
func (c *Ctx) multipartBody(field, dir string) (string, bool) {
	ct, _, _ := mime.ParseMediaType(c.R.Header.Get("Content-Type"))
	if ct != "multipart/form-data" {
		return "", true
	}
	if err := c.R.ParseMultipartForm(32 << 20); err != nil {
		c.Send(400, "Bad Request")
		return "", false
	}
	body := OM{}
	for k, vs := range c.R.MultipartForm.Value {
		if len(vs) == 1 {
			body.Set(k, vs[0])
		} else {
			arr := make([]any, len(vs))
			for i, v := range vs {
				arr[i] = v
			}
			body.Set(k, arr)
		}
	}
	c.Body = body
	files := c.R.MultipartForm.File[field]
	if len(files) == 0 {
		return "", true
	}
	fh := files[0]
	_ = os.MkdirAll(dir, 0o755)
	dst := filepath.Join(dir, fmt.Sprintf("%s-%d%s", field, nowMs(), filepath.Ext(fh.Filename)))
	src, err := fh.Open()
	if err != nil {
		c.Send(500, "Internal Server Error")
		return "", false
	}
	defer src.Close()
	out, err := os.Create(dst)
	if err != nil {
		c.Send(500, "Internal Server Error")
		return "", false
	}
	_, err = io.Copy(out, src)
	out.Close()
	if err != nil {
		c.Send(500, "Internal Server Error")
		return "", false
	}
	return dst, true
}

// listRef gives an addressable view of settings[key] ([]any of OM).
type listRef struct {
	settings *OM
	key      string
}

func (l listRef) items() []any {
	v, _ := l.settings.Get(l.key).([]any)
	return v
}

func (l listRef) index(id any) int {
	for i, e := range l.items() {
		if o, ok := e.(OM); ok && o.Get("id") == id {
			return i
		}
	}
	return -1
}

func (l listRef) get(i int) OM { o, _ := l.items()[i].(OM); return o }

func (l listRef) put(i int, o OM) { l.items()[i] = o }

func (l listRef) push(o OM) { l.settings.Set(l.key, append(l.items(), o)) }

func (l listRef) remove(id any) bool {
	items := l.items()
	out := make([]any, 0, len(items))
	for _, e := range items {
		if o, ok := e.(OM); ok && o.Get("id") == id {
			continue
		}
		out = append(out, e)
	}
	l.settings.Set(l.key, out)
	return len(out) != len(items)
}

func parseIntOr0(v any) int64 {
	if n, ok := ParseIntJS(v); ok {
		return n
	}
	return 0
}

func parseJSONList(v any) (any, bool) {
	s := "[]"
	if Truthy(v) {
		s = JSString(v)
	}
	p, err := ParseJSON([]byte(s))
	if err != nil {
		return []any{}, false
	}
	return p, true
}

func xcEpgURL(xc any) (string, error) {
	v, err := ParseJSON([]byte(JSString(xc)))
	if err != nil {
		return "", err
	}
	o, _ := v.(OM)
	return fmt.Sprintf("%s/xmltv.php?username=%s&password=%s", JSString(getU(o, "server")), JSString(getU(o, "username")), JSString(getU(o, "password"))), nil
}

func removeIfExists(p string) error {
	if p == "" || !fileExists(p) {
		return nil
	}
	return os.Remove(p)
}

func (a *App) registerSourceRoutes() {
	a.Handle("POST", "/api/sources/fetch-groups", a.requireAuth, func(c *Ctx) bool {
		b := c.BodyMap()
		refreshQ, _ := c.Q("refresh")
		force := refreshQ == "true" || b.Get("refresh") == true
		typ, srcURL, xc, sourceID := getU(b, "type"), getU(b, "url"), getU(b, "xc"), getU(b, "sourceId")
		log.Printf("[API_GROUPS] Fetching groups for type: %s, SourceID: %s, Refresh: %v", JSString(typ), JSString(sourceID), force)
		fail := func(err error) bool {
			log.Printf("[API_GROUPS] Failed to fetch or parse M3U for groups: %v", err)
			return c.JSON(500, Obj("error", "Failed to fetch or process groups: "+err.Error()))
		}
		var src OM
		if Truthy(sourceID) {
			s := a.getSettings()
			for _, k := range []string{"m3uSources", "epgSources"} {
				if src == nil {
					src = findByID(mustArr(s.Get(k)), sourceID)
				}
			}
		}
		content, usedCache := "", false
		if !force && src != nil && Truthy(src.Get("cachedRawPath")) {
			if data, err := os.ReadFile(JSString(src.Get("cachedRawPath"))); err == nil {
				log.Printf("[API_GROUPS] Using cached raw file: %s", JSString(src.Get("cachedRawPath")))
				content, usedCache = string(data), true
			}
		}
		dbCats := func(q string, id any) ([]string, error) {
			rows, err := a.db.All(q, sqlArg(id))
			if err != nil {
				return nil, err
			}
			var out []string
			for _, r := range rows {
				if s, ok := r.Get("category_name").(string); ok {
					if t := jsTrim(s); t != "" {
						out = append(out, t)
					}
				}
			}
			return out, nil
		}
		const qMovies = `SELECT DISTINCT m.category_name FROM movies m JOIN provider_movie_relations r ON m.id = r.movie_id WHERE r.provider_id = ?`
		const qSeries = `SELECT DISTINCT s.category_name FROM series s JOIN provider_series_relations r ON s.id = r.series_id WHERE r.provider_id = ?`
		toList := func(list []string) []any {
			out := []any{}
			for _, s := range list {
				out = append(out, s)
			}
			return out
		}
		if typ == "xc" && Truthy(xc) {
			if !force && usedCache && src != nil && Truthy(src.Get("id")) {
				live := newOrderedSet()
				for _, line := range strings.Split(content, "\n") {
					if strings.HasPrefix(line, "#EXTINF:") {
						if m := reGroupTitleNonEmpty.FindStringSubmatch(line); m != nil {
							live.add(jsTrim(m[1]))
						}
					}
				}
				movies, err1 := dbCats(qMovies, src.Get("id"))
				series, err2 := dbCats(qSeries, src.Get("id"))
				if err1 == nil && err2 == nil {
					sortLocale(movies)
					sortLocale(series)
					liveList := live.list()
					sortLocale(liveList)
					if len(liveList) > 0 || len(movies) > 0 || len(series) > 0 {
						log.Printf("[API_GROUPS] Served XC categories from local cache + DB for %s (Live: %d, Movie: %d, Series: %d).", JSString(src.Get("id")), len(liveList), len(movies), len(series))
						return c.JSON(200, Obj("success", true, "groups", Obj("live", toList(liveList), "movie", toList(movies), "series", toList(series)), "usedCache", true))
					}
				}
			}
			var info OM
			if s, ok := xc.(string); ok {
				v, err := ParseJSON([]byte(s))
				if err != nil {
					return fail(fmt.Errorf("%s", jsonParseMessage(s, err)))
				}
				info, _ = v.(OM)
			} else {
				info, _ = xc.(OM)
			}
			if !Truthy(info.Get("server")) || !Truthy(info.Get("username")) || !Truthy(info.Get("password")) {
				return c.JSON(400, Obj("error", "XC source requires server, username, and password."))
			}
			log.Println("[API_GROUPS] Source is XC type. Using XtreamClient to fetch categorized categories.")
			client, err := newXtreamClient(JSString(info.Get("server")), JSString(info.Get("username")), JSString(info.Get("password")), activeUserAgent(a.getSettings()))
			if err != nil {
				return fail(err)
			}
			return c.JSON(200, Obj("success", true, "groups", client.categorizedCategories(), "usedCache", false))
		}
		if !usedCache {
			if force {
				log.Println("[API_GROUPS] Refresh forced. Fetching from original source.")
			} else {
				log.Println("[API_GROUPS] Cache not used/found. Fetching from original source.")
			}
			switch {
			case typ == "url" && Truthy(srcURL):
				data, err := fetchURL(JSString(srcURL), nil)
				if err != nil {
					return fail(err)
				}
				content = string(data)
			case typ == "file" && Truthy(srcURL):
				p := filepath.Join(a.cfg.SourcesDir, filepath.Base(JSString(srcURL)))
				if src != nil && Truthy(src.Get("path")) {
					p = JSString(src.Get("path"))
				}
				data, err := os.ReadFile(p)
				if err != nil {
					return c.JSON(400, Obj("error", "File source path not found or invalid."))
				}
				content = string(data)
			default:
				return c.JSON(400, Obj("error", "Valid source details (URL, XC, or File path) are required."))
			}
		}
		live, movie, series := newOrderedSet(), newOrderedSet(), newOrderedSet()
		if v, err := ParseJSON([]byte(content)); err == nil {
			log.Println("[API_GROUPS] Successfully parsed content as JSON. Scanning for group titles.")
			if list, ok := v.([]any); ok {
				for _, e := range list {
					if o, ok := e.(OM); ok {
						if s, ok := o.Get("category_name").(string); ok && jsTrim(s) != "" {
							live.add(jsTrim(s))
						}
					}
				}
			}
		} else {
			log.Println("[API_GROUPS] Content is not valid JSON, parsing M3U by channel type.")
			var group, ctype string
			have := false
			for _, raw := range strings.Split(content, "\n") {
				t := jsTrim(raw)
				if strings.HasPrefix(t, "#EXTINF:") {
					group, ctype, have = "", "", true
					if m := reGroupTitleNonEmpty.FindStringSubmatch(t); m != nil {
						group = jsTrim(m[1])
					}
					if m := reTvgTypeNonEmpty.FindStringSubmatch(t); m != nil {
						ctype = jsTrim(strings.ToLower(m[1]))
					}
				} else if strings.HasPrefix(t, "http") && have {
					if group != "" {
						switch {
						case strings.Contains(t, "/movie/") || ctype == "movie":
							movie.add(group)
						case strings.Contains(t, "/series/") || ctype == "series":
							series.add(group)
						default:
							live.add(group)
						}
					}
					have = false
				}
			}
		}
		if src != nil && Truthy(src.Get("id")) {
			if names, err := dbCats(qMovies, src.Get("id")); err == nil {
				for _, n := range names {
					movie.add(n)
					live.remove(n)
				}
				if names, err := dbCats(qSeries, src.Get("id")); err == nil {
					for _, n := range names {
						series.add(n)
						live.remove(n)
					}
				}
			}
		}
		l, m, s := live.list(), movie.list(), series.list()
		sortLocale(l)
		sortLocale(m)
		sortLocale(s)
		log.Printf("[API_GROUPS] Found %d unique groups (Live: %d, Movie: %d, Series: %d).", len(l)+len(m)+len(s), len(l), len(m), len(s))
		return c.JSON(200, Obj("success", true, "groups", Obj("live", toList(l), "movie", toList(m), "series", toList(s)), "usedCache", usedCache))
	})

	a.Handle("GET", "/api/sources-version", a.requireAuth, func(c *Ctx) bool {
		v := a.getSettings().Get("sourcesLastUpdated")
		if !Truthy(v) {
			v = nil
		}
		return c.JSON(200, Obj("sourcesLastUpdated", v))
	})

	a.Handle("POST", "/api/sources", a.requireAuth, func(c *Ctx) bool {
		file, ok := c.multipartBody("sourceFile", a.cfg.SourcesDir)
		if !ok {
			return false
		}
		b := c.BodyMap()
		sourceType, name, srcURL, isActive, id := getU(b, "sourceType"), getU(b, "name"), getU(b, "url"), getU(b, "isActive"), getU(b, "id")
		refreshHours, xc, selectedGroups, preDL := getU(b, "refreshHours"), getU(b, "xc"), getU(b, "selectedGroups"), getU(b, "preDownloadLogos")
		parsedPreDL := true
		if preDL != Undefined {
			parsedPreDL = preDL == "true" || preDL == true
		}
		action := "Adding"
		if Truthy(id) {
			action = "Updating"
		}
		log.Printf("[SOURCES_API] %s source. Type: %s, Name: %s", action, JSString(sourceType), JSString(name))
		if !Truthy(sourceType) || !Truthy(name) {
			_ = removeIfExists(file)
			log.Println("[SOURCES_API] Source type or name missing for source operation.")
			return c.JSON(400, Obj("error", "Source type and name are required."))
		}
		settings := a.getSettings()
		key := "epgSources"
		if sourceType == "m3u" {
			key = "m3uSources"
		}
		list := listRef{&settings, key}
		epgs := listRef{&settings, "epgSources"}
		hasURL := srcURL != Undefined && srcURL != nil
		if Truthy(id) {
			idx := list.index(id)
			if idx == -1 {
				_ = removeIfExists(file)
				log.Printf("[SOURCES_API] Source ID %s not found for update.", JSString(id))
				return c.JSON(404, Obj("error", "Source to update not found."))
			}
			s := list.get(idx)
			log.Printf("[SOURCES_API] Found existing source for update: %s", JSString(s.Get("name")))
			s.Set("name", name)
			s.Set("isActive", isActive == "true")
			if sourceType == "m3u" {
				if preDL != Undefined {
					s.Set("preDownloadLogos", parsedPreDL)
				} else {
					s.Set("preDownloadLogos", s.Get("preDownloadLogos") != false)
				}
			}
			s.Set("refreshHours", parseIntOr0(refreshHours))
			s.Set("lastUpdated", nowISO())
			if g, ok := parseJSONList(selectedGroups); ok {
				s.Set("selectedGroups", g)
			} else {
				log.Printf("[SOURCES_API] Could not parse selectedGroups for source %s, saving as empty array.", JSString(id))
				s.Set("selectedGroups", []any{})
			}
			oldPath := JSString(s.Get("path"))
			switch {
			case file != "":
				if s.Get("type") == "file" {
					_ = removeIfExists(oldPath)
				}
				ext := ".xml"
				if sourceType == "m3u" {
					ext = ".m3u"
				}
				np := filepath.Join(a.cfg.SourcesDir, fmt.Sprintf("%s_%s%s", JSString(sourceType), JSString(id), ext))
				if err := os.Rename(file, np); err != nil {
					log.Printf("[SOURCES_API] Error renaming updated source file: %v", err)
					return c.JSON(500, Obj("error", "Could not save updated file."))
				}
				s.Set("path", np)
				s.Set("type", "file")
				s.Delete("xc_data")
			case hasURL:
				if s.Get("type") == "file" {
					_ = removeIfExists(oldPath)
				}
				s.Set("path", srcURL)
				s.Set("type", "url")
				s.Delete("xc_data")
			case Truthy(xc):
				if s.Get("type") == "file" {
					_ = removeIfExists(oldPath)
				}
				s.Set("xc_data", xc)
				s.Set("type", "xc")
				s.Set("path", "Xtream Codes Source")
				if v, err := ParseJSON([]byte(JSString(xc))); err == nil {
					if o, ok := v.(OM); ok && Truthy(o.Get("server")) {
						s.Set("path", o.Get("server"))
					}
				}
			case s.Get("type") == "file" && (!Truthy(s.Get("path")) || !fileExists(JSString(s.Get("path")))):
				log.Printf("[SOURCES_API] Existing file source %s has no file and no new file/URL provided.", JSString(id))
				return c.JSON(400, Obj("error", "Existing file source requires a new file if original is missing."))
			}
			wasXc := s.Get("type") == "xc"
			isNowXc := xc != Undefined && xc != nil
			if wasXc && !isNowXc {
				if epgs.remove("epg_for_" + JSString(id)) {
					log.Printf("[SOURCES_API] Deleted managed EPG source epg_for_%s because parent source type changed from XC.", JSString(id))
				}
			}
			if isNowXc {
				epgID := "epg_for_" + JSString(id)
				if u, err := xcEpgURL(xc); err != nil {
					log.Printf("[SOURCES_API] Error processing XC data for EPG sync on update: %v", err)
				} else if ei := epgs.index(epgID); ei != -1 {
					log.Printf("[SOURCES_API] Found and updating managed EPG source %s.", epgID)
					e := epgs.get(ei)
					e.Set("name", JSString(name)+" (EPG)")
					e.Set("path", u)
					e.Set("refreshHours", parseIntOr0(refreshHours))
					epgs.put(ei, e)
				} else {
					log.Printf("[SOURCES_API] Creating new managed EPG source %s because parent source type changed to XC.", epgID)
					epgs.push(Obj("id", epgID, "name", JSString(name)+" (EPG)", "type", "url", "path", u, "isActive", true, "isXcEpg", true,
						"refreshHours", parseIntOr0(refreshHours), "lastUpdated", nowISO(), "status", "Pending", "statusMessage", "Managed by XC source. Process to load data."))
				}
			}
			cache := s.Get("cachedRawPath")
			newType := s.Get("type")
			switch {
			case file != "":
				newType = "file"
			case hasURL:
				newType = "url"
			case Truthy(xc):
				newType = "xc"
			}
			del := false
			if Truthy(cache) {
				switch {
				case newType == "file":
					log.Printf("[SOURCES_API_CACHE_CLEANUP] Source %s changed to 'file' type. Flagging cache for deletion.", JSString(id))
					del = true
				case newType == "url" && s.Get("path") != srcURL:
					del = true
				case newType == "xc" && s.Get("xc_data") != xc:
					del = true
				}
			}
			if del && fileExists(JSString(cache)) {
				_ = os.Remove(JSString(cache))
				log.Printf("[SOURCES_API_CACHE_CLEANUP] Deleted stale cached raw file during update: %s", JSString(cache))
				s.Delete("cachedRawPath")
			}
			list.put(idx, s)
			a.saveSettings(settings)
			log.Printf("[SOURCES_API] Source %s updated successfully.", JSString(id))
			return c.JSON(200, Obj("success", true, "message", "Source updated successfully.", "settings", a.getSettings()))
		}

		groups, ok := parseJSONList(selectedGroups)
		if !ok {
			log.Println("[SOURCES_API] Could not parse selectedGroups for new source, saving as empty array.")
		}
		newID := fmt.Sprintf("src-%d", nowMs())
		var ns OM
		if Truthy(xc) {
			v, err := ParseJSON([]byte(JSString(xc)))
			if err != nil {
				log.Printf("Failed to parse XC JSON data: %v", err)
				return c.JSON(400, Obj("error", "Invalid XC data format."))
			}
			o, _ := v.(OM)
			p := any("Xtream Codes Source")
			if Truthy(o.Get("server")) {
				p = o.Get("server")
			}
			ns = Obj("id", newID, "name", name, "type", "xc", "path", p, "xc_data", xc, "isActive", isActive == "true", "preDownloadLogos", parsedPreDL,
				"refreshHours", parseIntOr0(refreshHours), "lastUpdated", nowISO(), "status", "Pending", "statusMessage", "Source added. Process to load data.", "selectedGroups", groups)
		} else {
			typ, p := "url", srcURL
			if file != "" {
				typ, p = "file", file
			}
			ns = Obj("id", newID, "name", name, "type", typ, "path", p, "isActive", isActive == "true")
			if sourceType == "m3u" {
				ns.Set("preDownloadLogos", parsedPreDL)
			}
			ns = append(ns, Obj("refreshHours", parseIntOr0(refreshHours), "lastUpdated", nowISO(), "status", "Pending", "statusMessage", "Source added. Process to load data.", "selectedGroups", groups)...)
		}
		if ns.Get("type") == "url" && !Truthy(ns.Get("path")) {
			log.Println("[SOURCES_API] New URL source failed: URL is required.")
			return c.JSON(400, Obj("error", "URL is required for URL-type source."))
		}
		if file != "" {
			ext := ".xml"
			if sourceType == "m3u" {
				ext = ".m3u"
			}
			np := filepath.Join(a.cfg.SourcesDir, fmt.Sprintf("%s_%s%s", JSString(sourceType), newID, ext))
			if err := os.Rename(file, np); err != nil {
				log.Printf("[SOURCES_API] Error renaming new source file: %v", err)
				return c.JSON(500, Obj("error", "Could not save uploaded file."))
			}
			ns.Set("path", np)
			log.Printf("[SOURCES_API] Renamed uploaded file for new source to: %s", np)
		}
		list.push(ns)
		if ns.Get("type") == "xc" {
			if u, err := xcEpgURL(xc); err == nil {
				epgs.push(Obj("id", "epg_for_"+newID, "name", JSString(name)+" (EPG)", "type", "url", "path", u, "isActive", true, "isXcEpg", true,
					"refreshHours", ns.Get("refreshHours"), "lastUpdated", nowISO(), "status", "Pending", "statusMessage", "Managed by XC source. Process to load data."))
				log.Printf("[SOURCES_API] Automatically added managed EPG source for XC source %q.", JSString(name))
			}
		}
		a.saveSettings(settings)
		log.Printf("[SOURCES_API] New source %q added successfully (ID: %s).", JSString(name), newID)
		return c.JSON(200, Obj("success", true, "message", "Source added successfully.", "settings", a.getSettings()))
	})

	a.Handle("PUT", "/api/sources/:sourceType/:id", a.requireAuth, func(c *Ctx) bool {
		st, id := c.Params["sourceType"], c.Params["id"]
		b := c.BodyMap()
		log.Printf("[SOURCES_API] Partial update source ID: %s, Type: %s, isActive: %s", id, st, JSString(getU(b, "isActive")))
		settings := a.getSettings()
		key := "epgSources"
		if st == "m3u" {
			key = "m3uSources"
		}
		list := listRef{&settings, key}
		idx := list.index(id)
		if idx == -1 {
			return c.JSON(404, Obj("error", "Source not found."))
		}
		s := list.get(idx)
		if v := b.Get("name"); v != nil {
			s.Set("name", v)
		}
		if v := b.Get("isActive"); v != nil {
			s.Set("isActive", v)
		}
		if s.Get("type") == "url" && b.Has("path") {
			s.Set("path", b.Get("path"))
		}
		s.Set("lastUpdated", nowISO())
		list.put(idx, s)
		a.saveSettings(settings)
		log.Printf("[SOURCES_API] Source %s partially updated.", id)
		return c.JSON(200, Obj("success", true, "message", "Source updated.", "settings", a.getSettings()))
	})

	a.Handle("DELETE", "/api/sources/:sourceType/:id", a.requireAuth, func(c *Ctx) bool {
		st, id := c.Params["sourceType"], c.Params["id"]
		log.Printf("[SOURCES_API] Deleting source ID: %s, Type: %s", id, st)
		settings := a.getSettings()
		key := "epgSources"
		if st == "m3u" {
			key = "m3uSources"
		}
		list := listRef{&settings, key}
		var src OM
		if i := list.index(id); i != -1 {
			src = list.get(i)
		}
		if src != nil && src.Get("type") == "file" {
			if err := removeIfExists(JSString(src.Get("path"))); err == nil && fileExists(JSString(src.Get("path"))) == false {
				log.Printf("[SOURCES_API] Deleted associated file: %s", JSString(src.Get("path")))
			}
		}
		if src != nil && Truthy(src.Get("cachedRawPath")) {
			_ = removeIfExists(JSString(src.Get("cachedRawPath")))
		}
		if !list.remove(id) {
			log.Printf("[SOURCES_API] Source ID %s not found for deletion.", id)
			return c.JSON(404, Obj("error", "Source not found."))
		}
		if st == "m3u" && src != nil && src.Get("type") == "xc" {
			if (listRef{&settings, "epgSources"}).remove("epg_for_" + id) {
				log.Printf("[SOURCES_API] Automatically deleted managed EPG source epg_for_%s as its parent XC source was deleted.", id)
			}
		}
		a.saveSettings(settings)
		log.Printf("[SOURCES_API] Source %s deleted successfully from settings.", id)
		if st == "m3u" {
			if _, _, err := a.db.Run(`DELETE FROM channel_logos WHERE channel_key LIKE ?`, id+"_%"); err != nil {
				log.Printf("[SOURCES_API] Warning cleaning up channel_logos for source %s: %v", id, err)
			}
		}
		if st == "m3u" && src != nil && src.Get("type") == "xc" {
			log.Printf("[SOURCES_API] Deleting VOD relations for provider: %s", id)
			err := func() error {
				tx, err := a.db.Begin()
				if err != nil {
					return err
				}
				defer func() { _ = tx.Rollback() }()
				for _, q := range []string{
					`DELETE FROM provider_movie_relations WHERE provider_id = ?`,
					`DELETE FROM provider_series_relations WHERE provider_id = ?`,
					`DELETE FROM provider_episode_relations WHERE provider_id = ?`,
				} {
					if _, _, err := tx.Run(q, id); err != nil {
						return err
					}
				}
				for _, q := range []string{
					`DELETE FROM movies WHERE id NOT IN (SELECT DISTINCT movie_id FROM provider_movie_relations)`,
					`DELETE FROM series WHERE id NOT IN (SELECT DISTINCT series_id FROM provider_series_relations)`,
					`DELETE FROM episodes WHERE id NOT IN (SELECT DISTINCT episode_id FROM provider_episode_relations)`,
				} {
					if _, _, err := tx.Run(q); err != nil {
						return err
					}
				}
				return tx.Commit()
			}()
			if err != nil {
				log.Printf("[SOURCES_API] Error cleaning up VOD data for provider %s: %v", id, err)
			} else {
				log.Printf("[SOURCES_API] Successfully cleaned up VOD data for provider: %s", id)
			}
		}
		return c.JSON(200, Obj("success", true, "message", "Source deleted.", "settings", a.getSettings()))
	})

	a.Handle("POST", "/api/process-sources", a.requireAuth, func(c *Ctx) bool {
		log.Println("[API] Received request to /api/process-sources (manual trigger).")
		settings := a.processAndMergeSources(c.Session.Get("userId"))
		if err := a.writeSettingsFile(settings); err != nil {
			log.Printf("[API] Error during manual source processing: %v", err)
			a.sendProcessingStatus(c.Session.Get("userId"), "A critical error occurred: "+err.Error(), "error")
			return c.JSON(500, Obj("error", "Failed to process sources. Check server logs."))
		}
		log.Println("[API] Source processing completed and settings saved (manual trigger).")
		a.notifyClientsSourcesUpdated("manual")
		return c.JSON(200, Obj("success", true, "message", "Sources merged successfully."))
	})

	a.Handle("POST", "/api/validate-url", a.requireAuth, func(c *Ctx) bool {
		u := getU(c.BodyMap(), "url")
		if !Truthy(u) {
			return c.JSON(400, Obj("error", "URL is required."))
		}
		log.Printf("[VALIDATE_URL] Testing URL: %s", JSString(u))
		if _, err := fetchURL(JSString(u), nil); err != nil {
			return c.JSON(400, Obj("success", false, "error", "URL is not reachable. Error: "+err.Error()))
		}
		return c.JSON(200, Obj("success", true, "message", "URL is reachable and returned a successful response."))
	})
}

var (
	reGroupTitleNonEmpty = regexpMust(`group-title="([^"]+)"`)
	reTvgTypeNonEmpty    = regexpMust(`tvg-type="([^"]+)"`)
)

// orderedSet is a JavaScript Set of strings.
type orderedSet struct {
	order []string
	has   map[string]bool
}

func newOrderedSet() *orderedSet { return &orderedSet{has: map[string]bool{}} }

func (s *orderedSet) add(v string) {
	if !s.has[v] {
		s.has[v] = true
		s.order = append(s.order, v)
	}
}

func (s *orderedSet) remove(v string) {
	if s.has[v] {
		delete(s.has, v)
		for i, x := range s.order {
			if x == v {
				s.order = append(s.order[:i], s.order[i+1:]...)
				break
			}
		}
	}
}

func (s *orderedSet) list() []string { return append([]string(nil), s.order...) }

// jsonParseMessage approximates V8's JSON.parse error text.
func jsonParseMessage(src string, err error) string {
	return fmt.Sprintf("Unexpected token in JSON: %v", err)
}
