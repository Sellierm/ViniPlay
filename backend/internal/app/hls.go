package app

// HLS output for clients without Media Source Extensions for MPEG-TS (iPhone Safari, iOS PWAs).
// The stream profile's ffmpeg command is reused with its output switched from "pipe:1" to an
// HLS playlist on disk; the "redirect" profile becomes a light remux (video copy, audio to AAC).
// Sessions are registered as regular transcoded streams, so live activity, /api/stream/stop,
// admin stop and the inactivity janitor apply unchanged.

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type hlsSession struct {
	id   string
	key  string
	dir  string
	proc *streamProc
	vod  bool
}

type hlsRegistry struct {
	mu       sync.Mutex
	sessions map[string]*hlsSession // by id
	dirs     map[string]string      // segment directory by session id, kept a while after the session ends
}

func newHLSRegistry() *hlsRegistry {
	return &hlsRegistry{sessions: map[string]*hlsSession{}, dirs: map[string]string{}}
}

// newDir creates the segment directory of a starting session. The same user, URL and profile always
// give the same id, so each session gets its own directory: removing the one of an ended session
// must not touch the session that replaced it.
func (r *hlsRegistry) newDir(root, id string) (string, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(root, id+"-")
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	r.dirs[id] = dir
	r.mu.Unlock()
	return dir, nil
}

// segmentDir returns the directory of the latest session with this id, or "".
func (r *hlsRegistry) segmentDir(id string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dirs[id]
}

func (r *hlsRegistry) removeDir(id, dir string) {
	r.mu.Lock()
	if r.dirs[id] == dir {
		delete(r.dirs, id)
	}
	r.mu.Unlock()
	_ = os.RemoveAll(dir)
}

var reHlsSegment = regexp.MustCompile(`^seg_[0-9]{5}\.(ts|m4s)$`)

// hlsArgs turns profile arguments ending in "-f <fmt> ... pipe:1" into HLS output arguments.
func hlsArgs(args []string, dir string, vod bool) []string {
	out := make([]string, 0, len(args)+16)
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "pipe:1" || args[i] == "-":
			continue
		case (args[i] == "-f" || args[i] == "-movflags") && i+1 < len(args) && i > indexOf(args, "-i"):
			i++ // drop the output container and its mp4 flags
			continue
		}
		out = append(out, args[i])
	}
	flags := "delete_segments+independent_segments+omit_endlist"
	listSize := "10"
	extra := []string{}
	if vod {
		// Keep every segment so the viewer can seek back within what has been produced.
		flags, listSize = "independent_segments", "0"
		extra = []string{"-hls_playlist_type", "event"}
	}
	joined := " " + strings.Join(out, " ") + " "
	if !strings.Contains(joined, " -c:v copy ") && !strings.Contains(joined, " -c copy ") && !strings.Contains(joined, " -vcodec copy ") {
		// Encoders default to long GOPs; segments can only be cut on keyframes.
		out = append(out, "-force_key_frames", "expr:gte(t,n_forced*2)")
	}
	out = append(out, "-f", "hls", "-hls_time", "2", "-hls_list_size", listSize, "-hls_flags", flags)
	out = append(out, extra...)
	return append(out, "-hls_segment_filename", filepath.Join(dir, "seg_%05d.ts"), filepath.Join(dir, "index.m3u8"))
}

func indexOf(list []string, v string) int {
	for i, s := range list {
		if s == v {
			return i
		}
	}
	return -1
}

// waitForPlaylist waits until ffmpeg has written a playlist that lists at least one segment.
func waitForPlaylist(path string, done <-chan struct{}, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil && strings.Contains(string(data), "#EXTINF") {
			return true
		}
		select {
		case <-done:
			return false
		case <-time.After(200 * time.Millisecond):
		}
	}
	return false
}

func (a *App) touchHLS(s *hlsSession) {
	s.proc.mu.Lock()
	s.proc.lastAccess = nowMs()
	s.proc.mu.Unlock()
}

func (a *App) registerHLSRoutes() {
	reg := newHLSRegistry()

	// GET /hls/stream.m3u8 takes the same query as /stream. Safari re-requests this URL to refresh a
	// live playlist, so an existing session for the same user, URL and profile is reused.
	a.Handle("GET", "/hls/stream.m3u8", func(c *Ctx) bool {
		userID, username, ok := a.streamIdentity(c)
		if !ok {
			return false
		}
		q := c.R.URL.Query()
		streamURL := q.Get("url")
		if streamURL == "" || !isValidHttpStreamURL(streamURL) {
			return c.Send(400, "Error: Valid http(s) `url` query parameter is required.")
		}
		profileID, userAgentID := q.Get("profileId"), q.Get("userAgentId")
		vodName, vodLogo := q.Get("vodName"), q.Get("vodLogo")
		vod := vodName != "" || q.Get("mediaType") == "movie" || q.Get("mediaType") == "series"
		seek := 0.0
		if f, ok := parseFloatJS(q.Get("startTime")); ok && f > 0 {
			seek = math.Floor(f)
		}
		key := fmt.Sprintf("%s::%s::%s::hls", JSString(userID), streamURL, profileID)
		if seek > 0 {
			key += fmt.Sprintf("::%d", int64(seek))
		}
		sum := sha256.Sum256([]byte(key))
		sid := hex.EncodeToString(sum[:8])

		reg.mu.Lock()
		s := reg.sessions[sid]
		reg.mu.Unlock()
		if s != nil {
			select {
			case <-s.proc.done:
				s = nil // ffmpeg ended (stopped by the janitor or an admin): start over
			default:
			}
		}
		if s == nil {
			settings := a.getSettings()
			profile := findProfile(settings, profileID)
			if profile == nil {
				return c.Send(404, fmt.Sprintf("Error: Stream profile with ID \"%s\" not found.", profileID))
			}
			var ua OM
			for _, u := range sourceList(settings, "userAgents") {
				if JSString(u.Get("id")) == userAgentID {
					ua = u
					break
				}
			}
			if ua == nil {
				return c.Send(404, fmt.Sprintf("Error: User agent with ID \"%s\" not found.", userAgentID))
			}
			command := JSString(profile.Get("command"))
			if command == "redirect" {
				command = `-user_agent "{userAgent}" -i "{streamUrl}" -map 0:v:0? -map 0:a:0? -c:v copy -c:a aac -b:a 160k -f mpegts pipe:1`
			}
			if seek > 0 {
				command = strings.Replace(command, `-i "{streamUrl}"`, fmt.Sprintf(`-ss %d -i "{streamUrl}"`, int64(seek)), 1)
			}
			dir, err := reg.newDir(filepath.Join(a.cfg.DataDir, "hls"), sid)
			if err != nil {
				log.Printf("[HLS] Failed to create the segment directory of %s: %v", sid, err)
				return c.Send(500, "Failed to start streaming service. Check server logs.")
			}
			uaValue := JSString(ua.Get("value"))
			args := hlsArgs(buildSafeFfmpegArgs("-v level+"+JSString(getU(settings, "playerLogLevel"))+" "+command,
				[][2]string{{"{streamUrl}", streamURL}, {"{userAgent}", uaValue}, {"{clientUserAgent}", uaValue}}), dir, vod)
			log.Printf("[HLS] Starting session %s: ffmpeg %s", sid, strings.Join(args, " "))
			cmd := exec.Command("ffmpeg", args...)
			stderr, _ := cmd.StderrPipe()
			if err := cmd.Start(); err != nil {
				log.Printf("[HLS] Failed to start ffmpeg for %s: %v", key, err)
				reg.removeDir(sid, dir)
				return c.Send(500, "Failed to start streaming service. Check server logs.")
			}
			var channelName, channelID, channelLogo any = "Direct Stream", nil, nil
			if vodName != "" {
				channelName = vodName
				if vodLogo != "" {
					channelLogo = vodLogo
				}
			} else {
				data, _ := os.ReadFile(a.cfg.LiveChannelsM3UPath)
				for _, ch := range parseM3U(string(data)) {
					if ch.URL == streamURL {
						channelName = ch.DisplayName
						if ch.DisplayName == "" {
							channelName = ch.Name
						}
						channelID, channelLogo = ch.ID, ch.Logo
						break
					}
				}
			}
			var mediaTypeQ any = Undefined
			if q.Has("mediaType") {
				mediaTypeQ = q.Get("mediaType")
			}
			var vodNameV any
			if vodName != "" {
				vodNameV = vodName
			}
			profileName := JSString(profile.Get("name")) + " (HLS)"
			startTime := nowISO()
			p := &streamProc{cmd: cmd, contentType: "application/vnd.apple.mpegurl", StreamKey: key, UserID: userID, Username: username,
				ChannelID: channelID, ChannelName: channelName, ChannelLogo: channelLogo, StreamProfileName: profileName, StartTime: startTime,
				ClientIP: cleanClientIP(c.RawIP), ClientInfo: parseClientPlatform(c.R.Header.Get("User-Agent")),
				MediaType: inferStreamMediaType(mediaTypeQ, vodNameV, channelID, channelName, streamURL), lastAccess: nowMs(), done: make(chan struct{})}
			if id, _, err := a.db.Run(`INSERT INTO stream_history (user_id, username, channel_id, channel_name, start_time, status, client_ip, channel_logo, stream_profile_name, media_type, client_info) VALUES (?, ?, ?, ?, ?, 'playing', ?, ?, ?, ?, ?)`,
				sqlArg(userID), sqlArg(username), sqlArg(channelID), sqlArg(channelName), startTime, p.ClientIP, sqlArg(channelLogo), profileName, p.MediaType, p.ClientInfo); err == nil {
				p.HistoryID = id
			} else {
				log.Printf("[STREAM_HISTORY] Error logging HLS stream start: %v", err)
			}
			s = &hlsSession{id: sid, key: key, dir: dir, proc: p, vod: vod}
			a.st.mu.Lock()
			a.st.setStream(key, p)
			a.st.mu.Unlock()
			reg.mu.Lock()
			reg.sessions[sid] = s
			reg.mu.Unlock()
			a.broadcastAdminUpdate()
			go func() {
				sc := bufio.NewScanner(stderr)
				for sc.Scan() {
					log.Printf("[HLS][%s] %s", sid, sc.Text())
				}
			}()
			go func(s *hlsSession) {
				_ = cmd.Wait()
				close(p.done)
				log.Printf("[HLS] Session %s ended.", s.id)
				a.st.mu.Lock()
				cur := a.st.streams[key] == p
				if cur {
					a.st.deleteStream(key)
				}
				a.st.mu.Unlock()
				if cur {
					a.endHistory(p.HistoryID, p.StartTime, time.Now())
					a.broadcastAdminUpdate()
				}
				reg.mu.Lock()
				if reg.sessions[s.id] == s {
					delete(reg.sessions, s.id)
				}
				reg.mu.Unlock()
				// Give players a moment to fetch the last segments before removing them.
				time.AfterFunc(30*time.Second, func() { reg.removeDir(s.id, s.dir) })
			}(s)
		}
		a.touchHLS(s)
		playlist := filepath.Join(s.dir, "index.m3u8")
		if !waitForPlaylist(playlist, s.proc.done, 25*time.Second) {
			return c.Send(502, "HLS stream failed to start.")
		}
		data, err := os.ReadFile(playlist)
		if err != nil {
			return c.Send(502, "HLS stream failed to start.")
		}
		var b strings.Builder
		for _, line := range strings.Split(string(data), "\n") {
			if line != "" && !strings.HasPrefix(line, "#") {
				line = "/hls/" + s.id + "/" + filepath.Base(line)
			}
			b.WriteString(line + "\n")
		}
		setNoCacheCORS(c, "application/vnd.apple.mpegurl")
		return c.Send(200, strings.TrimSuffix(b.String(), "\n"))
	})

	a.Handle("GET", "/hls/:sid/:file", func(c *Ctx) bool {
		if _, _, ok := a.streamIdentity(c); !ok {
			return false
		}
		sid, file := c.Params["sid"], c.Params["file"]
		if !reHlsSegment.MatchString(file) || len(sid) != 16 {
			return c.Send(400, "Invalid segment.")
		}
		reg.mu.Lock()
		s := reg.sessions[sid]
		reg.mu.Unlock()
		if s != nil {
			a.touchHLS(s)
		}
		dir := reg.segmentDir(sid)
		if dir == "" {
			return c.Send(404, "Segment not found.")
		}
		f, err := os.Open(filepath.Join(dir, file))
		if err != nil {
			return c.Send(404, "Segment not found.")
		}
		defer f.Close()
		setNoCacheCORS(c, "video/mp2t")
		st, _ := f.Stat()
		c.W.Header().Set("Content-Length", fmt.Sprint(st.Size()))
		c.W.WriteHeader(200)
		_, _ = f.WriteTo(c.W)
		return false
	})
}

// cleanupHLSDir removes leftovers of sessions from a previous run.
func (a *App) cleanupHLSDir() {
	_ = os.RemoveAll(filepath.Join(a.cfg.DataDir, "hls"))
}
