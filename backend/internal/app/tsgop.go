package app

import "log"

// tsGOPCache follows the MPEG-TS output of a transcode and keeps the packets written since the
// start of the latest video GOP. ffmpeg writes a PAT and a PMT right before each video keyframe,
// so the cache starts at that PAT: a viewer joining a running transcode gets it first and starts
// decoding on a keyframe at once, instead of waiting mid-GOP on undecodable frames.
//
// For streams without video (radio) every PAT starts a new "GOP".

const (
	tsPacketSize  = 188
	tsSyncByte    = 0x47
	tsGOPCacheMax = 16 << 20 // past this (no keyframe for a long time) the cache is dropped
)

type tsGOPCache struct {
	partial   []byte // start of a packet split across two writes
	cache     []byte // packets since the last anchor (or since the last PAT while unanchored)
	anchored  bool   // cache starts on a GOP boundary and can be replayed
	patAt     int    // offset in cache of the last PAT packet, -1 if none
	pmtPID    int    // -1 until a PAT names it
	videoPID  int    // -1 until a PMT lists a video stream
	pmtParsed bool
	broken    bool // sync lost: bytes pass through unchanged and nothing is cached
}

func newTSGOPCache() *tsGOPCache {
	return &tsGOPCache{patAt: -1, pmtPID: -1, videoPID: -1}
}

// write consumes a chunk of transcoder output and returns the whole packets it completes, so
// that every chunk handed to viewers starts on a packet boundary. b must not be reused by the
// caller.
func (g *tsGOPCache) write(b []byte) []byte {
	if g.broken {
		return b
	}
	data := b
	if len(g.partial) > 0 {
		data = append(g.partial, b...)
		g.partial = nil
	}
	n := len(data) / tsPacketSize * tsPacketSize
	for off := 0; off < n; off += tsPacketSize {
		if data[off] != tsSyncByte {
			log.Printf("[STREAM] MPEG-TS sync lost at byte %d of a chunk; late viewers will join without a GOP cache.", off)
			g.broken, g.cache, g.anchored, g.partial = true, nil, false, nil
			return data
		}
		g.packet(data[off : off+tsPacketSize])
	}
	if n < len(data) {
		g.partial = append([]byte(nil), data[n:]...)
	}
	return data[:n]
}

// snapshot returns the cached GOP, or nil when there is none to replay. The slice is shared and
// must not be modified; later writes never touch its bytes.
func (g *tsGOPCache) snapshot() []byte {
	if !g.anchored || len(g.cache) == 0 {
		return nil
	}
	return g.cache[:len(g.cache):len(g.cache)]
}

// restartAt drops the cache before off, copying the rest into a new array so that snapshots
// already handed out keep their bytes.
func (g *tsGOPCache) restartAt(off int) {
	rest := make([]byte, len(g.cache)-off, len(g.cache)-off+256<<10)
	copy(rest, g.cache[off:])
	g.cache = rest
	if g.patAt >= off {
		g.patAt -= off
	} else {
		g.patAt = -1
	}
}

func (g *tsGOPCache) packet(pkt []byte) {
	pid := int(pkt[1]&0x1f)<<8 | int(pkt[2])
	pusi := pkt[1]&0x40 != 0
	afc := pkt[3] >> 4 & 3
	payload := 4
	rai := false
	if afc&2 != 0 {
		afLen := int(pkt[4])
		rai = afLen > 0 && pkt[5]&0x40 != 0
		payload += 1 + afLen
	}
	hasPayload := afc&1 != 0 && payload < tsPacketSize

	switch {
	case pid == 0:
		if pusi && hasPayload {
			if p := parsePATProgramPID(pkt[payload:]); p >= 0 {
				g.pmtPID = p
			}
		}
		switch {
		case g.pmtParsed && g.videoPID < 0:
			g.restartAt(len(g.cache)) // audio only: each PAT is a starting point
			g.anchored = true
		case !g.anchored:
			g.restartAt(len(g.cache)) // nothing worth keeping before a PAT
		}
		g.patAt = len(g.cache)
	case pid == g.pmtPID && pusi && hasPayload:
		if v, ok := parsePMTVideoPID(pkt[payload:]); ok {
			g.videoPID, g.pmtParsed = v, true
		}
	case pid == g.videoPID && pusi && rai:
		// Keyframe: the GOP starts at the PAT written just before it, else at the keyframe.
		start := len(g.cache)
		if g.patAt >= 0 {
			start = g.patAt
		}
		g.restartAt(start)
		g.patAt = -1
		g.anchored = true
	}

	g.cache = append(g.cache, pkt...)
	if len(g.cache) > tsGOPCacheMax {
		g.cache, g.anchored, g.patAt = nil, false, -1
	}
}

// psiSection returns the section that starts in a PSI payload (after the pointer field).
func psiSection(payload []byte, tableID byte) []byte {
	if len(payload) < 1 {
		return nil
	}
	start := 1 + int(payload[0])
	if start+3 > len(payload) || payload[start] != tableID {
		return nil
	}
	s := payload[start:]
	end := 3 + (int(s[1]&0x0f)<<8 | int(s[2]))
	if end > len(s) || end < 12 {
		return nil // sections spanning packets are not needed for ffmpeg's output
	}
	return s[:end-4] // without the CRC
}

// parsePATProgramPID returns the PMT PID of the first program, or -1.
func parsePATProgramPID(payload []byte) int {
	s := psiSection(payload, 0x00)
	for i := 8; i+4 <= len(s); i += 4 {
		if s[i] != 0 || s[i+1] != 0 { // program 0 is the network PID
			return int(s[i+2]&0x1f)<<8 | int(s[i+3])
		}
	}
	return -1
}

// parsePMTVideoPID returns the PID of the first video stream (-1 if none) and whether the PMT
// could be read.
func parsePMTVideoPID(payload []byte) (int, bool) {
	s := psiSection(payload, 0x02)
	if s == nil {
		return -1, false
	}
	i := 12 + (int(s[10]&0x0f)<<8 | int(s[11]))
	for i+5 <= len(s) {
		streamType := s[i]
		pid := int(s[i+1]&0x1f)<<8 | int(s[i+2])
		switch streamType {
		case 0x01, 0x02, 0x10, 0x1b, 0x20, 0x24, 0x33, 0x42, 0xd1, 0xea:
			return pid, true
		}
		i += 5 + (int(s[i+3]&0x0f)<<8 | int(s[i+4]))
	}
	return -1, true
}
