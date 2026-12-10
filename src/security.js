// Cookies, URL validation, safe FFmpeg argument building and CSRF protection.
'use strict';

const crypto = require('crypto');
const { COOKIE_SAMESITE } = require('./config');

// SameSite=None is only accepted by browsers together with Secure, which is only possible over HTTPS.
// Plain-HTTP requests (e.g. http://LAN-IP:8998) therefore keep the legacy strict, non-secure cookies,
// so local access keeps working while HTTPS access can be embedded.
const isSecureRequest = (req) => Boolean(req && req.secure);
const usesEmbedCookies = (req) => COOKIE_SAMESITE === 'none' && isSecureRequest(req);

const baseCookieOptions = (req) => {
    if (usesEmbedCookies(req)) {
        // Partitioned (CHIPS) keeps the cookie usable when browsers block third-party cookies.
        return { secure: true, sameSite: 'none', partitioned: true, path: '/' };
    }
    const sameSite = COOKIE_SAMESITE === 'none' ? 'strict' : COOKIE_SAMESITE;
    return { secure: process.env.NODE_ENV === 'production', sameSite, path: '/' };
};

// Cookies are only cleared by the browser when the attributes match the ones used to set them.
const clearAuthCookies = (req, res) => {
    res.clearCookie('connect.sid', baseCookieOptions(req));
    res.clearCookie('viniplay_csrf', baseCookieOptions(req));
};

// --- Security Helpers: URL validation, safe FFmpeg arg builder, and CSRF protection ---
function isValidHttpStreamUrl(rawUrl) {
    if (typeof rawUrl !== 'string') return false;
    const trimmed = rawUrl.trim();
    if (!trimmed || trimmed.length > 4096) return false;
    if (/[\r\n\0]/.test(trimmed)) return false;
    try {
        const parsed = new URL(trimmed);
        return parsed.protocol === 'http:' || parsed.protocol === 'https:';
    } catch {
        return false;
    }
}

function buildSafeFfmpegArgs(templateString, replacements = {}) {
    const rawTokens = (templateString.match(/(?:[^\s"]+|"[^"]*")+/g) || [])
        .map(arg => arg.replace(/^"|"$/g, ''));
    return rawTokens.map(token => {
        let out = token;
        for (const [placeholder, value] of Object.entries(replacements)) {
            if (out.includes(placeholder)) {
                const sanitized = String(value ?? '').replace(/[\r\n\0]/g, '');
                out = out.split(placeholder).join(sanitized);
            }
        }
        return out;
    });
}

function tokensMatchSafe(a, b) {
    if (typeof a !== 'string' || typeof b !== 'string' || !a || !b) return false;
    const bufA = Buffer.from(a, 'utf8');
    const bufB = Buffer.from(b, 'utf8');
    if (bufA.length !== bufB.length) return false;
    return crypto.timingSafeEqual(bufA, bufB);
}

function parseCookieHeader(cookieHeader, name) {
    if (!cookieHeader || typeof cookieHeader !== 'string') return null;
    const parts = cookieHeader.split(';');
    for (const part of parts) {
        const idx = part.indexOf('=');
        if (idx === -1) continue;
        const k = part.slice(0, idx).trim();
        if (k === name) {
            try {
                return decodeURIComponent(part.slice(idx + 1).trim());
            } catch {
                return part.slice(idx + 1).trim();
            }
        }
    }
    return null;
}

function setCsrfCookie(res, token) {
    res.cookie('viniplay_csrf', token, {
        ...baseCookieOptions(res.req),
        maxAge: 30 * 24 * 60 * 60 * 1000,
        httpOnly: false,
    });
}

function ensureCsrfToken(req, res, forceRotate = false) {
    if (!req.session) return null;
    let minted = false;
    if (forceRotate || !req.session.csrfToken) {
        req.session.csrfToken = crypto.randomBytes(32).toString('hex');
        minted = true;
    }
    const existingCookie = parseCookieHeader(req.headers.cookie, 'viniplay_csrf');
    if (forceRotate || existingCookie !== req.session.csrfToken) {
        setCsrfCookie(res, req.session.csrfToken);
    }
    if (minted && typeof req.session.save === 'function') {
        req.session.save(() => {});
    }
    return req.session.csrfToken;
}

const csrfProtection = (req, res, next) => {
    if (req.session && req.session.userId) {
        ensureCsrfToken(req, res);
    }

    const method = (req.method || 'GET').toUpperCase();
    if (method === 'GET' || method === 'HEAD' || method === 'OPTIONS') {
        return next();
    }

    // 1. Block cross-site browser requests via Fetch Metadata
    const secFetchSite = (req.headers['sec-fetch-site'] || '').toLowerCase();
    if (secFetchSite === 'cross-site') {
        console.warn(`[SECURITY_CSRF] Blocked cross-site ${method} ${req.originalUrl} (Sec-Fetch-Site: cross-site)`);
        return res.status(403).json({ error: 'Cross-site request blocked.' });
    }

    // 2. Validate Origin header when present
    const originHeader = req.headers.origin;
    if (originHeader) {
        let originHost = null;
        try {
            originHost = new URL(originHeader).host.toLowerCase();
        } catch {
            originHost = null;
        }
        const allowedHosts = new Set();
        const hostHeader = (req.get('host') || '').trim().toLowerCase();
        if (hostHeader) allowedHosts.add(hostHeader);
        const forwardedHost = (req.get('x-forwarded-host') || '').split(',')[0].trim().toLowerCase();
        if (forwardedHost) allowedHosts.add(forwardedHost);

        if (!originHost || !allowedHosts.has(originHost)) {
            console.warn(`[SECURITY_CSRF] Blocked ${method} ${req.originalUrl} from mismatched Origin: ${originHeader}`);
            return res.status(403).json({ error: 'Invalid request origin.' });
        }
    }

    // 3. Verify per-session cryptographic CSRF token for authenticated state-changing requests
    if (req.session && req.session.userId) {
        // Backward compatibility for native Android ViniLogger client (non-browser, no Origin/Sec-Fetch-Site)
        const isNativeAndroidLogger =
            req.path === '/api/logs/client' &&
            req.headers['user-agent'] === 'ViniPlayAndroid/1.0' &&
            !originHeader &&
            !secFetchSite;

        if (!isNativeAndroidLogger) {
            const providedToken =
                req.get('x-csrf-token') ||
                (typeof req.query?._csrf === 'string' ? req.query._csrf : '') ||
                (req.body && typeof req.body === 'object' && typeof req.body._csrf === 'string' ? req.body._csrf : '');

            if (!tokensMatchSafe(providedToken, req.session.csrfToken)) {
                console.warn(`[SECURITY_CSRF] Missing or invalid CSRF token on ${method} ${req.originalUrl} for user ${req.session.userId}`);
                return res.status(403).json({ error: 'Invalid or missing CSRF token.' });
            }
        }
    }

    next();
};

module.exports = { isValidHttpStreamUrl, buildSafeFfmpegArgs, usesEmbedCookies, csrfProtection, clearAuthCookies, ensureCsrfToken, baseCookieOptions };
