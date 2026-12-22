package app

import (
	"context"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Run starts the server: config, logs, database, session secret, routes, background jobs, HTTP.
func Run() error {
	log.SetFlags(0)
	cfg := LoadConfig()
	logSys := &logSystem{dir: cfg.LogsDir}
	log.SetOutput(logSys)
	db, err := OpenDB(cfg.DBPath)
	if err != nil {
		log.Fatalf("[DB] Error opening database: %v", err)
	}
	a := &App{cfg: cfg, db: db, st: newEngineState(), logos: newLogoStore(), recentFailedLogos: map[string]int64{},
		sched: newSourceScheduler(), dvr: newDvrState(), logSys: logSys}
	settings := a.getSettings()
	logSys.setSettings(settings)
	a.logoSettings.set(settings)
	a.onSettingsSaved = a.updateAndScheduleSourceRefreshes
	a.loadOrCreateVapidKeys()
	a.initSessionSecret()
	a.cleanupHLSDir()
	a.recoverDvrJobs()
	a.initChannelHealth()
	logSys.cleanupByAge()
	go func() {
		for range time.Tick(24 * time.Hour) {
			logSys.cleanupByAge()
		}
	}()
	log.Println("[LOG_SYSTEM] Log rotation system initialized.")
	a.registerRoutes()
	a.detectHardwareAcceleration()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: a, ReadHeaderTimeout: 30 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		a.endAllStreams()
		a.dvrStopAll()
		_ = srv.Shutdown(shutdown)
	}()
	log.Printf("\n======================================================\n VINI PLAY server listening at http://localhost%s\n======================================================\n", cfg.ListenAddr)
	a.startBackgroundJobs()
	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

// startBackgroundJobs mirrors the post-listen startup of server.js.
func (a *App) startBackgroundJobs() {
	a.closeInterruptedHistory()
	go func() {
		s := a.processAndMergeSources(nil)
		log.Println("[INIT] Initial source processing complete.")
		if err := a.writeSettingsFile(s); err != nil {
			log.Printf("[INIT] Initial source processing failed: %v", err)
		}
		a.updateAndScheduleSourceRefreshes()
		a.runVodPurge()
	}()
	go func() {
		for range time.Tick(60 * time.Second) {
			a.checkAndSendNotifications()
		}
	}()
	log.Println("[Push] Notification checker started.")
	go func() {
		for range time.Tick(60 * time.Second) {
			a.cleanupInactiveStreams()
		}
	}()
	log.Println("[JANITOR] Inactive stream cleanup process started.")
	go a.timeshiftJanitor()
	go func() {
		for {
			now := time.Now()
			next := time.Date(now.Year(), now.Month(), now.Day(), 2, 0, 0, 0, time.Local)
			if !next.After(now) {
				next = next.AddDate(0, 0, 1)
			}
			time.Sleep(time.Until(next))
			a.autoDeleteOldRecordings()
			a.runVodPurge()
		}
	}()
	log.Println("[DVR_STORAGE] Scheduled daily cleanup of old recordings.")
	go a.channelHealthScheduler()
	log.Printf("[HEALTH] Nightly channel check scheduled at %02d:00 (settings channelHealthHour, -1 disables).", a.healthHour())
}

// registerRoutes registers every route in the original Express order.
func (a *App) registerRoutes() {
	a.Handle("GET", "/dvr/*", a.requireAuth, a.serveDvrFile)
	a.registerAuthRoutes()
	a.registerUserRoutes()
	a.registerAdminUserDelete()
	a.registerSourceRoutes()
	a.registerSettingsRoutes()
	a.registerVodRoutes()
	a.registerUserDataRoutes()
	a.registerAdminRoutes()
	a.registerStreamRoutes()
	a.registerHLSRoutes()
	a.registerDvrRoutes()
	a.registerSystemRoutes()
	a.registerImageRoutes()
	a.registerLogRoutes()
	a.registerChannelHealthRoutes()
	a.Handle("GET", "*", a.serveSPA)
}

// serveDvrFile mirrors app.use('/dvr', requireAuth, express.static(DVR_DIR)); misses fall through to the SPA.
func (a *App) serveDvrFile(c *Ctx) bool {
	rel := c.R.URL.Path[len("/dvr"):] // already decoded; the route matched the prefix case-insensitively
	clean := path.Clean("/" + rel)
	hidden := false
	for _, part := range strings.Split(clean, "/") {
		if strings.HasPrefix(part, ".") {
			hidden = true
		}
	}
	file := filepath.Join(a.cfg.DvrDir, filepath.FromSlash(clean))
	if st, err := os.Stat(file); err == nil && !hidden && st.Mode().IsRegular() {
		a.serveStatic(c.W, c.R, file, false)
		return false
	}
	return a.serveSPA(c)
}

// serveSPA mirrors the catch-all app.get('*'): a public file, else index.html (never cached).
func (a *App) serveSPA(c *Ctx) bool {
	if p := c.R.URL.Path; !strings.Contains(p, "\x00") {
		file := filepath.Join(a.cfg.PublicDir, filepath.FromSlash(path.Clean("/"+p)))
		if st, err := os.Lstat(file); err == nil && st.Mode().IsRegular() {
			a.serveStatic(c.W, c.R, file, true)
			return false
		}
	}
	c.W.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	a.serveStatic(c.W, c.R, filepath.Join(a.cfg.PublicDir, "index.html"), true)
	return false
}

// initSessionSecret mirrors src/session.js: env, else settings.json, else generate and persist.
func (a *App) initSessionSecret() {
	if a.cfg.SessionSecretEnv != "" {
		log.Println("[SECURITY] Loaded SESSION_SECRET from environment variable.")
		a.sessionSecret = a.cfg.SessionSecretEnv
	} else {
		log.Println("[SECURITY] SESSION_SECRET not found in environment. Checking settings.json...")
		settings := a.getSettings()
		if s, ok := settings.Get("generatedSessionSecret").(string); ok && s != "" {
			log.Println("[SECURITY] Found existing session secret in settings.json.")
			a.sessionSecret = s
		} else {
			log.Println("[SECURITY] No secret in settings.json. Generating a new one...")
			a.sessionSecret = randomHex(64)
			settings.Set("generatedSessionSecret", a.sessionSecret)
			a.saveSettings(settings)
			log.Println("[SECURITY] New session secret generated and saved to settings.json.")
		}
	}
	if strings.Contains(a.sessionSecret, "replace_this") {
		log.Println("[SECURITY] Using a weak or default SESSION_SECRET. Please replace it.")
	}
}
