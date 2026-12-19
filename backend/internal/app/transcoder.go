package app

// A transcoder is one ffmpeg process whose output fans out to every viewer session attached to
// it. Live MPEG-TS transcodes are shared by every user watching the same channel with the same
// stream profile and user agent: one GPU encode and one upstream (provider) connection instead of
// one per viewer. Seeks, VOD and fMP4 output stay private to their session.
//
// Viewer sessions (streamProc) keep their own key, history row and live-activity entry; stopping
// one (admin stop, /api/stream/stop, janitor) detaches it, and ffmpeg is killed when the last
// session detaches.

import (
	"bufio"
	"io"
	"log"
	"os/exec"
	"strings"
	"sync"
	"time"
)

type transcoder struct {
	key         string // sharing key; "" when private to one session
	cmd         *exec.Cmd
	contentType string

	mu      sync.Mutex
	subs    map[int]chan []byte
	nextSub int
	done    chan struct{} // closed when ffmpeg's output ends
	gop     *tsGOPCache   // MPEG-TS output only
	viewers int           // attached sessions
	closing bool          // the last session left: no new session may attach
}

// shareKeyFor returns the key under which a transcode can be shared, or "" when it must stay
// private: seeking, VOD and non-MPEG-TS output (fMP4 needs its init segment, which late joiners
// would miss).
func shareKeyFor(streamURL, profileID, userAgentID, contentType, mediaType string, seeking bool) string {
	if seeking || contentType != "video/mp2t" || mediaType != "live" {
		return ""
	}
	return streamURL + "::" + profileID + "::" + userAgentID
}

func newTranscoder(key string, cmd *exec.Cmd, contentType string) *transcoder {
	t := &transcoder{key: key, cmd: cmd, contentType: contentType, subs: map[int]chan []byte{}, done: make(chan struct{}), viewers: 1}
	if contentType == "video/mp2t" {
		t.gop = newTSGOPCache()
	}
	return t
}

// acquire attaches one more session; it fails once the transcoder is shutting down or has ended.
func (t *transcoder) acquire() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	select {
	case <-t.done:
		return false
	default:
	}
	if t.closing {
		return false
	}
	t.viewers++
	return true
}

// release detaches one session and kills ffmpeg when it was the last one.
func (t *transcoder) release() {
	t.mu.Lock()
	t.viewers--
	last := t.viewers <= 0 && !t.closing
	if last {
		t.closing = true
	}
	t.mu.Unlock()
	if last && t.cmd != nil && t.cmd.Process != nil {
		log.Printf("[STREAM] Last viewer left transcode PID %d; terminating it.", t.cmd.Process.Pid)
		_ = t.cmd.Process.Kill()
	}
}

func (t *transcoder) viewerCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.viewers
}

func (t *transcoder) pid() int {
	if t.cmd != nil && t.cmd.Process != nil {
		return t.cmd.Process.Pid
	}
	return 0
}

// subscribe registers a reader of the output. A late reader of MPEG-TS output first gets the
// cached GOP so that it starts on a keyframe. The channel closes when ffmpeg ends or the reader
// lags too far behind.
func (t *transcoder) subscribe() (int, chan []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	ch := make(chan []byte, 512)
	id := t.nextSub
	t.nextSub++
	select {
	case <-t.done:
		close(ch)
		return id, ch
	default:
	}
	if t.gop != nil {
		if snap := t.gop.snapshot(); len(snap) > 0 {
			ch <- snap
		}
	}
	t.subs[id] = ch
	return id, ch
}

func (t *transcoder) unsubscribe(id int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ch, ok := t.subs[id]; ok {
		delete(t.subs, id)
		close(ch)
	}
}

// pump copies ffmpeg stdout to every subscriber (data is dropped while nobody listens).
func (t *transcoder) pump(r io.Reader) {
	buf := make([]byte, 64*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			t.mu.Lock()
			if t.gop != nil {
				chunk = t.gop.write(chunk)
			}
			if len(chunk) > 0 {
				for id, ch := range t.subs {
					select {
					case ch <- chunk:
					default:
						log.Printf("[STREAM] Client %d of transcode %d is too slow; dropping it.", id, t.pid())
						delete(t.subs, id)
						close(ch)
					}
				}
			}
			t.mu.Unlock()
		}
		if err != nil {
			break
		}
	}
	t.mu.Lock()
	close(t.done)
	for id, ch := range t.subs {
		delete(t.subs, id)
		close(ch)
	}
	t.mu.Unlock()
}

// startTranscoder starts ffmpeg and registers it under shareKey when that is not empty. label
// (the first session's key) tags its log lines. The caller holds a.st.mu.
func (a *App) startTranscoder(shareKey, label string, args []string, contentType string) (*transcoder, error) {
	cmd := exec.Command("ffmpeg", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	tc := newTranscoder(shareKey, cmd, contentType)
	if shareKey != "" {
		a.st.transcoders[shareKey] = tc
	}
	log.Printf("[STREAM] Started FFMPEG process with PID: %d for %s (shared: %t).", tc.pid(), label, shareKey != "")
	go func() {
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			text := strings.TrimSpace(sc.Text())
			if text == "" {
				continue
			}
			if reFfmpegLevel.MatchString(text) {
				log.Printf("[FFMPEG] Stream: %s - %s", label, text)
			} else {
				log.Printf("[FFMPEG_ERROR] Stream: %s - %s", label, text)
			}
		}
	}()
	go func() {
		tc.pump(stdout)
		code := 0
		if err := cmd.Wait(); err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			}
		}
		log.Printf("[STREAM] ffmpeg process PID %d (%s) exited with code %d", tc.pid(), label, code)
		a.st.mu.Lock()
		if shareKey != "" && a.st.transcoders[shareKey] == tc {
			delete(a.st.transcoders, shareKey)
		}
		var ended []*streamProc
		for _, k := range append([]string(nil), a.st.streamOrder...) {
			if p := a.st.streams[k]; p.tc == tc {
				a.st.deleteStream(k)
				p.end(false)
				ended = append(ended, p)
			}
		}
		a.st.mu.Unlock()
		now := time.Now()
		for _, p := range ended {
			a.endHistory(p.HistoryID, p.StartTime, now)
		}
		a.broadcastAdminUpdate()
	}()
	return tc, nil
}
