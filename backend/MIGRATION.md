# Migration Node.js -> Go

The Go server (`backend/`) replaces the Node.js server (`server.js` + `src/`) with the same HTTP API,
so the web frontend, the Android app (WebView) and the iOS PWA keep working.

During the migration the Go server listens on 8998, serves the routes already ported and forwards
the others to the Node server on an internal port (`VINIPLAY_NODE_UPSTREAM`). Both share the SQLite
database, `settings.json`, and the express-session store/cookie, so logins work on both sides.

Domains move as a whole when they own in-memory state (timers, processes, SSE clients).

| Domain | Node module | Go | Status |
| --- | --- | --- | --- |
| Config, DB schema, sessions, CSRF, static files | config, db, session, security | config.go, db.go, session.go, security.go, server.go | done |
| Auth, Jellyfin SSO, users (except delete) | routes/auth.js | auth.go | done |
| Settings (getSettings/saveSettings), user settings | settings.js, routes/settings.js (user) | settings.go, userdata.go | done |
| Watch progress, push subscriptions and reminders (routes), multiview | routes/progress.js, routes/notifications.js, routes/multiview.js | userdata.go | done |
