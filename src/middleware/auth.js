// Authentication/authorization middlewares.
'use strict';

const { db } = require('../db');
const { clearAuthCookies } = require('../security');
const { activeCastTokens } = require('../state');

// MODIFIED: requireAuth now checks if the user still exists in the database on every request.
const requireAuth = (req, res, next) => {
    if (!req.session || !req.session.userId) {
        return res.status(401).json({ error: 'Authentication required.' });
    }

    db.get("SELECT id FROM users WHERE id = ?", [req.session.userId], (err, user) => {
        if (err) {
            console.error('[AUTH_MIDDLEWARE] DB error checking user existence:', err);
            return res.status(500).json({ error: 'Server error during authentication.' });
        }
        if (!user) {
            console.warn(`[AUTH_MIDDLEWARE] User ID ${req.session.userId} from session not found in DB. Destroying session.`);
            req.session.destroy();
            clearAuthCookies(req, res);
            return res.status(401).json({ error: 'User account no longer exists. Please log in again.' });
        }
        // User exists, proceed.
        next();
    });
};

const requireAdmin = (req, res, next) => {
    if (req.session && req.session.isAdmin) return next();
    return res.status(403).json({ error: 'Administrator privileges required.' });
};
const requireDvrAccess = (req, res, next) => {
    if (req.session && (req.session.canUseDvr || req.session.isAdmin)) return next();
    return res.status(403).json({ error: 'DVR access required.' });
};

// Middleware to allow local network access OR authenticated access OR cast token
// This enables Chromecast devices to access streams using temporary tokens
function allowLocalOrAuth(req, res, next) {
    // Check if authenticated via session
    if (req.session && req.session.userId) {
        return next();
    }

    // Check for Cast token (priority for Chromecast)
    const { castToken } = req.query;
    if (castToken) {
        const tokenData = activeCastTokens.get(castToken);

        if (!tokenData) {
            console.warn(`[STREAM_AUTH] Invalid cast token: ${castToken.substring(0, 8)}...`);
            return res.status(401).send('Invalid cast token');
        }

        if (tokenData.expiresAt < Date.now()) {
            console.warn(`[STREAM_AUTH] Expired cast token: ${castToken.substring(0, 8)}...`);
            activeCastTokens.delete(castToken);
            return res.status(401).send('Expired cast token');
        }

        console.log(`[STREAM_AUTH] ✓ Valid cast token for user ${tokenData.userId}`);

        // Set session from token
        req.session = req.session || {};
        req.session.userId = tokenData.userId;
        req.session.username = 'Cast User';

        // One-time use: delete token after successful auth
        activeCastTokens.delete(castToken);

        return next();
    }

    // Get the real client IP (first IP in X-Forwarded-For chain, before Cloudflare)
    let clientIp = req.clientIp || req.ip;

    // X-Forwarded-For can be a comma-separated list: "client, proxy1, proxy2"
    // We want the FIRST IP (the real client)
    if (clientIp && clientIp.includes(',')) {
        clientIp = clientIp.split(',')[0].trim();
    }

    console.log(`[STREAM_AUTH] Checking IP: ${clientIp} (original: ${req.clientIp || req.ip})`);

    // Check if request is from local network (fallback for direct local access)
    const isLocal = clientIp.startsWith('192.168.') ||
        clientIp.startsWith('10.') ||
        clientIp.startsWith('172.16.') ||
        clientIp === '127.0.0.1' ||
        clientIp === '::1' ||
        clientIp === '::ffff:127.0.0.1';

    if (isLocal) {
        console.log(`[STREAM_AUTH] ✓ Allowing unauthenticated access from local network: ${clientIp}`);
        // Set a dummy session for logging purposes
        req.session = req.session || {};
        req.session.userId = 1; // Default to admin user for local access
        req.session.username = 'Local Network';
        return next();
    }

    console.warn(`[STREAM_AUTH] ✗ Unauthorized access attempt from: ${clientIp}`);
    res.status(401).send('Authentication required');
}

module.exports = { requireAuth, allowLocalOrAuth, requireAdmin, requireDvrAccess };
