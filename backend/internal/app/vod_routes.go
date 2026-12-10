package app

import (
	"context"
	"fmt"
	"log"
	"math"
	"net/url"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

// or returns the first truthy value, else nil (JS a || b || null).
// or mirrors JavaScript's a || b || c: the first truthy value, else the last one.
func or(vals ...any) any {
	for _, v := range vals {
		if Truthy(v) {
			return v
		}
	}
	if len(vals) == 0 {
		return nil
	}
	return vals[len(vals)-1]
}

type xcProvider struct {
	baseURL, username, password string
	selected                    map[string]bool
}

// xcProviders maps the active XC sources (optionally filtered by keep) to their credentials.
func xcProviders(settings OM, keep func(OM) bool) (map[string]*xcProvider, []string) {
	out := map[string]*xcProvider{}
	var ids []string
	for _, p := range sourceList(settings, "m3uSources") {
		if !Truthy(p.Get("isActive")) || p.Get("type") != "xc" || (keep != nil && !keep(p)) {
			continue
		}
		v, err := ParseJSON([]byte(JSString(p.Get("xc_data"))))
		info, _ := v.(OM)
		if err != nil || info == nil {
			log.Printf("[API_VOD] Skipping provider %s, invalid XC data: %v", JSString(p.Get("name")), err)
			continue
		}
		u, err := url.Parse(JSString(info.Get("server")))
		if err != nil || u.Scheme == "" || u.Host == "" {
			log.Printf("[API_VOD] Skipping provider %s, invalid XC data: Invalid URL", JSString(p.Get("name")))
			continue
		}
		sel := map[string]bool{}
		for _, g := range stringList(p.Get("selectedGroups")) {
			sel[g] = true
		}
		id := JSString(p.Get("id"))
		if _, dup := out[id]; !dup {
			ids = append(ids, id)
		}
		out[id] = &xcProvider{baseURL: u.Scheme + "://" + u.Host, username: JSString(getU(info, "username")), password: JSString(getU(info, "password")), selected: sel}
	}
	return out, ids
}

func anyIncludes(list any, v any) bool {
	arr, _ := list.([]any)
	for _, x := range arr {
		if x == v {
			return true
		}
	}
	return false
}

// vodGroupAllowed applies allowed_sources movie/series group rules.
func vodGroupAllowed(perms OM, allKey, groupsKey string, category any) bool {
	if perms == nil || !Truthy(perms.Get("allowed")) {
		return true
	}
	if perms.Has(allKey) && perms.Get(allKey) != Undefined {
		if !Truthy(perms.Get(allKey)) {
			return anyIncludes(perms.Get(groupsKey), category)
		}
		return true
	}
	groups, _ := perms.Get("groups").([]any)
	return len(groups) == 0 || anyIncludes(groups, category)
}

var (
	vodDurMu    sync.Mutex
	vodDurCache = OM{}
)

func streamDurationSeconds(streamURL, ua string) any {
	if !isValidHttpStreamURL(streamURL) {
		return nil
	}
	vodDurMu.Lock()
	if v := vodDurCache.Get(streamURL); v != nil {
		vodDurMu.Unlock()
		return v
	}
	vodDurMu.Unlock()
	var args []string
	if clean := strings.NewReplacer("\r", "", "\n", "", "\x00", "").Replace(ua); clean != "" {
		args = append(args, "-user_agent", clean)
	}
	args = append(args, "-v", "error", "-show_entries", "format=duration", "-of", "default=noprint_wrappers=1:nokey=1", "-i", streamURL)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ffprobe", args...).Output()
	if err != nil || len(out) == 0 {
		return nil
	}
	d, ok := parseFloatJS(strings.TrimSpace(string(out)))
	if !ok || !(d > 0) {
		return nil
	}
	r := int64(math.Floor(d + 0.5))
	vodDurMu.Lock()
	vodDurCache.Set(streamURL, r)
	if len(vodDurCache) > 1000 {
		vodDurCache = vodDurCache[1:]
	}
	vodDurMu.Unlock()
	return r
}

// userAllowedSources returns parsed users.allowed_sources (nil when unset).
func (a *App) userAllowedSources(userID any) (OM, error) {
	user, err := a.db.Get("SELECT allowed_sources FROM users WHERE id = ?", sqlArg(userID))
	if err != nil || user == nil || !Truthy(user.Get("allowed_sources")) {
		return nil, err
	}
	v, err := ParseJSON([]byte(JSString(user.Get("allowed_sources"))))
	if err != nil {
		return nil, err
	}
	o, _ := v.(OM)
	if o == nil {
		o = OM{}
	}
	return o, nil
}

func (a *App) vodPermitted(c *Ctx, providerID any, label string) bool {
	allowed, err := a.userAllowedSources(c.Session.Get("userId"))
	if err != nil {
		log.Printf("[%s] Error checking permissions: %v", label, err)
		return true
	}
	if allowed == nil {
		return true
	}
	perms, _ := allowed.Get(JSString(providerID)).(OM)
	if allowed.Has(JSString(providerID)) && Truthy(allowed.Get(JSString(providerID))) {
		if !Truthy(perms.Get("allowed")) {
			return false
		}
		return true
	}
	return false
}

func positiveInt(v any) any {
	if n, ok := ParseIntJS(v); ok && n != 0 {
		return n
	}
	return nil
}

func backdropOf(info OM, fallbacks ...string) any {
	switch b := info.Get("backdrop_path").(type) {
	case []any:
		if len(b) > 0 {
			return b[0]
		}
	case string:
		if t := jsTrim(b); t != "" {
			return t
		}
	}
	for _, k := range fallbacks {
		if Truthy(info.Get(k)) {
			return info.Get(k)
		}
	}
	return nil
}

func (a *App) registerVodRoutes() {
	a.Handle("GET", "/api/vod/library", a.requireAuth, func(c *Ctx) bool {
		log.Println("[API_VOD] Request received for /api/vod/library (DB Query)")
		var allowed OM
		if user, err := a.db.Get("SELECT id, isAdmin, allowed_sources FROM users WHERE id = ?", sqlArg(c.Session.Get("userId"))); err != nil {
			log.Printf("[API_VOD] Error fetching user permissions: %v", err)
		} else if user != nil && !Truthy(user.Get("isAdmin")) && Int64(user.Get("id")) != 1 && !Truthy(c.Session.Get("isAdmin")) && Truthy(user.Get("allowed_sources")) {
			if v, err := ParseJSON([]byte(JSString(user.Get("allowed_sources")))); err == nil {
				if o, ok := v.(OM); ok && len(o) > 0 {
					allowed = o
				}
			}
		}
		settings := a.getSettings()
		var keep func(OM) bool
		if allowed != nil {
			keep = func(p OM) bool {
				perms, _ := allowed.Get(JSString(p.Get("id"))).(OM)
				return perms != nil && Truthy(perms.Get("allowed"))
			}
		}
		providers, ids := xcProviders(settings, keep)
		if allowed != nil {
			var names []string
			for _, p := range sourceList(settings, "m3uSources") {
				if Truthy(p.Get("isActive")) && p.Get("type") == "xc" && keep(p) {
					names = append(names, JSString(p.Get("name")))
				}
			}
			log.Printf("[API_VOD] Filtered VOD providers for user %s. Allowed: %s", JSString(getUSession(c.Session, "username")), strings.Join(names, ", "))
		}
		if len(ids) == 0 {
			log.Println("[API_VOD] No active XC providers found. Returning empty library.")
			return c.JSON(200, Obj("movies", []any{}, "series", []any{}))
		}
		ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		args := make([]any, len(ids))
		for i, id := range ids {
			args[i] = id
		}
		movies, err := a.db.All(`SELECT m.provider_unique_id, m.name, m.year, m.description, m.logo, m.tmdb_id, m.imdb_id, m.category_name,
                   m.director, m.cast, m.genre, m.rating, m.duration, m.duration_secs, m.release_date, m.country, m.backdrop_url, m.youtube_trailer,
                   r.stream_id, r.container_extension, r.provider_id
            FROM movies m JOIN provider_movie_relations r ON m.id = r.movie_id
            WHERE r.provider_id IN (`+ph+`) ORDER BY m.name`, args...)
		if err != nil {
			log.Printf("[API_VOD] Error fetching VOD library from DB: %v", err)
			return c.JSON(500, Obj("error", "Could not retrieve VOD library from database."))
		}
		outMovies := []any{}
		cats := newOrderedSet()
		for _, m := range movies {
			p := providers[JSString(m.Get("provider_id"))]
			if p == nil {
				continue
			}
			cat := m.Get("category_name")
			if len(p.selected) > 0 && !p.selected[JSString(cat)] {
				continue
			}
			if allowed != nil {
				perms, _ := allowed.Get(JSString(m.Get("provider_id"))).(OM)
				if !vodGroupAllowed(perms, "allMovieGroups", "movieGroups", cat) {
					continue
				}
			}
			ext := or(m.Get("container_extension"))
			if ext == nil {
				ext = "mp4"
			}
			u := fmt.Sprintf("%s/movie/%s/%s/%s.%s", p.baseURL, p.username, p.password, JSString(m.Get("stream_id")), JSString(ext))
			outMovies = append(outMovies, Obj("id", m.Get("provider_unique_id"), "name", m.Get("name"), "year", m.Get("year"), "description", m.Get("description"),
				"logo", m.Get("logo"), "tmdb_id", m.Get("tmdb_id"), "imdb_id", m.Get("imdb_id"), "director", or(m.Get("director")), "cast", or(m.Get("cast")),
				"genre", or(m.Get("genre")), "rating", or(m.Get("rating")), "duration", or(m.Get("duration")), "duration_secs", or(m.Get("duration_secs")),
				"release_date", or(m.Get("release_date")), "country", or(m.Get("country")), "backdrop_url", or(m.Get("backdrop_url")),
				"youtube_trailer", or(m.Get("youtube_trailer")), "provider_id", m.Get("provider_id"), "stream_id", m.Get("stream_id"),
				"container_extension", ext, "url", u, "type", "movie", "group", cat))
			if Truthy(cat) {
				cats.add(JSString(cat))
			}
		}
		log.Printf("[API_VOD] Fetched %d movies from DB.", len(outMovies))
		series, err := a.db.All(`SELECT DISTINCT s.provider_unique_id, s.name, s.year, s.description, s.logo, s.tmdb_id, s.imdb_id, s.category_name,
                   s.director, s.cast, s.genre, s.rating, s.release_date, s.country, s.backdrop_url, s.youtube_trailer, r.provider_id
            FROM series s JOIN provider_series_relations r ON s.id = r.series_id
            WHERE r.provider_id IN (`+ph+`) ORDER BY s.name`, args...)
		if err != nil {
			log.Printf("[API_VOD] Error fetching VOD library from DB: %v", err)
			return c.JSON(500, Obj("error", "Could not retrieve VOD library from database."))
		}
		outSeries := []any{}
		for _, s := range series {
			p := providers[JSString(s.Get("provider_id"))]
			if p == nil {
				continue
			}
			cat := s.Get("category_name")
			if len(p.selected) > 0 && !p.selected[JSString(cat)] {
				continue
			}
			if allowed != nil {
				perms, _ := allowed.Get(JSString(s.Get("provider_id"))).(OM)
				if !vodGroupAllowed(perms, "allSeriesGroups", "seriesGroups", cat) {
					continue
				}
			}
			o := mergeSettings(s, OM{})
			o.Set("type", "series")
			o.Set("id", s.Get("provider_unique_id"))
			o.Set("group", cat)
			outSeries = append(outSeries, o)
		}
		for _, s := range outSeries {
			if g := s.(OM).Get("group"); Truthy(g) {
				cats.add(JSString(g))
			}
		}
		log.Printf("[API_VOD] Processed %d series headers (filtered). Episodes will be lazy-loaded.", len(outSeries))
		names := cats.list()
		sortUTF16(names)
		catList := []any{}
		for _, n := range names {
			catList = append(catList, n)
		}
		return c.JSON(200, Obj("movies", outMovies, "series", outSeries, "categories", catList))
	})

	a.Handle("POST", "/api/vod/duration", a.requireAuth, func(c *Ctx) bool {
		u := getU(c.BodyMap(), "url")
		if !Truthy(u) || !isValidHttpStreamURL(u) {
			return c.JSON(400, Obj("error", "Invalid or missing 'url' parameter. Must be a valid http(s) URL."))
		}
		return c.JSON(200, Obj("duration", streamDurationSeconds(JSString(u), activeUserAgent(a.getSettings()))))
	})

	a.Handle("GET", "/api/vod/series/:seriesId", a.requireAuth, func(c *Ctx) bool {
		param := c.Params["seriesId"]
		log.Printf("[API_VOD_SERIES] Request received for Series ID: %s", param)
		fail := func(err error) bool {
			log.Printf("[API_VOD_SERIES] Error fetching details for Series ID %s: %v", param, err)
			return c.JSON(500, Obj("error", "Could not retrieve series details."))
		}
		info, err := a.db.Get("SELECT * FROM series WHERE provider_unique_id = ?", param)
		if err != nil {
			return fail(err)
		}
		if info == nil {
			return c.JSON(404, Obj("error", "Series not found."))
		}
		sid := info.Get("id")
		rel, err := a.db.Get("SELECT provider_id, external_series_id FROM provider_series_relations WHERE series_id = ? LIMIT 1", sid)
		if err != nil {
			return fail(err)
		}
		settings := a.getSettings()
		var prov OM
		if rel != nil {
			prov = findByID(mustArr(settings.Get("m3uSources")), rel.Get("provider_id"))
		}
		provName := any("Unknown Source")
		if prov != nil && Truthy(prov.Get("name")) {
			provName = prov.Get("name")
		}
		if rel != nil && !a.vodPermitted(c, rel.Get("provider_id"), "API_VOD") && !Truthy(c.Session.Get("isAdmin")) {
			return c.JSON(403, Obj("error", "Access denied to this series."))
		}
		const epQuery = `SELECT e.*, r.provider_id, r.provider_stream_id, r.container_extension FROM episodes e
            JOIN provider_episode_relations r ON e.id = r.episode_id WHERE e.series_id = ? ORDER BY e.season_num, e.episode_num`
		episodes, err := a.db.All(epQuery, sid)
		if err != nil {
			return fail(err)
		}
		needs := len(episodes) == 0
		for _, ep := range episodes {
			if !Truthy(ep.Get("duration")) && !Truthy(ep.Get("duration_secs")) {
				needs = true
			}
		}
		if needs && rel != nil && prov != nil && prov.Get("type") == "xc" && Truthy(prov.Get("xc_data")) {
			log.Printf("[API_VOD_SERIES] Fetching details and episode metadata from provider for Series ID %s...", JSString(sid))
			server, user, pass, _, perr := xcCredentials(prov)
			if perr == nil && server != "" && user != "" && pass != "" {
				var details OM
				if client, err := newXtreamClient(server, user, pass, activeUserAgent(settings)); err == nil {
					if v, err := client.request("get_series_info", [2]string{"series_id", JSString(rel.Get("external_series_id"))}); err == nil {
						details, _ = v.(OM)
					} else {
						log.Printf("[API_VOD_SERIES] XC Client error for series %s: %v", JSString(sid), err)
					}
				}
				if si, ok := details.Get("info").(OM); ok && Truthy(si) {
					vals := map[string]any{
						"director": or(si.Get("director"), info.Get("director")), "cast": or(si.Get("cast"), si.Get("actors"), info.Get("cast")),
						"genre": or(si.Get("genre"), info.Get("genre")), "rating": or(si.Get("rating"), si.Get("rating_5based"), info.Get("rating")),
						"release_date": or(si.Get("releaseDate"), si.Get("release_date"), info.Get("release_date")), "country": or(si.Get("country"), info.Get("country")),
						"youtube_trailer": or(si.Get("youtube_trailer"), info.Get("youtube_trailer")), "tmdb_id": or(si.Get("tmdb_id"), si.Get("tmdb"), info.Get("tmdb_id")),
						"imdb_id": or(si.Get("imdb_id"), si.Get("imdb"), info.Get("imdb_id")), "backdrop_url": or(backdropOf(si, "cover"), info.Get("backdrop_url")),
					}
					_, _, _ = a.db.Run(`UPDATE series SET director = COALESCE(?, director), cast = COALESCE(?, cast), genre = COALESCE(?, genre), rating = COALESCE(?, rating),
                        release_date = COALESCE(?, release_date), country = COALESCE(?, country), backdrop_url = COALESCE(?, backdrop_url),
                        youtube_trailer = COALESCE(?, youtube_trailer), tmdb_id = COALESCE(?, tmdb_id), imdb_id = COALESCE(?, imdb_id) WHERE id = ?`,
						sqlArg(vals["director"]), sqlArg(vals["cast"]), sqlArg(vals["genre"]), sqlArg(vals["rating"]), sqlArg(vals["release_date"]), sqlArg(vals["country"]),
						sqlArg(vals["backdrop_url"]), sqlArg(vals["youtube_trailer"]), sqlArg(vals["tmdb_id"]), sqlArg(vals["imdb_id"]), sid)
					for _, k := range []string{"director", "cast", "genre", "rating", "release_date", "country", "backdrop_url", "youtube_trailer", "tmdb_id", "imdb_id"} {
						info.Set(k, or(vals[k], info.Get(k)))
					}
				}
				if eps, ok := details.Get("episodes").(OM); ok {
					log.Printf("[API_VOD_SERIES] Processing episodes and metadata from provider for Series ID %s...", JSString(sid))
					if err := a.saveEpisodes(sid, rel.Get("provider_id"), eps); err != nil {
						log.Printf("[API_VOD_SERIES] DB Error saving episodes for Series ID %s: %v", JSString(sid), err)
					} else {
						log.Printf("[API_VOD_SERIES] Successfully updated episodes and metadata for Series ID %s.", JSString(sid))
					}
					if e2, err := a.db.All(epQuery, sid); err == nil {
						episodes = e2
					} else {
						return fail(err)
					}
				}
			}
		} else {
			log.Printf("[API_VOD_SERIES] Found %d episodes with metadata in DB for Series ID %s.", len(episodes), JSString(sid))
		}
		providers, _ := xcProviders(settings, nil)
		seasons := OM{}
		for _, ep := range episodes {
			p := providers[JSString(ep.Get("provider_id"))]
			if p == nil {
				continue
			}
			ext := or(ep.Get("container_extension"))
			if ext == nil {
				ext = "mp4"
			}
			key := JSString(ep.Get("season_num"))
			list, _ := seasons.Get(key).([]any)
			list = append(list, Obj("id", JSString(ep.Get("id")), "name", ep.Get("name"), "description", ep.Get("description"), "air_date", ep.Get("air_date"),
				"duration", ep.Get("duration"), "duration_secs", ep.Get("duration_secs"), "tmdb_id", ep.Get("tmdb_id"), "season", ep.Get("season_num"),
				"episode", ep.Get("episode_num"), "url", fmt.Sprintf("%s/series/%s/%s/%s.%s", p.baseURL, p.username, p.password, JSString(ep.Get("provider_stream_id")), JSString(ext))))
			seasons.Set(key, list)
		}
		out := mergeSettings(info, OM{})
		for _, k := range []string{"director", "cast", "genre", "rating", "release_date", "country", "backdrop_url", "youtube_trailer", "tmdb_id", "imdb_id"} {
			out.Set(k, or(info.Get(k)))
		}
		var provID any
		if rel != nil {
			provID = or(rel.Get("provider_id"))
		}
		out.Set("id", info.Get("provider_unique_id"))
		out.Set("type", "series")
		out.Set("group", info.Get("category_name"))
		out.Set("provider_id", provID)
		out.Set("provider_name", provName)
		out.Set("seasons", OM(jsObjectOrder(seasons)))
		return c.JSON(200, out)
	})

	a.Handle("GET", "/api/vod/movie/:movieId", a.requireAuth, func(c *Ctx) bool {
		param := c.Params["movieId"]
		log.Printf("[API_VOD_MOVIE] Request received for Movie ID: %s", param)
		fail := func(err error) bool {
			log.Printf("[API_VOD_MOVIE] Error fetching details for Movie ID %s: %v", param, err)
			return c.JSON(500, Obj("error", "Could not retrieve movie details."))
		}
		info, err := a.db.Get("SELECT * FROM movies WHERE provider_unique_id = ?", param)
		if err != nil {
			return fail(err)
		}
		if info == nil {
			return c.JSON(404, Obj("error", "Movie not found."))
		}
		mid := info.Get("id")
		rel, err := a.db.Get("SELECT provider_id, stream_id, container_extension FROM provider_movie_relations WHERE movie_id = ? LIMIT 1", mid)
		if err != nil {
			return fail(err)
		}
		settings := a.getSettings()
		var prov OM
		if rel != nil {
			prov = findByID(mustArr(settings.Get("m3uSources")), rel.Get("provider_id"))
		}
		provName := any("Unknown Source")
		if prov != nil && Truthy(prov.Get("name")) {
			provName = prov.Get("name")
		}
		if rel != nil && !a.vodPermitted(c, rel.Get("provider_id"), "API_VOD_MOVIE") && !Truthy(c.Session.Get("isAdmin")) {
			return c.JSON(403, Obj("error", "Access denied to this movie source."))
		}
		needs := !Truthy(info.Get("director")) || !Truthy(info.Get("cast")) || !Truthy(info.Get("duration_secs")) || !Truthy(info.Get("genre")) || !Truthy(info.Get("backdrop_url"))
		if needs && rel != nil && prov != nil && prov.Get("type") == "xc" && Truthy(prov.Get("xc_data")) {
			log.Printf("[API_VOD_MOVIE] Fetching rich metadata from provider for Movie ID %s (Stream ID: %s)...", JSString(mid), JSString(rel.Get("stream_id")))
			server, user, pass, _, perr := xcCredentials(prov)
			if perr == nil && server != "" && user != "" && pass != "" {
				var details OM
				if client, err := newXtreamClient(server, user, pass, activeUserAgent(settings)); err == nil {
					if v, err := client.request("get_vod_info", [2]string{"vod_id", JSString(rel.Get("stream_id"))}); err == nil {
						details, _ = v.(OM)
					} else {
						log.Printf("[API_VOD_MOVIE] XC Client error for movie %s: %v", JSString(mid), err)
					}
				}
				if vi, ok := details.Get("info").(OM); ok && Truthy(vi) {
					durSecs := positiveInt(or(vi.Get("duration_secs"), 0))
					if durSecs == nil && Truthy(vi.Get("episode_run_time")) {
						if m, ok := ParseIntJS(vi.Get("episode_run_time")); ok && m > 0 {
							durSecs = m * 60
						}
					}
					durStr := or(vi.Get("duration"))
					if durStr == nil && durSecs != nil {
						s := durSecs.(int64)
						h, m := s/3600, (s%3600)/60
						if h > 0 {
							durStr = fmt.Sprintf("%dh %dm", h, m)
						} else {
							durStr = fmt.Sprintf("%dm", m)
						}
					}
					vals := []KV{
						{"director", or(vi.Get("director"), info.Get("director"))}, {"cast", or(vi.Get("cast"), vi.Get("actors"), info.Get("cast"))},
						{"genre", or(vi.Get("genre"), info.Get("genre"))}, {"rating", or(vi.Get("rating"), vi.Get("rating_5based"), info.Get("rating"))},
						{"duration", durStr}, {"duration_secs", durSecs},
						{"release_date", or(vi.Get("release_date"), vi.Get("releasedate"), info.Get("release_date"))}, {"country", or(vi.Get("country"), info.Get("country"))},
						{"backdrop_url", or(backdropOf(vi, "movie_image", "cover_big"), info.Get("backdrop_url"))},
						{"youtube_trailer", or(vi.Get("youtube_trailer"), info.Get("youtube_trailer"))}, {"tmdb_id", or(vi.Get("tmdb_id"), info.Get("tmdb_id"))},
						{"imdb_id", or(vi.Get("imdb_id"), vi.Get("imdb"), info.Get("imdb_id"))}, {"description", or(vi.Get("plot"), vi.Get("description"), info.Get("description"))},
					}
					args := []any{}
					for _, kv := range vals {
						args = append(args, sqlArg(kv.V))
					}
					args = append(args, mid)
					_, _, _ = a.db.Run(`UPDATE movies SET director = COALESCE(?, director), cast = COALESCE(?, cast), genre = COALESCE(?, genre), rating = COALESCE(?, rating),
                        duration = COALESCE(?, duration), duration_secs = COALESCE(?, duration_secs), release_date = COALESCE(?, release_date), country = COALESCE(?, country),
                        backdrop_url = COALESCE(?, backdrop_url), youtube_trailer = COALESCE(?, youtube_trailer), tmdb_id = COALESCE(?, tmdb_id), imdb_id = COALESCE(?, imdb_id),
                        description = COALESCE(?, description) WHERE id = ?`, args...)
					for _, kv := range vals {
						info.Set(kv.K, kv.V)
					}
				}
			}
		}
		streamURL := ""
		if rel != nil && prov != nil && prov.Get("type") == "xc" && Truthy(prov.Get("xc_data")) {
			if ps, _ := xcProviders(Obj("m3uSources", []any{mergeSettings(prov, Obj("isActive", true))}), nil); len(ps) == 1 {
				for _, p := range ps {
					ext := or(rel.Get("container_extension"))
					if ext == nil {
						ext = "mp4"
					}
					streamURL = fmt.Sprintf("%s/movie/%s/%s/%s.%s", p.baseURL, p.username, p.password, JSString(rel.Get("stream_id")), JSString(ext))
				}
			}
		}
		out := mergeSettings(info, OM{})
		var provID, streamID any
		ext := any("mp4")
		if rel != nil {
			provID, streamID = or(rel.Get("provider_id")), or(rel.Get("stream_id"))
			if Truthy(rel.Get("container_extension")) {
				ext = rel.Get("container_extension")
			}
		}
		out.Set("id", info.Get("provider_unique_id"))
		out.Set("type", "movie")
		out.Set("group", info.Get("category_name"))
		out.Set("url", streamURL)
		out.Set("provider_id", provID)
		out.Set("provider_name", provName)
		out.Set("stream_id", streamID)
		out.Set("container_extension", ext)
		out.Set("tmdb_id", or(info.Get("tmdb_id")))
		out.Set("imdb_id", or(info.Get("imdb_id")))
		return c.JSON(200, out)
	})

	a.Handle("GET", "/api/vod/categories", a.requireAuth, func(c *Ctx) bool {
		log.Println("[API_VOD] Request received for /api/vod/categories")
		allowedGroups := map[string]bool{}
		for _, p := range sourceList(a.getSettings(), "m3uSources") {
			if Truthy(p.Get("isActive")) {
				for _, g := range stringList(p.Get("selectedGroups")) {
					allowedGroups[g] = true
				}
			}
		}
		rows, err := a.db.All("SELECT category_name FROM vod_categories ORDER BY category_name")
		if err != nil {
			log.Printf("[API_VOD] Error fetching VOD categories: %v", err)
			return c.JSON(500, Obj("error", "Could not retrieve VOD categories."))
		}
		names := []any{}
		for _, r := range rows {
			n := r.Get("category_name")
			if !Truthy(n) || (len(allowedGroups) > 0 && !allowedGroups[JSString(n)]) {
				continue
			}
			names = append(names, n)
		}
		return c.JSON(200, Obj("success", true, "categories", names))
	})
}

// saveEpisodes stores the provider's episode list for a series (get_series_info.episodes).
func (a *App) saveEpisodes(seriesID, providerID any, eps OM) error {
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	lastSeen := nowISO()
	for _, kv := range jsObjectOrder(eps) {
		list, ok := kv.V.([]any)
		if !ok {
			continue
		}
		for _, e := range list {
			ep, _ := e.(OM)
			if ep == nil {
				ep = OM{}
			}
			epInfo, _ := ep.Get("info").(OM)
			if epInfo == nil {
				epInfo = OM{}
			}
			var season any
			if ep.Has("season") && ep.Get("season") != Undefined {
				season = sqlArg(ep.Get("season"))
			} else if n, ok := ParseIntJS(kv.K); ok {
				season = n
			}
			var episode any = int64(1)
			if ep.Has("episode_num") && ep.Get("episode_num") != Undefined {
				episode = sqlArg(ep.Get("episode_num"))
			}
			durSecs := positiveInt(or(epInfo.Get("duration_secs"), ep.Get("duration_secs"), 0))
			durStr := or(epInfo.Get("duration"), ep.Get("duration"))
			if durStr == nil && durSecs != nil {
				durStr = fmt.Sprintf("%d min", durSecs.(int64)/60)
			}
			airDate := or(epInfo.Get("releasedate"), epInfo.Get("air_date"), ep.Get("releasedate"), ep.Get("air_date"))
			plot := or(epInfo.Get("plot"), ep.Get("plot"))
			title := or(ep.Get("title"), ep.Get("name"))
			if title == nil {
				title = "Episode " + JSString(episode)
			}
			rows, err := tx.All(`SELECT id, duration, duration_secs, air_date FROM episodes WHERE series_id = ? AND season_num = ? AND episode_num = ?`, seriesID, season, episode)
			if err != nil {
				return err
			}
			var epID int64
			if len(rows) > 0 {
				epID = Int64(rows[0].Get("id"))
				if (durSecs != nil || durStr != nil || airDate != nil) && !Truthy(rows[0].Get("duration")) && !Truthy(rows[0].Get("duration_secs")) {
					_, _, _ = tx.Run("UPDATE episodes SET duration = COALESCE(?, duration), duration_secs = COALESCE(?, duration_secs), air_date = COALESCE(air_date, ?) WHERE id = ?",
						sqlArg(durStr), durSecs, sqlArg(airDate), epID)
				}
			} else {
				epID, _, err = tx.Run(`INSERT OR IGNORE INTO episodes (series_id, season_num, episode_num, name, description, air_date, duration, duration_secs, tmdb_id, imdb_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					seriesID, season, episode, sqlArg(title), sqlArg(plot), sqlArg(airDate), sqlArg(durStr), durSecs, nil, nil)
				if err != nil {
					return err
				}
			}
			ext := or(ep.Get("container_extension"))
			if ext == nil {
				ext = "mp4"
			}
			if _, _, err := tx.Run(`INSERT OR IGNORE INTO provider_episode_relations (provider_id, episode_id, provider_stream_id, container_extension, last_seen) VALUES (?, ?, ?, ?, ?)`,
				sqlArg(providerID), epID, JSString(getU(ep, "id")), sqlArg(ext), lastSeen); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// sortUTF16 mirrors Array#sort() default comparison (UTF-16 code units).
func sortUTF16(list []string) {
	sort.SliceStable(list, func(i, j int) bool { return utf16Less(list[i], list[j]) })
}

func utf16Less(a, b string) bool {
	ra, rb := []rune(a), []rune(b)
	ua, ub := encodeUTF16(ra), encodeUTF16(rb)
	for i := 0; i < len(ua) && i < len(ub); i++ {
		if ua[i] != ub[i] {
			return ua[i] < ub[i]
		}
	}
	return len(ua) < len(ub)
}
