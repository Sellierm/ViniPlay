package app

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

// dvrState holds scheduled DVR jobs, recording supervisors and timeshift sessions.
type dvrState struct {
	mu          sync.Mutex
	jobs        map[int64]*dvrSchedule
	supervisors map[int64]*dvrSupervisor
	timeshift   map[string]*timeshiftSession
}

type dvrSchedule struct{ start, stop *time.Timer }

func (s *dvrSchedule) cancel() {
	if s.start != nil {
		s.start.Stop()
	}
	if s.stop != nil {
		s.stop.Stop()
	}
}

func newDvrState() *dvrState {
	return &dvrState{jobs: map[int64]*dvrSchedule{}, supervisors: map[int64]*dvrSupervisor{}, timeshift: map[string]*timeshiftSession{}}
}

// parseJSDate parses the date strings the clients send (ISO 8601) or epoch milliseconds.
func parseJSDate(v any) (time.Time, bool) {
	if n, ok := JSNumberStrict(v); ok {
		return time.UnixMilli(int64(n)), true
	}
	s, ok := v.(string)
	if !ok {
		return time.Time{}, false
	}
	s = strings.TrimSpace(s)
	for _, l := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02"} {
		loc := time.Local
		if l == "2006-01-02" {
			loc = time.UTC // date-only ISO strings are UTC in JavaScript
		}
		if t, err := time.ParseInLocation(l, s, loc); err == nil {
			return t, true
		}
	}
	if t, err := time.Parse(time.RFC1123, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func mediaDurationSeconds(path string) any {
	if path == "" || !fileExists(path) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-show_entries", "format=duration", "-of", "default=noprint_wrappers=1:nokey=1", "-i", path).Output()
	if err != nil || len(out) == 0 {
		return nil
	}
	if d, ok := parseFloatJS(strings.TrimSpace(string(out))); ok && d > 0 {
		return int64(math.Floor(d + 0.5))
	}
	return nil
}

type remuxResult struct {
	ok       bool
	err      string
	mp4      string
	size     int64
	duration any
}

var reTsExt = regexp.MustCompile(`(?i)\.ts$`)

// remuxTsToMp4 converts a finished TS recording to a seekable MP4 and removes the TS.
func remuxTsToMp4(ts string) remuxResult {
	if ts == "" || !fileExists(ts) {
		return remuxResult{err: "File does not exist"}
	}
	if !strings.HasSuffix(ts, ".ts") {
		return remuxResult{err: "File is not a TS file"}
	}
	mp4 := reTsExt.ReplaceAllString(ts, ".mp4")
	log.Printf("[DVR_REMUX] Starting fast remux: %s -> %s", ts, mp4)
	start := time.Now()
	cmd := exec.Command("ffmpeg", "-y", "-i", ts, "-c:v", "copy", "-c:a", "aac", "-movflags", "+faststart", mp4)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			log.Printf("[DVR_REMUX] FFmpeg process error: %v", err)
			return remuxResult{err: err.Error()}
		}
	}
	if code == 0 {
		if st, err := os.Stat(mp4); err == nil && st.Size() > 1024*1024 {
			_ = os.Chmod(mp4, 0o666)
			if err := os.Remove(ts); err == nil {
				log.Printf("[DVR_REMUX] Successfully remuxed in %.1fs and unlinked original TS file: %s", time.Since(start).Seconds(), ts)
			} else {
				log.Printf("[DVR_REMUX] Failed to delete original TS file: %v", err)
			}
			return remuxResult{ok: true, mp4: mp4, size: st.Size(), duration: mediaDurationSeconds(mp4)}
		}
	}
	tail := stderr.String()
	if len(tail) > 300 {
		tail = tail[len(tail)-300:]
	}
	log.Printf("[DVR_REMUX] Remux failed with code %d. Stderr: %s", code, tail)
	_ = os.Remove(mp4)
	return remuxResult{err: fmt.Sprintf("FFmpeg exited with code %d", code)}
}

// broadcastDvrUpdate sends dvr-update to the job owner first, then to every other connected user.
func (a *App) broadcastDvrUpdate(userID any, data OM) {
	if Truthy(userID) {
		a.sendSseEvent(userID, "dvr-update", data)
	}
	a.st.mu.Lock()
	keys := append([]string(nil), a.st.sseOrder...)
	a.st.mu.Unlock()
	for _, k := range keys {
		if k != JSString(userID) {
			a.sendSseEvent(k, "dvr-update", data)
		}
	}
}

// dvrSupervisor records one job, reconnecting on drops (TS only) and watching for stalls.
type dvrSupervisor struct {
	a            *App
	job          OM
	id           int64
	userID       any
	channelURL   string
	profile      OM
	uaValue      string
	path         string
	settings     OM
	isTs         bool
	mu           sync.Mutex
	cmd          *exec.Cmd
	file         *os.File
	stopped      bool
	retries      int
	retryTimer   *time.Timer
	watchdog     *time.Ticker
	watchdogDone chan struct{}
	lastData     int64
	bytes        int64
	actualStart  time.Time
	lastErr      strings.Builder
	reconnecting bool
	finalized    bool
}

func (a *App) jobChannelURL(channelID any) (string, bool) {
	data, _ := os.ReadFile(a.cfg.LiveChannelsM3UPath)
	for _, ch := range parseM3U(string(data)) {
		if ch.ID == JSString(channelID) && ch.URL != "" {
			return ch.URL, true
		}
	}
	return "", false
}

func (s *dvrSupervisor) start() {
	a := s.a
	_ = os.MkdirAll(a.cfg.DvrDir, 0o755)
	stale := filepath.Join(a.cfg.DvrDir, ".timeshift", fmt.Sprint(s.id))
	if fileExists(stale) {
		_ = os.RemoveAll(stale)
		log.Printf("[DVR_SUPERVISOR][%d] Purged stale timeshift directory: %s", s.id, stale)
	}
	st := s.job.Get("status")
	if st != "recording" && st != "reconnecting" && fileExists(s.path) {
		if os.Remove(s.path) == nil {
			log.Printf("[DVR_SUPERVISOR][%d] Removed stale target file prior to fresh start: %s", s.id, s.path)
		}
	}
	if s.isTs {
		f, err := os.OpenFile(s.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666)
		if err != nil {
			log.Printf("[DVR_SUPERVISOR][%d] Could not create write stream: %v", s.id, err)
		}
		s.file = f
	}
	s.startWatchdog()
	s.spawn()
}

func (s *dvrSupervisor) spawn() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	a := s.a
	url := s.channelURL
	if u, ok := a.jobChannelURL(s.job.Get("channelId")); ok {
		url = u
	}
	conflict := false
	a.st.mu.Lock()
	for _, k := range append([]string(nil), a.st.streamOrder...) {
		if strings.Contains(k, url) {
			log.Printf("[DVR_SUPERVISOR][%d] Found active conflicting stream for URL %s. Terminating to free upstream tuner.", s.id, url)
			a.st.streams[k].kill()
			a.st.deleteStream(k)
			conflict = true
		}
	}
	for _, k := range append([]string(nil), a.st.redirectOrder...) {
		if strings.Contains(k, url) {
			log.Printf("[DVR_SUPERVISOR][%d] Found active conflicting redirect stream for URL %s. Closing.", s.id, url)
			a.st.deleteRedirect(k)
			conflict = true
		}
	}
	a.st.mu.Unlock()
	if conflict {
		time.Sleep(400 * time.Millisecond)
	}
	if !isValidHttpStreamURL(url) {
		log.Printf("[DVR_SUPERVISOR][%d] Refusing to spawn FFmpeg for invalid stream URL.", s.id)
		s.handleExit(1)
		return
	}
	level := "warning"
	if Truthy(s.settings.Get("dvrLogLevel")) {
		level = JSString(s.settings.Get("dvrLogLevel"))
	}
	target := s.path
	if s.isTs {
		target = "pipe:1"
	}
	args := buildSafeFfmpegArgs("-v level+"+level+" "+JSString(s.profile.Get("command")),
		[][2]string{{"{streamUrl}", url}, {"{userAgent}", s.uaValue}, {"{filePath}", target}})
	log.Printf("[DVR_SUPERVISOR][%d] Spawning FFmpeg (attempt %d/%d): ffmpeg %s", s.id, s.retries+1, 6, strings.Join(args, " "))
	cmd := exec.Command("ffmpeg", args...)
	var stdout io.ReadCloser
	if s.isTs && s.file != nil {
		stdout, _ = cmd.StdoutPipe()
	}
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		log.Printf("[DVR_SUPERVISOR][%d] Failed to spawn FFmpeg: %v", s.id, err)
		s.handleExit(1)
		return
	}
	s.mu.Lock()
	s.cmd = cmd
	s.lastData = nowMs()
	s.lastErr.Reset()
	s.mu.Unlock()
	startISO := isoTime(s.actualStart)
	_, _, _ = a.db.Run("UPDATE dvr_jobs SET status = 'recording', startTime = ?, actualStartTime = ?, ffmpeg_pid = ?, filePath = ? WHERE id = ?",
		startISO, startISO, cmd.Process.Pid, s.path, s.id)
	a.broadcastDvrUpdate(s.userID, Obj("jobId", s.id, "status", "recording", "startTime", startISO, "actualStartTime", startISO))
	var wg sync.WaitGroup
	if stdout != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 64*1024)
			for {
				n, err := stdout.Read(buf)
				if n > 0 {
					_, _ = s.file.Write(buf[:n])
					s.mu.Lock()
					s.lastData = nowMs()
					s.bytes += int64(n)
					rec := s.reconnecting
					s.reconnecting = false
					s.mu.Unlock()
					if rec {
						_, _, _ = a.db.Run("UPDATE dvr_jobs SET status = 'recording' WHERE id = ?", s.id)
						a.broadcastDvrUpdate(s.userID, Obj("jobId", s.id, "status", "recording"))
					}
				}
				if err != nil {
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if level == "debug" || strings.Contains(line, "Error") || strings.Contains(line, "failed") {
				log.Printf("[FFMPEG_DVR][%d] %s", s.id, line)
			}
			s.mu.Lock()
			s.lastErr.WriteString(line + "\n")
			s.mu.Unlock()
		}
	}()
	go func() {
		wg.Wait()
		code := 0
		if err := cmd.Wait(); err != nil {
			code = -1
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
				if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
					code = -1
				}
			}
		}
		log.Printf("[DVR_SUPERVISOR][%d] FFmpeg exited with code %d.", s.id, code)
		s.mu.Lock()
		s.cmd = nil
		s.mu.Unlock()
		s.handleExit(code)
	}()
}

func (s *dvrSupervisor) startWatchdog() {
	s.watchdog = time.NewTicker(10 * time.Second)
	s.watchdogDone = make(chan struct{})
	go func() {
		for {
			select {
			case <-s.watchdogDone:
				return
			case <-s.watchdog.C:
			}
			s.mu.Lock()
			if s.stopped || s.cmd == nil {
				s.mu.Unlock()
				continue
			}
			if !s.isTs {
				if st, err := os.Stat(s.path); err == nil && st.Size() > s.bytes {
					s.bytes = st.Size()
					s.lastData = nowMs()
				}
			}
			since := nowMs() - s.lastData
			cmd := s.cmd
			s.mu.Unlock()
			if since > 25000 {
				log.Printf("[DVR_WATCHDOG][%d] Silent stream stall detected! No data received for %ds. Terminating stalled process to trigger reconnect...", s.id, (since+500)/1000)
				_ = cmd.Process.Kill()
			}
		}
	}()
}

func (s *dvrSupervisor) stopWatchdog() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.watchdog != nil {
		s.watchdog.Stop()
		close(s.watchdogDone)
		s.watchdog = nil
	}
}

func (s *dvrSupervisor) handleExit(code int) {
	s.mu.Lock()
	stopped := s.stopped
	lastErr := s.lastErr.String()
	s.mu.Unlock()
	if stopped {
		s.finalize("completed")
		return
	}
	end, _ := parseJSDate(s.job.Get("endTime"))
	now := time.Now()
	if !now.Before(end) {
		log.Printf("[DVR_SUPERVISOR][%d] Scheduled end time reached.", s.id)
		s.finalize("completed")
		return
	}
	normal := code == 0 || code == 255 || strings.Contains(lastErr, "Exiting normally")
	if normal && !now.Before(end.Add(-15*time.Second)) {
		s.finalize("completed")
		return
	}
	if s.isTs && s.retries < 5 {
		s.mu.Lock()
		s.retries++
		s.reconnecting = true
		n := s.retries
		s.mu.Unlock()
		delay := math.Min(3000*math.Pow(1.5, float64(n-1)), 15000)
		log.Printf("[DVR_SUPERVISOR][%d] Stream dropped unexpectedly. Reconnect attempt %d/5 in %ds...", s.id, n, int(math.Round(delay/1000)))
		_, _, _ = s.a.db.Run("UPDATE dvr_jobs SET status = 'reconnecting', ffmpeg_pid = NULL WHERE id = ?", s.id)
		s.a.broadcastDvrUpdate(s.userID, Obj("jobId", s.id, "status", "reconnecting"))
		s.mu.Lock()
		s.retryTimer = time.AfterFunc(time.Duration(delay)*time.Millisecond, s.spawn)
		s.mu.Unlock()
		return
	}
	log.Printf("[DVR_SUPERVISOR][%d] Stream dropped and maximum reconnect attempts (5) reached.", s.id)
	s.finalize("interrupted")
}

func (s *dvrSupervisor) finalize(reason string) {
	a := s.a
	s.stopWatchdog()
	s.mu.Lock()
	if s.finalized {
		s.mu.Unlock()
		return
	}
	s.finalized = true
	if s.retryTimer != nil {
		s.retryTimer.Stop()
	}
	if s.file != nil {
		_ = s.file.Close()
		s.file = nil
	}
	retries := s.retries
	lastErr := s.lastErr.String()
	s.mu.Unlock()
	a.dvr.mu.Lock()
	if a.dvr.supervisors[s.id] == s {
		delete(a.dvr.supervisors, s.id)
	}
	a.dvr.mu.Unlock()
	a.cleanupTimeshiftSession(fmt.Sprint(s.id), true)
	_ = os.Chmod(s.path, 0o666)
	st, statErr := os.Stat(s.path)
	if statErr == nil && st.Size() > 2*1024*1024 {
		finalPath, size := s.path, st.Size()
		dur := mediaDurationSeconds(s.path)
		jobStart, _ := parseJSDate(s.job.Get("startTime"))
		wall := max(1, int64(math.Round(time.Since(jobStart).Seconds())))
		if s.isTs && strings.HasSuffix(s.path, ".ts") {
			log.Printf("[DVR_SUPERVISOR][%d] Remuxing completed TS recording to seekable MP4...", s.id)
			if r := remuxTsToMp4(s.path); r.ok {
				finalPath, size = r.mp4, r.size
				if r.duration != nil {
					dur = r.duration
				}
				log.Printf("[DVR_SUPERVISOR][%d] Remux complete: %s", s.id, finalPath)
			} else {
				log.Printf("[DVR_SUPERVISOR][%d] Remux failed (%s), retaining original TS file.", s.id, r.err)
			}
		}
		if dur == nil {
			dur = wall
		}
		end, _ := parseJSDate(s.job.Get("endTime"))
		actualEnd := s.job.Get("endTime")
		if reason == "manual" || reason == "stopped" || reason == "interrupted" || time.Now().Before(end) {
			actualEnd = nowISO()
		}
		ae, _ := parseJSDate(actualEnd)
		actualStart := isoTime(ae.Add(-time.Duration(dur.(int64)) * time.Second))
		log.Printf("[DVR_SUPERVISOR][%d] Preserving recording (%.1f MB, %ds, reason: %s, window: %s -> %s).", s.id, float64(size)/(1024*1024), dur, reason, actualStart, JSString(actualEnd))
		if _, _, err := a.db.Run(`INSERT INTO dvr_recordings (job_id, user_id, channelName, programTitle, startTime, durationSeconds, fileSizeBytes, filePath) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			s.id, sqlArg(s.userID), sqlArg(s.job.Get("channelName")), sqlArg(s.job.Get("programTitle")), actualStart, dur, size, finalPath); err != nil {
			log.Printf("[DVR_SUPERVISOR][%d] Failed to insert into dvr_recordings: %v", s.id, err)
		} else {
			log.Printf("[DVR_SUPERVISOR][%d] Successfully logged to dvr_recordings.", s.id)
		}
		var errMsg any
		if reason == "interrupted" {
			errMsg = fmt.Sprintf("Recording completed partially (Stream dropped after %d reconnect attempts).", retries)
		}
		_, _, _ = a.db.Run("UPDATE dvr_jobs SET status = ?, startTime = ?, endTime = ?, ffmpeg_pid = NULL, filePath = ?, errorMessage = ? WHERE id = ?", "completed", actualStart, sqlArg(actualEnd), finalPath, errMsg, s.id)
		a.broadcastDvrUpdate(s.userID, Obj("jobId", s.id, "status", "completed", "startTime", actualStart, "endTime", actualEnd, "errorMessage", errMsg))
		return
	}
	if len(lastErr) > 500 {
		lastErr = lastErr[len(lastErr)-500:]
	}
	msg := fmt.Sprintf("Recording failed or file too small (<2MB). Reason: %s. Output: %s", reason, lastErr)
	log.Printf("[DVR_SUPERVISOR][%d] %s", s.id, msg)
	_, _, _ = a.db.Run("UPDATE dvr_jobs SET status = 'error', ffmpeg_pid = NULL, errorMessage = ? WHERE id = ?", msg, s.id)
	a.broadcastDvrUpdate(s.userID, Obj("jobId", s.id, "status", "error", "errorMessage", msg))
	if statErr == nil {
		if os.Remove(s.path) == nil {
			log.Printf("[DVR_SUPERVISOR][%d] Cleaned up small/failed file: %s", s.id, s.path)
		}
	}
}

func (s *dvrSupervisor) stop() {
	log.Printf("[DVR_SUPERVISOR][%d] Stopping supervisor intentionally.", s.id)
	s.stopWatchdog()
	s.mu.Lock()
	s.stopped = true
	if s.retryTimer != nil {
		s.retryTimer.Stop()
	}
	cmd := s.cmd
	s.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
			_ = cmd.Process.Kill()
		}
		return
	}
	go s.finalize("stopped")
}

func (a *App) stopRecording(jobID int64) {
	a.cleanupTimeshiftSession(fmt.Sprint(jobID), true)
	a.dvr.mu.Lock()
	s := a.dvr.supervisors[jobID]
	a.dvr.mu.Unlock()
	if s != nil {
		log.Printf("[DVR] Stopping active supervisor for job %d.", jobID)
		s.stop()
		return
	}
	log.Printf("[DVR] Cannot stop job %d: No running supervisor or ffmpeg process found.", jobID)
}

func (a *App) startRecording(job OM) {
	id := Int64(job.Get("id"))
	log.Printf("[DVR] Starting recording for job %d: %q", id, JSString(job.Get("programTitle")))
	settings := a.getSettings()
	fail := func(msg string) {
		log.Printf("[DVR] Cannot start recording job %d: %s", id, msg)
		_, _, _ = a.db.Run("UPDATE dvr_jobs SET status = 'error', ffmpeg_pid = NULL, errorMessage = ? WHERE id = ?", msg, id)
		a.broadcastDvrUpdate(job.Get("user_id"), Obj("jobId", id, "status", "error", "errorMessage", msg))
	}
	url, ok := a.jobChannelURL(job.Get("channelId"))
	if !ok {
		fail(fmt.Sprintf("Channel ID %s not found in M3U.", JSString(job.Get("channelId"))))
		return
	}
	dvrCfg, _ := settings.Get("dvr").(OM)
	var profile OM
	for _, p := range sourceList(dvrCfg, "recordingProfiles") {
		if p.Get("id") == job.Get("profileId") {
			profile = p
			break
		}
	}
	if profile == nil {
		fail(fmt.Sprintf("Recording profile ID \"%s\" not found.", JSString(job.Get("profileId"))))
		return
	}
	ua := "ViniPlay/1.0"
	for _, u := range sourceList(settings, "userAgents") {
		if u.Get("id") == job.Get("userAgentId") {
			ua = JSString(u.Get("value"))
			break
		}
	}
	log.Printf("[DVR] Using recording profile: %q", JSString(profile.Get("name")))
	cmdStr := JSString(profile.Get("command"))
	ext := ".ts"
	if strings.Contains(cmdStr, "-f mp4") {
		ext = ".mp4"
	}
	safe := strings.ToLower(regexp.MustCompile(`(?i)[^a-z0-9]`).ReplaceAllString(JSString(job.Get("programTitle")), "_"))
	path := filepath.Join(a.cfg.DvrDir, fmt.Sprintf("%d_%s%s", id, safe, ext))
	a.dvr.mu.Lock()
	old := a.dvr.supervisors[id]
	a.dvr.mu.Unlock()
	if old != nil {
		old.stop()
	}
	s := &dvrSupervisor{a: a, job: job, id: id, userID: job.Get("user_id"), channelURL: url, profile: profile, uaValue: ua, path: path,
		settings: settings, isTs: !strings.Contains(cmdStr, "-f mp4"), actualStart: time.Now(), lastData: nowMs()}
	a.dvr.mu.Lock()
	a.dvr.supervisors[id] = s
	a.dvr.mu.Unlock()
	go s.start()
}

// scheduleDvrJob arms the start/stop timers of a job (or starts it now when already running).
func (a *App) scheduleDvrJob(job OM) {
	id := Int64(job.Get("id"))
	a.dvr.mu.Lock()
	if old := a.dvr.jobs[id]; old != nil {
		old.cancel()
		delete(a.dvr.jobs, id)
	}
	a.dvr.mu.Unlock()
	start, okS := parseJSDate(job.Get("startTime"))
	end, okE := parseJSDate(job.Get("endTime"))
	now := time.Now()
	if !okE || !end.After(now) {
		log.Printf("[DVR] Job %d for %q is already in the past. Skipping schedule.", id, JSString(job.Get("programTitle")))
		if job.Get("status") == "scheduled" {
			_, _, _ = a.db.Run("UPDATE dvr_jobs SET status = 'error', errorMessage = 'Job was scheduled for a time in the past.' WHERE id = ?", id)
		}
		return
	}
	sched := &dvrSchedule{}
	if okS && start.After(now) {
		sched.start = time.AfterFunc(start.Sub(now), func() { a.startRecording(job) })
		log.Printf("[DVR] Scheduled recording start for job %d at %s", id, start.Format(time.RFC1123))
	} else {
		a.startRecording(job)
	}
	sched.stop = time.AfterFunc(end.Sub(now), func() { a.stopRecording(id) })
	log.Printf("[DVR] Scheduled recording stop for job %d at %s", id, end.Format(time.RFC1123))
	a.dvr.mu.Lock()
	a.dvr.jobs[id] = sched
	a.dvr.mu.Unlock()
}

func (a *App) cancelDvrSchedule(id int64) {
	a.dvr.mu.Lock()
	if s := a.dvr.jobs[id]; s != nil {
		s.cancel()
		delete(a.dvr.jobs, id)
	}
	a.dvr.mu.Unlock()
}

// dvrStopAll cancels every timer and stops every recording (hard reset).
func (a *App) dvrStopAll() {
	a.dvr.mu.Lock()
	for id, s := range a.dvr.jobs {
		s.cancel()
		delete(a.dvr.jobs, id)
	}
	sups := make([]*dvrSupervisor, 0, len(a.dvr.supervisors))
	for id, s := range a.dvr.supervisors {
		sups = append(sups, s)
		delete(a.dvr.supervisors, id)
	}
	a.dvr.mu.Unlock()
	for _, s := range sups {
		s.stop()
	}
}

func (a *App) checkForConflicts(start, end time.Time, userID any) ([]any, error) {
	max := 1.0
	if d, ok := a.getSettings().Get("dvr").(OM); ok {
		if n, ok := JSNumber(d.Get("maxConcurrentRecordings")); ok && n != 0 {
			max = n
		}
	}
	rows, err := a.db.All("SELECT * FROM dvr_jobs WHERE user_id = ? AND status = 'scheduled'", sqlArg(userID))
	if err != nil {
		return nil, err
	}
	conflicts := []any{}
	for _, r := range rows {
		es, ok1 := parseJSDate(r.Get("startTime"))
		ee, ok2 := parseJSDate(r.Get("endTime"))
		if ok1 && ok2 && start.Before(ee) && end.After(es) {
			conflicts = append(conflicts, r)
		}
	}
	if float64(len(conflicts)) >= max {
		return conflicts, nil
	}
	return []any{}, nil
}

// autoDeleteOldRecordings removes recordings older than the user's dvr.autoDeleteDays.
func (a *App) autoDeleteOldRecordings() {
	log.Println("[DVR_STORAGE] Running daily check for old recordings to delete.")
	users, err := a.db.All("SELECT id FROM users")
	if err != nil {
		log.Printf("[DVR_STORAGE] Could not fetch users for auto-delete check: %v", err)
		return
	}
	for _, u := range users {
		base, _ := a.getSettings().Get("dvr").(OM)
		cfg := base
		if row, err := a.db.Get("SELECT value FROM user_settings WHERE user_id = ? AND key = 'dvr'", u.Get("id")); err == nil && row != nil {
			if v, err := ParseJSON([]byte(JSString(row.Get("value")))); err == nil {
				if o, ok := v.(OM); ok {
					cfg = mergeSettings(base, o)
				}
			}
		}
		days, _ := JSNumber(cfg.Get("autoDeleteDays"))
		if !(days > 0) {
			continue
		}
		cutoff := isoTime(time.Now().AddDate(0, 0, -int(days)))
		recs, err := a.db.All("SELECT id, filePath FROM dvr_recordings WHERE user_id = ? AND startTime < ?", u.Get("id"), cutoff)
		if err != nil {
			log.Printf("[DVR_STORAGE] Error fetching old recordings for user %s: %v", JSString(u.Get("id")), err)
			continue
		}
		if len(recs) > 0 {
			log.Printf("[DVR_STORAGE] Found %d old recording(s) to delete for user %s.", len(recs), JSString(u.Get("id")))
		}
		for _, r := range recs {
			p := JSString(r.Get("filePath"))
			if fileExists(p) {
				if err := os.Remove(p); err != nil {
					log.Printf("[DVR_STORAGE] Failed to delete file %s: %v", p, err)
					continue
				}
				log.Printf("[DVR_STORAGE] Deleted old recording file and DB record: %s", p)
			}
			_, _, _ = a.db.Run("DELETE FROM dvr_recordings WHERE id = ?", r.Get("id"))
		}
	}
}

// recoverDvrJobs mirrors the DVR restart recovery of src/db.js.
func (a *App) recoverDvrJobs() {
	log.Println("[DVR] Checking and recovering pending/active DVR jobs from database...")
	active, err := a.db.All("SELECT * FROM dvr_jobs WHERE status IN ('recording', 'reconnecting')")
	if err != nil {
		log.Printf("[DVR] Error fetching interrupted DVR jobs on startup: %v", err)
	} else if len(active) > 0 {
		log.Printf("[DVR] Found %d in-progress recording job(s) from before restart.", len(active))
		for _, job := range active {
			id := Int64(job.Get("id"))
			end, _ := parseJSDate(job.Get("endTime"))
			if time.Now().Before(end) {
				log.Printf("[DVR] Resuming in-progress recording for job %d (%q).", id, JSString(job.Get("programTitle")))
				a.scheduleDvrJob(job)
				continue
			}
			job := job
			go func() {
				log.Printf("[DVR] Job %d (%q) ended while server was down. Checking file on disk...", id, JSString(job.Get("programTitle")))
				p := strOrEmpty(job.Get("filePath"))
				st, err := os.Stat(p)
				if p == "" || err != nil || st.Size() <= 2*1024*1024 {
					_, _, _ = a.db.Run("UPDATE dvr_jobs SET status = 'error', ffmpeg_pid = NULL, errorMessage = 'Server restarted and recording file was empty or missing.' WHERE id = ?", id)
					return
				}
				final, size := p, st.Size()
				dur := mediaDurationSeconds(p)
				start, _ := parseJSDate(job.Get("startTime"))
				wall := max(1, int64(math.Round(end.Sub(start).Seconds())))
				if strings.HasSuffix(p, ".ts") {
					if r := remuxTsToMp4(p); r.ok {
						final, size = r.mp4, r.size
						if r.duration != nil {
							dur = r.duration
						}
					}
				}
				if dur == nil {
					dur = wall
				}
				if _, _, err := a.db.Run(`INSERT INTO dvr_recordings (job_id, user_id, channelName, programTitle, startTime, durationSeconds, fileSizeBytes, filePath) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
					id, job.Get("user_id"), job.Get("channelName"), job.Get("programTitle"), job.Get("startTime"), dur, size, final); err != nil {
					log.Printf("[DVR] Error preserving interrupted recording for job %d: %v", id, err)
				} else {
					log.Printf("[DVR] Preserved interrupted recording for job %d (%.1f MB).", id, float64(size)/(1024*1024))
				}
				actualEnd := isoTime(start.Add(time.Duration(dur.(int64)) * time.Second))
				_, _, _ = a.db.Run("UPDATE dvr_jobs SET status = 'completed', endTime = ?, ffmpeg_pid = NULL, filePath = ?, errorMessage = 'Recording interrupted by server restart; partial file preserved.' WHERE id = ?", actualEnd, final, id)
			}()
		}
	}
	if jobs, err := a.db.All("SELECT * FROM dvr_jobs WHERE status = 'scheduled'"); err != nil {
		log.Printf("[DVR] Error fetching pending DVR jobs: %v", err)
	} else {
		for _, j := range jobs {
			a.scheduleDvrJob(j)
		}
		log.Printf("[DVR] Loaded and scheduled %d pending DVR jobs.", len(jobs))
	}
	if rows, err := a.db.All("SELECT id, filePath FROM dvr_recordings WHERE filePath LIKE '%.ts'"); err == nil && len(rows) > 0 {
		log.Printf("[DVR_MIGRATION] Found %d legacy .ts recording(s) to optimize for seekable MP4 playback.", len(rows))
		go func() {
			for _, r := range rows {
				p := JSString(r.Get("filePath"))
				if !fileExists(p) {
					continue
				}
				log.Printf("[DVR_MIGRATION] Auto-remuxing recording #%s: %s...", JSString(r.Get("id")), p)
				if res := remuxTsToMp4(p); res.ok {
					_, _, _ = a.db.Run("UPDATE dvr_recordings SET filePath = ?, fileSizeBytes = ?, durationSeconds = COALESCE(?, durationSeconds) WHERE id = ?", res.mp4, res.size, res.duration, r.Get("id"))
					_, _, _ = a.db.Run("UPDATE dvr_jobs SET filePath = ? WHERE filePath = ?", res.mp4, p)
					log.Printf("[DVR_MIGRATION] Recording #%s successfully updated to MP4.", JSString(r.Get("id")))
				}
			}
		}()
	}
}

// ---------------------------------------------------------------- timeshift (src/dvr/timeshift.js)

type timeshiftSession struct {
	jobID      string
	tail, ff   *exec.Cmd
	dir        string
	playlist   string
	lastAccess int64
}

func (a *App) cleanupTimeshiftSession(jobID string, deleteDir bool) {
	a.dvr.mu.Lock()
	s := a.dvr.timeshift[jobID]
	delete(a.dvr.timeshift, jobID)
	a.dvr.mu.Unlock()
	if s == nil {
		if deleteDir {
			d := filepath.Join(a.cfg.DvrDir, ".timeshift", jobID)
			if fileExists(d) && os.RemoveAll(d) == nil {
				log.Printf("[DVR_TIMESHIFT] Removed timeshift directory on completion/deletion: %s", d)
			}
		}
		return
	}
	log.Printf("[DVR_TIMESHIFT] Cleaning up timeshift session for job %s (deleteDirectory: %v)", jobID, deleteDir)
	for _, c := range []*exec.Cmd{s.tail, s.ff} {
		if c != nil && c.Process != nil {
			_ = c.Process.Kill()
		}
	}
	if deleteDir {
		time.AfterFunc(1500*time.Millisecond, func() {
			if fileExists(s.dir) {
				if err := os.RemoveAll(s.dir); err != nil {
					log.Printf("[DVR_TIMESHIFT] Could not remove timeshift dir %s: %v", s.dir, err)
				} else {
					log.Printf("[DVR_TIMESHIFT] Removed temporary timeshift directory: %s", s.dir)
				}
			}
		})
	}
}

func (a *App) getOrCreateTimeshiftSession(jobID, file string) *timeshiftSession {
	a.dvr.mu.Lock()
	if s := a.dvr.timeshift[jobID]; s != nil {
		s.lastAccess = nowMs()
		a.dvr.mu.Unlock()
		return s
	}
	a.dvr.mu.Unlock()
	dir := filepath.Join(a.cfg.DvrDir, ".timeshift", jobID)
	if fileExists(dir) {
		_ = os.RemoveAll(dir)
		log.Printf("[DVR_TIMESHIFT] Purged stale directory before creating session: %s", dir)
	}
	if err := os.MkdirAll(dir, 0o777); err != nil {
		log.Printf("[DVR_TIMESHIFT] Error creating clean sessionDir %s: %v", dir, err)
	}
	token := fmt.Sprintf("%x", nowMs())
	playlist := filepath.Join(dir, "stream.m3u8")
	log.Printf("[DVR_TIMESHIFT] Spawning timeshift HLS session for job %s (token: %s) from %s...", jobID, token, file)
	tail := exec.Command("tail", "-c", "+1", "-f", file)
	ff := exec.Command("ffmpeg", "-y", "-f", "mpegts", "-i", "pipe:0", "-c", "copy", "-f", "hls", "-hls_time", "4", "-hls_list_size", "0",
		"-hls_playlist_type", "event", "-hls_flags", "append_list+omit_endlist", "-hls_segment_filename", filepath.Join(dir, "seg_"+token+"_%05d.ts"), playlist)
	pipe, _ := tail.StdoutPipe()
	ff.Stdin = pipe
	if err := tail.Start(); err != nil {
		log.Printf("[DVR_TIMESHIFT][%s] Tail error: %v", jobID, err)
	}
	if err := ff.Start(); err != nil {
		log.Printf("[DVR_TIMESHIFT][%s] FFmpeg error: %v", jobID, err)
	}
	go func() { _ = tail.Wait() }()
	go func() { _ = ff.Wait() }()
	s := &timeshiftSession{jobID: jobID, tail: tail, ff: ff, dir: dir, playlist: playlist, lastAccess: nowMs()}
	a.dvr.mu.Lock()
	a.dvr.timeshift[jobID] = s
	a.dvr.mu.Unlock()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if st, err := os.Stat(playlist); err == nil && st.Size() > 50 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return s
}

func (a *App) timeshiftJanitor() {
	for range time.Tick(30 * time.Second) {
		now := nowMs()
		a.dvr.mu.Lock()
		var idle []string
		for id, s := range a.dvr.timeshift {
			if now-s.lastAccess > 300000 {
				idle = append(idle, id)
			}
		}
		a.dvr.mu.Unlock()
		for _, id := range idle {
			log.Printf("[DVR_TIMESHIFT] Timeshift session for job %s idle for > 5 min. Stopping background processes.", id)
			a.cleanupTimeshiftSession(id, false)
		}
	}
}

var reEventType = regexp.MustCompile(`(#EXT-X-PLAYLIST-TYPE:EVENT\r?\n)`)

func sendTimeshiftPlaylist(c *Ctx, path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return c.Send(500, "Error reading timeshift playlist.")
	}
	pl := string(data)
	if !strings.Contains(pl, "#EXT-X-START") {
		if loc := reEventType.FindStringIndex(pl); loc != nil {
			pl = pl[:loc[1]] + "#EXT-X-START:TIME-OFFSET=0,PRECISE=YES\n" + pl[loc[1]:]
		}
	}
	setNoCacheCORS(c, "application/vnd.apple.mpegurl")
	return c.Send(200, pl)
}

func setNoCacheCORS(c *Ctx, ct string) {
	h := c.W.Header()
	h.Set("Content-Type", ct)
	h.Set("Cache-Control", "no-cache, no-store, must-revalidate")
	h.Set("Pragma", "no-cache")
	h.Set("Expires", "0")
	h.Set("Access-Control-Allow-Origin", "*")
}

// ---------------------------------------------------------------- routes (src/routes/dvr.js)

func (a *App) ownedQuery(c *Ctx, admin, user string, id any) (string, []any) {
	if Truthy(c.Session.Get("isAdmin")) {
		return admin, []any{id}
	}
	return user, []any{id, sqlArg(c.Session.Get("userId"))}
}

func (a *App) registerDvrRoutes() {
	a.Handle("HEAD", "/api/dvr/timeshift/:jobId/stream.m3u8", a.requireAuth, a.requireDvrAccess, func(c *Ctx) bool {
		setNoCacheCORS(c, "application/vnd.apple.mpegurl")
		return c.NoContent(200)
	})

	a.Handle("GET", "/api/dvr/timeshift/:jobId/stream.m3u8", a.requireAuth, a.requireDvrAccess, func(c *Ctx) bool {
		jobID := c.Params["jobId"]
		q, args := a.ownedQuery(c, "SELECT filePath, status FROM dvr_jobs WHERE id = ?", "SELECT filePath, status FROM dvr_jobs WHERE id = ? AND user_id = ?", jobID)
		job, err := a.db.Get(q, args...)
		if err != nil || job == nil {
			return c.Send(404, "Recording job not found or not authorized.")
		}
		if job.Get("status") != "recording" && job.Get("status") != "reconnecting" {
			return c.Send(400, "Cannot timeshift a recording that is not in progress.")
		}
		fp := strOrEmpty(job.Get("filePath"))
		if fp == "" || !fileExists(fp) {
			return c.Send(404, "Recording file not found on disk.")
		}
		s := a.getOrCreateTimeshiftSession(jobID, fp)
		a.dvr.mu.Lock()
		s.lastAccess = nowMs()
		a.dvr.mu.Unlock()
		if !fileExists(s.playlist) {
			return c.Send(503, "Timeshift stream initializing, please retry.")
		}
		return sendTimeshiftPlaylist(c, s.playlist)
	})

	a.Handle("GET", "/api/dvr/timeshift/:jobId/:file", a.requireAuth, a.requireDvrAccess, func(c *Ctx) bool {
		jobID, file := c.Params["jobId"], c.Params["file"]
		a.dvr.mu.Lock()
		s := a.dvr.timeshift[jobID]
		dir := filepath.Join(a.cfg.DvrDir, ".timeshift", jobID)
		if s != nil {
			s.lastAccess = nowMs()
			dir = s.dir
		}
		a.dvr.mu.Unlock()
		if file == "stream.m3u8" {
			p := filepath.Join(dir, "stream.m3u8")
			if !fileExists(p) {
				return c.Send(404, "Timeshift stream not found.")
			}
			return sendTimeshiftPlaylist(c, p)
		}
		if !strings.HasPrefix(file, "seg_") || !strings.HasSuffix(file, ".ts") || strings.ContainsAny(file, "/\\") || strings.Contains(file, "..") {
			return c.Send(400, "Invalid segment filename.")
		}
		p := filepath.Join(dir, file)
		f, err := os.Open(p)
		if err != nil {
			return c.Send(404, "Segment not found.")
		}
		defer f.Close()
		setNoCacheCORS(c, "video/mp2t")
		c.W.WriteHeader(200)
		_, _ = io.Copy(c.W, f)
		return false
	})

	a.Handle("POST", "/api/dvr/timeshift/:jobId/stop", a.requireAuth, a.requireDvrAccess, func(c *Ctx) bool {
		a.cleanupTimeshiftSession(c.Params["jobId"], false)
		return c.JSON(200, Obj("success", true))
	})

	a.Handle("GET", "/api/dvr/timeshift/:jobId", a.requireAuth, a.requireDvrAccess, func(c *Ctx) bool {
		return c.redirect(302, "/api/dvr/timeshift/"+c.Params["jobId"]+"/stream.m3u8")
	})

	insertJob := func(c *Ctx, job OM, withProgramStart bool) bool {
		cols := "user_id, channelId, channelName, programTitle, startTime, endTime, status, profileId, userAgentId, preBufferMinutes, postBufferMinutes"
		vals := "?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?"
		args := []any{}
		for _, k := range []string{"user_id", "channelId", "channelName", "programTitle", "startTime", "endTime", "status", "profileId", "userAgentId", "preBufferMinutes", "postBufferMinutes"} {
			args = append(args, sqlArg(job.Get(k)))
		}
		if withProgramStart {
			cols += ", programStart"
			vals += ", ?"
			args = append(args, sqlArg(job.Get("programStart")))
		}
		id, _, err := a.db.Run("INSERT INTO dvr_jobs ("+cols+") VALUES ("+vals+")", args...)
		if err != nil {
			log.Printf("[DVR_API] Error scheduling new recording: %v", err)
			return c.JSON(500, Obj("error", "Could not schedule recording."))
		}
		job = mergeSettings(job, OM{})
		job.Set("id", id)
		a.scheduleDvrJob(job)
		return c.JSON(201, Obj("success", true, "job", job))
	}
	dvrSettings := func() (OM, OM) {
		s := a.getSettings()
		d, _ := s.Get("dvr").(OM)
		if d == nil {
			d = OM{}
		}
		return s, d
	}

	a.Handle("POST", "/api/dvr/schedule", a.requireAuth, a.requireDvrAccess, func(c *Ctx) bool {
		b := c.BodyMap()
		settings, d := dvrSettings()
		pre, _ := JSNumber(or(d.Get("preBufferMinutes"), 0))
		post, _ := JSNumber(or(d.Get("postBufferMinutes"), 0))
		ps, ok1 := parseJSDate(getU(b, "programStart"))
		pe, ok2 := parseJSDate(getU(b, "programStop"))
		if !ok1 || !ok2 {
			// The Node server crashed here (RangeError: Invalid time value).
			return c.JSON(400, Obj("error", "Valid programStart and programStop are required."))
		}
		planned := ps.Add(-time.Duration(pre * float64(time.Minute)))
		start := planned
		if planned.Before(time.Now()) {
			start = time.Now()
		}
		end := pe.Add(time.Duration(post * float64(time.Minute)))
		job := Obj("user_id", c.Session.Get("userId"), "channelId", getU(b, "channelId"), "channelName", getU(b, "channelName"), "programTitle", getU(b, "programTitle"),
			"startTime", isoTime(start), "programStart", getU(b, "programStart"), "endTime", isoTime(end), "status", "scheduled",
			"profileId", getU(d, "activeRecordingProfileId"), "userAgentId", getU(settings, "activeUserAgentId"),
			"preBufferMinutes", or(d.Get("preBufferMinutes"), int64(0)), "postBufferMinutes", or(d.Get("postBufferMinutes"), int64(0)))
		conflicts, err := a.checkForConflicts(start, end, c.Session.Get("userId"))
		if err != nil {
			return c.JSON(500, Obj("error", "Could not schedule recording."))
		}
		if len(conflicts) > 0 {
			return c.JSON(409, Obj("error", "Recording conflict detected.", "newJob", job, "conflictingJobs", conflicts))
		}
		return insertJob(c, job, true)
	})

	a.Handle("POST", "/api/dvr/schedule/manual", a.requireAuth, a.requireDvrAccess, func(c *Ctx) bool {
		b := c.BodyMap()
		settings, d := dvrSettings()
		job := Obj("user_id", c.Session.Get("userId"), "channelId", getU(b, "channelId"), "channelName", getU(b, "channelName"),
			"programTitle", "Manual Recording: "+JSString(getU(b, "channelName")), "startTime", getU(b, "startTime"), "endTime", getU(b, "endTime"),
			"status", "scheduled", "profileId", getU(d, "activeRecordingProfileId"), "userAgentId", getU(settings, "activeUserAgentId"),
			"preBufferMinutes", int64(0), "postBufferMinutes", int64(0))
		start, _ := parseJSDate(getU(b, "startTime"))
		end, _ := parseJSDate(getU(b, "endTime"))
		conflicts, err := a.checkForConflicts(start, end, c.Session.Get("userId"))
		if err != nil {
			return c.JSON(500, Obj("error", "Could not schedule recording."))
		}
		if len(conflicts) > 0 {
			return c.JSON(409, Obj("error", "Recording conflict detected.", "newJob", job, "conflictingJobs", conflicts))
		}
		return insertJob(c, job, false)
	})

	a.Handle("GET", "/api/dvr/jobs", a.requireAuth, func(c *Ctx) bool {
		toList := func(rows []OM, extra func(OM) OM) []any {
			out := []any{}
			for _, r := range rows {
				if extra != nil {
					r = extra(r)
				}
				out = append(out, r)
			}
			return out
		}
		switch {
		case Truthy(c.Session.Get("isAdmin")):
			rows, err := a.db.All(`SELECT j.*, u.username, r.durationSeconds as recordedDuration FROM dvr_jobs j JOIN users u ON j.user_id = u.id
                LEFT JOIN dvr_recordings r ON r.job_id = j.id ORDER BY j.startTime DESC`)
			if err != nil {
				return c.JSON(500, Obj("error", "Failed to retrieve all recording jobs."))
			}
			return c.JSON(200, toList(rows, nil))
		case Truthy(c.Session.Get("canUseDvr")):
			rows, err := a.db.All(`SELECT j.*, r.durationSeconds as recordedDuration FROM dvr_jobs j LEFT JOIN dvr_recordings r ON r.job_id = j.id
                WHERE j.user_id = ? ORDER BY j.startTime DESC`, sqlArg(c.Session.Get("userId")))
			if err != nil {
				return c.JSON(500, Obj("error", "Failed to retrieve your recording jobs."))
			}
			return c.JSON(200, toList(rows, func(r OM) OM {
				o := mergeSettings(r, OM{})
				o.Set("username", getUSession(c.Session, "username"))
				return o
			}))
		}
		return c.JSON(200, []any{})
	})

	a.Handle("GET", "/api/dvr/recordings", a.requireAuth, func(c *Ctx) bool {
		rows, err := a.db.All("SELECT r.*, u.username FROM dvr_recordings r JOIN users u ON r.user_id = u.id ORDER BY r.startTime DESC")
		if err != nil {
			return c.JSON(500, Obj("error", "Failed to retrieve recordings."))
		}
		out := []any{}
		for _, r := range rows {
			o := mergeSettings(r, OM{})
			o.Set("filename", filepath.Base(JSString(r.Get("filePath"))))
			out = append(out, o)
		}
		return c.JSON(200, out)
	})

	a.Handle("POST", "/api/dvr/recordings/:id/remux", a.requireAuth, a.requireDvrAccess, func(c *Ctx) bool {
		id := c.Params["id"]
		rec, err := a.db.Get("SELECT * FROM dvr_recordings WHERE id = ?", id)
		if err != nil || rec == nil {
			return c.JSON(404, Obj("error", "Recording not found."))
		}
		fp := JSString(rec.Get("filePath"))
		if !strings.HasSuffix(fp, ".ts") {
			return c.JSON(200, Obj("success", true, "filename", filepath.Base(fp), "alreadyMp4", true))
		}
		if !fileExists(fp) {
			return c.JSON(404, Obj("error", "Recording file missing on disk."))
		}
		log.Printf("[DVR_REMUX_API] Remuxing requested for recording #%s (%s)", id, fp)
		r := remuxTsToMp4(fp)
		if !r.ok {
			return c.JSON(500, Obj("error", "Failed to remux recording: "+r.err))
		}
		_, _, _ = a.db.Run("UPDATE dvr_recordings SET filePath = ?, fileSizeBytes = ?, durationSeconds = COALESCE(?, durationSeconds) WHERE id = ?", r.mp4, r.size, r.duration, id)
		_, _, _ = a.db.Run("UPDATE dvr_jobs SET filePath = ? WHERE filePath = ?", r.mp4, fp)
		return c.JSON(200, Obj("success", true, "filename", filepath.Base(r.mp4), "durationSeconds", r.duration, "fileSizeBytes", r.size))
	})

	a.Handle("GET", "/api/dvr/storage", a.requireAuth, func(c *Ctx) bool {
		if !Truthy(c.Session.Get("canUseDvr")) && !Truthy(c.Session.Get("isAdmin")) {
			return c.JSON(200, Obj("total", 0, "used", 0, "percentage", 0))
		}
		var st syscall.Statfs_t
		if err := syscall.Statfs(a.cfg.DvrDir, &st); err != nil {
			log.Printf("[DVR_STORAGE] Error checking disk usage: %v", err)
			return c.JSON(500, Obj("error", "Could not get storage information."))
		}
		total := int64(st.Blocks) * int64(st.Bsize)
		free := int64(st.Bfree) * int64(st.Bsize)
		used := total - free
		pct := int64(0)
		if total > 0 {
			pct = int64(math.Round(float64(used) / float64(total) * 100))
		}
		return c.JSON(200, Obj("total", total, "used", used, "percentage", pct))
	})

	a.Handle("DELETE", "/api/dvr/jobs/all", a.requireAuth, a.requireDvrAccess, func(c *Ctx) bool {
		uid := sqlArg(c.Session.Get("userId"))
		log.Printf("[DVR_API] Clearing all scheduled/historical jobs for user %s.", JSString(uid))
		jobs, err := a.db.All("SELECT id FROM dvr_jobs WHERE user_id = ? AND status = 'scheduled'", uid)
		if err != nil {
			return c.JSON(500, Obj("error", "Could not fetch jobs to cancel."))
		}
		for _, j := range jobs {
			a.cancelDvrSchedule(Int64(j.Get("id")))
		}
		_, n, err := a.db.Run("DELETE FROM dvr_jobs WHERE user_id = ?", uid)
		if err != nil {
			return c.JSON(500, Obj("error", "Could not clear jobs from database."))
		}
		return c.JSON(200, Obj("success", true, "deletedCount", n))
	})

	a.Handle("DELETE", "/api/dvr/recordings/all", a.requireAuth, a.requireDvrAccess, func(c *Ctx) bool {
		uid := sqlArg(c.Session.Get("userId"))
		log.Printf("[DVR_API] Deleting all completed recordings for user %s.", JSString(uid))
		recs, err := a.db.All("SELECT id, filePath FROM dvr_recordings WHERE user_id = ?", uid)
		if err != nil {
			return c.JSON(500, Obj("error", "Could not fetch recordings to delete."))
		}
		for _, r := range recs {
			_ = removeIfExists(JSString(r.Get("filePath")))
		}
		_, n, err := a.db.Run("DELETE FROM dvr_recordings WHERE user_id = ?", uid)
		if err != nil {
			return c.JSON(500, Obj("error", "Could not clear recordings from database."))
		}
		return c.JSON(200, Obj("success", true, "deletedCount", n))
	})

	a.Handle("DELETE", "/api/dvr/jobs/:id", a.requireAuth, a.requireDvrAccess, func(c *Ctx) bool {
		id, _ := ParseIntJS(c.Params["id"])
		a.cancelDvrSchedule(id)
		a.stopRecording(id)
		q, args := a.ownedQuery(c, "UPDATE dvr_jobs SET status = 'cancelled' WHERE id = ?", "UPDATE dvr_jobs SET status = 'cancelled' WHERE id = ? AND user_id = ?", id)
		_, n, err := a.db.Run(q, args...)
		if err != nil {
			return c.JSON(500, Obj("error", "Could not cancel job."))
		}
		if n == 0 {
			return c.JSON(404, Obj("error", "Job not found or not authorized to cancel."))
		}
		log.Printf("[DVR_API] Cancelled job %d.", id)
		return c.JSON(200, Obj("success", true))
	})

	a.Handle("DELETE", "/api/dvr/recordings/:id", a.requireAuth, a.requireDvrAccess, func(c *Ctx) bool {
		id := c.Params["id"]
		q, args := a.ownedQuery(c, "SELECT filePath FROM dvr_recordings WHERE id = ?", "SELECT filePath FROM dvr_recordings WHERE id = ? AND user_id = ?", id)
		row, err := a.db.Get(q, args...)
		if err != nil || row == nil {
			return c.JSON(404, Obj("error", "Recording not found or not authorized."))
		}
		_ = removeIfExists(JSString(row.Get("filePath")))
		if _, _, err := a.db.Run("DELETE FROM dvr_recordings WHERE id = ?", id); err != nil {
			return c.JSON(500, Obj("error", "Failed to delete recording record."))
		}
		return c.JSON(200, Obj("success", true))
	})

	a.Handle("POST", "/api/dvr/jobs/:id/stop", a.requireAuth, a.requireDvrAccess, func(c *Ctx) bool {
		id, _ := ParseIntJS(c.Params["id"])
		log.Printf("[DVR_API] Received request to stop recording for job %d.", id)
		a.stopRecording(id)
		end := nowISO()
		q := "UPDATE dvr_jobs SET status = 'completed', endTime = ? WHERE id = ? AND user_id = ?"
		args := []any{end, id, sqlArg(c.Session.Get("userId"))}
		if Truthy(c.Session.Get("isAdmin")) {
			q, args = "UPDATE dvr_jobs SET status = 'completed', endTime = ? WHERE id = ?", []any{end, id}
		}
		_, n, err := a.db.Run(q, args...)
		if err != nil {
			return c.JSON(500, Obj("error", "Could not update job status after stop."))
		}
		if n == 0 {
			return c.JSON(404, Obj("error", "Job not found or not authorized to stop."))
		}
		a.broadcastDvrUpdate(c.Session.Get("userId"), Obj("jobId", id, "status", "completed", "endTime", end))
		return c.JSON(200, Obj("success", true, "endTime", end))
	})

	a.Handle("PUT", "/api/dvr/jobs/:id", a.requireAuth, a.requireDvrAccess, func(c *Ctx) bool {
		id := c.Params["id"]
		b := c.BodyMap()
		st, en := getU(b, "startTime"), getU(b, "endTime")
		if !Truthy(st) || !Truthy(en) {
			return c.JSON(400, Obj("error", "Both startTime and endTime are required."))
		}
		q, args := a.ownedQuery(c, "SELECT * from dvr_jobs WHERE id = ?", "SELECT * from dvr_jobs WHERE id = ? AND user_id = ?", id)
		job, err := a.db.Get(q, args...)
		if err != nil {
			return c.JSON(500, Obj("error", "DB error fetching job."))
		}
		if job == nil {
			return c.JSON(404, Obj("error", "Job not found or unauthorized."))
		}
		if job.Get("status") != "scheduled" {
			return c.JSON(400, Obj("error", "Only scheduled jobs can be modified."))
		}
		if _, _, err := a.db.Run("UPDATE dvr_jobs SET startTime = ?, endTime = ? WHERE id = ?", sqlArg(st), sqlArg(en), id); err != nil {
			return c.JSON(500, Obj("error", "Could not update job."))
		}
		job = mergeSettings(job, Obj("startTime", st, "endTime", en))
		a.scheduleDvrJob(job)
		log.Printf("[DVR_API] Updated and rescheduled job %s.", id)
		return c.JSON(200, Obj("success", true, "job", job))
	})

	a.Handle("DELETE", "/api/dvr/jobs/:id/history", a.requireAuth, a.requireDvrAccess, func(c *Ctx) bool {
		id := c.Params["id"]
		q, args := a.ownedQuery(c, "SELECT status FROM dvr_jobs WHERE id = ?", "SELECT status FROM dvr_jobs WHERE id = ? AND user_id = ?", id)
		job, err := a.db.Get(q, args...)
		if err != nil || job == nil {
			return c.JSON(404, Obj("error", "Job not found or unauthorized."))
		}
		switch job.Get("status") {
		case "error", "cancelled", "completed":
			if _, _, err := a.db.Run("DELETE FROM dvr_jobs WHERE id = ?", id); err != nil {
				return c.JSON(500, Obj("error", "Could not delete job history."))
			}
			log.Printf("[DVR_API] Deleted job history for job %s.", id)
			return c.JSON(200, Obj("success", true))
		}
		return c.JSON(400, Obj("error", "Only completed, cancelled, or error jobs can be removed from history."))
	})
}
