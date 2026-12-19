package app

import (
	"bytes"
	"os"
	"testing"
)

// testdata/gop.ts: 3 s of 160x90 H.264 (keyframe every 25 frames) + AAC, written by
//
//	ffmpeg -f lavfi -i testsrc=size=160x90:rate=25 -f lavfi -i sine -t 3 \
//	  -c:v libx264 -preset ultrafast -g 25 -c:a aac -f mpegts pipe:1
func loadGOPFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/gop.ts")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func tsPID(pkt []byte) int { return int(pkt[1]&0x1f)<<8 | int(pkt[2]) }

func isVideoKeyframe(pkt []byte, videoPID int) bool {
	return tsPID(pkt) == videoPID && pkt[1]&0x40 != 0 && pkt[3]&0x20 != 0 && pkt[4] > 0 && pkt[5]&0x40 != 0
}

func TestTSGOPCacheStartsOnPATBeforeKeyframe(t *testing.T) {
	ts := loadGOPFixture(t)
	g := newTSGOPCache()
	var out bytes.Buffer
	// Odd chunk sizes split packets across writes, as pipe reads do.
	for off, step := 0, 1000; off < len(ts); off += step {
		end := min(off+step, len(ts))
		out.Write(g.write(append([]byte(nil), ts[off:end]...)))
		if len(out.Bytes())%tsPacketSize != 0 {
			t.Fatalf("write returned a partial packet (total %d bytes)", out.Len())
		}
	}
	if !bytes.Equal(out.Bytes(), ts) {
		t.Fatal("aligned output differs from the input stream")
	}
	if g.videoPID != 0x100 {
		t.Fatalf("video PID = %#x, want 0x100", g.videoPID)
	}
	snap := g.snapshot()
	if len(snap) == 0 || len(snap)%tsPacketSize != 0 {
		t.Fatalf("snapshot of %d bytes", len(snap))
	}
	if tsPID(snap) != 0 || tsPID(snap[tsPacketSize:]) != g.pmtPID || !isVideoKeyframe(snap[2*tsPacketSize:], g.videoPID) {
		t.Fatal("snapshot must start with PAT, PMT, then a video keyframe")
	}
	if !bytes.HasSuffix(ts, snap) {
		t.Fatal("snapshot must be the tail of the stream")
	}
	// The cache holds one GOP (1 s), not the whole stream.
	if len(snap) >= len(ts)/2 {
		t.Fatalf("snapshot keeps %d of %d bytes: more than one GOP", len(snap), len(ts))
	}
}

func TestTSGOPCacheSnapshotsAreStable(t *testing.T) {
	ts := loadGOPFixture(t)
	g := newTSGOPCache()
	var snaps [][]byte
	var copies [][]byte
	for off := 0; off < len(ts); off += tsPacketSize * 7 {
		g.write(append([]byte(nil), ts[off:min(off+tsPacketSize*7, len(ts))]...))
		if s := g.snapshot(); s != nil {
			snaps = append(snaps, s)
			copies = append(copies, append([]byte(nil), s...))
		}
	}
	for i := range snaps {
		if !bytes.Equal(snaps[i], copies[i]) {
			t.Fatalf("snapshot %d changed after later writes", i)
		}
	}
}

func TestTSGOPCacheNoSnapshotBeforeKeyframe(t *testing.T) {
	ts := loadGOPFixture(t)
	g := newTSGOPCache()
	g.write(append([]byte(nil), ts[:3*tsPacketSize]...)) // SDT, PAT, PMT: no keyframe yet
	if g.snapshot() != nil {
		t.Fatal("no snapshot may exist before the first keyframe")
	}
}

func TestTSGOPCachePassesThroughWithoutSync(t *testing.T) {
	g := newTSGOPCache()
	junk := bytes.Repeat([]byte("not a transport stream "), 40)
	if got := g.write(append([]byte(nil), junk...)); !bytes.Equal(got, junk) {
		t.Fatal("non-TS bytes must pass through unchanged")
	}
	if got := g.write([]byte("tail")); string(got) != "tail" || g.snapshot() != nil {
		t.Fatal("after losing sync the cache must stay off and pass bytes through")
	}
}
