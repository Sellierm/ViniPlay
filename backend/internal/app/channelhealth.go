package app

// Channel health: once a night every live channel is probed with ffprobe, one at a time, to find
// the ones that no longer play (dead links, channels off the air). The guide marks them and the
// admin panel lists them.
//
// Providers often allow only one or two connections per account, so the check never runs next
// to playback: it waits while anything streams (transcode, redirect, DVR recording, timeshift)
// and resumes once the server is idle.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	healthDefaultHour  = 4 // local time of the nightly check
	healthProbeTimeout = 20 * time.Second
	healthProbeGap     = time.Second
	healthBusyRecheck  = 30 * time.Second
)

type channelHealth struct {
	mu       sync.Mutex
	running  bool
	cancel   context.CancelFunc
	done     int
	total    int
	paused   bool // waiting for playback to end
	started  string
	finished string
	lastDay  string // YYYY-MM-DD of the last scheduled run
}

type healthResult struct {
	ok   bool
	info string // "h264 1280x720, eac3"
	err  string
}

func (a *App) initChannelHealth() {
	a.health = &channelHealth{}
	a.db.mustExec("channel_health", `CREATE TABLE IF NOT EXISTS channel_health (url TEXT PRIMARY KEY, channel_id TEXT, channel_name TEXT, ok INTEGER NOT NULL, info TEXT, error TEXT, checked_at TEXT NOT NULL, fail_count INTEGER NOT NULL DEFAULT 0)`)
	if row, err := a.db.Get("SELECT MAX(checked_at) AS last FROM channel_health"); err == nil && row != nil && Truthy(row.Get("last")) {
		a.health.finished = JSString(row.Get("last"))
	}
}

// healthHour returns the hour of the nightly check, or -1 when it is disabled
// (settings "channelHealthHour": 0-23, or -1).
func (a *App) healthHour() int {
	v := a.getSettings().Get("channelHealthHour")
	if n, ok := JSNumberStrict(v); ok && n >= -1 && n <= 23 {
		return int(n)
	}
	return healthDefaultHour
}

// channelHealthScheduler starts the check once a day at the configured hour.
func (a *App) channelHealthScheduler() {
	for range time.Tick(time.Minute) {
		h := a.healthHour()
		now := time.Now()
		if h < 0 || now.Hour() != h {
			continue
		}
		day := now.Format("2006-01-02")
		a.health.mu.Lock()
		due := a.health.lastDay != day
		if due {
			a.health.lastDay = day
		}
		a.health.mu.Unlock()
		if due {
			a.startChannelHealthCheck("schedule")
		}
	}
}

// playbackActive reports whether anything holds an upstream connection.
func (a *App) playbackActive() bool {
	a.st.mu.Lock()
	busy := len(a.st.streams) > 0 || len(a.st.redirects) > 0
	a.st.mu.Unlock()
	if busy || a.dvr == nil {
		return busy
	}
	a.dvr.mu.Lock()
	defer a.dvr.mu.Unlock()
	return len(a.dvr.supervisors) > 0 || len(a.dvr.timeshift) > 0
}

// startChannelHealthCheck starts a check in the background; it reports false if one is running.
func (a *App) startChannelHealthCheck(reason string) bool {
	h := a.health
	h.mu.Lock()
	if h.running {
		h.mu.Unlock()
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.running, h.cancel, h.done, h.total, h.paused, h.started = true, cancel, 0, 0, false, nowISO()
	h.mu.Unlock()
	go func() {
		defer func() {
			h.mu.Lock()
			h.running, h.cancel, h.paused, h.finished = false, nil, false, nowISO()
			h.mu.Unlock()
			cancel()
		}()
		a.runChannelHealthCheck(ctx, reason)
	}()
	return true
}

func (a *App) runChannelHealthCheck(ctx context.Context, reason string) {
	data, err := os.ReadFile(a.cfg.LiveChannelsM3UPath)
	if err != nil {
		log.Printf("[HEALTH] No channel list to check: %v", err)
		return
	}
	var channels []M3UChannel
	seen := map[string]bool{}
	for _, ch := range parseM3U(string(data)) {
		if ch.URL != "" && isValidHttpStreamURL(ch.URL) && !seen[ch.URL] {
			seen[ch.URL] = true
			channels = append(channels, ch)
		}
	}
	settings := a.getSettings()
	ua := ""
	for _, u := range sourceList(settings, "userAgents") {
		if u.Get("id") == settings.Get("activeUserAgentId") {
			ua = JSString(u.Get("value"))
		}
	}
	a.health.mu.Lock()
	a.health.total = len(channels)
	a.health.mu.Unlock()
	log.Printf("[HEALTH] Checking %d channels (%s).", len(channels), reason)

	failed := 0
	for i, ch := range channels {
		if !a.waitForIdle(ctx) {
			log.Printf("[HEALTH] Check cancelled after %d of %d channels.", i, len(channels))
			return
		}
		res := probeChannel(ctx, ch.URL, ua)
		if !res.ok && ctx.Err() == nil {
			// One retry: a single failure is often a provider hiccup.
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
			}
			if a.waitForIdle(ctx) {
				res = probeChannel(ctx, ch.URL, ua)
			}
		}
		if ctx.Err() != nil {
			log.Printf("[HEALTH] Check cancelled after %d of %d channels.", i, len(channels))
			return
		}
		if !res.ok {
			failed++
			log.Printf("[HEALTH] %s is offline: %s", channelLabel(ch), res.err)
		}
		a.saveHealthResult(ch, res)
		a.health.mu.Lock()
		a.health.done = i + 1
		a.health.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-time.After(healthProbeGap):
		}
	}
	// Forget channels that left the list.
	if len(channels) > 0 {
		args := make([]any, 0, len(channels))
		marks := make([]string, 0, len(channels))
		for _, ch := range channels {
			args = append(args, ch.URL)
			marks = append(marks, "?")
		}
		if _, _, err := a.db.Run("DELETE FROM channel_health WHERE url NOT IN ("+strings.Join(marks, ",")+")", args...); err != nil {
			log.Printf("[HEALTH] Could not prune old results: %v", err)
		}
	}
	log.Printf("[HEALTH] Check finished: %d of %d channels offline.", failed, len(channels))
}

func channelLabel(ch M3UChannel) string {
	if ch.DisplayName != "" {
		return ch.DisplayName
	}
	return ch.Name
}

// waitForIdle blocks while something plays; it returns false when the check is cancelled.
func (a *App) waitForIdle(ctx context.Context) bool {
	for a.playbackActive() {
		a.health.mu.Lock()
		first := !a.health.paused
		a.health.paused = true
		a.health.mu.Unlock()
		if first {
			log.Println("[HEALTH] Playback in progress: pausing the channel check.")
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(healthBusyRecheck):
		}
	}
	a.health.mu.Lock()
	if a.health.paused {
		log.Println("[HEALTH] Server idle again: resuming the channel check.")
	}
	a.health.paused = false
	a.health.mu.Unlock()
	return ctx.Err() == nil
}

var execProbe = func(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "ffprobe", args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if i := strings.LastIndexByte(msg, '\n'); i >= 0 {
			msg = msg[i+1:]
		}
		if msg == "" {
			msg = err.Error()
		}
		return out, fmt.Errorf("%s", msg)
	}
	return out, nil
}

// probeChannel opens the stream with ffprobe and reports its streams.
func probeChannel(parent context.Context, url, userAgent string) healthResult {
	ctx, cancel := context.WithTimeout(parent, healthProbeTimeout)
	defer cancel()
	args := []string{"-v", "error"}
	if userAgent != "" {
		args = append(args, "-user_agent", userAgent)
	}
	args = append(args, "-rw_timeout", "10000000", "-analyzeduration", "5000000", "-probesize", "5000000",
		"-show_entries", "stream=codec_type,codec_name,width,height", "-of", "json", url)
	out, err := execProbe(ctx, args...)
	if ctx.Err() == context.DeadlineExceeded {
		return healthResult{err: "timed out"}
	}
	if err != nil {
		// ffprobe starts its message with the stream URL, which only clutters the badge's tooltip.
		return healthResult{err: strings.TrimPrefix(err.Error(), url+": ")}
	}
	return parseProbeOutput(out)
}

func parseProbeOutput(out []byte) healthResult {
	var probe struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
			CodecName string `json:"codec_name"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &probe); err != nil {
		return healthResult{err: "unreadable ffprobe output"}
	}
	var parts []string
	for _, s := range probe.Streams {
		switch s.CodecType {
		case "video":
			if s.Width > 0 {
				parts = append(parts, fmt.Sprintf("%s %dx%d", s.CodecName, s.Width, s.Height))
			} else {
				parts = append(parts, s.CodecName)
			}
		case "audio":
			parts = append(parts, s.CodecName)
		}
	}
	if len(parts) == 0 {
		return healthResult{err: "no audio or video stream"}
	}
	return healthResult{ok: true, info: strings.Join(parts, ", ")}
}

func (a *App) saveHealthResult(ch M3UChannel, res healthResult) {
	ok, fail := 1, 0
	if !res.ok {
		ok, fail = 0, 1
	}
	_, _, err := a.db.Run(`INSERT INTO channel_health (url, channel_id, channel_name, ok, info, error, checked_at, fail_count) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(url) DO UPDATE SET channel_id = excluded.channel_id, channel_name = excluded.channel_name, ok = excluded.ok, info = excluded.info,
		error = excluded.error, checked_at = excluded.checked_at, fail_count = CASE WHEN excluded.ok = 1 THEN 0 ELSE channel_health.fail_count + 1 END`,
		ch.URL, ch.ID, channelLabel(ch), ok, res.info, res.err, nowISO(), fail)
	if err != nil {
		log.Printf("[HEALTH] Could not save the result for %s: %v", channelLabel(ch), err)
	}
}

func (a *App) healthStatus() OM {
	hour := a.healthHour()
	h := a.health
	h.mu.Lock()
	defer h.mu.Unlock()
	return Obj("running", h.running, "paused", h.paused, "done", h.done, "total", h.total,
		"startedAt", nilIfEmpty(h.started), "finishedAt", nilIfEmpty(h.finished), "hour", hour)
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (a *App) registerChannelHealthRoutes() {
	// Results for the channels the user can see, keyed by stream URL.
	a.Handle("GET", "/api/channels/health", a.requireAuth, func(c *Ctx) bool {
		visible := map[string]bool{}
		if data, err := os.ReadFile(a.cfg.LiveChannelsM3UPath); err == nil {
			raw := string(data)
			if allowed := a.allowedSourcesFor(c); allowed != nil {
				raw = filterM3UForUser(raw, allowed)
			}
			for _, ch := range parseM3U(raw) {
				visible[ch.URL] = true
			}
		}
		rows, err := a.db.All("SELECT url, channel_id, channel_name, ok, info, error, checked_at, fail_count FROM channel_health")
		if err != nil {
			return c.JSON(500, Obj("error", "Could not read channel health."))
		}
		channels := OM{}
		offline := []any{}
		okCount := 0
		for _, r := range rows {
			url := JSString(r.Get("url"))
			if !visible[url] {
				continue
			}
			isOK := Truthy(r.Get("ok"))
			entry := Obj("ok", isOK, "info", r.Get("info"), "error", r.Get("error"), "checkedAt", r.Get("checked_at"), "failCount", r.Get("fail_count"))
			channels.Set(url, entry)
			if isOK {
				okCount++
			} else {
				offline = append(offline, Obj("name", r.Get("channel_name"), "id", r.Get("channel_id"), "error", r.Get("error"), "failCount", r.Get("fail_count")))
			}
		}
		sort.Slice(offline, func(i, j int) bool {
			return strings.ToLower(JSString(offline[i].(OM).Get("name"))) < strings.ToLower(JSString(offline[j].(OM).Get("name")))
		})
		return c.JSON(200, Obj("status", a.healthStatus(), "okCount", okCount, "offline", offline, "channels", channels))
	})

	a.Handle("POST", "/api/admin/channels/health/run", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		if !a.startChannelHealthCheck("requested by " + JSString(getUSession(c.Session, "username"))) {
			return c.JSON(409, Obj("error", "A channel check is already running.", "status", a.healthStatus()))
		}
		return c.JSON(202, Obj("success", true, "status", a.healthStatus()))
	})

	a.Handle("POST", "/api/admin/channels/health/cancel", a.requireAuth, a.requireAdmin, func(c *Ctx) bool {
		a.health.mu.Lock()
		cancel := a.health.cancel
		a.health.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return c.JSON(200, Obj("success", true))
	})
}
