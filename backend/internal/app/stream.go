package app

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// getU returns o[k] or Undefined when the key is absent (JS property access).
func getU(o OM, k string) any {
	if o.Has(k) {
		return o.Get(k)
	}
	return Undefined
}

func findProfile(settings OM, id any) OM {
	for _, key := range []string{"streamProfiles", "castProfiles"} {
		for _, p := range sourceList(settings, key) {
			if p.Get("id") == id {
				return p
			}
		}
	}
	return nil
}

// streamIdentity resolves allowLocalOrAuth: session user, one-time cast token or local network.
// The identity is per request only (never written to the session).
func (a *App) streamIdentity(c *Ctx) (userID, username any, ok bool) {
	if c.Session.LoggedIn() {
		return c.Session.Get("userId"), getUSession(c.Session, "username"), true
	}
	if tok, has := c.Q("castToken"); has && tok != "" {
		a.st.mu.Lock()
		t, found := a.st.castTokens[tok]
		if found {
			delete(a.st.castTokens, tok)
		}
		a.st.mu.Unlock()
		short := tok
		if len(short) > 8 {
			short = short[:8]
		}
		if !found {
			log.Printf("[STREAM_AUTH] Invalid cast token: %s...", short)
			c.Send(401, "Invalid cast token")
			return nil, nil, false
		}
		if t.expiresAt < nowMs() {
			log.Printf("[STREAM_AUTH] Expired cast token: %s...", short)
			c.Send(401, "Expired cast token")
			return nil, nil, false
		}
		log.Printf("[STREAM_AUTH] ✓ Valid cast token for user %s", JSString(t.userID))
		return t.userID, "Cast User", true
	}
	ip := c.RawIP
	if ip == "" {
		ip = c.IP
	}
	if i := strings.IndexByte(ip, ','); i >= 0 {
		ip = strings.TrimSpace(ip[:i])
	}
	log.Printf("[STREAM_AUTH] Checking IP: %s (original: %s)", ip, c.RawIP)
	if strings.HasPrefix(ip, "192.168.") || strings.HasPrefix(ip, "10.") || strings.HasPrefix(ip, "172.16.") || ip == "127.0.0.1" || ip == "::1" || ip == "::ffff:127.0.0.1" {
		log.Printf("[STREAM_AUTH] ✓ Allowing unauthenticated access from local network: %s", ip)
		return int64(1), "Local Network", true
	}
	log.Printf("[STREAM_AUTH] ✗ Unauthorized access attempt from: %s", ip)
	c.Send(401, "Authentication required")
	return nil, nil, false
}

func getUSession(s *Session, k string) any {
	if s.Data.Has(k) {
		return s.Data.Get(k)
	}
	return Undefined
}

var reFfmpegLevel = regexp.MustCompile(`(?i)\[(warning|info|verbose)\]`)

// subscribe registers a client of a running transcode; the returned channel closes when ffmpeg ends
// or the client lags too far behind.
func (p *streamProc) subscribe() (int, chan []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ch := make(chan []byte, 512)
	id := p.nextSub
	p.nextSub++
	if p.subs == nil {
		p.subs = map[int]chan []byte{}
	}
	select {
	case <-p.done:
		close(ch)
	default:
		p.subs[id] = ch
	}
	return id, ch
}

func (p *streamProc) unsubscribe(id int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ch, ok := p.subs[id]; ok {
		delete(p.subs, id)
		close(ch)
	}
}

// pump copies ffmpeg stdout to every subscriber (data is dropped while nobody listens).
func (p *streamProc) pump(r io.Reader) {
	buf := make([]byte, 64*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			p.mu.Lock()
			for id, ch := range p.subs {
				select {
				case ch <- chunk:
				default:
					log.Printf("[STREAM] Client %d of %s is too slow; dropping it.", id, p.StreamKey)
					delete(p.subs, id)
					close(ch)
				}
			}
			p.mu.Unlock()
		}
		if err != nil {
			break
		}
	}
	p.mu.Lock()
	close(p.done)
	for id, ch := range p.subs {
		delete(p.subs, id)
		close(ch)
	}
	p.mu.Unlock()
}

// serveSubscriber streams chunks to the client until the stream ends or the client leaves.
// It reports whether any byte was written.
func serveSubscriber(c *Ctx, ch chan []byte) bool {
	wrote := false
	ctx := c.R.Context()
	for {
		select {
		case <-ctx.Done():
			return wrote
		case chunk, ok := <-ch:
			if !ok {
				return wrote
			}
			if _, err := c.W.Write(chunk); err != nil {
				return true
			}
			wrote = true
			c.W.Flush()
		}
	}
}

func (a *App) releaseStreamRef(p *streamProc, label string) {
	p.mu.Lock()
	p.references--
	p.lastAccess = nowMs()
	refs := p.references
	p.mu.Unlock()
	log.Printf("[STREAM] Client closed connection for %s stream %s. Decrementing ref count.", label, p.StreamKey)
	if refs <= 0 {
		log.Printf("[STREAM] Last client disconnected. Ref count is 0. Process for PID: %d will be cleaned up by the janitor.", p.pid())
	}
}

func (a *App) registerStreamRoutes() {
	// HEAD /stream: content type probe for cast receivers (no ffmpeg spawned). Registered before
	// GET /stream, which would otherwise answer HEAD (as Express does) and start a transcode.
	a.Handle("HEAD", "/stream", func(c *Ctx) bool {
		if _, _, ok := a.streamIdentity(c); !ok {
			return false
		}
		var pid any = Undefined
		if v, ok := c.Q("profileId"); ok {
			pid = v
		}
		profile := findProfile(a.getSettings(), pid)
		if profile == nil {
			return c.NoContent(404)
		}
		if strings.Contains(JSString(profile.Get("command")), "-f mp4") {
			c.W.Header().Set("Content-Type", "video/mp4")
		} else {
			c.W.Header().Set("Content-Type", "video/mp2t")
		}
		c.W.Header().Set("Access-Control-Allow-Origin", "*")
		c.W.Header().Set("Access-Control-Expose-Headers", "Content-Type, Content-Length")
		return c.NoContent(200)
	})

	a.Handle("GET", "/stream", func(c *Ctx) bool {
		userID, username, ok := a.streamIdentity(c)
		if !ok {
			return false
		}
		q := c.R.URL.Query()
		streamURL := q.Get("url")
		if streamURL == "" || !isValidHttpStreamURL(streamURL) {
			return c.Send(400, "Error: Valid http(s) `url` query parameter is required.")
		}
		var profileID any = Undefined
		if q.Has("profileId") {
			profileID = q.Get("profileId")
		}
		var userAgentID any = Undefined
		if q.Has("userAgentId") {
			userAgentID = q.Get("userAgentId")
		}
		vodName, vodLogo := q.Get("vodName"), q.Get("vodLogo")
		clientIP := cleanClientIP(c.RawIP)
		clientInfo := parseClientPlatform(c.R.Header.Get("User-Agent"))
		seekSec := math.NaN()
		isSeek := false
		if q.Has("startTime") {
			if f, ok := parseFloatJS(q.Get("startTime")); ok {
				seekSec, isSeek = f, true
			}
		}
		baseKey := fmt.Sprintf("%s::%s::%s", JSString(userID), streamURL, JSString(profileID))
		key := baseKey
		if isSeek {
			key = fmt.Sprintf("%s::%d", baseKey, int64(math.Floor(seekSec)))
			a.st.mu.Lock()
			for _, k := range append([]string(nil), a.st.streamOrder...) {
				if strings.HasPrefix(k, baseKey) && k != key {
					log.Printf("[STREAM] User seeking to %ss. Terminating previous stream: %s", jsNumber(seekSec), k)
					a.st.streams[k].kill()
					a.st.deleteStream(k)
				}
			}
			a.st.mu.Unlock()
		}

		a.st.mu.Lock()
		existing := a.st.streams[key]
		a.st.mu.Unlock()
		if existing != nil {
			existing.mu.Lock()
			existing.references++
			existing.lastAccess = nowMs()
			refs := existing.references
			existing.mu.Unlock()
			log.Printf("[STREAM] Existing stream requested. Key: %s. New ref count: %d.", key, refs)
			c.W.Header().Set("Content-Type", existing.contentType)
			id, ch := existing.subscribe()
			serveSubscriber(c, ch)
			existing.unsubscribe(id)
			a.releaseStreamRef(existing, "existing")
			return false
		}

		log.Printf("[STREAM] New request: URL=%s, ProfileID=%s, UserAgentID=%s", streamURL, JSString(profileID), JSString(userAgentID))
		settings := a.getSettings()
		profile := findProfile(settings, profileID)
		if profile == nil {
			log.Printf("[STREAM] Stream profile with ID %q not found in settings.", JSString(profileID))
			return c.Send(404, fmt.Sprintf("Error: Stream profile with ID \"%s\" not found.", JSString(profileID)))
		}
		command := JSString(profile.Get("command"))
		if command == "redirect" {
			log.Printf("[STREAM] Redirecting to stream URL: %s", streamURL)
			return c.redirect(302, streamURL)
		}
		var ua OM
		for _, u := range sourceList(settings, "userAgents") {
			if u.Get("id") == userAgentID {
				ua = u
				break
			}
		}
		if ua == nil {
			log.Printf("[STREAM] User agent with ID %q not found in settings.", JSString(userAgentID))
			return c.Send(404, fmt.Sprintf("Error: User agent with ID \"%s\" not found.", JSString(userAgentID)))
		}
		var channelName, channelID, channelLogo any
		if vodName != "" {
			channelName = vodName
			if vodLogo != "" {
				channelLogo = vodLogo
			}
			log.Printf("[STREAM] VOD stream detected for logging: Name='%s'", vodName)
		} else {
			data, _ := os.ReadFile(a.cfg.LiveChannelsM3UPath)
			channelName = "Direct Stream"
			for _, ch := range parseM3U(string(data)) {
				if ch.URL == streamURL {
					channelName = ch.DisplayName
					if channelName == "" {
						channelName = ch.Name
					}
					channelID, channelLogo = ch.ID, ch.Logo
					break
				}
			}
		}
		profileName := profile.Get("name")
		log.Printf("[STREAM] Using Profile='%s' (ID=%s), UserAgent='%s'", JSString(profileName), JSString(profile.Get("id")), JSString(ua.Get("name")))
		profileCmd := command
		if isSeek && seekSec > 0 {
			fl := int64(math.Floor(seekSec))
			if strings.Contains(profileCmd, `-i "{streamUrl}"`) {
				profileCmd = strings.Replace(profileCmd, `-i "{streamUrl}"`, fmt.Sprintf(`-ss %d -i "{streamUrl}"`, fl), 1)
			} else if strings.Contains(profileCmd, "{streamUrl}") {
				profileCmd = strings.Replace(profileCmd, "{streamUrl}", fmt.Sprintf("-ss %d {streamUrl}", fl), 1)
			}
		}
		uaValue := JSString(ua.Get("value"))
		args := buildSafeFfmpegArgs("-v level+"+JSString(getU(settings, "playerLogLevel"))+" "+profileCmd,
			[][2]string{{"{streamUrl}", streamURL}, {"{userAgent}", uaValue}, {"{clientUserAgent}", uaValue}})
		log.Printf("[STREAM] FFmpeg command args: ffmpeg %s", strings.Join(args, " "))

		cmd := exec.Command("ffmpeg", args...)
		stdout, _ := cmd.StdoutPipe()
		stderr, _ := cmd.StderrPipe()
		startTime := nowISO()
		var mediaTypeQ any = Undefined
		if q.Has("mediaType") {
			mediaTypeQ = q.Get("mediaType")
		}
		var vodNameV any
		if vodName != "" {
			vodNameV = vodName
		}
		mediaType := inferStreamMediaType(mediaTypeQ, vodNameV, channelID, channelName, streamURL)
		if err := cmd.Start(); err != nil {
			log.Printf("[STREAM] Failed to start ffmpeg process for %s: %v", key, err)
			return c.Send(500, "Failed to start streaming service. Check server logs.")
		}
		p := &streamProc{cmd: cmd, contentType: contentTypeFor(command), StreamKey: key, UserID: userID, Username: username, ChannelID: channelID, ChannelName: channelName,
			ChannelLogo: channelLogo, StreamProfileName: profileName, StartTime: startTime, ClientIP: clientIP, ClientInfo: clientInfo,
			MediaType: mediaType, references: 1, lastAccess: nowMs(), done: make(chan struct{})}
		id, ch := p.subscribe()
		historyID, _, err := a.db.Run(`INSERT INTO stream_history (user_id, username, channel_id, channel_name, start_time, status, client_ip, channel_logo, stream_profile_name, media_type, client_info) VALUES (?, ?, ?, ?, ?, 'playing', ?, ?, ?, ?, ?)`,
			sqlArg(userID), sqlArg(username), sqlArg(channelID), sqlArg(channelName), startTime, clientIP, sqlArg(channelLogo), sqlArg(profileName), mediaType, clientInfo)
		if err != nil {
			log.Printf("[STREAM_HISTORY] Error logging stream start: %v", err)
		} else {
			p.HistoryID = historyID
			log.Printf("[STREAM_HISTORY] Logged stream start with history ID: %d", historyID)
			a.st.mu.Lock()
			a.st.setStream(key, p)
			a.st.mu.Unlock()
			log.Printf("[STREAM] Started FFMPEG process with PID: %d for user %s for stream key: %s.", p.pid(), JSString(userID), key)
			a.broadcastAdminUpdate()
		}
		go func() {
			sc := bufio.NewScanner(stderr)
			sc.Buffer(make([]byte, 64*1024), 1024*1024)
			for sc.Scan() {
				text := strings.TrimSpace(sc.Text())
				if text == "" {
					continue
				}
				if reFfmpegLevel.MatchString(text) {
					log.Printf("[FFMPEG] Stream: %s - %s", key, text)
				} else {
					log.Printf("[FFMPEG_ERROR] Stream: %s - %s", key, text)
				}
			}
		}()
		go func() {
			p.pump(stdout)
			code := 0
			if err := cmd.Wait(); err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					code = ee.ExitCode()
				}
			}
			log.Printf("[STREAM] ffmpeg process for %s exited with code %d", key, code)
			a.st.mu.Lock()
			cur := a.st.streams[key]
			if cur == p {
				a.st.deleteStream(key)
			}
			a.st.mu.Unlock()
			if cur == p {
				a.endHistory(p.HistoryID, p.StartTime, time.Now())
			}
			a.broadcastAdminUpdate()
		}()
		c.W.Header().Set("Content-Type", p.contentType)
		if p.contentType == "video/mp4" {
			log.Println("[STREAM] Setting Content-Type: video/mp4")
		}
		wrote := serveSubscriber(c, ch)
		p.unsubscribe(id)
		if !wrote && c.R.Context().Err() == nil {
			c.W.Header().Del("Content-Type")
			return c.Send(500, "FFmpeg stream ended unexpectedly or failed to start.")
		}
		a.st.mu.Lock()
		registered := a.st.streams[key] == p
		a.st.mu.Unlock()
		if registered {
			a.releaseStreamRef(p, "new")
		} else if c.R.Context().Err() != nil {
			log.Printf("[STREAM] Client closed connection for %s, but no process was found in the map.", key)
		}
		return false
	})

	a.Handle("POST", "/api/cast/generate-token", a.requireAuth, func(c *Ctx) bool {
		b := c.BodyMap()
		streamURL := getU(b, "streamUrl")
		if !Truthy(streamURL) {
			return c.JSON(400, Obj("error", "streamUrl is required"))
		}
		buf := make([]byte, 32)
		_, _ = rand.Read(buf)
		tok := hex.EncodeToString(buf)
		userID := c.Session.Get("userId")
		a.st.mu.Lock()
		a.st.castTokens[tok] = &castToken{userID: userID, streamURL: streamURL, expiresAt: nowMs() + 5*60*1000}
		a.st.mu.Unlock()
		time.AfterFunc(5*time.Minute, func() {
			a.st.mu.Lock()
			delete(a.st.castTokens, tok)
			a.st.mu.Unlock()
			log.Printf("[CAST_TOKEN] Token expired and removed: %s...", tok[:8])
		})
		log.Printf("[CAST_TOKEN] Generated token for user %s, expires in 5 minutes", JSString(userID))
		return c.JSON(200, Obj("token", tok))
	})

	a.Handle("POST", "/api/stream/stop", a.requireAuth, func(c *Ctx) bool {
		b := c.BodyMap()
		streamURL, profileID := getU(b, "url"), getU(b, "profileId")
		if !Truthy(streamURL) {
			return c.JSON(400, Obj("error", "Stream URL is required to stop the stream."))
		}
		uid := JSString(c.Session.Get("userId"))
		a.st.mu.Lock()
		var key string
		if Truthy(profileID) {
			full := uid + "::" + JSString(streamURL) + "::" + JSString(profileID)
			key = full
			if _, ok := a.st.streams[full]; !ok {
				for _, k := range a.st.streamOrder {
					if strings.HasPrefix(k, full) {
						key = k
						break
					}
				}
			}
		} else {
			partial := uid + "::" + JSString(streamURL)
			key = partial
			if _, ok := a.st.streams[partial]; !ok {
				for _, k := range a.st.streamOrder {
					if strings.HasPrefix(k, partial+"::") {
						key = k
						break
					}
				}
			}
		}
		p := a.st.streams[key]
		if p == nil {
			a.st.mu.Unlock()
			log.Printf("[STREAM_STOP_API] Received stop request for user %s, but no active stream was found for key (or partial match): %s", uid, key)
			return c.JSON(200, Obj("success", true, "message", "No active stream to stop."))
		}
		log.Printf("[STREAM_STOP_API] Received request to stop stream for user %s. Key: %s", uid, key)
		p.mu.Lock()
		refs := p.references
		p.mu.Unlock()
		if refs > 1 {
			a.st.mu.Unlock()
			log.Printf("[STREAM_STOP_API] Stream %s has %d active references. NOT terminating process.", key, refs)
			return c.JSON(200, Obj("success", true, "message", "Stream kept alive for other active clients."))
		}
		log.Printf("[STREAM_STOP_API] No other references. Terminating process for key: %s", key)
		p.kill()
		a.st.deleteStream(key)
		a.st.mu.Unlock()
		a.endHistory(p.HistoryID, p.StartTime, time.Now())
		a.broadcastAdminUpdate()
		log.Printf("[STREAM_STOP_API] Successfully terminated process for key: %s", key)
		return c.JSON(200, Obj("success", true, "message", fmt.Sprintf("Stream process for %s terminated.", key)))
	})

	a.Handle("POST", "/api/activity/start-redirect", a.requireAuth, func(c *Ctx) bool {
		b := c.BodyMap()
		userID, username := c.Session.Get("userId"), getUSession(c.Session, "username")
		clientIP := cleanClientIP(c.RawIP)
		clientInfo := parseClientPlatform(c.R.Header.Get("User-Agent"))
		startTime := nowISO()
		mediaType := inferStreamMediaType(getU(b, "mediaType"), Undefined, getU(b, "channelId"), getU(b, "channelName"), getU(b, "streamUrl"))
		historyID, _, err := a.db.Run(`INSERT INTO stream_history (user_id, username, channel_id, channel_name, start_time, status, client_ip, channel_logo, stream_profile_name, media_type, client_info) VALUES (?, ?, ?, ?, ?, 'playing', ?, ?, ?, ?, ?)`,
			sqlArg(userID), sqlArg(username), sqlArg(b.Get("channelId")), sqlArg(b.Get("channelName")), startTime, clientIP, sqlArg(b.Get("channelLogo")), "Redirect", mediaType, clientInfo)
		if err != nil {
			log.Printf("[REDIRECT_LOG] Error logging redirect stream start: %v", err)
			return c.JSON(500, Obj("error", "Could not log stream start."))
		}
		log.Printf("[REDIRECT_LOG] Logged redirect stream start for user %s with history ID: %d", JSString(username), historyID)
		key := fmt.Sprintf("%s::%d", JSString(userID), historyID)
		a.st.mu.Lock()
		a.st.setRedirect(key, &redirectStream{StreamKey: key, UserID: userID, Username: username, ChannelID: b.Get("channelId"), ChannelName: b.Get("channelName"),
			ChannelLogo: b.Get("channelLogo"), StartTime: startTime, LastHeartbeat: nowMs(), ClientIP: clientIP, ClientInfo: clientInfo, MediaType: mediaType, HistoryID: historyID})
		a.st.mu.Unlock()
		a.broadcastAdminUpdate()
		return c.JSON(201, Obj("success", true, "historyId", historyID))
	})

	a.Handle("POST", "/api/activity/heartbeat", a.requireAuth, func(c *Ctx) bool {
		hid := getU(c.BodyMap(), "historyId")
		if !Truthy(hid) {
			return c.JSON(400, Obj("error", "History ID is required for heartbeat."))
		}
		key := JSString(c.Session.Get("userId")) + "::" + JSString(hid)
		a.st.mu.Lock()
		r := a.st.redirects[key]
		if r != nil {
			r.LastHeartbeat = nowMs()
		}
		a.st.mu.Unlock()
		return c.JSON(200, Obj("success", true, "active", r != nil))
	})

	a.Handle("POST", "/api/activity/stop-redirect", a.requireAuth, func(c *Ctx) bool {
		hid := getU(c.BodyMap(), "historyId")
		if !Truthy(hid) {
			return c.JSON(400, Obj("error", "History ID is required."))
		}
		key := JSString(c.Session.Get("userId")) + "::" + JSString(hid)
		a.st.mu.Lock()
		removed := a.st.deleteRedirect(key)
		a.st.mu.Unlock()
		if removed {
			a.broadcastAdminUpdate()
		}
		end := time.Now()
		row, err := a.db.Get("SELECT start_time FROM stream_history WHERE id = ? AND user_id = ?", sqlArg(hid), sqlArg(c.Session.Get("userId")))
		if err != nil || row == nil {
			return c.JSON(200, Obj("success", true, "message", "Stream stopped, history record not found."))
		}
		st, _ := time.Parse(time.RFC3339Nano, JSString(row.Get("start_time")))
		dur := int64(math.Round(float64(end.Sub(st).Milliseconds()) / 1000))
		for attempt := 0; ; attempt++ {
			_, _, err := a.db.Run("UPDATE stream_history SET end_time = ?, duration_seconds = ?, status = 'stopped' WHERE id = ? AND end_time IS NULL", isoTime(end), dur, sqlArg(hid))
			if err == nil {
				log.Printf("[REDIRECT_LOG] Logged redirect stream end for history ID: %s", JSString(hid))
				return c.JSON(200, Obj("success", true))
			}
			delays := []int{250, 600, 1200}
			if attempt >= len(delays) {
				log.Printf("[REDIRECT_LOG] Could not update stream_history after retries for history ID %s: %v", JSString(hid), err)
				return c.JSON(200, Obj("success", true, "warning", "Stream stopped; history log deferred."))
			}
			time.Sleep(time.Duration(delays[attempt]) * time.Millisecond)
		}
	})
}

// redirect mirrors res.redirect(status, url).
func (c *Ctx) redirect(code int, target string) bool {
	c.W.Header().Set("Location", encodeURL(target))
	body := fmt.Sprintf("<p>%s. Redirecting to %s</p>", http.StatusText(code), escapeHTML(encodeURL(target)))
	if !strings.Contains(c.R.Header.Get("Accept"), "html") {
		c.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
		body = fmt.Sprintf("%s. Redirecting to %s", http.StatusText(code), encodeURL(target))
	}
	if c.R.Method == "HEAD" {
		return c.NoContent(code)
	}
	return c.Send(code, body)
}

// encodeURL mirrors the encodeurl package (keeps reserved characters and existing escapes).
func encodeURL(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			b.WriteByte(ch)
			continue
		}
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || strings.IndexByte("!#$&'()*+,-./:;=?@[]_~", ch) >= 0 {
			b.WriteByte(ch)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", ch)
	}
	return b.String()
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func escapeHTML(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;").Replace(s)
}

func contentTypeFor(command string) string {
	if strings.Contains(command, "-f mp4") {
		return "video/mp4"
	}
	return "video/mp2t"
}
