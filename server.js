// A Node.js server for the VINI PLAY IPTV Player. 
// Implements server-side EPG parsing, secure environment variables, and improved logging.

// Load environment variables from .env file
require('dotenv').config();

const express = require('express');
const fs = require('fs');
const path = require('path');
const bodyParser = require('body-parser');
const schedule = require('node-schedule');

const { COOKIE_SAMESITE, DVR_DIR, FRAME_ANCESTORS, PUBLIC_DIR, SETTINGS_PATH } = require('./src/config');
const { dbReady } = require('./src/db');
const { autoDeleteOldRecordings } = require('./src/dvr/recorder');
const { detectHardwareAcceleration } = require('./src/hardware');
const { initializeLogSystem } = require('./src/logger');
const { requireAuth } = require('./src/middleware/auth');
const { checkAndSendNotifications } = require('./src/notifications');
const { csrfProtection, usesEmbedCookies } = require('./src/security');
const { defaultSessionMiddleware, embedSessionMiddleware } = require('./src/session');
const { processAndMergeSources } = require('./src/sources/process');
const { updateAndScheduleSourceRefreshes } = require('./src/sources/scheduler');
const stateModule = require('./src/state');
const { cleanupInactiveStreams } = require('./src/streams');

const app = express();

if (process.env.TRUST_PROXY !== undefined && process.env.TRUST_PROXY !== '') {
    const raw = process.env.TRUST_PROXY.trim();
    let trustValue = raw;
    if (/^(true|false)$/i.test(raw)) trustValue = raw.toLowerCase() === 'true';
    else if (/^\d+$/.test(raw)) trustValue = parseInt(raw, 10);
    app.set('trust proxy', trustValue);
    console.log(`[SECURITY] Express 'trust proxy' set to: ${JSON.stringify(trustValue)}`);
}

if (COOKIE_SAMESITE === 'none') {
    console.log('[SECURITY] Iframe embedding enabled: HTTPS requests use SameSite=None; Secure; Partitioned cookies (plain HTTP keeps SameSite=Strict).');
    if (!app.get('trust proxy')) {
        console.warn('[SECURITY] SameSite=None cookies are Secure-only. If ViniPlay runs behind an HTTPS reverse proxy, set TRUST_PROXY (e.g. TRUST_PROXY=1) or the session cookie will not be set.');
    }
}

if (FRAME_ANCESTORS) {
    app.use((req, res, next) => {
        res.setHeader('Content-Security-Policy', `frame-ancestors ${FRAME_ANCESTORS}`);
        next();
    });
}
// When the Go server runs in front (migration), Node listens on an internal port only.
const port = parseInt(process.env.VINIPLAY_NODE_PORT || '8998', 10);
const host = process.env.VINIPLAY_NODE_HOST || undefined;

// --- Middleware ---
// 1. Smart Caching for API: Allow cache presence but FORCE revalidation every time.
// 'no-cache' = "Check with server before using cached copy".
app.use('/api', (req, res, next) => {
    res.set('Cache-Control', 'private, no-cache, must-revalidate');
    next();
});

// 2. Smart Caching for Static Files:
// Ensure browsers and CDNs (e.g. Cloudflare) always revalidate HTML/JS/CSS without applying long TTLs
app.use(express.static(PUBLIC_DIR, {
    setHeaders: (res, path) => {
        if (path.endsWith('index.html') || path.endsWith('.js') || path.endsWith('.css')) {
            res.set('Cache-Control', 'no-cache, no-store, must-revalidate, max-age=0');
            res.set('Pragma', 'no-cache');
            res.set('Expires', '0');
        }
    }
}));
app.use(bodyParser.json());
app.use(bodyParser.urlencoded({ extended: true }));
app.use((req, res, next) =>
    (usesEmbedCookies(req) ? embedSessionMiddleware : defaultSessionMiddleware)(req, res, next)
);

app.use(csrfProtection);

app.use((req, res, next) => {
    // Add client IP to the request object for logging
    req.clientIp = req.headers['x-forwarded-for'] || req.socket.remoteAddress;

    if (req.path === '/api/events' || req.path === '/api/image-proxy' || req.path.startsWith('/api/logos/channel/')) {
        return next();
    }
    const user_info = req.session.userId ? `User ID: ${req.session.userId}, Admin: ${req.session.isAdmin}, DVR: ${req.session.canUseDvr}` : 'No session';
    console.log(`[HTTP_TRACE] ${req.method} ${req.originalUrl} - IP: ${req.clientIp} - Session: [${user_info}]`);
    next();
});

// *** FIX: DVR Playback Access ***
// Removed `requireDvrAccess` from this route. Now, any authenticated user can access
// the /dvr directory to play back recorded files. The API endpoints for creating
// and managing recordings remain protected by `requireDvrAccess`.
app.use('/dvr', requireAuth, express.static(DVR_DIR));

// Initialize the log system
initializeLogSystem();

// --- Routes (mounted in their original registration order) ---
app.use(require('./src/routes/auth'));
app.use(require('./src/routes/sources'));
app.use(require('./src/routes/settings'));
app.use(require('./src/routes/vod'));
app.use(require('./src/routes/progress'));
app.use(require('./src/routes/notifications'));
app.use(require('./src/routes/admin'));
app.use(require('./src/routes/stream'));
app.use(require('./src/routes/multiview'));
app.use(require('./src/routes/dvr'));
app.use(require('./src/routes/system'));
app.use(require('./src/routes/images'));
app.use(require('./src/routes/logs'));

// --- Main Route Handling ---
app.get('*', (req, res) => {
    const filePath = path.join(PUBLIC_DIR, req.path);
    if (fs.existsSync(filePath) && fs.lstatSync(filePath).isFile()) {
        if (/\.(html|js|css)$/i.test(filePath)) {
            res.setHeader('Cache-Control', 'no-store, no-cache, must-revalidate');
        }
        return res.sendFile(filePath);
    }
    res.setHeader('Cache-Control', 'no-store, no-cache, must-revalidate');
    res.sendFile(path.join(PUBLIC_DIR, 'index.html'));
});

// --- Server Start ---
// NEW: Run hardware detection and ensure DB schema is ready before starting the server
Promise.all([detectHardwareAcceleration(), dbReady]).then(() => {
    app.listen(port, host, () => {
        console.log(`\n======================================================`);
        console.log(` VINI PLAY server listening at http://localhost:${port}`);
        console.log(`======================================================\n`);

        processAndMergeSources().then((result) => {
            console.log('[INIT] Initial source processing complete.');
            if (result.success) fs.writeFileSync(SETTINGS_PATH, JSON.stringify(result.updatedSettings, null, 2));
            updateAndScheduleSourceRefreshes();
        }).catch(error => console.error('[INIT] Initial source processing failed:', error.message));

        if (stateModule.notificationCheckInterval) clearInterval(stateModule.notificationCheckInterval);
        stateModule.notificationCheckInterval = setInterval(checkAndSendNotifications, 60000);
        console.log('[Push] Notification checker started.');

        setInterval(cleanupInactiveStreams, 60000);
        console.log('[JANITOR] Inactive stream cleanup process started.');

        schedule.scheduleJob('0 2 * * *', autoDeleteOldRecordings);
        console.log('[DVR_STORAGE] Scheduled daily cleanup of old recordings.');


    });
});
