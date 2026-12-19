package app

import (
	"bytes"
	"io"
	"testing"
	"time"
)

func drain(ch chan []byte, timeout time.Duration) []byte {
	var out bytes.Buffer
	deadline := time.After(timeout)
	for {
		select {
		case c, ok := <-ch:
			if !ok {
				return out.Bytes()
			}
			out.Write(c)
		case <-deadline:
			return out.Bytes()
		}
	}
}

func TestTranscoderLateViewerStartsOnKeyframe(t *testing.T) {
	ts := loadGOPFixture(t)
	tc := newTranscoder("url::profile::ua", nil, "video/mp2t")
	r, w := io.Pipe()
	go tc.pump(r)

	_, first := tc.subscribe()
	half := len(ts) / 2
	_, _ = w.Write(ts[:half])
	// Wait until the pump has consumed the first half.
	for deadline := time.Now().Add(2 * time.Second); ; {
		tc.mu.Lock()
		got := tc.gop.snapshot() != nil
		tc.mu.Unlock()
		if got || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !tc.acquire() {
		t.Fatal("a running transcoder must accept another viewer")
	}
	_, late := tc.subscribe()
	_, _ = w.Write(ts[half:])
	_ = w.Close()

	all := drain(first, 2*time.Second)
	if !bytes.Equal(all, ts) {
		t.Fatalf("first viewer got %d bytes, want the whole %d-byte stream", len(all), len(ts))
	}
	got := drain(late, 2*time.Second)
	if len(got) == 0 || tsPID(got) != 0 || !isVideoKeyframe(got[2*tsPacketSize:], 0x100) {
		t.Fatal("late viewer must start with PAT, PMT and a video keyframe")
	}
	if !bytes.HasSuffix(ts, got) || len(got) >= len(ts) {
		t.Fatalf("late viewer got %d bytes that are not a tail of the stream", len(got))
	}
	if tc.acquire() {
		t.Fatal("an ended transcoder must refuse new viewers")
	}
}

func TestTranscoderReleaseKeepsItForOtherViewers(t *testing.T) {
	tc := newTranscoder("k", nil, "video/mp2t") // one viewer
	if !tc.acquire() || tc.viewerCount() != 2 {
		t.Fatal("acquire must add a viewer")
	}
	tc.release()
	if tc.closing || tc.viewerCount() != 1 {
		t.Fatal("one viewer left: the transcoder must keep running")
	}
	tc.release()
	if !tc.closing {
		t.Fatal("last viewer left: the transcoder must shut down")
	}
	if tc.acquire() {
		t.Fatal("a closing transcoder must refuse new viewers")
	}
}

func TestShareKeyFor(t *testing.T) {
	if k := shareKeyFor("http://x/1", "p", "ua", "video/mp2t", "live", false); k == "" {
		t.Fatal("live MPEG-TS must be shareable")
	}
	for name, k := range map[string]string{
		"seek": shareKeyFor("http://x/1", "p", "ua", "video/mp2t", "live", true),
		"fmp4": shareKeyFor("http://x/1", "p", "ua", "video/mp4", "live", false),
		"vod":  shareKeyFor("http://x/1", "p", "ua", "video/mp2t", "movie", false),
	} {
		if k != "" {
			t.Fatalf("%s must stay private, got share key %q", name, k)
		}
	}
}

func TestStreamSessionKillDetachesOnlyItself(t *testing.T) {
	tc := newTranscoder("k", nil, "video/mp2t")
	tc.acquire()
	a := &streamProc{tc: tc, done: make(chan struct{})}
	b := &streamProc{tc: tc, done: make(chan struct{})}
	a.kill()
	a.kill() // idempotent
	select {
	case <-a.done:
	default:
		t.Fatal("killed session must be done")
	}
	select {
	case <-b.done:
		t.Fatal("the other session must keep playing")
	default:
	}
	if tc.viewerCount() != 1 || tc.closing {
		t.Fatalf("viewers = %d, closing = %t; want 1 viewer still running", tc.viewerCount(), tc.closing)
	}
	b.kill()
	if !tc.closing {
		t.Fatal("transcoder must shut down when its last session is killed")
	}
}
