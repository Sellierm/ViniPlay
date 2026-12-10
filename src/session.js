// Session secret and express-session middlewares (default and iframe-embed variants).
'use strict';

const crypto = require('crypto');
const session = require('express-session');
const SQLiteStore = require('connect-sqlite3')(session);
const { COOKIE_SAMESITE, DATA_DIR } = require('./config');
const { baseCookieOptions } = require('./security');
const { getSettings, saveSettings } = require('./settings');

// --- Session Management ---
let sessionSecret = process.env.SESSION_SECRET;

if (!sessionSecret) {
    console.log('[SECURITY] SESSION_SECRET not found in environment. Checking settings.json...');
    let settings = getSettings();
    if (settings.generatedSessionSecret) {
        console.log('[SECURITY] Found existing session secret in settings.json.');
        sessionSecret = settings.generatedSessionSecret;
    } else {
        console.log('[SECURITY] No secret in settings.json. Generating a new one...');
        sessionSecret = crypto.randomBytes(64).toString('hex');
        settings.generatedSessionSecret = sessionSecret;
        saveSettings(settings);
        console.log('[SECURITY] New session secret generated and saved to settings.json.');
    }
} else {
    console.log('[SECURITY] Loaded SESSION_SECRET from environment variable.');
}

if (sessionSecret.includes('replace_this')) {
    console.warn('[SECURITY] Using a weak or default SESSION_SECRET. Please replace it.');
}

// Each session middleware needs its own store instance: express-session attaches its cookie
// settings to the store (store.generate), so a shared instance would mix the two cookie modes.
// Both instances use the same SQLite table, so a session is valid whichever mode created it.
// busy_timeout: a session write waits for a held lock instead of failing with SQLITE_BUSY, e.g. when
// several clients reconnect at once while startup source processing holds the shared DB
// (restored from #133, lost in DEV 0.12.2).
const buildSessionStore = () => {
    const store = new SQLiteStore({ db: 'viniplay.db', dir: DATA_DIR, table: 'sessions', concurrentDB: true });
    store.db.run('PRAGMA busy_timeout = 8000');
    return store;
};
const buildSessionMiddleware = (cookieOptions) => session({
    store: buildSessionStore(),
    secret: sessionSecret,
    resave: false,
    saveUninitialized: false,
    cookie: {
        ...cookieOptions,
        maxAge: 30 * 24 * 60 * 60 * 1000,
        httpOnly: true,
    },
});
const defaultSessionMiddleware = buildSessionMiddleware(baseCookieOptions(null));
const embedSessionMiddleware = COOKIE_SAMESITE === 'none'
    ? buildSessionMiddleware(baseCookieOptions({ secure: true }))
    : defaultSessionMiddleware;

module.exports = { defaultSessionMiddleware, embedSessionMiddleware };
