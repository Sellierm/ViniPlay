package app

import (
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var reYear = regexp.MustCompile(`\b(19\d\d|20\d\d)\b`)

func yearFromName(name string) any {
	if m := reYear.FindStringSubmatch(name); m != nil {
		y, _ := strconv.Atoi(m[1])
		return int64(y)
	}
	return nil
}

// jsDateYear mirrors new Date(s).getFullYear() for the formats providers send (YYYY-MM-DD...).
func jsDateYear(v any) (int, bool) {
	s := strings.TrimSpace(JSString(v))
	for _, layout := range []string{"2006-01-02", "2006-01-02 15:04:05", time.RFC3339, "2006-01-02T15:04:05", "2006"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t.Year(), true
		}
	}
	if len(s) >= 4 {
		if y, err := strconv.Atoi(s[:4]); err == nil && len(s) >= 10 && s[4] == '-' {
			return y, true
		}
	}
	return 0, false
}

func firstTruthy(o OM, keys ...string) any {
	for _, k := range keys {
		if v := o.Get(k); Truthy(v) {
			return v
		}
	}
	return nil
}

func (a *App) vodYear(item OM, cleanName string) any {
	if Truthy(item.Get("releaseDate")) {
		if y, ok := jsDateYear(item.Get("releaseDate")); ok && y > 1800 && y < 2100 {
			return int64(y)
		}
	}
	return yearFromName(cleanName)
}

// refreshVodContent mirrors vodProcessor.refreshVodContent for an XC provider.
func (a *App) refreshVodContent(provider OM, settings OM, status func(string, string)) {
	name := JSString(provider.Get("name"))
	log.Printf("[VOD Processor] Starting VOD refresh for: %s", name)
	scanStart := nowISO()
	server, user, pass, _, err := xcCredentials(provider)
	if err == nil && (server == "" || user == "" || pass == "") {
		err = fmt.Errorf("Missing server, username, or password within xc_data.")
	}
	if err != nil {
		log.Printf("[VOD Processor] Failed to parse XC credentials for provider %s: %v", name, err)
		status("Failed to parse XC credentials for "+name, "error")
		return
	}
	client, err := newXtreamClient(server, user, pass, activeUserAgent(settings))
	if err != nil {
		log.Printf("[VOD Processor] %v", err)
		status(fmt.Sprintf("Movie processing FAILED for %s: %v", name, err), "error")
		return
	}
	providerID := JSString(provider.Get("id"))
	selected := stringList(provider.Get("selectedGroups"))
	selectedSet := map[string]bool{}
	for _, g := range selected {
		selectedSet[g] = true
	}
	filtered := func(cat string) bool { return len(selected) > 0 && !selectedSet[cat] }

	// Categories (VOD then series, keyed by category_id; numeric keys first like a JS object).
	categoryMap := map[string]string{}
	status(fmt.Sprintf("Fetching VOD and Series categories for %s...", name), "info")
	all := OM{}
	for _, action := range []string{"get_vod_categories", "get_series_categories"} {
		data, err := client.request(action)
		if err != nil {
			log.Printf("[VOD Processor] Could not fetch categories (%s) for %s: %v", action, name, err)
			continue
		}
		if list, ok := data.([]any); ok {
			for _, c := range list {
				if co, ok := c.(OM); ok && Truthy(co.Get("category_id")) {
					all.Set(JSString(co.Get("category_id")), co)
				}
			}
		}
	}
	if len(all) > 0 {
		log.Printf("[VOD Processor] Fetched %d combined VOD/Series categories from provider.", len(all))
		status(fmt.Sprintf("Processing %d VOD/Series categories...", len(all)), "info")
		if tx, err := a.db.Begin(); err == nil {
			ok := true
			for _, kv := range jsObjectOrder(all) {
				co := kv.V.(OM)
				if Truthy(co.Get("category_id")) && Truthy(co.Get("category_name")) {
					if _, _, err := tx.Run(`INSERT OR IGNORE INTO vod_categories (category_id, category_name) VALUES (?, ?)`, sqlArg(co.Get("category_id")), sqlArg(co.Get("category_name"))); err != nil {
						log.Printf("[VOD Processor] Category processing warning for %s: %v. Proceeding with default categories.", name, err)
						ok = false
						break
					}
					categoryMap[JSString(co.Get("category_id"))] = JSString(co.Get("category_name"))
				}
			}
			if ok {
				_ = tx.Commit()
			} else {
				_ = tx.Rollback()
			}
		}
	}

	type kind struct {
		label, plural, idKey, table, relTable, prefix, defCat string
	}
	process := func(k kind, items []any) error {
		tx, err := a.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		existing, err := tx.All(fmt.Sprintf("SELECT id, provider_unique_id FROM %s WHERE provider_unique_id IS NOT NULL", k.table))
		if err != nil {
			return err
		}
		ids := map[string]int64{}
		for _, r := range existing {
			ids[JSString(r.Get("provider_unique_id"))] = Int64(r.Get("id"))
		}
		processed, skipped := 0, 0
		for _, it := range items {
			item, _ := it.(OM)
			if item == nil || !Truthy(item.Get(k.idKey)) {
				continue
			}
			extID := item.Get(k.idKey)
			raw := ""
			if v := firstTruthy(item, "name", "title"); v != nil {
				raw = jsTrim(JSString(v))
			}
			clean := raw
			if clean == "" {
				clean = fmt.Sprintf("%s %s", k.label, JSString(extID))
			}
			uid := fmt.Sprintf("%s_%s_%s", k.prefix, providerID, JSString(extID))
			year := a.vodYear(item, clean)
			cat, ok := categoryMap[JSString(item.Get("category_id"))]
			if !ok || cat == "" {
				cat = k.defCat
			}
			if filtered(cat) {
				continue
			}
			plot := firstTruthy(item, "plot", "description")
			var logo any
			if k.table == "movies" {
				logo = firstTruthy(item, "stream_icon", "cover", "cover_big", "movie_image")
			} else {
				logo = firstTruthy(item, "cover", "logo", "cover_big")
			}
			id, found := ids[uid]
			var e error
			if found {
				_, _, e = tx.Run(fmt.Sprintf("UPDATE %s SET name = ?, year = ?, description = ?, logo = ?, category_name = ? WHERE id = ?", k.table), clean, year, sqlArg(plot), sqlArg(logo), cat, id)
			} else {
				id, _, e = tx.Run(fmt.Sprintf("INSERT INTO %s (name, year, description, logo, category_name, provider_unique_id) VALUES (?, ?, ?, ?, ?, ?)", k.table), clean, year, sqlArg(plot), sqlArg(logo), cat, uid)
				if e == nil {
					ids[uid] = id
				}
			}
			if e == nil {
				if k.table == "movies" {
					ext := "mp4"
					if v := item.Get("container_extension"); Truthy(v) {
						ext = strings.TrimPrefix(JSString(v), ".")
					}
					_, _, e = tx.Run(`INSERT OR REPLACE INTO provider_movie_relations (provider_id, movie_id, stream_id, container_extension, last_seen) VALUES (?, ?, ?, ?, ?)`, providerID, id, sqlArg(extID), ext, scanStart)
				} else {
					_, _, e = tx.Run(`INSERT OR REPLACE INTO provider_series_relations (provider_id, series_id, external_series_id, last_seen) VALUES (?, ?, ?, ?)`, providerID, id, sqlArg(extID), scanStart)
				}
			}
			if e != nil {
				skipped++
				if skipped <= 10 {
					log.Printf("[VOD Processor] Skipping malformed %s (%s: %s): %v", strings.ToLower(k.label), k.idKey, JSString(extID), e)
				}
				continue
			}
			processed++
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if skipped > 0 {
			log.Printf("[VOD Processor] Finished processing %s: %d processed, %d skipped due to errors.", k.plural, processed, skipped)
		}
		return nil
	}

	success := map[string]bool{}
	for _, k := range []kind{
		{"Movie", "movies", "stream_id", "movies", "provider_movie_relations", "movie", "VOD"},
		{"Series", "series", "series_id", "series", "provider_series_relations", "series", "Series"},
	} {
		action := "get_vod_streams"
		if k.table == "series" {
			action = "get_series"
		}
		status(fmt.Sprintf("Fetching %s for %s...", k.plural, name), "info")
		data, err := client.request(action)
		if err == nil {
			if list, ok := data.([]any); ok {
				log.Printf("[VOD Processor] Fetched %d %s from provider.", len(list), k.plural)
				status(fmt.Sprintf("Processing %d %s...", len(list), k.plural), "info")
				err = process(k, list)
				if err == nil {
					success[k.table] = true
				}
			} else {
				log.Printf("[VOD Processor] No %s returned or invalid format for %s.", k.plural, name)
			}
		}
		if err != nil {
			log.Printf("[VOD Processor] %s processing FAILED for %s: %v", k.label, name, err)
			status(fmt.Sprintf("%s processing FAILED for %s: %v", k.label, name, err), "error")
		}
	}

	status(fmt.Sprintf("Cleaning up old VOD entries for %s...", name), "info")
	if err := func() error {
		tx, err := a.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if success["movies"] {
			if _, n, err := tx.Run("DELETE FROM provider_movie_relations WHERE provider_id = ? AND last_seen < ?", providerID, scanStart); err != nil {
				return err
			} else if n > 0 {
				log.Printf("[VOD Processor] Removed %d stale movie relations.", n)
			}
		} else {
			log.Printf("[VOD Processor] Preserving existing movie relations for %s because movie sync was incomplete or failed.", name)
		}
		if success["series"] {
			if _, n, err := tx.Run("DELETE FROM provider_series_relations WHERE provider_id = ? AND last_seen < ?", providerID, scanStart); err != nil {
				return err
			} else if n > 0 {
				log.Printf("[VOD Processor] Removed %d stale series relations.", n)
			}
			if _, n, err := tx.Run(`DELETE FROM provider_episode_relations WHERE provider_id = ? AND episode_id IN (SELECT id FROM episodes WHERE series_id NOT IN (SELECT series_id FROM provider_series_relations WHERE provider_id = ?))`, providerID, providerID); err != nil {
				return err
			} else if n > 0 {
				log.Printf("[VOD Processor] Removed %d stale episode relations.", n)
			}
		} else {
			log.Printf("[VOD Processor] Preserving existing series relations for %s because series sync was incomplete or failed.", name)
		}
		for _, q := range []string{
			`DELETE FROM movies WHERE id NOT IN (SELECT DISTINCT movie_id FROM provider_movie_relations)`,
			`DELETE FROM series WHERE id NOT IN (SELECT DISTINCT series_id FROM provider_series_relations)`,
			`DELETE FROM episodes WHERE series_id NOT IN (SELECT DISTINCT id FROM series)`,
		} {
			if _, _, err := tx.Run(q); err != nil {
				return err
			}
		}
		return tx.Commit()
	}(); err != nil {
		log.Printf("[VOD Processor] Cleanup FAILED for %s: %v", name, err)
		status(fmt.Sprintf("Cleanup FAILED for %s: %v", name, err), "error")
	}
	status(fmt.Sprintf("VOD refresh successful for %s.", name), "success")
}

// jsObjectOrder returns an object's entries in JavaScript property order
// (canonical array indices ascending first, then insertion order).
func jsObjectOrder(o OM) []KV {
	var idx, rest []KV
	for _, kv := range o {
		if n, err := strconv.ParseUint(kv.K, 10, 32); err == nil && strconv.FormatUint(n, 10) == kv.K && n < 4294967295 {
			idx = append(idx, kv)
		} else {
			rest = append(rest, kv)
		}
	}
	sortKV(idx)
	return append(idx, rest...)
}

func sortKV(list []KV) {
	for i := 1; i < len(list); i++ {
		for j := i; j > 0; j-- {
			a, _ := strconv.ParseUint(list[j-1].K, 10, 64)
			b, _ := strconv.ParseUint(list[j].K, 10, 64)
			if a <= b {
				break
			}
			list[j-1], list[j] = list[j], list[j-1]
		}
	}
}

var reM3UAttr = regexp.MustCompile(`([a-zA-Z0-9_-]+)="([^"]*)"`)
var reM3UName = regexp.MustCompile(`,(.*)$`)
var reSpaces = regexp.MustCompile(`\s+`)

// processM3UVod mirrors vodProcessor.processM3uVod: movies/series entries of a plain M3U.
func (a *App) processM3UVod(content string, provider OM, status func(string, string)) {
	scanStart := nowISO()
	providerID := JSString(provider.Get("id"))
	name := JSString(provider.Get("name"))
	selected := stringList(provider.Get("selectedGroups"))
	selectedSet := map[string]bool{}
	for _, g := range selected {
		selectedSet[g] = true
	}
	type entry struct {
		name  string
		attrs map[string]string
		url   string
	}
	var movies, series []entry
	var cur *entry
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "#EXTINF:") {
			cur = &entry{attrs: map[string]string{}}
			for _, m := range reM3UAttr.FindAllStringSubmatch(line, -1) {
				cur.attrs[m[1]] = m[2]
			}
			// /,(.*)$/ : "." does not match line terminators, so take the text after the
			// first comma of the last line segment.
			seg := line
			if i := strings.LastIndexAny(seg, "\r  "); i >= 0 {
				seg = seg[i+1:]
			}
			if m := reM3UName.FindStringSubmatch(seg); m != nil {
				cur.name = jsTrim(m[1])
			} else {
				cur.name = "Untitled"
			}
		} else if strings.HasPrefix(jsTrim(line), "http") && cur != nil {
			u := jsTrim(line)
			cur.url = u
			if strings.Contains(u, "/movie/") || cur.attrs["tvg-type"] == "movie" {
				movies = append(movies, *cur)
			} else if strings.Contains(u, "/series/") || cur.attrs["tvg-type"] == "series" {
				series = append(series, *cur)
			}
			cur = nil
		}
	}
	status(fmt.Sprintf("Processing %d movies and %d series from %s...", len(movies), len(series), name), "info")
	err := func() error {
		tx, err := a.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		streamIDOf := func(u, def string) string {
			s := u[strings.LastIndexByte(u, '/')+1:]
			s = strings.SplitN(s, ".", 2)[0]
			if s == "" {
				return def
			}
			return s
		}
		for _, group := range []struct {
			list   []entry
			table  string
			defCat string
		}{{movies, "movies", "VOD"}, {series, "series", "Series"}} {
			if len(group.list) == 0 {
				continue
			}
			existing, err := tx.All(fmt.Sprintf("SELECT id, provider_unique_id FROM %s WHERE provider_unique_id IS NOT NULL", group.table))
			if err != nil {
				return err
			}
			ids := map[string]int64{}
			for _, r := range existing {
				ids[JSString(r.Get("provider_unique_id"))] = Int64(r.Get("id"))
			}
			for _, e := range group.list {
				var uid, clean, extID string
				if group.table == "movies" {
					extID = streamIDOf(e.url, "stream")
					uid = fmt.Sprintf("movie_%s_%s", providerID, extID)
					clean = jsTrim(e.name)
					if clean == "" {
						clean = "Movie " + extID
					}
				} else {
					sid := streamIDOf(e.url, "series")
					clean = jsTrim(e.name)
					if clean == "" {
						clean = "Series " + sid
					}
					extID = strings.ToLower(reSpaces.ReplaceAllString(clean, "_"))
					if extID == "" {
						extID = sid
					}
					uid = fmt.Sprintf("series_%s_%s", providerID, extID)
				}
				var logo any
				if v := e.attrs["tvg-logo"]; v != "" {
					logo = v
				}
				cat := e.attrs["group-title"]
				if cat == "" {
					cat = group.defCat
				}
				if len(selected) > 0 && !selectedSet[cat] {
					continue
				}
				id, ok := ids[uid]
				var e2 error
				if !ok {
					id, _, e2 = tx.Run(fmt.Sprintf("INSERT OR IGNORE INTO %s (name, year, logo, category_name, provider_unique_id) VALUES (?, ?, ?, ?, ?)", group.table), clean, yearFromName(clean), logo, cat, uid)
					if e2 == nil {
						ids[uid] = id
					}
				}
				if e2 == nil {
					if group.table == "movies" {
						parts := strings.Split(e.url, ".")
						ext := parts[len(parts)-1]
						if ext == "" {
							ext = "mp4"
						}
						_, _, e2 = tx.Run(`INSERT OR REPLACE INTO provider_movie_relations (provider_id, movie_id, stream_id, container_extension, last_seen) VALUES (?, ?, ?, ?, ?)`, providerID, id, extID, ext, scanStart)
					} else {
						_, _, e2 = tx.Run(`INSERT OR REPLACE INTO provider_series_relations (provider_id, series_id, external_series_id, last_seen) VALUES (?, ?, ?, ?)`, providerID, id, extID, scanStart)
					}
				}
				if e2 != nil {
					log.Printf("[VOD Processor M3U] Skipping malformed %s: %v", strings.TrimSuffix(group.table, "s"), e2)
				}
			}
		}
		return tx.Commit()
	}()
	if err != nil {
		log.Printf("[VOD Processor M3U] Processing FAILED for %s: %v", name, err)
		status(fmt.Sprintf("M3U VOD processing FAILED for %s: %v", name, err), "error")
		return
	}
	status(fmt.Sprintf("Successfully processed VOD content from %s.", name), "success")
}
