package app

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// historyFilter mirrors buildStreamHistoryFilter(query).
type historyFilter struct {
	where    []string
	params   []any
	orderCol string
	orderDir string
}

func (f historyFilter) whereString() string {
	if len(f.where) == 0 {
		return ""
	}
	return "WHERE " + strings.Join(f.where, " AND ")
}

func buildHistoryFilter(c *Ctx) historyFilter {
	q := func(k, def string) string {
		if v, ok := c.Q(k); ok && v != "" {
			return v
		}
		return def
	}
	search := jsTrim(q("search", ""))
	user := jsTrim(q("user", "all"))
	mediaType := strings.ToLower(jsTrim(q("mediaType", "all")))
	streamMode := strings.ToLower(jsTrim(q("streamMode", "all")))
	dateFilter := jsTrim(q("dateFilter", "all"))
	var f historyFilter
	if search != "" {
		f.where = append(f.where, `(username LIKE ? OR channel_name LIKE ? OR client_ip LIKE ? OR stream_profile_name LIKE ? OR COALESCE(client_info, '') LIKE ? OR COALESCE(media_type, 'live') LIKE ?)`)
		t := "%" + search + "%"
		f.params = append(f.params, t, t, t, t, t, t)
	}
	if user != "" && user != "all" {
		f.where = append(f.where, "username = ?")
		f.params = append(f.params, user)
	}
	if mediaType != "" && mediaType != "all" {
		f.where = append(f.where, "LOWER(COALESCE(media_type, 'live')) = ?")
		f.params = append(f.params, mediaType)
	}
	switch streamMode {
	case "direct":
		f.where = append(f.where, `(LOWER(COALESCE(stream_profile_name, '')) IN ('redirect', 'direct', 'direct play') OR stream_profile_name IS NULL)`)
	case "transcode":
		f.where = append(f.where, `(LOWER(COALESCE(stream_profile_name, '')) NOT IN ('redirect', 'direct', 'direct play') AND stream_profile_name IS NOT NULL)`)
	}
	now := time.Now()
	since := func(d time.Duration) {
		f.where = append(f.where, "start_time >= ?")
		f.params = append(f.params, isoTime(now.Add(-d)))
	}
	switch dateFilter {
	case "today":
		y, m, d := now.Date()
		f.where = append(f.where, "start_time >= ?")
		f.params = append(f.params, isoTime(time.Date(y, m, d, 0, 0, 0, 0, time.Local)))
	case "24h":
		since(24 * time.Hour)
	case "7d":
		since(7 * 24 * time.Hour)
	case "30d":
		since(30 * 24 * time.Hour)
	case "90d":
		since(90 * 24 * time.Hour)
	case "custom":
		bound := func(s string, end bool) (time.Time, bool) {
			parts := strings.Split(s, "-")
			if len(parts) == 3 {
				y, e1 := strconv.Atoi(parts[0])
				m, e2 := strconv.Atoi(parts[1])
				d, e3 := strconv.Atoi(parts[2])
				if e1 != nil || e2 != nil || e3 != nil {
					return time.Time{}, false
				}
				if end {
					return time.Date(y, time.Month(m), d, 23, 59, 59, 999e6, time.Local), true
				}
				return time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.Local), true
			}
			t, err := time.Parse(time.RFC3339Nano, s)
			return t, err == nil
		}
		if s, ok := c.Q("startDate"); ok && s != "" {
			if t, ok := bound(s, false); ok {
				f.where = append(f.where, "start_time >= ?")
				f.params = append(f.params, isoTime(t))
			}
		}
		if s, ok := c.Q("endDate"); ok && s != "" {
			if t, ok := bound(s, true); ok {
				f.where = append(f.where, "start_time <= ?")
				f.params = append(f.params, isoTime(t))
			}
		}
	}
	cols := map[string]string{"date": "start_time", "start_time": "start_time", "end_time": "COALESCE(end_time, start_time)", "username": "username COLLATE NOCASE",
		"client_ip": "client_ip", "channel_name": "channel_name COLLATE NOCASE", "stream_profile_name": "stream_profile_name COLLATE NOCASE", "duration_seconds": "COALESCE(duration_seconds, 0)"}
	sortBy, _ := c.Q("sortBy")
	f.orderCol = cols[sortBy]
	if f.orderCol == "" {
		f.orderCol = "start_time"
	}
	f.orderDir = "DESC"
	if strings.ToLower(q("sortDir", "desc")) == "asc" {
		f.orderDir = "ASC"
	}
	return f
}

func formatHistoryDuration(v any) string {
	s, ok := JSNumberStrict(v)
	if !ok || math.IsNaN(s) || s < 0 {
		return "N/A"
	}
	h, m, sec := int64(s/3600), int64(math.Mod(s, 3600)/60), int64(math.Mod(s, 60))
	switch {
	case h > 0:
		return fmt.Sprintf("%dh %dm %ds", h, m, sec)
	case m > 0:
		return fmt.Sprintf("%dm %ds", m, sec)
	}
	return fmt.Sprintf("%ds", sec)
}

func csvEscape(v any) string {
	s := ""
	if v != nil && v != Undefined {
		s = JSString(v)
	}
	if strings.ContainsAny(s, "\",\r\n") {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

func strOr(v any, def string) any {
	if Truthy(v) {
		return v
	}
	return def
}

// cpuSampler mirrors systeminformation.currentLoad (load since the previous call).
var cpuSampler struct {
	sync.Mutex
	idle, total uint64
}

func readCPU() (idle, total uint64) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	if sc.Scan() {
		fields := strings.Fields(sc.Text())
		for i, v := range fields[1:] {
			n, _ := strconv.ParseUint(v, 10, 64)
			total += n
			if i == 3 || i == 4 {
				idle += n
			}
		}
	}
	return
}

func currentCPULoad() float64 {
	idle, total := readCPU()
	cpuSampler.Lock()
	defer cpuSampler.Unlock()
	di, dt := idle-cpuSampler.idle, total-cpuSampler.total
	cpuSampler.idle, cpuSampler.total = idle, total
	if dt == 0 {
		return 0
	}
	return 100 * float64(dt-di) / float64(dt)
}

func memInfo() (total, active float64) {
	data, _ := os.ReadFile("/proc/meminfo")
	vals := map[string]float64{}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 {
			n, _ := strconv.ParseFloat(f[1], 64)
			vals[strings.TrimSuffix(f[0], ":")] = n * 1024
		}
	}
	total = vals["MemTotal"]
	avail := vals["MemAvailable"]
	if avail == 0 {
		avail = vals["MemFree"] + vals["Buffers"] + vals["Cached"]
	}
	return total, total - avail
}

// diskFor returns size/used/use% of the filesystem mounted exactly at dir (like si.fsSize().find(mount === dir)).
func diskFor(dir string) OM {
	data, _ := os.ReadFile("/proc/mounts")
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[1] == dir {
			var st syscall.Statfs_t
			if syscall.Statfs(dir, &st) != nil {
				break
			}
			size := float64(st.Blocks) * float64(st.Bsize)
			avail := float64(st.Bavail) * float64(st.Bsize)
			used := size - float64(st.Bfree)*float64(st.Bsize)
			use := 0.0
			if used+avail > 0 {
				use = math.Round(100*used/(used+avail)*100) / 100
			}
			return Obj("total", size, "used", used, "percent", use)
		}
	}
	return Obj("total", 0, "used", 0, "percent", 0)
}

func (a *App) killUserStreams(uid int64) int {
	a.st.mu.Lock()
	defer a.st.mu.Unlock()
	n := 0
	for _, k := range append([]string(nil), a.st.streamOrder...) {
		p := a.st.streams[k]
		if id, ok := JSNumberStrict(p.UserID); ok && int64(id) == uid {
			log.Printf("[USER_DELETION] Found active stream for deleted user %d. Terminating PID: %d.", uid, p.pid())
			p.kill()
			a.st.deleteStream(k)
			n++
		}
	}
	return n
}

func (a *App) registerAdminUserDelete() {
	a.Handle("DELETE", "/api/users/:id", a.requireAdmin, func(c *Ctx) bool {
		id, ok := ParseIntJS(c.Params["id"])
		if !ok {
			log.Printf("[USER_API] Deleting user ID: NaN")
			return c.JSON(404, Obj("error", "User not found."))
		}
		log.Printf("[USER_API] Deleting user ID: %d", id)
		if LooseEq(c.Session.Get("userId"), float64(id)) {
			log.Printf("[USER_API] Attempted to delete own account for user %d.", id)
			return c.JSON(403, Obj("error", "You cannot delete your own account."))
		}
		if n := a.killUserStreams(id); n > 0 {
			log.Printf("[USER_DELETION] Terminated %d active stream(s) for deleted user %d.", n, id)
		}
		a.sendSseEvent(id, "force-logout", Obj("reason", "Your account has been deleted by an administrator."))
		_, changes, err := a.db.Run("DELETE FROM users WHERE id = ?", id)
		if err != nil {
			return c.JSON(500, Obj("error", err.Error()))
		}
		if changes == 0 {
			log.Printf("[USER_API] User %d not found for deletion.", id)
			return c.JSON(404, Obj("error", "User not found."))
		}
		log.Printf("[USER_API] User %d deleted successfully from database.", id)
		return c.JSON(200, Obj("success", true))
	})
}

func (a *App) registerAdminRoutes() {

	a.Handle("DELETE", "/api/data", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		log.Printf("[API_RESET] ADMIN ACTION: Received request to /api/data (HARD RESET) from admin %s.", JSString(getUSession(c.Session, "username")))
		log.Println("[API_RESET] Stopping all scheduled tasks...")
		a.sched.mu.Lock()
		for id, t := range a.sched.timers {
			t.Stop()
			delete(a.sched.timers, id)
		}
		a.sched.mu.Unlock()
		a.dvrStopAll()
		a.st.mu.Lock()
		for _, k := range append([]string(nil), a.st.streamOrder...) {
			a.st.streams[k].kill()
			a.st.deleteStream(k)
		}
		a.st.mu.Unlock()
		a.logos.mu.Lock()
		a.logos.sync.CancelRequested = true
		a.logos.mu.Unlock()
		a.logoMu.Lock()
		a.recentFailedLogos = map[string]int64{}
		a.logoMu.Unlock()
		log.Println("[API_RESET] Wiping all data files...")
		for _, f := range []string{a.cfg.LiveChannelsM3UPath, a.cfg.LiveEPGJSONPath, a.cfg.VodMoviesJSONPath, a.cfg.VodSeriesJSONPath, a.cfg.SettingsPath, a.cfg.VapidKeysPath} {
			_ = os.Remove(f)
		}
		for _, d := range []string{a.cfg.SourcesDir, a.cfg.DvrDir, a.cfg.LogosDir, a.cfg.ImageCacheDir} {
			if fileExists(d) {
				entries, _ := os.ReadDir(d)
				for _, e := range entries {
					_ = os.RemoveAll(filepath.Join(d, e.Name()))
				}
			}
		}
		a.settingsMu.Lock()
		a.settingsValidatedOnce = false
		a.settingsMu.Unlock()
		log.Println("[API_RESET] Wiping all database tables...")
		for _, t := range []string{"stream_history", "dvr_recordings", "dvr_jobs", "notification_deliveries", "notifications", "push_subscriptions", "multiview_layouts", "channel_logos", "user_settings", "users", "sessions"} {
			if _, _, err := a.db.Run("DELETE FROM " + t); err != nil {
				log.Printf("[API_RESET] Error clearing table %s: %v", t, err)
			}
		}
		log.Println("[API_RESET] Hard reset complete. The application is now in a fresh-install state.")
		return c.JSON(200, Obj("success", true, "message", "All application data has been cleared."))
	})

	a.Handle("GET", "/api/version", a.requireAuth, func(c *Ctx) bool {
		data, err := os.ReadFile(filepath.Join(a.cfg.AppRoot, "package.json"))
		if err != nil {
			return c.JSON(200, Obj("version", "Unknown"))
		}
		v, err := ParseJSON(data)
		if err != nil {
			log.Printf("[API] Error reading package.json: %v", err)
			return c.JSON(500, Obj("error", "Could not determine app version."))
		}
		o, _ := v.(OM)
		return c.JSON(200, Obj("version", strOr(o.Get("version"), "Unknown")))
	})

	a.Handle("GET", "/api/admin/activity", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		live := a.liveActivity()
		page := int64(1)
		if p, ok := ParseIntJS(c.R.URL.Query().Get("page")); ok && p > 1 {
			page = p
		}
		pageSize := int64(25)
		if p, ok := ParseIntJS(c.R.URL.Query().Get("pageSize")); ok && p != 0 {
			pageSize = max(1, min(500, p))
		}
		f := buildHistoryFilter(c)
		fail := func(err error) bool {
			log.Printf("[ADMIN_API] Error fetching paginated stream history: %v", err)
			return c.JSON(500, Obj("error", "Could not retrieve stream history."))
		}
		sum, err := a.db.Get("SELECT COUNT(*) as total, COALESCE(SUM(duration_seconds), 0) as totalDuration FROM stream_history "+f.whereString(), f.params...)
		if err != nil {
			return fail(err)
		}
		rows, err := a.db.All(fmt.Sprintf("SELECT * FROM stream_history %s ORDER BY %s %s LIMIT ? OFFSET ?", f.whereString(), f.orderCol, f.orderDir), append(f.params, pageSize, (page-1)*pageSize)...)
		if err != nil {
			return fail(err)
		}
		items := []any{}
		for _, r := range rows {
			o := mergeSettings(r, OM{})
			o.Set("client_ip", cleanClientIP(strOrEmpty(r.Get("client_ip"))))
			if !Truthy(r.Get("media_type")) {
				o.Set("media_type", inferStreamMediaType(Undefined, Undefined, r.Get("channel_id"), r.Get("channel_name"), Undefined))
			}
			o.Set("client_info", strOr(r.Get("client_info"), "Web Client"))
			items = append(items, o)
		}
		urows, err := a.db.All(`SELECT DISTINCT username FROM stream_history WHERE username IS NOT NULL AND username != '' ORDER BY username COLLATE NOCASE ASC`)
		if err != nil {
			return fail(err)
		}
		users := []any{}
		for _, u := range urows {
			users = append(users, u.Get("username"))
		}
		total := Int64(sum.Get("total"))
		return c.JSON(200, Obj("live", live, "history", Obj("items", items, "totalItems", total, "totalDurationSeconds", or(sum.Get("totalDuration"), int64(0)),
			"totalPages", max(1, int64(math.Ceil(float64(total)/float64(pageSize)))), "currentPage", page, "pageSize", pageSize), "users", users))
	})

	a.Handle("GET", "/api/admin/activity/export", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		format := "csv"
		if v, _ := c.Q("format"); strings.ToLower(v) == "json" {
			format = "json"
		}
		f := buildHistoryFilter(c)
		rows, err := a.db.All(fmt.Sprintf("SELECT * FROM stream_history %s ORDER BY %s %s", f.whereString(), f.orderCol, f.orderDir), f.params...)
		if err != nil {
			log.Printf("[ADMIN_API] Error exporting watch history: %v", err)
			return c.JSON(500, Obj("error", "Could not export watch history."))
		}
		stamp := nowISO()[:10]
		var items []OM
		for _, r := range rows {
			profile := strOr(r.Get("stream_profile_name"), "N/A")
			direct := false
			switch strings.ToLower(JSString(profile)) {
			case "redirect", "direct", "direct play":
				direct = true
			}
			date := ""
			if t, err := time.Parse(time.RFC3339Nano, strOrEmpty(r.Get("start_time"))); err == nil {
				date = isoTime(t)[:10]
			}
			var dur any
			if r.Get("duration_seconds") != nil {
				dur = r.Get("duration_seconds")
			}
			mt := r.Get("media_type")
			if !Truthy(mt) {
				mt = inferStreamMediaType(Undefined, Undefined, r.Get("channel_id"), r.Get("channel_name"), Undefined)
			}
			mode := "Transcode"
			if direct {
				mode = "Direct"
			}
			items = append(items, Obj("id", r.Get("id"), "date", date, "startTime", strOr(r.Get("start_time"), ""), "endTime", strOr(r.Get("end_time"), ""),
				"durationSeconds", dur, "durationFormatted", formatHistoryDuration(r.Get("duration_seconds")), "username", strOr(r.Get("username"), ""),
				"clientIp", cleanClientIP(strOrEmpty(r.Get("client_ip"))), "clientInfo", strOr(r.Get("client_info"), "Web Client"), "mediaType", mt,
				"title", strOr(r.Get("channel_name"), ""), "channelId", strOr(r.Get("channel_id"), ""), "streamMode", mode, "streamProfile", profile, "status", strOr(r.Get("status"), "")))
		}
		if format == "json" {
			list := []any{}
			for _, it := range items {
				list = append(list, it)
			}
			c.W.Header().Set("Content-Type", "application/json; charset=utf-8")
			c.W.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="viniplay-watch-history-%s.json"`, stamp))
			return c.Send(200, JSONStringifyIndent(list))
		}
		headers := []string{"ID", "Date", "Start Time (ISO)", "Stop Time (ISO)", "Duration (Seconds)", "Duration", "User", "IP Address", "Client / Platform", "Media Type", "Title / Channel", "Stream Mode", "Stream Profile", "Status"}
		lines := []string{strings.Join(headers, ",")}
		for _, it := range items {
			var cells []string
			for _, k := range []string{"id", "date", "startTime", "endTime", "durationSeconds", "durationFormatted", "username", "clientIp", "clientInfo", "mediaType", "title", "streamMode", "streamProfile", "status"} {
				cells = append(cells, csvEscape(it.Get(k)))
			}
			lines = append(lines, strings.Join(cells, ","))
		}
		c.W.Header().Set("Content-Type", "text/csv; charset=utf-8")
		c.W.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="viniplay-watch-history-%s.csv"`, stamp))
		return c.Send(200, strings.Join(lines, "\r\n"))
	})

	a.Handle("DELETE", "/api/admin/activity/history/:id", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		id, ok := ParseIntJS(c.Params["id"])
		if !ok || id == 0 {
			return c.JSON(400, Obj("error", "Valid history entry ID is required."))
		}
		_, n, err := a.db.Run("DELETE FROM stream_history WHERE id = ?", id)
		if err != nil {
			log.Printf("[ADMIN_API] Error deleting history entry: %v", err)
			return c.JSON(500, Obj("error", "Failed to delete history entry."))
		}
		return c.JSON(200, Obj("success", true, "deletedCount", n))
	})

	a.Handle("DELETE", "/api/admin/activity/history", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		f := buildHistoryFilter(c)
		where := "WHERE " + strings.Join(append(f.where, "status != 'playing'"), " AND ")
		_, n, err := a.db.Run("DELETE FROM stream_history "+where, f.params...)
		if err != nil {
			log.Printf("[ADMIN_API] Error clearing filtered history: %v", err)
			return c.JSON(500, Obj("error", "Failed to clear filtered watch history."))
		}
		log.Printf("[ADMIN_API] Admin %s deleted %d watch history entries.", JSString(getUSession(c.Session, "username")), n)
		return c.JSON(200, Obj("success", true, "deletedCount", n))
	})

	a.Handle("POST", "/api/admin/stop-stream", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		key := getU(c.BodyMap(), "streamKey")
		if !Truthy(key) {
			return c.JSON(400, Obj("error", "A streamKey is required to stop the stream."))
		}
		k := JSString(key)
		admin := JSString(getUSession(c.Session, "username"))
		a.st.mu.Lock()
		if p := a.st.streams[k]; p != nil {
			p.kill()
			a.st.deleteStream(k)
			a.st.mu.Unlock()
			log.Printf("[ADMIN_API] Admin %s is terminating transcoded stream %s for user %s.", admin, k, JSString(p.Username))
			a.endHistory(p.HistoryID, p.StartTime, time.Now())
			a.sendSseEvent(p.UserID, "stop-stream", Obj("streamKey", key, "message", "An administrator has stopped your stream."))
			a.broadcastAdminUpdate()
			return c.JSON(200, Obj("success", true, "message", "Stream terminated for user "+JSString(p.Username)+"."))
		}
		if r := a.st.redirects[k]; r != nil {
			a.st.deleteRedirect(k)
			a.st.mu.Unlock()
			log.Printf("[ADMIN_API] Admin %s is terminating redirect stream %s for user %s.", admin, k, JSString(r.Username))
			a.endHistory(r.HistoryID, r.StartTime, time.Now())
			a.sendSseEvent(r.UserID, "stop-stream", Obj("streamKey", key, "historyId", r.HistoryID, "message", "An administrator has stopped your stream."))
			a.broadcastAdminUpdate()
			return c.JSON(200, Obj("success", true, "message", "Redirect stream terminated for user "+JSString(r.Username)+"."))
		}
		a.st.mu.Unlock()
		return c.JSON(404, Obj("error", "Active stream not found."))
	})

	a.Handle("POST", "/api/admin/change-stream", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		b := c.BodyMap()
		uid, ok := ParseIntJS(getU(b, "userId"))
		key, channel := getU(b, "streamKey"), getU(b, "channel")
		if !ok || uid == 0 || !Truthy(key) || !Truthy(channel) {
			return c.JSON(400, Obj("error", "User ID, stream key, and channel data are required."))
		}
		a.st.mu.Lock()
		var owner, uname any
		if p := a.st.streams[JSString(key)]; p != nil {
			owner, uname = p.UserID, p.Username
		} else if r := a.st.redirects[JSString(key)]; r != nil {
			owner, uname = r.UserID, r.Username
		}
		a.st.mu.Unlock()
		if n, ok := JSNumberStrict(owner); !ok || int64(n) != uid {
			return c.JSON(404, Obj("error", "The specified stream is not active for this user."))
		}
		chName := ""
		if o, ok := channel.(OM); ok {
			chName = JSString(getU(o, "name"))
		}
		log.Printf("[ADMIN_API] Admin %s is changing channel for user %s to %q.", JSString(getUSession(c.Session, "username")), JSString(uname), chName)
		a.sendSseEvent(uid, "change-channel", Obj("channel", channel))
		return c.JSON(200, Obj("success", true, "message", "Change channel command sent to user "+JSString(uname)+"."))
	})

	a.Handle("GET", "/api/admin/system-health", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		total, used := memInfo()
		pct := 0.0
		if total > 0 {
			pct = used / total * 100
		}
		return c.JSON(200, Obj("cpu", Obj("load", strconv.FormatFloat(currentCPULoad(), 'f', 2, 64)),
			"memory", Obj("total", total, "used", used, "percent", strconv.FormatFloat(pct, 'f', 2, 64)),
			"disks", Obj("data", diskFor(a.cfg.DataDir), "dvr", diskFor(a.cfg.DvrDir))))
	})

	a.Handle("GET", "/api/admin/analytics", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		f := buildHistoryFilter(c)
		chWhere := "WHERE " + strings.Join(append(append([]string{}, f.where...), "channel_name IS NOT NULL", "duration_seconds IS NOT NULL"), " AND ")
		usrWhere := "WHERE " + strings.Join(append(append([]string{}, f.where...), "duration_seconds IS NOT NULL"), " AND ")
		fail := func(err error) bool {
			log.Printf("[ADMIN_API] Error fetching analytics data: %v", err)
			return c.JSON(500, Obj("error", "Could not retrieve analytics data."))
		}
		ch, err := a.db.All(`SELECT channel_name, COUNT(*) as play_count, SUM(duration_seconds) as total_duration FROM stream_history `+chWhere+` GROUP BY channel_name ORDER BY total_duration DESC LIMIT 5`, f.params...)
		if err != nil {
			return fail(err)
		}
		us, err := a.db.All(`SELECT username, COUNT(*) as play_count, SUM(duration_seconds) as total_duration FROM stream_history `+usrWhere+` GROUP BY username ORDER BY total_duration DESC LIMIT 5`, f.params...)
		if err != nil {
			return fail(err)
		}
		toList := func(rows []OM) []any {
			out := []any{}
			for _, r := range rows {
				out = append(out, r)
			}
			return out
		}
		return c.JSON(200, Obj("topChannels", toList(ch), "topUsers", toList(us)))
	})

	a.Handle("POST", "/api/admin/broadcast", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		msg, ok := getU(c.BodyMap(), "message").(string)
		if !ok || jsTrim(msg) == "" {
			if v := getU(c.BodyMap(), "message"); Truthy(v) && !ok {
				return c.Send(500, "TypeError: message.trim is not a function")
			}
			return c.JSON(400, Obj("error", "Message cannot be empty."))
		}
		a.broadcastSseToAll("broadcast-message", Obj("message", jsTrim(msg), "sender", getUSession(c.Session, "username")), false)
		return c.JSON(200, Obj("success", true, "message", "Broadcast sent successfully."))
	})
}

func (a *App) registerSystemRoutes() {
	a.Handle("GET", "/api/events", a.requireAuth, func(c *Ctx) bool {
		uid := c.Session.Get("userId")
		key := JSString(uid)
		h := c.W.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-cache")
		h.Set("Connection", "keep-alive")
		c.W.WriteHeader(200)
		c.W.Flush()
		a.st.mu.Lock()
		a.st.nextSSEClientID++
		id := max(nowMs(), a.st.nextSSEClientID)
		a.st.nextSSEClientID = id
		cl := &sseClient{id: id, w: c.W, isAdmin: Truthy(c.Session.Get("isAdmin"))}
		if _, ok := a.st.sseClients[key]; !ok {
			a.st.sseOrder = append(a.st.sseOrder, key)
		}
		a.st.sseClients[key] = append(a.st.sseClients[key], cl)
		n := len(a.st.sseClients[key])
		a.st.mu.Unlock()
		log.Printf("[SSE] Client %d connected for user ID %s. Total clients for user: %d.", id, key, n)
		cl.write(sseMessage("connected", Obj("message", "Connection established")))
		<-c.R.Context().Done()
		a.st.mu.Lock()
		list := a.st.sseClients[key]
		for i, x := range list {
			if x == cl {
				list = append(list[:i], list[i+1:]...)
				log.Printf("[SSE] Client %d disconnected for user ID %s. Remaining clients for user: %d.", id, key, len(list))
				break
			}
		}
		if len(list) == 0 {
			delete(a.st.sseClients, key)
			a.st.sseOrder = removeKey(a.st.sseOrder, key)
		} else {
			a.st.sseClients[key] = list
		}
		a.st.mu.Unlock()
		cl.mu.Lock() // wait for an in-flight write before the handler returns
		cl.mu.Unlock()
		return false
	})

	a.Handle("GET", "/api/hardware", a.requireAuth, func(c *Ctx) bool {
		return c.JSON(200, a.st.hardware.JSON())
	})

	a.Handle("GET", "/api/public-ip", a.requireAuth, func(c *Ctx) bool {
		log.Println("[IP_API] Fetching public IP address...")
		data, err := fetchPlain("https://ifconfig.me/ip")
		if err != nil {
			log.Printf("[IP_API] Error fetching public IP: %v", err)
			return c.JSON(500, Obj("error", "Could not fetch public IP address."))
		}
		return c.JSON(200, Obj("publicIp", jsTrim(string(data))))
	})
}

func (a *App) registerLogRoutes() {
	a.Handle("GET", "/api/logs/info", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		files := listLogFiles(a.cfg.LogsDir)
		var total int64
		list := []any{}
		for _, f := range files {
			total += f.size
			list = append(list, Obj("name", f.name, "size", f.size, "mtime", isoTime(f.mtime)))
		}
		var oldest any
		if len(files) > 0 {
			oldest = isoTime(files[len(files)-1].mtime)
		}
		return c.JSON(200, Obj("fileCount", len(files), "totalSize", total, "oldestDate", oldest, "files", list))
	})

	a.Handle("GET", "/api/logs/download", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		files := listLogFiles(a.cfg.LogsDir)
		if len(files) == 0 {
			return c.JSON(404, Obj("error", "No log files found."))
		}
		var b strings.Builder
		sep := strings.Repeat("=", 80)
		fmt.Fprintf(&b, "ViniPlay Application Logs\nGenerated: %s\nTotal Files: %d\n%s\n\n", nowISO(), len(files), sep)
		for i := len(files) - 1; i >= 0; i-- {
			f := files[i]
			fmt.Fprintf(&b, "\n%s\nFile: %s\nModified: %s\n%s\n\n", sep, f.name, isoTime(f.mtime), sep)
			if data, err := os.ReadFile(filepath.Join(a.cfg.LogsDir, f.name)); err == nil {
				b.Write(data)
				b.WriteString("\n\n")
			} else {
				fmt.Fprintf(&b, "[ERROR] Could not read file: %v\n\n", err)
			}
		}
		name := "viniplay-logs-" + strings.NewReplacer(":", "-", ".", "-").Replace(nowISO()) + ".txt"
		c.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
		c.W.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
		c.Send(200, b.String())
		log.Printf("[API] User %s downloaded logs.", JSString(c.Session.Get("userId")))
		return false
	})

	a.Handle("POST", "/api/logs/cleanup", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		n := 0
		for _, f := range listLogFiles(a.cfg.LogsDir) {
			if err := os.Remove(filepath.Join(a.cfg.LogsDir, f.name)); err == nil {
				n++
			} else {
				log.Printf("[API] Error deleting log file %s: %v", f.name, err)
			}
		}
		if a.logSys != nil {
			a.logSys.resetCurrent()
		}
		log.Printf("[API] User %s cleared %d log files.", JSString(c.Session.Get("userId")), n)
		return c.JSON(200, Obj("success", true, "deletedCount", n))
	})

	a.Handle("POST", "/api/logs/client", a.requireAuth, func(c *Ctx) bool {
		var payload any = c.Body
		if c.Body == nil && strings.HasPrefix(strings.ToLower(c.R.Header.Get("Content-Type")), "text/") {
			raw, _ := io.ReadAll(io.LimitReader(c.R.Body, jsonBodyLimit+1))
			payload = string(raw)
			if v, err := ParseJSON(raw); err == nil {
				payload = v
			}
		}
		p, ok := payload.(OM)
		if !ok {
			if arr, isArr := payload.([]any); isArr {
				_ = arr
				p = OM{}
			} else {
				return c.SendStatus(204)
			}
		}
		device := strOr(p.Get("deviceId"), "unknown")
		var entries []any
		if l, ok := p.Get("logs").([]any); ok {
			entries = l
		} else if Truthy(p.Get("entry")) {
			entries = []any{p.Get("entry")}
		}
		for _, e := range entries {
			eo, _ := e.(OM)
			if eo == nil {
				continue
			}
			meta := ""
			if d := eo.Get("data"); Truthy(d) {
				if _, isObj := d.(OM); isObj {
					meta = " | " + JSONStringify(d)
				} else if _, isArr := d.([]any); isArr {
					meta = " | " + JSONStringify(d)
				} else {
					meta = " | " + JSString(d)
				}
			}
			log.Printf("[CLIENT:%s] [%s] %s%s", JSString(device), JSString(strOr(eo.Get("tag"), "CLIENT")), JSString(strOr(eo.Get("message"), "")), meta)
		}
		return c.SendStatus(204)
	})
}

func fetchPlain(u string) ([]byte, error) {
	return fetchURLQuiet(u)
}
