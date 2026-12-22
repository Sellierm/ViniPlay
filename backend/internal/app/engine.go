package app

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ---------------------------------------------------------------- runtime state (src/state.js)

// streamProc is a viewer session: one user's playback of a stream key, shared by that user's
// connections to it. /stream sessions read from a transcoder (possibly shared with other users);
// HLS sessions own their ffmpeg process (cmd).
type streamProc struct {
	cmd               *exec.Cmd
	tc                *transcoder
	contentType       string
	StreamKey         string
	UserID            any
	Username          any
	ChannelID         any
	ChannelName       any
	ChannelLogo       any
	StreamProfileName any
	StartTime         string
	HistoryID         int64
	ClientIP          string
	ClientInfo        string
	MediaType         string
	references        int
	lastAccess        int64

	mu      sync.Mutex
	done    chan struct{} // HLS: ffmpeg ended; /stream: the session ended (see end)
	endOnce sync.Once
}

// end closes a /stream session's done channel once; detach also releases its transcoder.
func (p *streamProc) end(detach bool) {
	p.endOnce.Do(func() {
		close(p.done)
		if detach && p.tc != nil {
			p.tc.release()
		}
	})
}

// redirectStream is a direct (non-transcoded) playback tracked through heartbeats.
type redirectStream struct {
	StreamKey     string
	UserID        any
	Username      any
	ChannelID     any
	ChannelName   any
	ChannelLogo   any
	StartTime     string
	LastHeartbeat int64
	ClientIP      string
	ClientInfo    string
	MediaType     string
	HistoryID     int64
}

type sseClient struct {
	id      int64
	w       http.ResponseWriter
	isAdmin bool
	mu      sync.Mutex
}

func (c *sseClient) write(msg string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, _ = io.WriteString(c.w, msg)
	if f, ok := c.w.(http.Flusher); ok {
		f.Flush()
	}
}

type castToken struct {
	userID    any
	streamURL any
	expiresAt int64
}

// engineState groups the in-memory state shared by the streaming, DVR and admin code.
type engineState struct {
	mu              sync.Mutex
	streams         map[string]*streamProc
	streamOrder     []string // insertion order, like a JavaScript Map
	redirects       map[string]*redirectStream
	redirectOrder   []string
	sseClients      map[string][]*sseClient // key: JSString(userId)
	sseOrder        []string
	castTokens      map[string]*castToken
	transcoders     map[string]*transcoder // shareable transcodes by share key
	nextSSEClientID int64
	hardware        *hardwareInfo
}

func newEngineState() *engineState {
	return &engineState{
		streams:     map[string]*streamProc{},
		redirects:   map[string]*redirectStream{},
		sseClients:  map[string][]*sseClient{},
		castTokens:  map[string]*castToken{},
		transcoders: map[string]*transcoder{},
		hardware:    &hardwareInfo{},
	}
}

func removeKey(order []string, key string) []string {
	for i, k := range order {
		if k == key {
			return append(order[:i], order[i+1:]...)
		}
	}
	return order
}

// setStream / deleteStream keep insertion order (caller holds mu).
func (e *engineState) setStream(key string, p *streamProc) {
	if _, ok := e.streams[key]; !ok {
		e.streamOrder = append(e.streamOrder, key)
	}
	e.streams[key] = p
}

func (e *engineState) deleteStream(key string) {
	if _, ok := e.streams[key]; ok {
		delete(e.streams, key)
		e.streamOrder = removeKey(e.streamOrder, key)
	}
}

func (e *engineState) setRedirect(key string, r *redirectStream) {
	if _, ok := e.redirects[key]; !ok {
		e.redirectOrder = append(e.redirectOrder, key)
	}
	e.redirects[key] = r
}

func (e *engineState) deleteRedirect(key string) bool {
	if _, ok := e.redirects[key]; ok {
		delete(e.redirects, key)
		e.redirectOrder = removeKey(e.redirectOrder, key)
		return true
	}
	return false
}

// ---------------------------------------------------------------- SSE (src/events.js)

func sseMessage(event string, data any) string {
	return "event: " + event + "\ndata: " + JSONStringify(data) + "\n\n"
}

// sendSseEvent mirrors sendSseEvent(userId, eventName, data).
func (a *App) sendSseEvent(userID any, event string, data any) {
	a.st.mu.Lock()
	clients := append([]*sseClient(nil), a.st.sseClients[JSString(userID)]...)
	a.st.mu.Unlock()
	if len(clients) == 0 {
		return
	}
	log.Printf("[SSE] Sending event '%s' to %d client(s) for user ID %s.", event, len(clients), JSString(userID))
	msg := sseMessage(event, data)
	for _, c := range clients {
		c.write(msg)
	}
}

// sendProcessingStatus mirrors sendProcessingStatus(req, message, type).
func (a *App) sendProcessingStatus(userID any, message, typ string) {
	if Truthy(userID) {
		a.sendSseEvent(userID, "processing-status", Obj("message", message, "type", typ))
	}
}

func (a *App) allSSEClients() []*sseClient {
	a.st.mu.Lock()
	defer a.st.mu.Unlock()
	var out []*sseClient
	for _, k := range a.st.sseOrder {
		out = append(out, a.st.sseClients[k]...)
	}
	return out
}

// broadcastSseToAll mirrors broadcastSseToAll(eventName, data, silent).
func (a *App) broadcastSseToAll(event string, data any, silent bool) {
	msg := sseMessage(event, data)
	clients := a.allSSEClients()
	for _, c := range clients {
		c.write(msg)
	}
	if !silent {
		log.Printf("[SSE_BROADCAST] Broadcasted event '%s' to %d total clients.", event, len(clients))
	}
}

// liveActivity returns the combined live view used by the admin panel.
func (a *App) liveActivity() []any {
	a.st.mu.Lock()
	defer a.st.mu.Unlock()
	out := []any{}
	for _, k := range a.st.streamOrder {
		p := a.st.streams[k]
		profileName, viewers := p.StreamProfileName, 1
		if p.tc != nil {
			if viewers = p.tc.viewerCount(); viewers > 1 {
				profileName = fmt.Sprintf("%s · ×%d", JSString(profileName), viewers)
			}
		}
		out = append(out, Obj("streamKey", p.StreamKey, "userId", p.UserID, "username", p.Username, "channelName", p.ChannelName,
			"channelLogo", p.ChannelLogo, "streamProfileName", profileName, "sharedViewers", viewers, "startTime", p.StartTime,
			"clientIp", cleanClientIP(p.ClientIP), "clientInfo", orDefault(p.ClientInfo, "Web Client"), "mediaType", orDefault(p.MediaType, "live"), "isTranscoded", true))
	}
	for _, k := range a.st.redirectOrder {
		r := a.st.redirects[k]
		out = append(out, Obj("streamKey", fmt.Sprintf("%s::%d", JSString(r.UserID), r.HistoryID), "userId", r.UserID, "username", r.Username,
			"channelName", r.ChannelName, "channelLogo", r.ChannelLogo, "streamProfileName", "Redirect", "startTime", r.StartTime,
			"clientIp", cleanClientIP(r.ClientIP), "clientInfo", orDefault(r.ClientInfo, "Web Client"), "mediaType", orDefault(r.MediaType, "live"), "isTranscoded", false))
	}
	return out
}

// broadcastAdminUpdate mirrors broadcastAdminUpdate(): live activity to every connected admin.
func (a *App) broadcastAdminUpdate() {
	live := a.liveActivity()
	msg := sseMessage("activity-update", Obj("live", live))
	for _, c := range a.allSSEClients() {
		if c.isAdmin {
			c.write(msg)
		}
	}
	log.Printf("[SSE_ADMIN] Broadcasted combined activity update (%d live streams) to all connected admins.", len(live))
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// ---------------------------------------------------------------- utils (src/utils.js)

func cleanClientIP(ip string) string {
	if ip == "" {
		return "Unknown"
	}
	c := strings.TrimSpace(ip)
	c = strings.TrimPrefix(c, "::ffff:")
	if c == "::1" {
		return "127.0.0.1"
	}
	return c
}

var platformRules = []struct {
	re *regexp.Regexp
	os string
}{
	{regexp.MustCompile(`(?i)Android\s+TV|BRAVIA|AFTM|AFTT|AFTS|AFTB|Shield`), "Android TV"},
	{regexp.MustCompile(`(?i)CrKey|Chromecast`), "Chromecast"},
	{regexp.MustCompile(`(?i)iPhone|iPod`), "iOS"},
	{regexp.MustCompile(`(?i)iPad`), "iPadOS"},
	{regexp.MustCompile(`(?i)Android`), "Android"},
	{regexp.MustCompile(`(?i)Macintosh|Mac OS X`), "macOS"},
	{regexp.MustCompile(`(?i)Windows NT`), "Windows"},
	{regexp.MustCompile(`(?i)CrOS`), "ChromeOS"},
	{regexp.MustCompile(`(?i)Linux`), "Linux"},
}

var (
	reVLC     = regexp.MustCompile(`(?i)VLC`)
	reFFmpeg  = regexp.MustCompile(`(?i)Lavf|FFmpeg`)
	reEdge    = regexp.MustCompile(`(?i)Edg/`)
	reOpera   = regexp.MustCompile(`(?i)OPR/|Opera`)
	reFirefox = regexp.MustCompile(`(?i)Firefox/`)
	reChrome  = regexp.MustCompile(`(?i)Chrome/`)
	reSafari  = regexp.MustCompile(`(?i)Safari/`)
)

func parseClientPlatform(ua string) string {
	if ua == "" {
		return "Web Client"
	}
	osName := "Web"
	for _, r := range platformRules {
		if r.re.MatchString(ua) {
			osName = r.os
			break
		}
	}
	browser := ""
	switch {
	case reVLC.MatchString(ua):
		browser = "VLC"
	case reFFmpeg.MatchString(ua):
		browser = "FFmpeg"
	case reEdge.MatchString(ua):
		browser = "Edge"
	case reOpera.MatchString(ua):
		browser = "Opera"
	case reFirefox.MatchString(ua):
		browser = "Firefox"
	case reChrome.MatchString(ua) && !reEdge.MatchString(ua):
		browser = "Chrome"
	case reSafari.MatchString(ua) && !reChrome.MatchString(ua):
		browser = "Safari"
	}
	if browser != "" {
		return osName + " • " + browser
	}
	return osName
}

var (
	reSeriesTitle = regexp.MustCompile(`(?i)S\d{1,2}\s*E\d{1,3}`)
	reSeriesURL   = regexp.MustCompile(`(?i)/series/`)
	reMovieURL    = regexp.MustCompile(`(?i)/movie/`)
	reMovieExt    = regexp.MustCompile(`(?i)\.(mp4|mkv|avi|m4v)(\?|$)`)
)

func inferStreamMediaType(mediaType, vodName, channelID, channelName, streamURL any) string {
	if Truthy(mediaType) {
		switch m := strings.ToLower(JSString(mediaType)); m {
		case "live", "movie", "series", "dvr":
			return m
		}
	}
	u := ""
	if Truthy(streamURL) {
		u = JSString(streamURL)
	}
	title := ""
	if Truthy(vodName) {
		title = JSString(vodName)
	} else if Truthy(channelName) {
		title = JSString(channelName)
	}
	if strings.HasPrefix(u, "/dvr/") || strings.Contains(u, "/api/dvr/timeshift/") {
		return "dvr"
	}
	if reSeriesTitle.MatchString(title) || reSeriesURL.MatchString(u) {
		return "series"
	}
	if Truthy(vodName) || reMovieURL.MatchString(u) || (!Truthy(channelID) && reMovieExt.MatchString(u)) {
		return "movie"
	}
	return "live"
}

// idleReader fails a read when no data arrives for `idle` (Node's socket timeout semantics).
type idleReader struct {
	r      io.Reader
	timer  *time.Timer
	idle   time.Duration
	cancel context.CancelFunc
}

func (i *idleReader) Read(p []byte) (int, error) {
	i.timer.Reset(i.idle)
	n, err := i.r.Read(p)
	return n, err
}

var fetchClient = &http.Client{
	Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, ResponseHeaderTimeout: 60 * time.Second, MaxIdleConnsPerHost: 4},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		log.Printf("[FETCH] Redirecting to: %s", req.URL.String())
		if len(via) >= 20 {
			return fmt.Errorf("too many redirects")
		}
		return nil
	},
}

// fetchURLQuiet is a plain GET (no logging, 60 s timeout) for small helper calls.
func fetchURLQuiet(rawURL string) ([]byte, error) {
	c := &http.Client{Timeout: 60 * time.Second}
	resp, err := c.Get(rawURL)
	if err != nil {
		return nil, nodeNetError(err)
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// fetchURL mirrors fetchUrlContent(url, options, asBuffer): GET with redirects, 60s idle timeout.
func fetchURL(rawURL string, headers map[string]string) ([]byte, error) {
	log.Printf("[FETCH] Attempting to fetch URL content: %s (Timeout: 60s)", rawURL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
	if err != nil || req.URL.Host == "" {
		return nil, errors.New("Invalid URL")
	}
	if sch := strings.ToLower(req.URL.Scheme); sch != "http" && sch != "https" {
		return nil, fmt.Errorf("Protocol %q not supported. Expected \"http:\"", sch+":")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	timer := time.AfterFunc(60*time.Second, cancel)
	defer timer.Stop()
	resp, err := fetchClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("Request to %s timed out after 60 seconds.", rawURL)
		}
		err = nodeNetError(err)
		log.Printf("[FETCH] Network error fetching %s: %v", rawURL, err)
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		log.Printf("[FETCH] Failed to fetch %s: Status Code %d", rawURL, resp.StatusCode)
		return nil, fmt.Errorf("Failed to fetch: Status Code %d", resp.StatusCode)
	}
	data, err := io.ReadAll(&idleReader{r: resp.Body, timer: timer, idle: 60 * time.Second})
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("Request to %s timed out after 60 seconds.", rawURL)
		}
		return nil, err
	}
	log.Printf("[FETCH] Successfully fetched content from: %s", rawURL)
	return data, nil
}

func gunzip(b []byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

// jsURLHref mirrors new URL(ref, base).href for redirects and relative links.
func jsURLHref(ref, base string) (string, error) {
	b, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	r, err := b.Parse(ref)
	if err != nil {
		return "", err
	}
	return r.String(), nil
}

// ---------------------------------------------------------------- hardware (src/hardware.js)

type hardwareInfo struct {
	mu                                        sync.Mutex
	nvidia, intelQSV, intelVAAPI, radeonVAAPI any
}

func (h *hardwareInfo) JSON() OM {
	h.mu.Lock()
	defer h.mu.Unlock()
	return Obj("nvidia", h.nvidia, "intel_qsv", h.intelQSV, "intel_vaapi", h.intelVAAPI, "radeon_vaapi", h.radeonVAAPI)
}

func extractVainfoGPUDetails(stdout string) string {
	const start, end = "Driver version: ", "vainfo: Supported profile"
	si := strings.Index(stdout, start)
	ei := strings.LastIndex(stdout, end) - 1
	from := si + len(start)
	if si < 0 {
		from = len(start) - 1
	}
	details := ""
	if ei > from && from >= 0 && ei <= len(stdout) {
		details = stdout[from:ei]
	}
	if details == "" {
		return stdout
	}
	log.Printf("[HW] Detected: %s", details)
	return details
}

// detectHardwareAcceleration mirrors src/hardware.js (nvidia-smi and vainfo probes).
func (a *App) detectHardwareAcceleration() {
	log.Println("[HW] Detecting hardware acceleration capabilities...")
	h := a.st.hardware
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		var stdout, stderr bytes.Buffer
		cmd := exec.Command("nvidia-smi", "--query-gpu=gpu_name", "--format=csv,noheader")
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil || stderr.Len() > 0 {
			log.Println("[HW] NVIDIA GPU not detected or nvidia-smi failed.")
			return
		}
		name := strings.TrimSpace(stdout.String())
		h.mu.Lock()
		h.nvidia = name
		h.mu.Unlock()
		log.Printf("[HW] NVIDIA GPU detected: %s", name)
	}()
	go func() {
		defer wg.Done()
		var stdout, stderr bytes.Buffer
		cmd := exec.Command("vainfo")
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		_ = cmd.Run()
		se := stderr.String()
		if se == "" {
			return
		}
		out := strings.TrimSpace(stdout.String())
		has := func(list ...string) bool {
			for _, s := range list {
				if strings.Contains(se, s) {
					return true
				}
			}
			return false
		}
		found := false
		h.mu.Lock()
		if has("iHD_drv_video.so") {
			h.intelQSV = extractVainfoGPUDetails(out)
			found = true
		}
		if has("r600_drv_video.so", "radeonsi_drv_video.so") {
			h.radeonVAAPI = extractVainfoGPUDetails(out)
			found = true
		}
		if has("i965_drv_video.so") {
			h.intelVAAPI = extractVainfoGPUDetails(out)
			found = true
		}
		h.mu.Unlock()
		if !found {
			log.Println("[HW] vainfo did not detect any recognized GPU")
			log.Printf("[HW] vainfo init (stderr): %s", strings.TrimSpace(se))
			if stdout.Len() > 0 {
				log.Printf("[HW] vainfo GPU info (stdout): %s", out)
			}
		}
	}()
	wg.Wait()
}

// ---------------------------------------------------------------- janitor (src/streams.js)

const (
	streamInactivityTimeout  = 30000
	redirectHeartbeatTimeout = 75000
)

// endHistory marks a stream_history row stopped.
func (a *App) endHistory(historyID int64, startTime string, end time.Time) {
	if historyID == 0 {
		return
	}
	st, _ := time.Parse(time.RFC3339Nano, startTime)
	dur := int64(end.Sub(st).Seconds() + 0.5)
	if _, _, err := a.db.Run("UPDATE stream_history SET end_time = ?, duration_seconds = ?, status = 'stopped' WHERE id = ? AND status = 'playing'",
		isoTime(end), dur, historyID); err != nil {
		log.Printf("[STREAM_HISTORY] Error updating stream_history %d: %v", historyID, err)
	}
}

// cleanupInactiveStreams mirrors src/streams.js.
func (a *App) cleanupInactiveStreams() {
	now := nowMs()
	a.st.mu.Lock()
	if len(a.st.streams)+len(a.st.redirects) > 0 {
		log.Printf("[JANITOR] Running cleanup for inactive streams. Active transcoded: %d, Active redirects: %d", len(a.st.streams), len(a.st.redirects))
	}
	broadcast := false
	type ended struct {
		id    int64
		start string
		at    time.Time
	}
	var ends []ended
	for _, k := range append([]string(nil), a.st.streamOrder...) {
		p := a.st.streams[k]
		p.mu.Lock()
		stale := p.references <= 0 && now-p.lastAccess > streamInactivityTimeout
		p.mu.Unlock()
		if stale {
			log.Printf("[JANITOR] Found stale stream process for key: %s. Terminating PID: %d.", k, p.pid())
			ends = append(ends, ended{p.HistoryID, p.StartTime, time.Now()})
			p.kill()
			a.st.deleteStream(k)
			broadcast = true
		}
	}
	for _, k := range append([]string(nil), a.st.redirectOrder...) {
		r := a.st.redirects[k]
		last := r.LastHeartbeat
		if last == 0 {
			if t, err := time.Parse(time.RFC3339Nano, r.StartTime); err == nil {
				last = t.UnixMilli()
			}
		}
		if now-last > redirectHeartbeatTimeout {
			log.Printf("[JANITOR] Found stale redirect stream for key: %s (no heartbeat for %ds). Closing session.", k, (now-last+500)/1000)
			ends = append(ends, ended{r.HistoryID, r.StartTime, time.UnixMilli(last)})
			a.st.deleteRedirect(k)
			broadcast = true
		}
	}
	a.st.mu.Unlock()
	for _, e := range ends {
		a.endHistory(e.id, e.start, e.at)
	}
	if broadcast {
		a.broadcastAdminUpdate()
	}
}

func (p *streamProc) pid() int {
	if p.tc != nil {
		return p.tc.pid()
	}
	if p.cmd != nil && p.cmd.Process != nil {
		return p.cmd.Process.Pid
	}
	return 0
}

// kill stops the session. A /stream session detaches from its transcoder, which ffmpeg survives
// while other sessions still watch it.
func (p *streamProc) kill() {
	if p.tc != nil {
		p.end(true)
		return
	}
	if p.cmd != nil && p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
}

// nodeNetError rewrites Go network errors into Node's wording ("connect ECONNREFUSED 1.2.3.4:80").
func nodeNetError(err error) error {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		if dnsErr.IsNotFound {
			return fmt.Errorf("getaddrinfo ENOTFOUND %s", dnsErr.Name)
		}
		return fmt.Errorf("getaddrinfo EAI_AGAIN %s", dnsErr.Name)
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" && op.Addr != nil {
		switch {
		case errors.Is(err, syscall.ECONNREFUSED):
			return fmt.Errorf("connect ECONNREFUSED %s", op.Addr.String())
		case errors.Is(err, syscall.EHOSTUNREACH):
			return fmt.Errorf("connect EHOSTUNREACH %s", op.Addr.String())
		case errors.Is(err, syscall.ENETUNREACH):
			return fmt.Errorf("connect ENETUNREACH %s", op.Addr.String())
		}
	}
	if errors.Is(err, syscall.ECONNRESET) {
		return errors.New("socket hang up")
	}
	return err
}

var regexpMust = regexp.MustCompile
