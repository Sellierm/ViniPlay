package app

import (
	"context"
	"log"
	"net/http"
	"time"
)

// serveHealthz answers GET/HEAD /healthz without authentication, for the Docker HEALTHCHECK and
// dashboards: 200 when the server is up and the database answers, 503 otherwise. It reveals nothing
// beyond that status.
func (a *App) serveHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	status, body := http.StatusOK, `{"status":"ok"}`
	if err := a.db.PingContext(ctx); err != nil {
		log.Printf("[HEALTH] Database check failed: %v", err)
		status, body = http.StatusServiceUnavailable, `{"status":"error"}`
	}
	w.WriteHeader(status)
	if r.Method != "HEAD" {
		_, _ = w.Write([]byte(body + "\n"))
	}
}
