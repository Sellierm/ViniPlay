# Migration Node.js -> Go

The Go server (`backend/`) replaces the Node.js server (`server.js` + `src/`) with the same HTTP API,
so the web frontend, the Android app (WebView) and the iOS PWA keep working. It reads the existing
data unchanged: SQLite database, `settings.json`, express-session sessions and cookie (`connect.sid`),
bcrypt hashes (`$2b$`), VAPID keys, logo store, poster cache and DVR files.

The Docker image no longer contains Node.js at runtime: `Dockerfile` builds a static Go binary
(pure-Go SQLite, no cgo) and keeps Jellyfin's ffmpeg for transcoding and recording.

| Domain | Node module | Go |
| --- | --- | --- |
| Config, DB schema, sessions, CSRF, static files, SPA fallback | config, db, session, security, server.js | config.go, db.go, session.go, security.go, server.go, app.go |
| Auth, Jellyfin SSO, users | routes/auth.js, routes/admin.js (delete) | auth.go, admin.go |
| Settings, user settings, import/export | settings.js, routes/settings.js | settings.go, settings_routes.go, userdata.go |
| Progress, push subscriptions, reminders, multiview | routes/progress.js, notifications.js, routes/multiview.js | userdata.go, push.go |
| Sources: M3U/EPG/XC fetch, merge, groups, scheduler | sources/*, routes/sources.js, xtreamClient.js | sources.go, sources_routes.go, scheduler.go, xtream.go |
| VOD library (XC + M3U) | vodProcessor.js, routes/vod.js | vod.go, vod_routes.go |
| Channel logo store, image proxy | logos.js, routes/images.js | logos.go, images.go |
| Streaming (ffmpeg fan-out, redirects, cast tokens) | streams.js, routes/stream.js | engine.go, stream.go |
| HLS output for iOS (new) | - | hls.go |
| DVR: scheduler, recorder, timeshift, routes | dvr/*, routes/dvr.js | dvr.go |
| Admin activity/history/analytics, system, logs | routes/admin.js, routes/system.js, routes/logs.js, logger.js | admin.go, logger.go |

## Verification

Differential tests run the original image and the Go binary side by side on throwaway containers and
compare every response:

- API scenario (auth, users, settings, progress, notifications, multiview, admin, logs): identical.
- Media scenario against a fake IPTV provider (M3U, XMLTV, Xtream Codes API, live TS, logos):
  source ingestion, groups, EPG, VOD library and details, logo store, image proxy, ffmpeg streaming,
  live activity, DVR scheduling/conflicts, recording with reconnect, timeshift HLS, `/dvr` files,
  remux, deletion: identical.

## Intentional differences

- `POST /api/dvr/schedule` with an invalid date returns 400 (Node crashed the whole process).
- `HEAD /stream` answers the content-type probe without starting ffmpeg (Node started a transcode
  that never ended).
- Several clients of the same transcoded stream share one ffmpeg process (Node left later clients
  hanging).
- Cast-token / local-network access to `/stream` gives a per-request identity and never writes it to
  the session.
- `/api/admin/system-health` reports tmpfs mounts (Node's systeminformation reported 0).
- `GET /hls/stream.m3u8` (same query as `/stream`) is new: see hls.go.

# Frontend: JavaScript -> TypeScript

The frontend sources moved from `public/js` to `web/src` as TypeScript and are bundled by esbuild into
`public/js/main.js` (built in the Docker image; Node.js is only used at build time). `npm run check`
type-checks with `tsc` (0 errors) before bundling. Shared state (`UIElements`, settings, user editor
access state, channel stats) and DOM accesses are typed; strictness can be raised module by module.

Type-checking found bugs that are fixed here:

- `settings.ts` called `updateProcessingStatus` without importing it (ReferenceError when starting
  source processing failed).
- Playing a `.ts` recording triggered the MP4 remux but read `success`/`filename` on the `Response`
  instead of its JSON body, so the player kept the old file name.
- The multiview "restore session?" dialog passed a cancel callback that `showConfirm` ignored; the
  dialog now supports an optional `onCancel`.
- "Settings changed, reloading" was shown as an error (`'info'` passed as the `isError` flag).
- `document.webkitExitFullscreen()` returns `undefined` on Safari; calling `.catch` on it threw.

## iOS

`web/src/modules/streamPlayer.ts` plays server streams with mpegts.js where MSE is available and with
native HLS (`/hls/stream.m3u8`, same query as `/stream`) on iPhone/iPad, including the "redirect"
profile (remuxed by the server since iOS cannot play raw MPEG-TS). The PWA manifest has proper
192/512/maskable icons and an `apple-touch-icon`; the status bar is opaque so the fixed header is not
drawn under it in home-screen mode.

Verified in Firefox (headless): login, guide rendering and centering, and mpegts.js live playback
behave as in the original app; in an iPhone simulation the player uses `/hls/stream.m3u8`, and the HLS
output (remux and transcode) plays with hls.js (720p, no errors).
