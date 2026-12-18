<div align="center">

# ViniPlay

**A powerful, self-hosted IPTV and VOD streaming platform with a modern web interface and Android companion app.**

Stream your M3U and Xtream Codes playlists with EPG data, browse Movies & Series, record and timeshift live TV, manage users with granular permissions, cast to your TV, and watch multiple channels at once.

Join my <a href="https://discord.gg/DXxvAw22Us">Discord</a> to talk with the community.

<p>
    <a href="https://github.com/ardoviniandrea/ViniPlay/releases/latest"><img src="https://img.shields.io/github/v/release/ardoviniandrea/ViniPlay?style=for-the-badge" alt="Latest Release"></a>
    <img src="https://img.shields.io/badge/docker-ready-blue.svg?style=for-the-badge&logo=docker" alt="Docker Ready">
    <img src="https://img.shields.io/badge/arch-amd64%20%7C%20arm64-informational.svg?style=for-the-badge" alt="Multi-Arch">
    <img src="https://img.shields.io/badge/backend-go-00ADD8.svg?style=for-the-badge&logo=go" alt="Go Backend"> <img src="https://img.shields.io/badge/frontend-typescript-3178C6.svg?style=for-the-badge&logo=typescript" alt="TypeScript Frontend">
    <a href="https://github.com/ardoviniandrea/ViniPlay/releases/latest"><img src="https://img.shields.io/badge/android-APK%20preview-3DDC84.svg?style=for-the-badge&logo=android&logoColor=white" alt="Android APK"></a>
</p>

</div>

> [!NOTE]
> This repository is a modified version of **ViniPlay** by [ardoviniandrea](https://github.com/ardoviniandrea). The original project lives at **https://github.com/ardoviniandrea/ViniPlay**: releases, Docker images and the upstream issue tracker are there.

---

ViniPlay transforms your M3U playlists, Xtream Codes (XC) accounts, and XMLTV EPG feeds into a polished, high-performance streaming experience. Packaged in a single multi-architecture Docker container (`linux/amd64` and `linux/arm64`) built on Ubuntu 24.04 with a Go server and `jellyfin-ffmpeg7`, it resolves common CORS, HTTPS mixed-content, and browser compatibility issues on the backend while offering a fast, responsive web/PWA frontend and an early native Android app.

For version-by-version changes, see [GitHub Releases](https://github.com/ardoviniandrea/ViniPlay/releases).

### Main User Interface Flow
![Main User Interface Flow](https://github.com/ardoviniandrea/ViniPlay/blob/main/images/viniplay-main%20ux-min.gif)

### Feature Snapshots

| TV Guide Page | Multi-View Page | Direct Player |
| :---: | :---: | :---: |
| ![TV Guide page](https://i.imgur.com/O7jk6X1.png) | ![Multi-View page](https://i.imgur.com/eE3R0Hr.png) <br> [View Animation](https://github.com/ardoviniandrea/ViniPlay/blob/main/images/multiview.gif) | ![Direct player](https://i.imgur.com/ftmxvss.png) |

| DVR & Recording | Admin Activity Monitoring | Push Notifications |
| :---: | :---: | :---: |
| ![DVR](https://i.imgur.com/XVhT1pH.png) <br> [View Animation](https://github.com/ardoviniandrea/ViniPlay/blob/main/images/DVR.gif) | ![Admin activity](https://i.imgur.com/4zaFF1v.png) | ![Notification](https://i.imgur.com/D4hFLoI.png) <br> [View Animation](https://github.com/ardoviniandrea/ViniPlay/blob/main/images/notification.gif) |

| Powerful Settings | Responsive Mobile View | Favorite Manager |
| :---: | :---: | :---: |
| ![Settings](https://i.imgur.com/FxOFq88.png) | ![Mobile TV Guide view](https://i.imgur.com/j8LjxSf.png) | ![Favorite manager](https://i.imgur.com/kKCnkFg.png) <br> [View Animation](https://github.com/ardoviniandrea/ViniPlay/blob/main/images/Favorites.gif) |

---

## ✨ Features

### Streaming, Guide & Playback
- 📺 **Modern Virtualized TV Guide (EPG)**: Smoothly handles thousands of channels and programs with a 48-hour timeline, live-follow auto-scroll, channel and program search, searchable multi-select **Source & Group** pick lists (dynamically scoped to the selected source), and 1-click **Favorites** and **Recents** header toggles with live counts.
- 🖼️ **Multi-View (Up to 9 Streams)**: Full-viewport `12×24` dynamic grid with non-destructive layout presets (`Auto`, `2×2`, `1+3`, `Freeform`), a slot stepper, and 1-click **Swap (`⇵`)** to reposition players without interrupting playback. Includes a collapsible channel side drawer (**Live Channels** and **Custom URL** tabs) with drag-and-drop, Quick Launch pills, saved layouts, auto-hiding HUD, mobile-friendly controls, and **Immersive Mode**.
- 🎬 **VOD Library (Movies & Series)**: Supports both **Xtream Codes API** and **M3U (URL & file upload)** sources, organized into **All / Movies / Series** with context-aware category filtering and horizontal season tabs. Features lazy-loaded rich metadata (plot, runtime, rating, genre, director, cast, episode dates/durations, HD backdrops), an in-app **YouTube trailer** player, **Copy Stream Link** (for external players like VLC, IINA, Infuse, or MPV), external links to **IMDb, TMDB, Trakt, Rotten Tomatoes, and Letterboxd**, full **seeking while transcoding**, and **cross-device resume prompts**.
- 📼 **DVR & Live Timeshifting**: Schedule recordings from the TV Guide or manually by channel and time.
  - **Live Chase Play**: Watch and scrub in-progress recordings live from `00:00` via HLS.
  - **Automatic MP4 Remuxing**: Completed `.ts` captures are automatically remuxed to `.mp4` (`-c:v copy -c:a aac -movflags +faststart`) and the raw `.ts` file is removed for instant native scrubbing with zero duplicated storage.
  - **Fault Tolerance & Resume**: Built-in stream stall watchdog, auto-reconnect, restart recovery, and cross-device watch progress with a resume prompt.
- 📽️ **Direct Stream Player**: Play `.m3u8`, `.ts`, and other stream URLs directly in the browser (direct or proxied) with a live logging console and recent link history.
- ▶️ **Player & Mobile Controls**: Supports Picture-in-Picture (including a desktop **"Playing in PiP"** Restore/Stop mini-bar), **Screen Wake Lock**, **Player Screen Lock** (prevents accidental touches and backdrop taps), **Audio-Only** mode with background audio support, readable codec info overlays, multi-language audio/subtitle controls (when available in the stream), and touch-resizable modals with aspect-ratio lock.
- 🛜 **Chromecast Support**: Cast live streams directly to Google Cast devices using dedicated Cast stream profiles (including GPU acceleration and Redirect profile support). *(Requires serving ViniPlay over `https://` via a reverse proxy; playback stability depends on source stream quality.)*

### Android App & Notifications
- 📱 **Android Companion App (Early Preview — `viniplay.apk` v1.1.2)**: A lightweight native Kotlin WebView shell (`android/`) that automatically picks up server-side web updates without reinstalling. Adds auto Picture-in-Picture on swipe-home with Wake Lock and a native **Audio-Only** button, uninterrupted background audio with Lock Screen / Quick Settings `MediaSession` controls, closed-app program reminders via `AlarmManager`, auto-landscape fullscreen, first-run Server URL setup, and remote log shipping to **Settings → Logs & Diagnostics**.
- 🔔 **Push Notifications & PWA**: Set reminders for upcoming programs and receive Web Push notifications even when the browser is closed (or native alarms on Android). Installable as a standalone Progressive Web App (`manifest.json`).

### Sources, Logos & Transcoding
- 📂 **Flexible Source Management**: Add M3U and EPG sources from remote URLs, **Xtream Codes** accounts (with a choice of `MPEG-TS (.ts)` or `HLS (.m3u8)` live streams), or uploaded local files, including gzip-compressed (`.gz`) XMLTV EPGs. Supports automatic refresh intervals, custom User-Agents, and per-source **Live / Movies / Series** group filtering.
- ⚙️ **Hardware-Accelerated Transcoding**: Powered by `jellyfin-ffmpeg7` with custom stream profiles and automatic GPU detection (showing only compatible profiles). Supports **NVIDIA NVENC**, **Intel QSV**, and **VA-API (Intel & AMD/Radeon)**, and defaults to the lightweight **Redirect (No Transcoding)** profile to minimize CPU usage.
- 🏷️ **Smart Internal Logo Store & HTTPS Image Proxy**: Content-addressed (SHA-256) persistent logo cache in `/data/logos/` with image validation, XMLTV icon fallbacks, smart channel name / `tvg-id` matching, zero-regression protection against broken upstream logos, lazy auto-healing on scroll, and a per-source background pre-download toggle. External logos and posters are routed through `/api/image-proxy` (with HTTP redirect following) to prevent HTTPS mixed-content blocks.

### Users, Monitoring & Security
- 👤 **Multi-User & Granular Access Control**: Protect ViniPlay with an admin account and manage standard users via a searchable table (role, join date, last login, password tools). Admins can hide specific navigation tabs per user and independently control **Live TV**, **VOD Movies**, and **VOD Series** source/group access plus per-channel exclusions.
- 🔄 **Per-Device Layouts & Cross-Device Sync**: Modal dimensions (player, program details), TV Guide column width, and active guide filters are saved per device, while DVR and VOD watch progress syncs to your user account across all devices.
- 📊 **Live Monitoring & Watch History**: Track active streams in real time (with 30-second client heartbeats to prevent ghost sessions), inspect server health metrics, broadcast messages to users, and explore a **Tautulli-style Watch History** table featuring unified date/media/user filters synced with Top cards, client platform detection, sortable/toggleable columns, delete mode, and **CSV / JSON export**.
- 🛡️ **Security & Stability**: Uses shell-free `execFile` execution, strict `http(s)` URL validation, safe FFmpeg template tokenization, `SameSite=Strict` session cookies, per-session CSRF token verification (`X-CSRF-Token`) with `Origin`/`Sec-Fetch-Site` checks, and SQLite WAL mode with busy-timeout handling.

---

## 🚀 Getting Started

ViniPlay is published as a multi-architecture Docker image (`linux/amd64` and `linux/arm64`) to both **Docker Hub** and **GitHub Container Registry (GHCR)**:

| Registry | Image | Common Tags |
| :--- | :--- | :--- |
| **Docker Hub** | `ardovini/viniplay` | `latest`, `0.12.0`, `0.12`, `dev` |
| **GHCR** | `ghcr.io/ardoviniandrea/viniplay` | `latest`, `0.12.0`, `0.12`, `dev` |

> **ARM64 / Raspberry Pi Note:** Hardware GPU acceleration is not available on Raspberry Pi in this image. Keep the default **Redirect (No Transcoding)** profile or use a very lightweight FFmpeg profile.

### Prerequisites

- Docker
- Docker Compose (Recommended)
- *(Optional)* A reverse proxy providing `https://` — required for **Chromecast** and **Web Push notifications**

### Method 1: Using Docker Compose (Recommended)

1. **Create Project Files:** Create a directory for your ViniPlay setup and add a `docker-compose.yml` and a `.env` file.

   - `docker-compose.yml`:

     ```yaml
     services:
       viniplay:
         image: ardovini/viniplay:latest
         # Alternative: image: ghcr.io/ardoviniandrea/viniplay:latest
         container_name: viniplay
         ports:
           - "8998:8998"
         restart: unless-stopped
         volumes:
           - ./viniplay-data:/data   # Database, settings, logs, and cached logos
           - ./viniplay-dvr:/dvr     # DVR recordings and timeshift data
         env_file:
           - ./.env

         # --- Optional: GPU Hardware Acceleration ---
         # For NVIDIA GPUs (requires NVIDIA Container Toolkit on the host):
         # deploy:
         #   resources:
         #     reservations:
         #       devices:
         #         - driver: nvidia
         #           count: 1
         #           capabilities: [gpu]
         #
         # For Intel Quick Sync (QSV) or AMD/Radeon VA-API:
         # devices:
         #   - /dev/dri:/dev/dri
     ```

   - `.env`:

     ```env
     # Replace this with a long, random, secret string to sign session cookies
     SESSION_SECRET=your_super_secret_session_key_here

     # Contact email used for VAPID Web Push notifications (must start with "mailto:")
     VAPID_CONTACT_EMAIL=mailto:your_email@example.com
     ```

     > **Security Note:** Setting a long, random `SESSION_SECRET` in `.env` is recommended. If omitted, ViniPlay automatically generates and stores one inside `/data` on first startup so you don't get locked out.

2. **Start the Container:**

   ```bash
   docker compose up -d
   ```

   To update to a newer release later:

   ```bash
   docker compose pull && docker compose up -d
   ```

### Method 2: Using `docker` CLI

Create the data directories (`mkdir -p viniplay-data viniplay-dvr`) and a `.env` file, then run the pre-built image:

```bash
docker run -d \
  -p 8998:8998 \
  --name viniplay \
  --restart unless-stopped \
  --env-file ./.env \
  -v "$(pwd)/viniplay-data":/data \
  -v "$(pwd)/viniplay-dvr":/dvr \
  ardovini/viniplay:latest
```

To build locally from source instead, clone the repository and run `docker build -t viniplay .`, then replace `ardovini/viniplay:latest` with `viniplay` above.

### Environment Variables

| Variable | Required | Default | Description |
| :--- | :---: | :--- | :--- |
| `SESSION_SECRET` | Recommended | Auto-generated in `/data` | Secret string used to sign session cookies. |
| `VAPID_CONTACT_EMAIL` | Optional | `mailto:admin@example.com` | Contact URI (`mailto:...`) required by Web Push services. |
| `NODE_ENV` | Optional | *(unset)* | Set to `production` **only** when serving over HTTPS (enables the `Secure` flag on session and CSRF cookies). |
| `TRUST_PROXY` | Optional | *(unset)* | Express `trust proxy` value (e.g. `1`, `loopback`, `true`). Needed behind a TLS-terminating reverse proxy so secure cookies are set. |
| `IFRAME_EMBEDDING` | Optional | `false` | Allow ViniPlay inside an `<iframe>` on another site: cookies become `SameSite=None; Secure; Partitioned` (HTTPS required). |
| `FRAME_ANCESTORS` | Optional | *(unset)* | CSP `frame-ancestors` list restricting who may embed ViniPlay. |
| `COOKIE_SAMESITE` | Optional | *(auto)* | Explicit cookie SameSite override: `strict`, `lax` or `none`. |
| `JELLYFIN_SSO_*` | Optional | *(disabled)* | Jellyfin single sign-on for the embedded view, see below. |

### Embedding in an iframe (Home Assistant, Organizr, Homarr...)

By default session cookies are `SameSite=Strict`, so a dashboard on another site cannot keep you logged in. Add the following to `.env` (HTTPS is required, since `SameSite=None` cookies are always `Secure`):

```
IFRAME_EMBEDDING=true
# Behind a TLS-terminating reverse proxy, trust it so secure cookies are set:
TRUST_PROXY=1
# Optional: restrict which sites may embed ViniPlay (CSP frame-ancestors)
# FRAME_ANCESTORS='self' https://ha.example.com
# Optional explicit override: strict | lax | none
# COOKIE_SAMESITE=none
```

Add `allow="fullscreen"` (or `allowfullscreen`) on the iframe for native fullscreen; without it the player falls back to filling the iframe.

### Jellyfin single sign-on

When ViniPlay is embedded in a Jellyfin tab, users already signed in to Jellyfin are signed in to the ViniPlay account with the same username (case and surrounding spaces ignored), without typing a password.

```
JELLYFIN_SSO_ENABLED=true
# How the ViniPlay server reaches Jellyfin (server to server):
JELLYFIN_SSO_URL=http://jellyfin:8096
# Browser origin of the Jellyfin page that embeds ViniPlay (https only):
JELLYFIN_SSO_ORIGIN=https://jellyfin.example.com
# Optional: create a regular (non-admin) account for Jellyfin users without one. Default: false
# JELLYFIN_SSO_AUTO_CREATE=true
# Optional: let those auto-created accounts use the recorder (DVR). Default: false
# JELLYFIN_SSO_AUTO_CREATE_DVR=true
# Optional: map Jellyfin users to ViniPlay accounts with another name (jellyfin:viniplay, comma-separated)
# JELLYFIN_SSO_USER_MAP=admin:alice,bob:robert
```

On the Jellyfin side, add this script with the JavaScript Injector plugin (replace the origin with yours). It answers only the ViniPlay iframe of the page, and only that origin:

```js
(function () {
    var VINIPLAY_ORIGIN = 'https://viniplay.example.com';
    window.addEventListener('message', function (e) {
        if (e.origin !== VINIPLAY_ORIGIN || !e.data || e.data.type !== 'viniplay-sso-request') return;
        var frames = document.querySelectorAll('iframe'), ok = false;
        for (var i = 0; i < frames.length; i++) if (frames[i].contentWindow === e.source) ok = true;
        var api = window.ApiClient, token = api && api.accessToken && api.accessToken();
        if (ok && token) e.source.postMessage({ type: 'viniplay-sso-token', token: token }, VINIPLAY_ORIGIN);
    });
})();
```

How it works: the iframe asks its parent page for the Jellyfin access token (`postMessage`, restricted to `JELLYFIN_SSO_ORIGIN`); the ViniPlay server validates it by calling Jellyfin's `/Users/Me`, never stores or logs it, and opens a normal session (disabled Jellyfin accounts are refused, attempts are rate-limited). Outside the iframe, and after an explicit logout in the iframe, the usual login form is used.

### First-Time Setup

Once the container is running, open your browser and navigate to `http://localhost:8998`. You will be prompted to create your initial **admin account**. After logging in, open **Settings → Sources & EPG** to add and process your playlists and EPG feeds.

### iPhone & iPad (no App Store needed)

ViniPlay installs as a home-screen web app on iOS/iPadOS:

1. Open your ViniPlay URL in **Safari** (HTTPS is required for push notifications).
2. Tap **Share → Add to Home Screen**.
3. Launch ViniPlay from the home screen and sign in.

Live TV and VOD play through native HLS on iPhone/iPad (the server repackages each stream profile as
HLS on `/hls/stream.m3u8`), which also brings AirPlay, Picture-in-Picture and background audio.
Push reminders work on iOS 16.4+ once the app is added to the home screen.

### Android App (Early Preview)

1. Download **`viniplay.apk`** (Android 8.0+ / API 26+) from the [latest GitHub Release](https://github.com/ardoviniandrea/ViniPlay/releases/latest) (also available in the repository root).
2. Sideload and install the APK on your Android device.
3. On first launch, enter your ViniPlay server URL and sign in. You can switch servers anytime using the **Change Server** button on the login/setup screen.

---

## 🔧 Configuration

All application configuration is managed via the 2-column sidebar inside the **Settings** tab:

- **Sources & EPG**: Add M3U (URL or file upload), Xtream Codes (with `.ts` or `.m3u8` live stream format), and XMLTV EPG sources (including `.gz`), configure per-source Live/Movies/Series group filters and background logo pre-downloading, set automatic refresh intervals, and click **Process Sources & View Guide** to merge and sync everything.
- **Logos & Posters**: View internal logo cache and coverage stats, trigger **Check & Update Logos Now**, and reset the channel logo or VOD poster caches.
- **Playback & Profiles**: Manage custom User-Agent strings, configure `ffmpeg` stream profiles (CPU and auto-detected GPU profiles), and set dedicated Chromecast profiles.
- **DVR & Recording**: Select default DVR recording profiles and manage recording settings (stored in `/dvr`).
- **Users & Access** *(Admin)*: Create, edit, and delete users, toggle visible navigation tabs per user, and assign independent **Live TV**, **VOD Movies**, and **VOD Series** group and channel permissions.
- **Logs & Diagnostics**: Inspect and download server and client/Android diagnostic logs (stored in `/data`).
- **System & Backup**: View the running ViniPlay version, back up or restore settings, and access Danger Zone reset actions.
- **Language:** The interface is available in French (default) and English. Use the **FR / EN** selector in the header; the choice is saved per device. Translations live in `web/src/modules/i18n.ts` (English source text → translation); channel names, programme and VOD titles are never translated.

---

## 🏗️ Project Structure

```text
/
├── .github/workflows/docker-image.yml   # Multi-arch Docker build & publish (Docker Hub + GHCR)
├── android/                             # Native Kotlin Android companion app (WebView, PiP, MediaSession)
├── backend/                             # Go server (single static binary)
│   ├── cmd/viniplay/main.go             # Entry point
│   ├── internal/app/                    # HTTP API, sessions/CSRF, SQLite, sources (M3U/EPG/Xtream),
│   │                                    # VOD, logo store, ffmpeg streaming & HLS, DVR, admin, logs
│   └── MIGRATION.md                     # Node.js -> Go migration notes and intentional differences
├── web/                                 # Frontend sources (TypeScript)
│   ├── src/main.ts                      # Application entry point & SSE event handling
│   ├── src/modules/*.ts                 # Guide, players, VOD, DVR, multiview, settings, admin...
│   ├── src/modules/streamPlayer.ts      # mpegts.js (MSE) or native HLS (iOS) playback
│   └── package.json                     # esbuild + tsc: bundles into public/js/main.js
├── public/                              # Static files served by the Go server
│   ├── index.html                       # Main SPA markup and styles
│   ├── manifest.json, icons/            # PWA manifest and icons (Android / iOS home screen)
│   ├── sw.js                            # Service Worker for push notifications
│   └── js/                              # Build output of web/ (not committed)
├── Dockerfile                           # web build (Node, build-only) -> Go build -> Ubuntu + jellyfin-ffmpeg7
├── docker-compose.yml                   # Docker Compose configuration
├── package.json                         # Version metadata
└── .env                                 # Example environment variables
```

### Development

```bash
# Frontend: type-check and bundle web/src into public/js/main.js
cd web && npm ci && npm run check      # or: npm run watch

# Backend (Go 1.26+)
cd backend && go build -o bin/viniplay ./cmd/viniplay
VINIPLAY_APP_ROOT=$PWD/.. VINIPLAY_DATA_DIR=/tmp/vp-data VINIPLAY_DVR_DIR=/tmp/vp-dvr ./bin/viniplay
```

---

## 🗺️ Roadmap

Upcoming ideas and community-requested improvements include:

- Optional reverse-proxy (trusted-header) SSO authentication.
- Sticky program titles in the TV Guide so ongoing shows stay readable while scrolling.
- `PUID` and `PGID` Docker environment variable support for easier file permissions on NAS/unRAID hosts.
- Condensed / compact mobile TV Guide row layout.
- Showing both show title and episode subtitle (`<sub-title>`) in the TV Guide.
- Keyboard and TV remote (D-pad) navigation support.
- Multi-day / unlimited horizontal scrolling in the TV Guide.

---

## ⚖️ License

ViniPlay is licensed under **CC BY-NC-SA 4.0**:

- **BY**: Give credit where credit’s due.
- **NC**: No commercial use.
- **SA**: Share alike if you remix.

For full license details, see [LICENSE](https://creativecommons.org/licenses/by-nc-sa/4.0/).
