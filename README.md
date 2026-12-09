<div align="center">

# ViniPlay

**A powerful, self-hosted IPTV player with a modern web interface.**

Stream your M3U playlists with EPG data, manage users, cast to your TV, and watch multiple channels at once.

Join my <a href="https://discord.gg/DXxvAw22Us">discord</a> to talk with the community.
<p>
    <img src="https://img.shields.io/badge/docker-ready-blue.svg?style=for-the-badge&logo=docker" alt="Docker Ready">
    <img src="https://img.shields.io/badge/platform-node-green.svg?style=for-the-badge&logo=node.js" alt="Node.js Backend">
</p>

</div>

---

ViniPlay transforms your M3U and EPG files into a polished, high-performance streaming experience. It's a full-featured IPTV solution that runs in a Docker container, providing a robust Node.js backend to handle streams and a sleek, responsive frontend for an exceptional user experience.

The server-side backend resolves common CORS and browser compatibility issues by proxying or transcoding streams with FFMPEG, while the feature-rich frontend provides a user experience comparable to premium IPTV services.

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

 - 👤 **Multi-User Management**: Secure the application with a dedicated admin account. Create, edit, and manage standard user accounts.
 - 📺 **Modern TV Guide**: A high-performance, virtualized EPG grid that handles thousands of channels and programs smoothly. Features include advanced search, channel favoriting, and a "Recents" category.
 - 🖼️ **Multi-View**: Drag, drop, and resize players on a grid to watch multiple streams simultaneously. Save and load custom layouts. "Immersive view" will hide all UI elements and only leave the players on the page to maximize the watching experience.
 - 🛜 **Chromecast Support**: Cast your streams directly to any Google Cast-enabled device on your network. (This will only work if your source signal is strong and correctly passed without package missing, due to Cast framework)
 - 🔔 **Push Notifications**: Set reminders for upcoming programs and receive push notifications in your browser, even when the app is closed.
 - ⚙️ **Powerful Transcoding - even with GPUs**: The backend uses FFMPEG to process streams, ensuring compatibility across all modern browsers and devices. Create custom stream profiles to tailor transcoding settings. GPU transcoding supported. (Nvidia, InterlQSV and Vaapi)
 - 📂 **Flexible Source Management**: Add M3U and EPG sources from either local files, XC code and remote URLs. Set automatic refresh intervals for URL-based sources to keep your guide data fresh.
 - 🚀 **High Performance UI**: The frontend is built with performance in mind, using UI virtualization for the guide and efficient state management to ensure a fast and responsive experience.
 - 🐳 **Dockerized Deployment**: The entire application is packaged in a single Docker container for simple, one-command deployment using Docker or Docker Compose.
 - ▶️ **Picture-in-Picture**: Pop out the player to keep watching while you work on other things.
 - 🎥 **DVR**: Record programs using FFMPEG. Schedule recording via the TV Guide, or set specific channels and time with ease.
 - 📽️ **Single player**: Play .m3u8 and .ts links directly from the browser, with detailed console logs and recorded history
 - 👥 **Admin monitoring page**: Monitor users watch stream in real time, store historical plays, and broadcast messages to all users.
 - 📺 **VODs support**: Play your VODs from your provider, divided cleanly in the UI with a scalable grid, with filters and tabs for Movies and Series (IMPORTANT: this only workd with XC API log in)
---


## 🚀 Getting Started

ViniPlay is designed for easy deployment using Docker.

### Prerequisites

-   Docker
-   Docker Compose (Recommended)
    
### Method 1: Using `docker-compose` (Recommended)

1.  **Create Project Files:** Create a directory for your ViniPlay setup and add a `docker-compose.yml` and a `.env` file.
    
    -   `docker-compose.yml`:
        
        ```
        version: "3.8"
        services:
          viniplay:
            image: ardovini/viniplay:latest
            container_name: viniplay
            ports:
              - "8998:8998"
            restart: unless-stopped
            volumes:
              - ./viniplay-data:/data
            env_file:
              - ./.env
        
        ```
        
    -   `.env`:
        
        ```
        # Replace this with a long, random, and secret string
        SESSION_SECRET=your_super_secret_session_key_here
        
        ```
        
        > **Security Note:** Your `SESSION_SECRET` should be a long, random string to properly secure user sessions.

        > **Embedding in an iframe (Home Assistant, Organizr, Homarr...):** by default session cookies are `SameSite=Strict`, so a dashboard on another site cannot keep you logged in. Add the following to `.env` (HTTPS is required, since `SameSite=None` cookies are always `Secure`):
        >
        > ```
        > IFRAME_EMBEDDING=true
        > # Behind a TLS-terminating reverse proxy, trust it so secure cookies are set:
        > TRUST_PROXY=1
        > # Optional: restrict which sites may embed ViniPlay (CSP frame-ancestors)
        > # FRAME_ANCESTORS='self' https://ha.example.com
        > # Optional explicit override: strict | lax | none
        > # COOKIE_SAMESITE=none
        > ```
        >
        > Add `allow="fullscreen"` (or `allowfullscreen`) on the iframe for native fullscreen; without it the player falls back to filling the iframe.

        > **Jellyfin single sign-on (ViniPlay embedded in a Jellyfin tab):** users already signed in to Jellyfin are signed in to the ViniPlay account with the same username (case and surrounding spaces ignored), without typing a password.
        >
        > ```
        > JELLYFIN_SSO_ENABLED=true
        > # How the ViniPlay server reaches Jellyfin (server to server):
        > JELLYFIN_SSO_URL=http://jellyfin:8096
        > # Browser origin of the Jellyfin page that embeds ViniPlay (https only):
        > JELLYFIN_SSO_ORIGIN=https://jellyfin.example.com
        > # Optional: create a regular (non-admin) account for Jellyfin users without one. Default: false
        > # JELLYFIN_SSO_AUTO_CREATE=true
        > # Optional: let those auto-created accounts use the recorder (DVR). Default: false
        > # JELLYFIN_SSO_AUTO_CREATE_DVR=true
        > # Optional: map Jellyfin users to ViniPlay accounts with another name (jellyfin:viniplay, comma-separated)
        > # JELLYFIN_SSO_USER_MAP=admin:alice,bob:robert
        > ```
        >
        > On the Jellyfin side, add this script with the JavaScript Injector plugin (replace the origin with yours). It answers only the ViniPlay iframe of the page, and only that origin:
        >
        > ```js
        > (function () {
        >     var VINIPLAY_ORIGIN = 'https://viniplay.example.com';
        >     window.addEventListener('message', function (e) {
        >         if (e.origin !== VINIPLAY_ORIGIN || !e.data || e.data.type !== 'viniplay-sso-request') return;
        >         var frames = document.querySelectorAll('iframe'), ok = false;
        >         for (var i = 0; i < frames.length; i++) if (frames[i].contentWindow === e.source) ok = true;
        >         var api = window.ApiClient, token = api && api.accessToken && api.accessToken();
        >         if (ok && token) e.source.postMessage({ type: 'viniplay-sso-token', token: token }, VINIPLAY_ORIGIN);
        >     });
        > })();
        > ```
        >
        > How it works: the iframe asks its parent page for the Jellyfin access token (`postMessage`, restricted to `JELLYFIN_SSO_ORIGIN`); the ViniPlay server validates it by calling Jellyfin's `/Users/Me`, never stores or logs it, and opens a normal session (disabled Jellyfin accounts are refused, attempts are rate-limited). Outside the iframe, and after an explicit logout in the iframe, the usual login form is used.
    
2.  **Build and Run the Container:**
    
    ```
    docker-compose up --build -d
    
    ```

### Method 2: Using `docker`

1.  **Build the Image:**
    
    ```
    docker build -t viniplay .
    
    ```
    
2.  **Run the Container:** Create a volume directory (`mkdir viniplay-data`) and a `.env` file first. Then run the container:
    
    ```
    docker run -d \
      -p 8998:8998 \
      --name viniplay \
      --env-file ./.env \
      -v "$(pwd)/viniplay-data":/data \
      viniplay
    
    ```
    
### First-Time Setup

Once the container is running, open your browser and navigate to `http://localhost:8998`. You will be prompted to create your initial **admin account**. After creating the admin account, you can log in and start configuring your sources in the **Settings** tab.

---
## 🔧 Configuration

All configuration is done via the web interface in the **Settings** tab.

-   **Data Sources:** Add your M3U and EPG sources from remote URLs, XC Codes, uploaded files.
-   **Processing:** After adding sources, click the **Process Sources & View Guide** button to download, parse, and merge all your data.
-   **Player Settings:** Manage User-Agent strings and define `ffmpeg` stream profiles.
-   **User Management (Admin):** Admins can create, edit, and delete user accounts.
-   **Language:** The interface is available in French (default) and English. Use the **FR / EN** selector in the header; the choice is saved per device. Translations live in `public/js/modules/i18n.js` (English source text → translation); channel names, programme and VOD titles are never translated.

---
## 🏗️ Project Structure

The project is organized into a Node.js backend and a modular vanilla JavaScript frontend.

```
/
├── public/                          # Frontend static files
│   ├── js/
│   │   ├── main.js                  # Main application entry point
│   │   └── modules/                 # Modular JS components for each feature
│   │       ├── api.js               # Backend API communication
│   │       ├── auth.js              # Authentication flow
│   │       ├── cast.js              # Google Cast logic
│   │       ├── dvr.js               # DVR logic
│   │       ├── guide.js             # TV Guide logic & rendering
│   │       ├── multiview.js         # Multi-View grid and players
│   │       ├── notification.js      # Push notification management
│   │       ├── player.js            # Video player (mpegts.js)
│   │       ├── settings.js          # Settings page logic
│   │       ├── state.js             # Shared application state
│   │       ├── ui.js                # Global UI functions (modals, etc.)
│   │       └── utils.js             # Utility functions (parsers)
│   ├── sw.js                        # Service Worker for push notifications
│   └── index.html                   # Main HTML file
│
├── server.js                        # Node.js backend (Express.js)
├── Dockerfile                       # Docker build instructions
├── docker-compose.yml               # Docker Compose configuration
├── package.json                     # Node.js dependencies
└── .env                             # Environment variables (e.g., SESSION_SECRET)

```

---
## 🏗️ Roadmap

Upcoming features and fixes include:

-   Add VODs support for M3U links and File uploads  
-   Making DVR .ts files seekable during recording.
-   Storing logos to improve load time.
-   Implementing full horizontal scroll in the TV Guide.

---
## ⚖️ License

ViniPlay is licensed under **CC BY-NC-SA 4.0**:

- **BY**: Give credit where credit’s due.
- **NC**: No commercial use.
- **SA**: Share alike if you remix.

For full license details, see [LICENSE](https://creativecommons.org/licenses/by-nc-sa/4.0/).
