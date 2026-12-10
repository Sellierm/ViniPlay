package app

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// Run starts the server: config, database, session secret, routes, optional legacy Node, HTTP.
func Run() error {
	log.SetFlags(0)
	cfg := LoadConfig()
	db, err := OpenDB(cfg.DBPath)
	if err != nil {
		log.Fatalf("[DB] Error opening database: %v", err)
	}
	a := &App{cfg: cfg, db: db}
	a.initSessionSecret()
	a.registerRoutes()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if script := os.Getenv("VINIPLAY_LEGACY_NODE_SCRIPT"); script != "" {
		a.startLegacyNode(ctx, script, stop)
	}
	if cfg.NodeUpstream != "" {
		a.proxy = newProxy(cfg.NodeUpstream)
		log.Printf("[PROXY] Routes not ported to Go yet are forwarded to %s", cfg.NodeUpstream)
	}

	srv := &http.Server{Addr: cfg.ListenAddr, Handler: a, ReadHeaderTimeout: 30 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Printf("\n======================================================\n VINI PLAY server listening at http://localhost%s\n======================================================\n", cfg.ListenAddr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

// registerRoutes registers every Go route in the original Express order.
func (a *App) registerRoutes() {
	a.registerAuthRoutes()
	a.registerUserRoutes()
}

// initSessionSecret mirrors src/session.js: env, else settings.json, else generate and persist.
func (a *App) initSessionSecret() {
	if a.cfg.SessionSecretEnv != "" {
		log.Println("[SECURITY] Loaded SESSION_SECRET from environment variable.")
		a.sessionSecret = a.cfg.SessionSecretEnv
	} else {
		log.Println("[SECURITY] SESSION_SECRET not found in environment. Checking settings.json...")
		settings := a.readSettingsRaw()
		if s, ok := settings.Get("generatedSessionSecret").(string); ok && s != "" {
			log.Println("[SECURITY] Found existing session secret in settings.json.")
			a.sessionSecret = s
		} else {
			log.Println("[SECURITY] No secret in settings.json. Generating a new one...")
			a.sessionSecret = randomHex(64)
			settings.Set("generatedSessionSecret", a.sessionSecret)
			if err := os.WriteFile(a.cfg.SettingsPath, []byte(JSONStringifyIndent(settings)), 0o644); err != nil {
				log.Printf("[SETTINGS] Error saving settings: %v", err)
			}
			log.Println("[SECURITY] New session secret generated and saved to settings.json.")
		}
	}
	if strings.Contains(a.sessionSecret, "replace_this") {
		log.Println("[SECURITY] Using a weak or default SESSION_SECRET. Please replace it.")
	}
}

// readSettingsRaw reads settings.json as an ordered object (empty when missing or invalid).
func (a *App) readSettingsRaw() OM {
	data, err := os.ReadFile(a.cfg.SettingsPath)
	if err != nil {
		return OM{}
	}
	v, err := ParseJSON(data)
	if err != nil {
		return OM{}
	}
	if m, ok := v.(OM); ok {
		return m
	}
	return OM{}
}

// startLegacyNode runs the Node server for the routes not ported yet; the Go server exits with it.
func (a *App) startLegacyNode(ctx context.Context, script string, stop context.CancelFunc) {
	cmd := exec.CommandContext(ctx, "node", script)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), "SESSION_SECRET="+a.sessionSecret)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	if err := cmd.Start(); err != nil {
		log.Fatalf("[LEGACY] Could not start the Node server: %v", err)
	}
	log.Printf("[LEGACY] Node server started (PID %d) for routes not ported to Go yet.", cmd.Process.Pid)
	go func() {
		err := cmd.Wait()
		if ctx.Err() == nil {
			log.Printf("[LEGACY] Node server exited (%v); stopping.", err)
			stop()
		}
	}()
}
