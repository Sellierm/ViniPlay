// Environment flags, constants and data paths. Creates the data directories on load.
'use strict';

const fs = require('fs');
const path = require('path');

const APP_ROOT = path.resolve(__dirname, '..');

// --- Reverse proxy & iframe embedding configuration ---
// TRUST_PROXY: value passed to Express' 'trust proxy' (e.g. "1", "loopback", "true").
//   Needed behind a TLS-terminating reverse proxy so secure cookies are actually set.
// IFRAME_EMBEDDING=true: allow ViniPlay to be embedded in an <iframe> served from another
//   site (Home Assistant, Organizr, Homarr, ...). Switches cookies to SameSite=None; Secure;
//   Partitioned, which requires HTTPS.
// COOKIE_SAMESITE: explicit override (strict | lax | none). Defaults to 'strict', or 'none' when
//   IFRAME_EMBEDDING is enabled.
// FRAME_ANCESTORS: optional CSP frame-ancestors list restricting who may embed ViniPlay
//   (e.g. "'self' https://ha.example.com"). Unset = no restriction header (legacy behaviour).
const envFlag = (value) => /^(1|true|yes|on)$/i.test(String(value || '').trim());
const IFRAME_EMBEDDING = envFlag(process.env.IFRAME_EMBEDDING);
const FRAME_ANCESTORS = (process.env.FRAME_ANCESTORS || '').trim();
// Jellyfin single sign-on for the embedded view: the Jellyfin page hands its user's access token to the
// ViniPlay iframe (postMessage), and the server validates it against Jellyfin before opening a session
// for the ViniPlay account with the same username. Off unless JELLYFIN_SSO_ENABLED=true.
const JELLYFIN_SSO_ENABLED = envFlag(process.env.JELLYFIN_SSO_ENABLED);
const JELLYFIN_SSO_URL = (process.env.JELLYFIN_SSO_URL || '').trim().replace(/\/+$/, '');           // server-side, e.g. http://jellyfin:8096
const JELLYFIN_SSO_ORIGIN = (process.env.JELLYFIN_SSO_ORIGIN || '').trim().replace(/\/+$/, '');     // browser origin of the Jellyfin page
const JELLYFIN_SSO_AUTO_CREATE = envFlag(process.env.JELLYFIN_SSO_AUTO_CREATE);
const JELLYFIN_SSO_AUTO_CREATE_DVR = envFlag(process.env.JELLYFIN_SSO_AUTO_CREATE_DVR); // auto-created accounts may record
// Optional explicit mapping when names differ: "jellyfinName:viniplayName,other:another" (case-insensitive).
const JELLYFIN_SSO_USER_MAP = new Map(
    (process.env.JELLYFIN_SSO_USER_MAP || '').split(',')
        .map(pair => pair.split(':').map(x => x.trim()))
        .filter(pair => pair.length === 2 && pair[0] && pair[1])
        .map(([jf, vp]) => [jf.toLowerCase(), vp])
);

const COOKIE_SAMESITE = (() => {
    const raw = (process.env.COOKIE_SAMESITE || '').trim().toLowerCase();
    if (['strict', 'lax', 'none'].includes(raw)) return raw;
    if (raw) console.warn(`[SECURITY] Ignoring invalid COOKIE_SAMESITE value "${raw}".`);
    return IFRAME_EMBEDDING ? 'none' : 'strict';
})();
const saltRounds = 10;

// Used to validate settings.
const validFFmpegLogLevels = ["debug", "verbose", "info", "warning", "error"];
const STREAM_INACTIVITY_TIMEOUT = 30000; // 30 seconds to kill an inactive stream process
const REDIRECT_HEARTBEAT_TIMEOUT = 75000; // 75 seconds without heartbeat to reap stale redirect stream

// --- Configuration ---
const DATA_DIR = '/data';
const DVR_DIR = '/dvr';
const LOGS_DIR = path.join(DATA_DIR, 'logs'); // NEW: Log management directory
const VAPID_KEYS_PATH = path.join(DATA_DIR, 'vapid.json');
const SOURCES_DIR = path.join(DATA_DIR, 'sources');
const RAW_CACHE_DIR = path.join(SOURCES_DIR, 'raw_cache');
const IMAGE_CACHE_DIR = path.join(DATA_DIR, 'image_cache'); // NEW: VOD poster image cache
const LOGOS_DIR = path.join(DATA_DIR, 'logos'); // NEW: Internal persistent channel logo store
const PUBLIC_DIR = path.join(APP_ROOT, 'public');
const DB_PATH = path.join(DATA_DIR, 'viniplay.db');
const LIVE_CHANNELS_M3U_PATH = path.join(DATA_DIR, 'live_channels.m3u'); // Renamed
const LIVE_EPG_JSON_PATH = path.join(DATA_DIR, 'epg.json'); // Renamed
const VOD_MOVIES_JSON_PATH = path.join(DATA_DIR, 'vod_movies.json'); // New
const VOD_SERIES_JSON_PATH = path.join(DATA_DIR, 'vod_series.json'); // New
const SETTINGS_PATH = path.join(DATA_DIR, 'settings.json');

console.log(`[INIT] Application starting. Data directory: ${DATA_DIR}, Public directory: ${PUBLIC_DIR}`);

// Ensure the data and dvr directories exist.
try {
    if (!fs.existsSync(DATA_DIR)) fs.mkdirSync(DATA_DIR, { recursive: true });
    if (!fs.existsSync(PUBLIC_DIR)) fs.mkdirSync(PUBLIC_DIR, { recursive: true });
    if (!fs.existsSync(SOURCES_DIR)) fs.mkdirSync(SOURCES_DIR, { recursive: true });
    if (!fs.existsSync(DVR_DIR)) fs.mkdirSync(DVR_DIR, { recursive: true });
    if (!fs.existsSync(RAW_CACHE_DIR)) fs.mkdirSync(RAW_CACHE_DIR, { recursive: true });
    if (!fs.existsSync(LOGS_DIR)) fs.mkdirSync(LOGS_DIR, { recursive: true });
    if (!fs.existsSync(IMAGE_CACHE_DIR)) fs.mkdirSync(IMAGE_CACHE_DIR, { recursive: true });
    if (!fs.existsSync(LOGOS_DIR)) fs.mkdirSync(LOGOS_DIR, { recursive: true });
    console.log(`[INIT] All required directories checked/created.`);
} catch (mkdirError) {
    console.error(`[INIT] FATAL: Failed to create necessary directories: ${mkdirError.message}`);
    process.exit(1);
}

module.exports = { STREAM_INACTIVITY_TIMEOUT, REDIRECT_HEARTBEAT_TIMEOUT, LIVE_CHANNELS_M3U_PATH, DATA_DIR, DVR_DIR, VAPID_KEYS_PATH, SOURCES_DIR, IMAGE_CACHE_DIR, LOGOS_DIR, LIVE_EPG_JSON_PATH, VOD_MOVIES_JSON_PATH, VOD_SERIES_JSON_PATH, SETTINGS_PATH, FRAME_ANCESTORS, COOKIE_SAMESITE, PUBLIC_DIR, JELLYFIN_SSO_ENABLED, JELLYFIN_SSO_URL, JELLYFIN_SSO_ORIGIN, JELLYFIN_SSO_AUTO_CREATE, JELLYFIN_SSO_AUTO_CREATE_DVR, JELLYFIN_SSO_USER_MAP, saltRounds, validFFmpegLogLevels, LOGS_DIR, RAW_CACHE_DIR, DB_PATH, APP_ROOT };
