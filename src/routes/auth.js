// Routes: setup, login/logout, Jellyfin SSO, auth status and user management.
'use strict';

const express = require('express');
const crypto = require('crypto');
const bcrypt = require('bcrypt');
const { JELLYFIN_SSO_AUTO_CREATE, JELLYFIN_SSO_AUTO_CREATE_DVR, JELLYFIN_SSO_ENABLED, JELLYFIN_SSO_ORIGIN, JELLYFIN_SSO_URL, JELLYFIN_SSO_USER_MAP, saltRounds } = require('../config');
const { db } = require('../db');
const { sendSseEvent } = require('../events');
const { requireAdmin } = require('../middleware/auth');
const { clearAuthCookies, ensureCsrfToken } = require('../security');
const { activeStreamProcesses } = require('../state');

const router = express.Router();

// ... existing helper functions ...

// --- Authentication API Endpoints ---
router.get('/api/auth/needs-setup', (req, res) => {
    console.log('[AUTH_API] Received request for /api/auth/needs-setup');
    db.get("SELECT COUNT(*) as count FROM users WHERE isAdmin = 1", [], (err, row) => {
        if (err) {
            console.error('[AUTH_API] Error checking admin user count:', err.message);
            return res.status(500).json({ error: err.message });
        }
        const needsSetup = row.count === 0;
        console.log(`[AUTH_API] Admin user count: ${row.count}. Needs setup: ${needsSetup}`);
        res.json({ needsSetup });
    });
});

router.post('/api/auth/setup-admin', (req, res) => {
    console.log('[AUTH_API] Received request for /api/auth/setup-admin');
    db.get("SELECT COUNT(*) as count FROM users", [], (err, row) => {
        if (err) {
            console.error('[AUTH_API] Error checking user count during admin setup:', err.message);
            return res.status(500).json({ error: err.message });
        }
        if (row.count > 0) {
            console.warn('[AUTH_API] Setup attempted but users already exist. Denying setup.');
            return res.status(403).json({ error: "Setup has already been completed." });
        }

        const { username, password } = req.body;
        if (!username || !password) {
            console.warn('[AUTH_API] Admin setup failed: Username and/or password missing.');
            return res.status(400).json({ error: "Username and password are required." });
        }

        bcrypt.hash(password, saltRounds, (err, hash) => {
            if (err) {
                console.error('[AUTH_API] Error hashing password during admin setup:', err);
                return res.status(500).json({ error: 'Error hashing password.' });
            }
            const nowIso = new Date().toISOString();
            db.run("INSERT INTO users (username, password, isAdmin, canUseDvr, created_at, last_login) VALUES (?, ?, 1, 1, ?, ?)", [username, hash, nowIso, nowIso], function (err) {
                if (err) {
                    console.error('[AUTH_API] Error inserting admin user:', err.message);
                    return res.status(500).json({ error: err.message });
                }
                req.session.userId = this.lastID;
                req.session.username = username;
                req.session.isAdmin = true;
                req.session.canUseDvr = true;
                req.session.allowed_tabs = null;
                const csrfToken = ensureCsrfToken(req, res, true);
                console.log(`[AUTH_API] Admin user "${username}" created successfully (ID: ${this.lastID}). Session set.`);
                res.json({ success: true, csrfToken, user: { id: this.lastID, username: req.session.username, isAdmin: req.session.isAdmin, canUseDvr: req.session.canUseDvr, allowed_tabs: null } });
            });
        });
    });
});

router.post('/api/auth/login', (req, res) => {
    console.log('[AUTH_API] Received request for /api/auth/login');
    const { username, password } = req.body;
    db.get("SELECT * FROM users WHERE username = ?", [username], (err, user) => {
        if (err) {
            console.error('[AUTH_API] Error querying user during login:', err.message);
            return res.status(500).json({ error: err.message });
        }
        if (!user) {
            console.warn(`[AUTH_API] Login failed for username "${username}": User not found.`);
            return res.status(401).json({ error: "Invalid username or password." });
        }

        bcrypt.compare(password, user.password, (err, result) => {
            if (err) {
                console.error('[AUTH_API] Error comparing password hash:', err);
                return res.status(500).json({ error: 'Authentication error.' });
            }
            if (result) {
                const nowIso = new Date().toISOString();
                db.run("UPDATE users SET last_login = ?, created_at = COALESCE(created_at, ?) WHERE id = ?", [nowIso, nowIso, user.id], () => { });

                let allowedTabs = null;
                if (user.allowed_tabs && user.isAdmin !== 1 && user.id !== 1) {
                    try {
                        const parsed = JSON.parse(user.allowed_tabs);
                        if (Array.isArray(parsed)) allowedTabs = parsed;
                    } catch (e) { }
                }

                req.session.userId = user.id;
                req.session.username = user.username;
                req.session.isAdmin = user.isAdmin === 1;
                req.session.canUseDvr = user.canUseDvr === 1;
                req.session.allowed_tabs = allowedTabs;
                const csrfToken = ensureCsrfToken(req, res, true);
                console.log(`[AUTH_API] User "${username}" (ID: ${user.id}) logged in successfully. Session set.`);
                res.json({
                    success: true,
                    csrfToken,
                    user: { id: user.id, username: user.username, isAdmin: user.isAdmin === 1, canUseDvr: user.canUseDvr === 1, allowed_tabs: allowedTabs }
                });
            } else {
                console.warn(`[AUTH_API] Login failed for username "${username}": Incorrect password.`);
                res.status(401).json({ error: "Invalid username or password." });
            }
        });
    });
});

// --- Jellyfin single sign-on (embedded view) ---
const jellyfinSsoReady = () => JELLYFIN_SSO_ENABLED && /^https?:\/\//.test(JELLYFIN_SSO_URL) && /^https:\/\/[^/]+$/.test(JELLYFIN_SSO_ORIGIN);
if (JELLYFIN_SSO_ENABLED && !jellyfinSsoReady()) {
    console.warn('[AUTH_SSO] JELLYFIN_SSO_ENABLED is set but JELLYFIN_SSO_URL / JELLYFIN_SSO_ORIGIN (https) are missing or invalid: SSO disabled.');
}
const ssoAttempts = new Map(); // ip -> [timestamps]
const SSO_WINDOW_MS = 10 * 60 * 1000, SSO_MAX_ATTEMPTS = 30;
const ssoRateLimited = (ip) => {
    const now = Date.now();
    const list = (ssoAttempts.get(ip) || []).filter(t => now - t < SSO_WINDOW_MS);
    list.push(now);
    ssoAttempts.set(ip, list);
    if (ssoAttempts.size > 5000) ssoAttempts.clear();
    return list.length > SSO_MAX_ATTEMPTS;
};

// Public: tells the client whether to ask its parent page for a Jellyfin token, and which origin to trust.
router.get('/api/auth/sso-config', (req, res) => {
    res.json({ jellyfin: jellyfinSsoReady() ? { enabled: true, parentOrigin: JELLYFIN_SSO_ORIGIN } : { enabled: false } });
});

router.post('/api/auth/jellyfin', async (req, res) => {
    if (!jellyfinSsoReady()) return res.status(404).json({ error: 'Not found.' });
    if (ssoRateLimited(req.ip)) return res.status(429).json({ error: 'Too many attempts. Please wait a few minutes.' });
    const token = req.body && typeof req.body.token === 'string' ? req.body.token.trim() : '';
    if (!/^[A-Za-z0-9-]{16,128}$/.test(token)) return res.status(400).json({ error: 'Invalid token.' });

    // Validate the token with Jellyfin itself (server to server); the token is never stored or logged.
    let jfUser;
    try {
        const r = await fetch(`${JELLYFIN_SSO_URL}/Users/Me`, {
            headers: { Authorization: `MediaBrowser Token="${token}"`, Accept: 'application/json' },
            signal: AbortSignal.timeout(5000),
        });
        if (r.status === 401 || r.status === 403) return res.status(401).json({ error: 'Jellyfin session is not valid.' });
        if (!r.ok) throw new Error(`HTTP ${r.status}`);
        jfUser = await r.json();
    } catch (e) {
        console.error(`[AUTH_SSO] Could not validate token with Jellyfin: ${e.message}`);
        return res.status(502).json({ error: 'Could not reach Jellyfin.' });
    }
    const jfName = typeof jfUser?.Name === 'string' ? jfUser.Name.trim() : '';
    if (!jfName) return res.status(401).json({ error: 'Jellyfin session is not valid.' });
    if (jfUser?.Policy?.IsDisabled) return res.status(403).json({ error: 'This Jellyfin account is disabled.' });

    const openSession = (user) => req.session.regenerate((err) => {
        if (err) {
            console.error('[AUTH_SSO] Session regeneration failed:', err.message);
            return res.status(500).json({ error: 'Authentication error.' });
        }
        let allowedTabs = null;
        if (user.allowed_tabs && user.isAdmin !== 1 && user.id !== 1) {
            try { const parsed = JSON.parse(user.allowed_tabs); if (Array.isArray(parsed)) allowedTabs = parsed; } catch (e) { }
        }
        req.session.userId = user.id;
        req.session.username = user.username;
        req.session.isAdmin = user.isAdmin === 1;
        req.session.canUseDvr = user.canUseDvr === 1;
        req.session.allowed_tabs = allowedTabs;
        req.session.authMethod = 'jellyfin';
        const nowIso = new Date().toISOString();
        db.run("UPDATE users SET last_login = ?, created_at = COALESCE(created_at, ?) WHERE id = ?", [nowIso, nowIso, user.id], () => { });
        const csrfToken = ensureCsrfToken(req, res, true);
        console.log(`[AUTH_SSO] Jellyfin user "${jfName}" signed in as ViniPlay user "${user.username}" (ID: ${user.id}).`);
        res.json({ success: true, csrfToken, user: { id: user.id, username: user.username, isAdmin: user.isAdmin === 1, canUseDvr: user.canUseDvr === 1, allowed_tabs: allowedTabs } });
    });

    // Mapped username if configured, else the same username, ignoring case and surrounding spaces.
    const mappedName = JELLYFIN_SSO_USER_MAP.get(jfName.toLowerCase());
    db.get("SELECT * FROM users WHERE lower(trim(username)) = lower(trim(?))", [mappedName || jfName], (err, user) => {
        if (err) return res.status(500).json({ error: 'Authentication error.' });
        if (user) return openSession(user);
        if (mappedName) {
            // An explicit mapping never falls back to creating an account.
            console.warn(`[AUTH_SSO] Jellyfin user "${jfName}" is mapped to ViniPlay user "${mappedName}", which does not exist.`);
            return res.status(403).json({ error: 'No ViniPlay account matches this Jellyfin user.', code: 'NO_ACCOUNT' });
        }
        if (!JELLYFIN_SSO_AUTO_CREATE) {
            console.warn(`[AUTH_SSO] Jellyfin user "${jfName}" has no ViniPlay account (auto-create disabled).`);
            return res.status(403).json({ error: 'No ViniPlay account matches this Jellyfin user.', code: 'NO_ACCOUNT' });
        }
        // Auto-created accounts are never admin; they may record only with JELLYFIN_SSO_AUTO_CREATE_DVR=true.
        // The random password is not shown anywhere (an admin can set one from the users page).
        bcrypt.hash(crypto.randomBytes(24).toString('hex'), 10, (hashErr, hash) => {
            if (hashErr) return res.status(500).json({ error: 'Authentication error.' });
            const nowIso = new Date().toISOString();
            db.run("INSERT INTO users (username, password, isAdmin, canUseDvr, created_at) VALUES (?, ?, 0, ?, ?)", [jfName, hash, JELLYFIN_SSO_AUTO_CREATE_DVR ? 1 : 0, nowIso], function (insErr) {
                if (insErr) return res.status(500).json({ error: 'Authentication error.' });
                console.log(`[AUTH_SSO] Created ViniPlay user "${jfName}" (ID: ${this.lastID}) from Jellyfin sign-in.`);
                db.get("SELECT * FROM users WHERE id = ?", [this.lastID], (e2, created) => created ? openSession(created) : res.status(500).json({ error: 'Authentication error.' }));
            });
        });
    });
});

router.post('/api/auth/logout', (req, res) => {
    console.log('[AUTH_API] Received request for /api/auth/logout');
    const username = req.session.username || 'unknown';
    req.session.destroy(err => {
        if (err) {
            console.error(`[AUTH_API] Error destroying session for user ${username}:`, err);
            return res.status(500).json({ error: 'Could not log out.' });
        }
        clearAuthCookies(req, res);
        console.log(`[AUTH_API] User ${username} logged out. Session destroyed.`);
        res.json({ success: true });
    });
});

router.get('/api/auth/status', (req, res) => {
    console.log(`[AUTH_API] GET /api/auth/status - Checking session ID: ${req.sessionID}`);
    if (req.session && req.session.userId) {
        db.get("SELECT id, username, isAdmin, canUseDvr, allowed_tabs FROM users WHERE id = ?", [req.session.userId], (err, row) => {
            if (err || !row) {
                console.log(`[AUTH_API_STATUS] Session user ID ${req.session.userId} not found in DB.`);
                return res.json({ isLoggedIn: false });
            }
            const isAdmin = row.isAdmin === 1 || row.id === 1;
            const canUseDvr = row.canUseDvr === 1 || isAdmin;
            let allowedTabs = null;
            if (!isAdmin && row.allowed_tabs) {
                try {
                    const parsed = JSON.parse(row.allowed_tabs);
                    if (Array.isArray(parsed)) allowedTabs = parsed;
                } catch (e) { }
            }
            req.session.username = row.username;
            req.session.isAdmin = isAdmin;
            req.session.canUseDvr = canUseDvr;
            req.session.allowed_tabs = allowedTabs;
            const csrfToken = ensureCsrfToken(req, res);
            console.log(`[AUTH_API_STATUS] Valid session found for user "${row.username}" (ID: ${row.id}). Responding with isLoggedIn: true.`);
            res.json({
                isLoggedIn: true,
                csrfToken,
                user: {
                    id: row.id,
                    username: row.username,
                    isAdmin: isAdmin,
                    canUseDvr: canUseDvr,
                    allowed_tabs: allowedTabs
                }
            });
        });
    } else {
        console.log('[AUTH_API_STATUS] No valid session found. Responding with isLoggedIn: false.');
        res.json({ isLoggedIn: false });
    }
});
// ... existing User Management API Endpoints ...
router.get('/api/users', requireAdmin, (req, res) => {
    console.log('[USER_API] Fetching all users.');
    db.all("SELECT id, username, isAdmin, canUseDvr, allowed_sources, allowed_tabs, created_at, last_login FROM users ORDER BY id ASC", [], (err, rows) => {
        if (err) {
            console.error('[USER_API] Error fetching users:', err.message);
            return res.status(500).json({ error: err.message });
        }
        console.log(`[USER_API] Found ${rows.length} users.`);
        res.json(rows);
    });
});

router.post('/api/users', requireAdmin, (req, res) => {
    console.log('[USER_API] Adding new user.');
    const { username, password, isAdmin, canUseDvr, allowed_sources, allowed_tabs } = req.body;
    if (!username || !password) {
        console.warn('[USER_API] Add user failed: Username and/or password missing.');
        return res.status(400).json({ error: "Username and password are required." });
    }

    bcrypt.hash(password, saltRounds, (err, hash) => {
        if (err) {
            console.error('[USER_API] Error hashing password for new user:', err);
            return res.status(500).json({ error: 'Error hashing password' });
        }
        const isUserAdmin = isAdmin ? 1 : 0;
        const allowedSourcesStr = (!isUserAdmin && allowed_sources) ? JSON.stringify(allowed_sources) : null;
        const allowedTabsStr = (!isUserAdmin && Array.isArray(allowed_tabs)) ? JSON.stringify(allowed_tabs) : null;
        const nowIso = new Date().toISOString();
        db.run(
            "INSERT INTO users (username, password, isAdmin, canUseDvr, allowed_sources, allowed_tabs, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
            [username, hash, isUserAdmin, (canUseDvr || isUserAdmin) ? 1 : 0, allowedSourcesStr, allowedTabsStr, nowIso],
            function (err) {
                if (err) {
                    console.error('[USER_API] Error inserting new user:', err.message);
                    return res.status(400).json({ error: "Username already exists." });
                }
                console.log(`[USER_API] User "${username}" added successfully (ID: ${this.lastID}).`);
                res.json({ success: true, id: this.lastID });
            }
        );
    });
});

router.put('/api/users/:id', requireAdmin, (req, res) => {
    const { id } = req.params;
    const { username, password, isAdmin, canUseDvr, allowed_sources, allowed_tabs } = req.body;
    console.log(`[USER_API] Updating user ID: ${id}. Username: ${username}, IsAdmin: ${isAdmin}, CanUseDvr: ${canUseDvr}`);

    const isUserAdmin = (isAdmin || Number(id) === 1) ? 1 : 0;
    const allowedSourcesStr = (!isUserAdmin && allowed_sources) ? JSON.stringify(allowed_sources) : null;
    const allowedTabsStr = (!isUserAdmin && Array.isArray(allowed_tabs)) ? JSON.stringify(allowed_tabs) : null;

    const updateUser = () => {
        if (password) {
            bcrypt.hash(password, saltRounds, (err, hash) => {
                if (err) {
                    console.error('[USER_API] Error hashing password during user update:', err);
                    return res.status(500).json({ error: 'Error hashing password' });
                }
                db.run(
                    "UPDATE users SET username = ?, password = ?, password_plain = NULL, isAdmin = ?, canUseDvr = ?, allowed_sources = ?, allowed_tabs = ? WHERE id = ?",
                    [username, hash, isUserAdmin, (canUseDvr || isUserAdmin) ? 1 : 0, allowedSourcesStr, allowedTabsStr, id],
                    (err) => {
                        if (err) {
                            console.error(`[USER_API] Error updating user ${id} with new password:`, err.message);
                            return res.status(500).json({ error: err.message });
                        }
                        if (req.session.userId == id) {
                            req.session.username = username;
                            req.session.isAdmin = Boolean(isUserAdmin);
                            req.session.canUseDvr = Boolean(canUseDvr || isUserAdmin);
                            req.session.allowed_tabs = isUserAdmin ? null : (Array.isArray(allowed_tabs) ? allowed_tabs : null);
                            console.log(`[USER_API] Current user's session (ID: ${id}) updated.`);
                        }
                        console.log(`[USER_API] User ${id} updated successfully (with password change).`);
                        res.json({ success: true });
                    }
                );
            });
        } else {
            db.run(
                "UPDATE users SET username = ?, isAdmin = ?, canUseDvr = ?, allowed_sources = ?, allowed_tabs = ? WHERE id = ?",
                [username, isUserAdmin, (canUseDvr || isUserAdmin) ? 1 : 0, allowedSourcesStr, allowedTabsStr, id],
                (err) => {
                    if (err) {
                        console.error(`[USER_API] Error updating user ${id} without password change:`, err.message);
                        return res.status(500).json({ error: err.message });
                    }
                    if (req.session.userId == id) {
                        req.session.username = username;
                        req.session.isAdmin = Boolean(isUserAdmin);
                        req.session.canUseDvr = Boolean(canUseDvr || isUserAdmin);
                        req.session.allowed_tabs = isUserAdmin ? null : (Array.isArray(allowed_tabs) ? allowed_tabs : null);
                        console.log(`[USER_API] Current user's session (ID: ${id}) updated.`);
                    }
                    console.log(`[USER_API] User ${id} updated successfully (without password change).`);
                    res.json({ success: true });
                }
            );
        }
    };

    if (req.session.userId == id && !isAdmin) {
        console.log(`[USER_API] Attempting to demote current admin user ${id}. Checking if last admin.`);
        db.get("SELECT COUNT(*) as count FROM users WHERE isAdmin = 1", [], (err, row) => {
            if (err) {
                console.error('[USER_API] Error checking admin count for demotion:', err.message);
                return res.status(500).json({ error: err.message });
            }
            if (row.count <= 1) {
                console.warn(`[USER_API] Cannot demote user ${id}: They are the last administrator.`);
                return res.status(403).json({ error: "Cannot remove the last administrator." });
            }
            updateUser();
        });
    } else {
        updateUser();
    }
});

// MODIFIED: User deletion now terminates active streams and forces logout.
router.delete('/api/users/:id', requireAdmin, (req, res) => {
    const idToDelete = parseInt(req.params.id, 10);
    console.log(`[USER_API] Deleting user ID: ${idToDelete}`);
    if (req.session.userId == idToDelete) {
        console.warn(`[USER_API] Attempted to delete own account for user ${idToDelete}.`);
        return res.status(403).json({ error: "You cannot delete your own account." });
    }

    // --- NEW: Terminate active streams for the deleted user ---
    let streamsKilled = 0;
    for (const [streamKey, streamInfo] of activeStreamProcesses.entries()) {
        if (streamInfo.userId === idToDelete) {
            console.log(`[USER_DELETION] Found active stream for deleted user ${idToDelete}. Terminating PID: ${streamInfo.process.pid}.`);
            try {
                streamInfo.process.kill('SIGKILL');
                activeStreamProcesses.delete(streamKey);
                streamsKilled++;
            } catch (e) {
                console.warn(`[USER_DELETION] Error killing stream process for user ${idToDelete}: ${e.message}`);
            }
        }
    }
    if (streamsKilled > 0) {
        console.log(`[USER_DELETION] Terminated ${streamsKilled} active stream(s) for deleted user ${idToDelete}.`);
    }

    // --- NEW: Force logout via SSE ---
    sendSseEvent(idToDelete, 'force-logout', { reason: 'Your account has been deleted by an administrator.' });

    db.run("DELETE FROM users WHERE id = ?", idToDelete, function (err) {
        if (err) {
            console.error(`[USER_API] Error deleting user ${idToDelete}:`, err.message);
            return res.status(500).json({ error: err.message });
        }
        if (this.changes === 0) {
            console.warn(`[USER_API] User ${idToDelete} not found for deletion.`);
            return res.status(404).json({ error: 'User not found.' });
        }
        console.log(`[USER_API] User ${idToDelete} deleted successfully from database.`);
        res.json({ success: true });
    });
});

module.exports = router;
