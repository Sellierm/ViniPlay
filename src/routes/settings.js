// Routes: client config, global/user settings, backup and restore.
'use strict';

const express = require('express');
const fs = require('fs');
const path = require('path');
const multer = require('multer');
const { DATA_DIR, LIVE_CHANNELS_M3U_PATH, LIVE_EPG_JSON_PATH, SETTINGS_PATH, VOD_MOVIES_JSON_PATH, VOD_SERIES_JSON_PATH } = require('../config');
const { db, dbGet } = require('../db');
const { applySmartLogoMatchesInDb, ensureChannelLogosSeededFromM3u, rewriteLiveM3uLogosFromStore, syncChannelLogos } = require('../logos');
const { requireAdmin, requireAuth } = require('../middleware/auth');
const { getSettings, saveSettings } = require('../settings');
const { processAndMergeSources } = require('../sources/process');
const { notifyClientsSourcesUpdated } = require('../sources/scheduler');

const router = express.Router();

router.get('/api/config', requireAuth, async (req, res) => {
    try {
        // ADDED vodMovies and vodSeries
        let config = { m3uContent: null, epgContent: null, settings: {}, vodMovies: [], vodSeries: [] };
        let globalSettings = getSettings();
        config.settings = globalSettings;

        // FETCH USER PERMISSIONS
        let allowedSources = null;
        try {
            const user = await dbGet(db, "SELECT id, allowed_sources, username, isAdmin FROM users WHERE id = ?", [req.session.userId]);
            if (user) {
                console.log(`[DEBUG_API_CONFIG] Fetching config for UserID: ${req.session.userId} (Session: ${req.sessionID})`);
                if (user.isAdmin || req.session.isAdmin || user.id === 1 || req.session.userId === 1) {
                    allowedSources = null;
                    console.log(`[DEBUG_API_CONFIG] User '${user.username}' is admin (full source access).`);
                } else if (user.allowed_sources) {
                    try {
                        const parsed = JSON.parse(user.allowed_sources);
                        if (parsed && typeof parsed === 'object' && Object.keys(parsed).length > 0) {
                            allowedSources = parsed;
                            console.log(`[DEBUG_API_CONFIG] DB allowed_sources for user '${user.username}':`, JSON.stringify(allowedSources, null, 2));
                        } else {
                            allowedSources = null;
                        }
                    } catch (e) {
                        allowedSources = null;
                    }
                } else {
                    console.log(`[DEBUG_API_CONFIG] No allowed_sources found for user '${user.username}' (admin/full access).`);
                }
            }
        } catch (dbErr) {
            console.error("[API] Error fetching user permissions:", dbErr);
        }

        // LOAD M3U
        if (fs.existsSync(LIVE_CHANNELS_M3U_PATH)) {
            let m3uRaw = fs.readFileSync(LIVE_CHANNELS_M3U_PATH, 'utf-8');

            // FILTER M3U
            if (allowedSources) {
                const lines = m3uRaw.split('\n');
                let filteredLines = [];
                if (lines.length > 0 && lines[0].startsWith('#EXTM3U')) {
                    filteredLines.push(lines[0]);
                }

                let currentExtInf = null;
                const groupTitleRegex = /group-title="([^"]*)"/;

                for (let i = 0; i < lines.length; i++) {
                    const line = lines[i].trim();
                    if (line.startsWith('#EXTINF:')) {
                        currentExtInf = line;

                        // Extract Source ID we injected earlier: tvg-id="sourceId_..."
                        const tvgIdMatch = line.match(/tvg-id="([^"]*)"/);
                        let isAllowed = false;

                        if (tvgIdMatch) {
                            const fullId = tvgIdMatch[1];
                            const underscoreIndex = fullId.indexOf('_');
                            if (underscoreIndex !== -1) {
                                const sourceId = fullId.substring(0, underscoreIndex);
                                // Check if this source is in allowedSources
                                if (allowedSources[sourceId]) {
                                    // Check if specifically allowed (if we use { allowed: true }) or just presence
                                    // Assuming format: { "sourceId": { allowed: true, groups: [], excludedChannels: [] } }
                                    if (allowedSources[sourceId].allowed) {
                                        isAllowed = true;
                                        const perms = allowedSources[sourceId];
                                        // Check Live Group Restrictions (supports explicit allLiveGroups flag + legacy groups array)
                                        const allLiveGroups = perms.allLiveGroups !== undefined
                                            ? Boolean(perms.allLiveGroups)
                                            : (!Array.isArray(perms.groups) || perms.groups.length === 0);
                                        if (!allLiveGroups) {
                                            const groups = Array.isArray(perms.groups) ? perms.groups : [];
                                            const groupMatch = line.match(groupTitleRegex);
                                            const group = groupMatch ? groupMatch[1] : 'Uncategorized';
                                            if (!groups.includes(group)) {
                                                isAllowed = false;
                                            }
                                        }
                                        // Check optional specific channel exclusions (Tier 3)
                                        const excludedChannels = perms.excludedChannels;
                                        if (isAllowed && Array.isArray(excludedChannels) && excludedChannels.length > 0) {
                                            if (excludedChannels.includes(fullId)) {
                                                isAllowed = false;
                                            }
                                        }
                                    }
                                }
                            }
                        }

                        if (!isAllowed) {
                            currentExtInf = null;
                        }

                    } else if (line.startsWith('http') || (line.startsWith('/') && !line.startsWith('//'))) { // URL or local path
                        if (currentExtInf) {
                            filteredLines.push(currentExtInf);
                            filteredLines.push(line);
                        }
                        currentExtInf = null;
                    }
                }
                config.m3uContent = filteredLines.join('\n');
                console.log(`[API] Loaded and FILTERED M3U content for user ${req.session.username}.`);
            } else {
                config.m3uContent = m3uRaw;
                console.log(`[API] Loaded M3U content from ${LIVE_CHANNELS_M3U_PATH}.`);
            }
        } else {
            console.log(`[API] No merged M3U file found at ${LIVE_CHANNELS_M3U_PATH}.`);
        }

        // LOAD EPG
        if (fs.existsSync(LIVE_EPG_JSON_PATH)) {
            try {
                const fullEpg = JSON.parse(fs.readFileSync(LIVE_EPG_JSON_PATH, 'utf-8'));
                if (allowedSources) {
                    const filteredEpg = {};
                    for (const channelId in fullEpg) {
                        const underscoreIndex = channelId.indexOf('_');
                        if (underscoreIndex !== -1) {
                            const sourceId = channelId.substring(0, underscoreIndex);
                            if (allowedSources[sourceId] && allowedSources[sourceId].allowed) {
                                // For EPG, we can't easily filter by group unless we look up the channel's group from M3U
                                // But EPG entries don't have group info. 
                                // However, the frontend matches EPG to M3U channels. 
                                // If M3U channel is hidden, EPG doesn't matter much, but good to filter for payload size.
                                // Limiting factor: We don't know the group here easily without re-parsing M3U or having a mapping.
                                // DECISION: Filter EPG by Source ID only. Granular group filtering happens naturally because the M3U won't have the channel.
                                filteredEpg[channelId] = fullEpg[channelId];
                            }
                        }
                    }
                    config.epgContent = filteredEpg;
                    console.log(`[API] Loaded and FILTERED EPG content for user ${req.session.username}.`);
                } else {
                    config.epgContent = fullEpg;
                    console.log(`[API] Loaded EPG content from ${LIVE_EPG_JSON_PATH}.`);
                }
            } catch (parseError) {
                console.error(`[API] Error parsing merged EPG JSON from ${LIVE_EPG_JSON_PATH}: ${parseError.message}`);
                config.epgContent = {};
            }
        } else {
            console.log(`[API] No merged EPG JSON file found at ${LIVE_EPG_JSON_PATH}.`);
        }

        // --- NEW: Load VOD Files (Legacy) ---
        // VOD filtering is complex here as it uses legacy JSON files. 
        // We will assume VOD is handled by the new /api/vod/library endpoint properly.
        // But to be safe, we can clear these if legacy mode is active and user is restricted.
        // For now, loading as is, but frontend uses the library endpoint.

        if (fs.existsSync(VOD_MOVIES_JSON_PATH)) {
            // ... legacy code kept simple
            try {
                config.vodMovies = JSON.parse(fs.readFileSync(VOD_MOVIES_JSON_PATH, 'utf-8'));
            } catch (e) { }
        }
        if (fs.existsSync(VOD_SERIES_JSON_PATH)) {
            try {
                config.vodSeries = JSON.parse(fs.readFileSync(VOD_SERIES_JSON_PATH, 'utf-8'));
            } catch (e) { }
        }
        // --- END NEW VOD ---

        db.all(`SELECT key, value FROM user_settings WHERE user_id = ?`, [req.session.userId], (err, rows) => {
            if (err) {
                console.error("[API] Error fetching user settings:", err);
                return res.status(200).json(config);
            }
            if (rows) {
                const userSettings = {};
                rows.forEach(row => {
                    try {
                        userSettings[row.key] = JSON.parse(row.value);
                    } catch (e) {
                        userSettings[row.key] = row.value;
                        console.warn(`[API] User setting key "${row.key}" could not be parsed as JSON. Storing as raw string.`);
                    }
                });

                config.settings = { ...config.settings, ...userSettings };
                console.log(`[API] Merged user settings for user ID: ${req.session.userId}`);
            }

            // --- CACHE INVALIDATION LOGIC ---
            // Calculate a signature for the user's permissions to force cache updates
            let userPermissionsSignature = 'default';
            if (allowedSources) {
                const str = JSON.stringify(allowedSources);
                let hash = 0;
                for (let i = 0; i < str.length; i++) {
                    const char = str.charCodeAt(i);
                    hash = ((hash << 5) - hash) + char;
                    hash = hash & hash; // Convert to 32bit integer
                }
                userPermissionsSignature = 'v1_' + hash;
            }
            config.settings.userPermissionsSignature = userPermissionsSignature;
            console.log(`[API] Serving config with permissions signature: ${userPermissionsSignature}`);
            // --------------------------------

            res.status(200).json(config);
        });

    } catch (error) {
        console.error("[API] Error reading config or related files:", error);
        res.status(500).json({ error: "Could not load configuration from server." });
    }
});


router.post('/api/save/settings', requireAuth, async (req, res) => {
    console.log('[API] Received request to /api/save/settings.');
    try {
        let currentSettings = getSettings();

        const oldTimezone = currentSettings.timezoneOffset;
        const oldStoreLogos = currentSettings.storeLogosInternally !== false;
        const oldSmartLogos = currentSettings.smartLogoMatching !== false;

        const updatedSettings = { ...currentSettings };
        for (const key in req.body) {
            if (!['favorites', 'playerDimensions', 'programDetailsDimensions', 'recordingPlayerDimensions', 'recentChannels', 'multiviewLayouts', 'channelColumnWidth', 'deviceSettings'].includes(key)) {
                updatedSettings[key] = req.body[key];
            } else {
                console.warn(`[SETTINGS_SAVE] Attempted to save user-specific key "${key}" to global settings. This is ignored.`);
            }
        }

        const newStoreLogos = updatedSettings.storeLogosInternally !== false;
        const newSmartLogos = updatedSettings.smartLogoMatching !== false;
        const logoSettingsChanged = (newStoreLogos !== oldStoreLogos) || (newSmartLogos !== oldSmartLogos);

        if (logoSettingsChanged) {
            updatedSettings.sourcesLastUpdated = new Date().toISOString();
        }

        saveSettings(updatedSettings);

        if (updatedSettings.timezoneOffset !== oldTimezone) {
            console.log("[API] Timezone setting changed, re-processing sources.");
            const result = await processAndMergeSources();
            if (result.success) {
                fs.writeFileSync(SETTINGS_PATH, JSON.stringify(result.updatedSettings, null, 2));
                notifyClientsSourcesUpdated('timezone');
            }
        } else if (logoSettingsChanged) {
            console.log(`[API] Logo settings changed (storeLogosInternally=${newStoreLogos}, smartLogoMatching=${newSmartLogos}). Updating M3U logos...`);
            await ensureChannelLogosSeededFromM3u();
            await applySmartLogoMatchesInDb();
            await rewriteLiveM3uLogosFromStore();
            if (newStoreLogos && !oldStoreLogos) {
                syncChannelLogos({ forceVerify: false, req }).catch(err => {
                    console.error('[LOGO_STORE] Background sync after enabling internal logos failed:', err.message);
                });
            }
        }

        res.json({ success: true, message: 'Settings saved.', settings: getSettings() });
    } catch (error) {
        console.error("[API] Error saving global settings:", error);
        res.status(500).json({ error: "Could not save settings. Check server logs." });
    }
});
// ... existing endpoint ...
router.post('/api/user/settings', requireAuth, (req, res) => {
    const { key, value } = req.body;
    const userId = req.session.userId;
    console.log(`[API] Saving user setting for user ${userId}: ${key}`);

    if (!key) {
        return res.status(400).json({ error: 'A setting key is required.' });
    }

    const valueJson = JSON.stringify(value);

    const saveAndRespond = () => {
        let globalSettings = getSettings();
        db.all(`SELECT key, value FROM user_settings WHERE user_id = ?`, [userId], (err, rows) => {
            if (err) {
                console.error("[API] Error re-fetching user settings after save:", err);
                return res.status(500).json({ error: 'Could not retrieve updated settings.' });
            }
            const userSettings = {};
            rows.forEach(row => {
                try { userSettings[row.key] = JSON.parse(row.value); }
                catch (e) { userSettings[row.key] = row.value; }
            });

            const finalSettings = { ...globalSettings, ...userSettings };
            res.json({ success: true, settings: finalSettings });
        });
    };

    db.run(
        `INSERT INTO user_settings (user_id, key, value) VALUES (?, ?, ?)
         ON CONFLICT(user_id, key) DO UPDATE SET value = excluded.value`,
        [userId, key, valueJson],
        function (err) {
            if (err) {
                console.error(`[API] Error saving user setting for user ${userId}, key ${key}:`, err);
                return res.status(500).json({ error: 'Could not save user setting.' });
            }
            console.log(`[API] User setting for user ${userId}, key ${key} saved successfully.`);
            saveAndRespond();
        }
    );
});


// --- Backup & Restore Endpoints ---
const settingsUpload = multer({
    storage: multer.diskStorage({
        destination: (req, file, cb) => cb(null, DATA_DIR),
        filename: (req, file, cb) => cb(null, 'settings.tmp.json')
    }),
    fileFilter: (req, file, cb) => {
        if (file.mimetype === 'application/json') {
            cb(null, true);
        } else {
            cb(new Error('Invalid file type. Only JSON is allowed.'), false);
        }
    }
});

router.get('/api/settings/export', requireAdmin, (req, res) => {
    if (fs.existsSync(SETTINGS_PATH)) {
        res.download(SETTINGS_PATH, 'viniplay-settings-backup.json', (err) => {
            if (err) {
                console.error('[SETTINGS_EXPORT] Error sending settings file:', err);
            }
        });
    } else {
        res.status(404).json({ error: 'Settings file not found.' });
    }
});

router.post('/api/settings/import', requireAdmin, settingsUpload.single('settingsFile'), (req, res) => {
    if (!req.file) {
        return res.status(400).json({ error: 'No settings file was uploaded.' });
    }
    const tempPath = path.join(DATA_DIR, 'settings.tmp.json');
    try {
        const fileContent = fs.readFileSync(tempPath, 'utf-8');
        JSON.parse(fileContent); // Validate that it's valid JSON
        fs.renameSync(tempPath, SETTINGS_PATH);
        console.log('[SETTINGS_IMPORT] Settings file imported successfully. App will now use new settings.');
        res.json({ success: true, message: 'Settings imported. The application will use them on next load.' });
    } catch (error) {
        console.error('[SETTINGS_IMPORT] Error processing imported settings file:', error.message);
        if (fs.existsSync(tempPath)) fs.unlinkSync(tempPath);
        res.status(400).json({ error: `Invalid settings file. Error: ${error.message}` });
    }
});

module.exports = router;
