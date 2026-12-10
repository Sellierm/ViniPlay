package app

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// logSystem mirrors src/logger.js: every log line goes to stdout and to a rotating
// viniplay-<timestamp>.log file in LOGS_DIR, with credentials redacted.
type logSystem struct {
	mu       sync.Mutex
	dir      string
	file     *os.File
	path     string
	size     int64
	cfgCache OM
}

// setSettings caches settings.logs (read once at startup, like the Node logger).
func (l *logSystem) setSettings(s OM) {
	logs, _ := s.Get("logs").(OM)
	l.mu.Lock()
	l.cfgCache = logs
	l.mu.Unlock()
}

var (
	reRedactUserinfo = regexp.MustCompile(`(\w+://)[^/\s:@]+:[^/\s@]+@`)
	reRedactQuery    = regexp.MustCompile(`(?i)([?&](?:username|password|user|pass|token|api_key|apikey)=)[^&\s"']+`)
	reRedactXCPath   = regexp.MustCompile(`(?i)(/(?:live|movie|series|timeshift)/)[^/\s]+/[^/\s]+/`)
	reRedactXCShort  = regexp.MustCompile(`(?i)(https?://[^/\s]+/)([^/\s?]+)/[^/\s?]+/(\d+(?:\.\w+)?)([\s"'?:,)]|$)`)
)

func redactSecrets(s string) string {
	s = reRedactUserinfo.ReplaceAllString(s, "${1}***:***@")
	s = reRedactQuery.ReplaceAllString(s, "${1}***")
	s = reRedactXCPath.ReplaceAllString(s, "${1}***/***/")
	// RE2 has no lookahead: emulate (?!(live|movie|series|timeshift)/) and (?=...).
	s = reRedactXCShort.ReplaceAllStringFunc(s, func(m string) string {
		g := reRedactXCShort.FindStringSubmatch(m)
		switch strings.ToLower(g[2]) {
		case "live", "movie", "series", "timeshift":
			return m
		}
		return g[1] + "***/***/" + g[3] + g[4]
	})
	return s
}

func (l *logSystem) cfg() (maxFiles int, maxSize int64, days float64) {
	maxFiles, maxSize, days = 5, 5*1024*1024, 7
	if logs := l.cfgCache; logs != nil {
		if v, ok := JSNumber(logs.Get("maxFiles")); ok && v != 0 {
			maxFiles = int(v)
		}
		if v, ok := JSNumber(logs.Get("maxFileSizeBytes")); ok && v != 0 {
			maxSize = int64(v)
		}
		days, _ = JSNumber(logs.Get("autoDeleteDays"))
	}
	return
}

func logTimestampName() string {
	return "viniplay-" + strings.NewReplacer(":", "-", ".", "-").Replace(nowISO()) + ".log"
}

// Write implements io.Writer for the standard logger.
func (l *logSystem) Write(p []byte) (int, error) {
	msg := redactSecrets(strings.TrimRight(string(p), "\n"))
	_, _ = os.Stdout.WriteString(msg + "\n")
	l.mu.Lock()
	defer l.mu.Unlock()
	_, maxSize, _ := l.cfg()
	if l.size >= maxSize {
		l.rotate()
	}
	if l.file == nil {
		if l.path == "" {
			l.path = filepath.Join(l.dir, logTimestampName())
		}
		f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return len(p), nil
		}
		l.file = f
		if st, err := f.Stat(); err == nil {
			l.size = st.Size()
		}
	}
	level := "LOG"
	if bytes.Contains(p, []byte("ERROR")) || bytes.Contains(p, []byte(" FAILED")) {
		level = "ERROR"
	}
	line := "[" + level + "] " + nowISO() + " " + msg + "\n"
	n, _ := l.file.WriteString(line)
	l.size += int64(n)
	return len(p), nil
}

func (l *logSystem) rotate() {
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
	l.path = filepath.Join(l.dir, logTimestampName())
	l.size = 0
	_, _ = os.Stdout.WriteString("[LOG_ROTATE] Created new log file: " + filepath.Base(l.path) + "\n")
	l.cleanupByCount()
}

type logFileInfo struct {
	name  string
	mtime time.Time
	size  int64
}

func listLogFiles(dir string) []logFileInfo {
	entries, _ := os.ReadDir(dir)
	var out []logFileInfo
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "viniplay-") && strings.HasSuffix(e.Name(), ".log") {
			if st, err := e.Info(); err == nil {
				out = append(out, logFileInfo{e.Name(), st.ModTime(), st.Size()})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].mtime.After(out[j].mtime) })
	return out
}

func (l *logSystem) cleanupByCount() {
	maxFiles, _, _ := l.cfg()
	files := listLogFiles(l.dir)
	if len(files) > maxFiles {
		for _, f := range files[maxFiles:] {
			if os.Remove(filepath.Join(l.dir, f.name)) == nil {
				_, _ = os.Stdout.WriteString("[LOG_CLEANUP] Deleted old log file: " + f.name + "\n")
			}
		}
	}
}

func (l *logSystem) cleanupByAge() {
	l.mu.Lock()
	_, _, days := l.cfg()
	l.mu.Unlock()
	if days == 0 {
		return
	}
	cutoff := time.Now().Add(-time.Duration(days * 24 * float64(time.Hour)))
	for _, f := range listLogFiles(l.dir) {
		if f.mtime.Before(cutoff) {
			if os.Remove(filepath.Join(l.dir, f.name)) == nil {
				_, _ = os.Stdout.WriteString("[LOG_CLEANUP] Deleted old log file (age): " + f.name + "\n")
			}
		}
	}
}

// currentLogPath returns the active log file (logs routes).
func (l *logSystem) currentLogPath() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.path
}

// resetCurrent closes the active file so the next line starts a new one (after clearing logs).
func (l *logSystem) resetCurrent() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
	l.path = ""
	l.size = 0
}
