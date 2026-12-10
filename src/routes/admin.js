// Routes: admin activity, history, health, analytics, broadcast, data reset and version.
'use strict';

const express = require('express');
const fs = require('fs');
const path = require('path');
const si = require('systeminformation');
const { APP_ROOT, DATA_DIR, DVR_DIR, IMAGE_CACHE_DIR, LIVE_CHANNELS_M3U_PATH, LIVE_EPG_JSON_PATH, LOGOS_DIR, SETTINGS_PATH, SOURCES_DIR, VAPID_KEYS_PATH, VOD_MOVIES_JSON_PATH, VOD_SERIES_JSON_PATH } = require('../config');
const { db } = require('../db');
const { broadcastAdminUpdate, broadcastSseToAll, sendSseEvent } = require('../events');
const { logoSyncState, recentFailedLogoChannels } = require('../logos');
const { requireAdmin, requireAuth } = require('../middleware/auth');
const { activeDvrJobs, activeDvrSupervisors, activeRedirectStreams, activeStreamProcesses, runningFFmpegProcesses, sourceRefreshTimers } = require('../state');
const stateModule = require('../state');
const { cleanClientIp, inferStreamMediaType } = require('../utils');

const router = express.Router();

router.delete('/api/data', requireAuth, requireAdmin, (req, res) => {
    console.log(`[API_RESET] ADMIN ACTION: Received request to /api/data (HARD RESET) from admin ${req.session.username}.`);
    try {
        console.log('[API_RESET] Stopping all scheduled tasks...');
        if (stateModule.notificationCheckInterval) clearInterval(stateModule.notificationCheckInterval);
        for (const timer of sourceRefreshTimers.values()) clearTimeout(timer);
        sourceRefreshTimers.clear();
        for (const job of activeDvrJobs.values()) job.cancel();
        activeDvrJobs.clear();
        for (const supervisor of activeDvrSupervisors.values()) supervisor.stop();
        activeDvrSupervisors.clear();
        for (const { process: ffmpegProcess } of activeStreamProcesses.values()) {
            try { ffmpegProcess.kill('SIGKILL'); } catch (e) { }
        }
        activeStreamProcesses.clear();
        for (const pid of runningFFmpegProcesses.values()) {
            try { process.kill(pid, 'SIGKILL'); } catch (e) { }
        }
        runningFFmpegProcesses.clear();

        logoSyncState.cancelRequested = true;
        recentFailedLogoChannels.clear();

        console.log('[API_RESET] Wiping all data files...');
        const filesToDelete = [LIVE_CHANNELS_M3U_PATH, LIVE_EPG_JSON_PATH, VOD_MOVIES_JSON_PATH, VOD_SERIES_JSON_PATH, SETTINGS_PATH, VAPID_KEYS_PATH];
        filesToDelete.forEach(file => {
            if (fs.existsSync(file)) fs.unlinkSync(file);
        });

        [SOURCES_DIR, DVR_DIR, LOGOS_DIR, IMAGE_CACHE_DIR].forEach(dir => {
            if (fs.existsSync(dir)) {
                fs.rmSync(dir, { recursive: true, force: true });
                fs.mkdirSync(dir, { recursive: true });
            }
        });

        console.log('[API_RESET] Wiping all database tables...');
        const tables = ['stream_history', 'dvr_recordings', 'dvr_jobs', 'notification_deliveries', 'notifications', 'push_subscriptions', 'multiview_layouts', 'channel_logos', 'user_settings', 'users', 'sessions'];
        db.serialize(() => {
            tables.forEach(table => {
                db.run(`DELETE FROM ${table}`, (err) => {
                    if (err) console.error(`[API_RESET] Error clearing table ${table}:`, err.message);
                });
            });
        });

        console.log('[API_RESET] Hard reset complete. The application is now in a fresh-install state.');
        res.json({ success: true, message: 'All application data has been cleared.' });

    } catch (error) {
        console.error("[API_RESET] Critical error during hard reset:", error);
        res.status(500).json({ error: "Failed to reset application data." });
    }
});

// --- NEW: App Version Endpoint ---
router.get('/api/version', requireAuth, (req, res) => {
    try {
        const packageJsonPath = path.join(APP_ROOT, 'package.json');
        if (fs.existsSync(packageJsonPath)) {
            const packageJson = JSON.parse(fs.readFileSync(packageJsonPath, 'utf8'));
            res.json({ version: packageJson.version || 'Unknown' });
        } else {
            res.json({ version: 'Unknown' });
        }
    } catch (error) {
        console.error('[API] Error reading package.json:', error);
        res.status(500).json({ error: 'Could not determine app version.' });
    }
});

/**
 * Builds shared SQL WHERE clauses, parameters, and ORDER BY clause for stream_history queries.
 */
function buildStreamHistoryFilter(query = {}) {
    const search = (query.search || '').trim();
    const user = (query.user || 'all').trim();
    const mediaType = (query.mediaType || 'all').trim().toLowerCase();
    const streamMode = (query.streamMode || 'all').trim().toLowerCase();
    const dateFilter = (query.dateFilter || 'all').trim();
    const customStart = query.startDate;
    const customEnd = query.endDate;

    const whereClauses = [];
    const queryParams = [];

    if (search) {
        whereClauses.push(`(username LIKE ? OR channel_name LIKE ? OR client_ip LIKE ? OR stream_profile_name LIKE ? OR COALESCE(client_info, '') LIKE ? OR COALESCE(media_type, 'live') LIKE ?)`);
        const searchTerm = `%${search}%`;
        queryParams.push(searchTerm, searchTerm, searchTerm, searchTerm, searchTerm, searchTerm);
    }

    if (user && user !== 'all') {
        whereClauses.push(`username = ?`);
        queryParams.push(user);
    }

    if (mediaType && mediaType !== 'all') {
        whereClauses.push(`LOWER(COALESCE(media_type, 'live')) = ?`);
        queryParams.push(mediaType);
    }

    if (streamMode === 'direct') {
        whereClauses.push(`(LOWER(COALESCE(stream_profile_name, '')) IN ('redirect', 'direct', 'direct play') OR stream_profile_name IS NULL)`);
    } else if (streamMode === 'transcode') {
        whereClauses.push(`(LOWER(COALESCE(stream_profile_name, '')) NOT IN ('redirect', 'direct', 'direct play') AND stream_profile_name IS NOT NULL)`);
    }

    const now = new Date();
    if (dateFilter === 'today') {
        const startOfToday = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 0, 0, 0, 0);
        whereClauses.push(`start_time >= ?`);
        queryParams.push(startOfToday.toISOString());
    } else if (dateFilter === '24h') {
        whereClauses.push(`start_time >= ?`);
        queryParams.push(new Date(now.getTime() - 24 * 60 * 60 * 1000).toISOString());
    } else if (dateFilter === '7d') {
        whereClauses.push(`start_time >= ?`);
        queryParams.push(new Date(now.getTime() - 7 * 24 * 60 * 60 * 1000).toISOString());
    } else if (dateFilter === '30d') {
        whereClauses.push(`start_time >= ?`);
        queryParams.push(new Date(now.getTime() - 30 * 24 * 60 * 60 * 1000).toISOString());
    } else if (dateFilter === '90d') {
        whereClauses.push(`start_time >= ?`);
        queryParams.push(new Date(now.getTime() - 90 * 24 * 60 * 60 * 1000).toISOString());
    } else if (dateFilter === 'custom') {
        if (customStart) {
            const parts = String(customStart).split('-').map(Number);
            const startBound = parts.length === 3
                ? new Date(parts[0], parts[1] - 1, parts[2], 0, 0, 0, 0)
                : new Date(customStart);
            if (!isNaN(startBound.getTime())) {
                whereClauses.push(`start_time >= ?`);
                queryParams.push(startBound.toISOString());
            }
        }
        if (customEnd) {
            const parts = String(customEnd).split('-').map(Number);
            const endBound = parts.length === 3
                ? new Date(parts[0], parts[1] - 1, parts[2], 23, 59, 59, 999)
                : new Date(customEnd);
            if (!isNaN(endBound.getTime())) {
                whereClauses.push(`start_time <= ?`);
                queryParams.push(endBound.toISOString());
            }
        }
    }

    const sortColumns = {
        date: 'start_time',
        start_time: 'start_time',
        end_time: 'COALESCE(end_time, start_time)',
        username: 'username COLLATE NOCASE',
        client_ip: 'client_ip',
        channel_name: 'channel_name COLLATE NOCASE',
        stream_profile_name: 'stream_profile_name COLLATE NOCASE',
        duration_seconds: 'COALESCE(duration_seconds, 0)'
    };
    const orderCol = sortColumns[query.sortBy] || 'start_time';
    const orderDir = String(query.sortDir || 'desc').toLowerCase() === 'asc' ? 'ASC' : 'DESC';

    const whereString = whereClauses.length > 0 ? `WHERE ${whereClauses.join(' AND ')}` : '';
    return { whereClauses, whereString, queryParams, orderCol, orderDir };
}

function formatHistoryDurationCsv(seconds) {
    if (seconds === null || seconds === undefined || isNaN(seconds) || seconds < 0) return 'N/A';
    const hrs = Math.floor(seconds / 3600);
    const mins = Math.floor((seconds % 3600) / 60);
    const secs = Math.floor(seconds % 60);
    if (hrs > 0) return `${hrs}h ${mins}m ${secs}s`;
    if (mins > 0) return `${mins}m ${secs}s`;
    return `${secs}s`;
}

// --- NEW/MODIFIED: Admin Monitoring Endpoints ---
router.get('/api/admin/activity', requireAuth, requireAdmin, async (req, res) => {
    // 1. Get Live Activity (already up-to-date in memory)
    const transcodedLive = Array.from(activeStreamProcesses.values()).map(info => ({
        streamKey: info.streamKey,
        userId: info.userId,
        username: info.username,
        channelName: info.channelName,
        channelLogo: info.channelLogo,
        streamProfileName: info.streamProfileName,
        startTime: info.startTime,
        clientIp: cleanClientIp(info.clientIp),
        clientInfo: info.clientInfo || 'Web Client',
        mediaType: info.mediaType || 'live',
        isTranscoded: true,
    }));

    const redirectLive = Array.from(activeRedirectStreams.values()).map(info => ({
        streamKey: `${info.userId}::${info.historyId}`,
        userId: info.userId,
        username: info.username,
        channelName: info.channelName,
        channelLogo: info.channelLogo,
        streamProfileName: info.streamProfileName,
        startTime: info.startTime,
        clientIp: cleanClientIp(info.clientIp),
        clientInfo: info.clientInfo || 'Web Client',
        mediaType: info.mediaType || 'live',
        isTranscoded: false,
    }));

    const liveActivity = [...transcodedLive, ...redirectLive];

    // 2. Get Paginated and Filtered History
    try {
        const page = Math.max(1, parseInt(req.query.page, 10) || 1);
        const pageSize = Math.max(1, Math.min(500, parseInt(req.query.pageSize, 10) || 25));
        const offset = (page - 1) * pageSize;

        const { whereString, queryParams, orderCol, orderDir } = buildStreamHistoryFilter(req.query);

        // Count total items and total duration with filters
        const summaryResult = await new Promise((resolve, reject) => {
            db.get(
                `SELECT COUNT(*) as total, COALESCE(SUM(duration_seconds), 0) as totalDuration FROM stream_history ${whereString}`,
                queryParams,
                (err, row) => err ? reject(err) : resolve(row)
            );
        });
        const totalItems = summaryResult.total || 0;
        const totalDurationSeconds = summaryResult.totalDuration || 0;

        // Get paginated items with filters
        const rawItems = await new Promise((resolve, reject) => {
            const query = `SELECT * FROM stream_history ${whereString} ORDER BY ${orderCol} ${orderDir} LIMIT ? OFFSET ?`;
            db.all(query, [...queryParams, pageSize, offset], (err, rows) => {
                if (err) reject(err);
                else resolve(rows || []);
            });
        });

        const historyItems = rawItems.map(r => ({
            ...r,
            client_ip: cleanClientIp(r.client_ip),
            media_type: r.media_type || inferStreamMediaType({ channelId: r.channel_id, channelName: r.channel_name }),
            client_info: r.client_info || 'Web Client'
        }));

        // Distinct users for the user filter dropdown
        const userRows = await new Promise((resolve, reject) => {
            db.all(`SELECT DISTINCT username FROM stream_history WHERE username IS NOT NULL AND username != '' ORDER BY username COLLATE NOCASE ASC`, [], (err, rows) => {
                if (err) reject(err);
                else resolve(rows || []);
            });
        });
        const users = userRows.map(u => u.username);

        const history = {
            items: historyItems,
            totalItems: totalItems,
            totalDurationSeconds: totalDurationSeconds,
            totalPages: Math.max(1, Math.ceil(totalItems / pageSize)),
            currentPage: page,
            pageSize: pageSize,
        };

        res.json({ live: liveActivity, history, users });

    } catch (err) {
        console.error('[ADMIN_API] Error fetching paginated stream history:', err.message);
        return res.status(500).json({ error: "Could not retrieve stream history." });
    }
});

// NEW: Export Watch History (CSV or JSON) with current filters applied
router.get('/api/admin/activity/export', requireAuth, requireAdmin, async (req, res) => {
    try {
        const format = String(req.query.format || 'csv').toLowerCase() === 'json' ? 'json' : 'csv';
        const { whereString, queryParams, orderCol, orderDir } = buildStreamHistoryFilter(req.query);

        const rows = await new Promise((resolve, reject) => {
            const query = `SELECT * FROM stream_history ${whereString} ORDER BY ${orderCol} ${orderDir}`;
            db.all(query, queryParams, (err, result) => err ? reject(err) : resolve(result || []));
        });

        const dateStamp = new Date().toISOString().split('T')[0];
        const enrichedRows = rows.map(r => {
            const profile = r.stream_profile_name || 'N/A';
            const isDirect = ['redirect', 'direct', 'direct play'].includes(profile.toLowerCase());
            const startDt = r.start_time ? new Date(r.start_time) : null;
            const endDt = r.end_time ? new Date(r.end_time) : null;
            return {
                id: r.id,
                date: startDt && !isNaN(startDt.getTime()) ? startDt.toISOString().split('T')[0] : '',
                startTime: r.start_time || '',
                endTime: r.end_time || '',
                durationSeconds: r.duration_seconds !== null && r.duration_seconds !== undefined ? r.duration_seconds : null,
                durationFormatted: formatHistoryDurationCsv(r.duration_seconds),
                username: r.username || '',
                clientIp: cleanClientIp(r.client_ip),
                clientInfo: r.client_info || 'Web Client',
                mediaType: r.media_type || inferStreamMediaType({ channelId: r.channel_id, channelName: r.channel_name }),
                title: r.channel_name || '',
                channelId: r.channel_id || '',
                streamMode: isDirect ? 'Direct' : 'Transcode',
                streamProfile: profile,
                status: r.status || ''
            };
        });

        if (format === 'json') {
            const filename = `viniplay-watch-history-${dateStamp}.json`;
            res.setHeader('Content-Type', 'application/json; charset=utf-8');
            res.setHeader('Content-Disposition', `attachment; filename="${filename}"`);
            return res.send(JSON.stringify(enrichedRows, null, 2));
        }

        // CSV Export
        const escapeCsv = (val) => {
            const str = val === null || val === undefined ? '' : String(val);
            if (/[",\r\n]/.test(str)) {
                return `"${str.replace(/"/g, '""')}"`;
            }
            return str;
        };

        const headers = [
            'ID',
            'Date',
            'Start Time (ISO)',
            'Stop Time (ISO)',
            'Duration (Seconds)',
            'Duration',
            'User',
            'IP Address',
            'Client / Platform',
            'Media Type',
            'Title / Channel',
            'Stream Mode',
            'Stream Profile',
            'Status'
        ];

        const csvLines = [headers.map(escapeCsv).join(',')];
        for (const item of enrichedRows) {
            csvLines.push([
                item.id,
                item.date,
                item.startTime,
                item.endTime,
                item.durationSeconds !== null ? item.durationSeconds : '',
                item.durationFormatted,
                item.username,
                item.clientIp,
                item.clientInfo,
                item.mediaType,
                item.title,
                item.streamMode,
                item.streamProfile,
                item.status
            ].map(escapeCsv).join(','));
        }

        const filename = `viniplay-watch-history-${dateStamp}.csv`;
        res.setHeader('Content-Type', 'text/csv; charset=utf-8');
        res.setHeader('Content-Disposition', `attachment; filename="${filename}"`);
        return res.send(csvLines.join('\r\n'));
    } catch (err) {
        console.error('[ADMIN_API] Error exporting watch history:', err.message);
        return res.status(500).json({ error: 'Could not export watch history.' });
    }
});

// NEW: Delete a single watch history entry
router.delete('/api/admin/activity/history/:id', requireAuth, requireAdmin, (req, res) => {
    const entryId = parseInt(req.params.id, 10);
    if (!entryId) {
        return res.status(400).json({ error: 'Valid history entry ID is required.' });
    }
    db.run(`DELETE FROM stream_history WHERE id = ?`, [entryId], function (err) {
        if (err) {
            console.error('[ADMIN_API] Error deleting history entry:', err.message);
            return res.status(500).json({ error: 'Failed to delete history entry.' });
        }
        return res.json({ success: true, deletedCount: this.changes });
    });
});

// NEW: Delete all watch history entries matching the current filter (excluding currently playing streams)
router.delete('/api/admin/activity/history', requireAuth, requireAdmin, (req, res) => {
    try {
        const { whereClauses, queryParams } = buildStreamHistoryFilter(req.query);
        const clauses = [...whereClauses, `status != 'playing'`];
        const whereString = `WHERE ${clauses.join(' AND ')}`;
        db.run(`DELETE FROM stream_history ${whereString}`, queryParams, function (err) {
            if (err) {
                console.error('[ADMIN_API] Error clearing filtered history:', err.message);
                return res.status(500).json({ error: 'Failed to clear filtered watch history.' });
            }
            console.log(`[ADMIN_API] Admin ${req.session.username} deleted ${this.changes} watch history entries.`);
            return res.json({ success: true, deletedCount: this.changes });
        });
    } catch (err) {
        console.error('[ADMIN_API] Error in bulk history delete:', err.message);
        return res.status(500).json({ error: 'Failed to clear watch history.' });
    }
});


router.post('/api/admin/stop-stream', requireAuth, requireAdmin, (req, res) => {
    const { streamKey } = req.body;
    if (!streamKey) {
        return res.status(400).json({ error: "A streamKey is required to stop the stream." });
    }

    const streamInfo = activeStreamProcesses.get(streamKey);
    if (streamInfo) {
        console.log(`[ADMIN_API] Admin ${req.session.username} is terminating transcoded stream ${streamKey} for user ${streamInfo.username}.`);
        try {
            if (streamInfo.historyId) {
                const endTime = new Date().toISOString();
                const duration = Math.round((new Date(endTime).getTime() - new Date(streamInfo.startTime).getTime()) / 1000);
                db.run("UPDATE stream_history SET end_time = ?, duration_seconds = ?, status = 'stopped' WHERE id = ? AND status = 'playing'",
                    [endTime, duration, streamInfo.historyId]);
            }
            streamInfo.process.kill('SIGKILL');
            activeStreamProcesses.delete(streamKey);
            sendSseEvent(streamInfo.userId, 'stop-stream', { streamKey, message: 'An administrator has stopped your stream.' });
            broadcastAdminUpdate();
            return res.json({ success: true, message: `Stream terminated for user ${streamInfo.username}.` });
        } catch (e) {
            console.error(`[ADMIN_API] Error terminating stream ${streamKey}: ${e.message}`);
            return res.status(500).json({ error: "Failed to terminate stream process." });
        }
    }

    // NEW: Support terminating redirect streams
    const redirectInfo = activeRedirectStreams.get(streamKey);
    if (redirectInfo) {
        console.log(`[ADMIN_API] Admin ${req.session.username} is terminating redirect stream ${streamKey} for user ${redirectInfo.username}.`);
        try {
            if (redirectInfo.historyId) {
                const endTime = new Date().toISOString();
                const duration = Math.round((new Date(endTime).getTime() - new Date(redirectInfo.startTime).getTime()) / 1000);
                db.run("UPDATE stream_history SET end_time = ?, duration_seconds = ?, status = 'stopped' WHERE id = ? AND status = 'playing'",
                    [endTime, duration, redirectInfo.historyId]);
            }
            activeRedirectStreams.delete(streamKey);
            sendSseEvent(redirectInfo.userId, 'stop-stream', { streamKey, historyId: redirectInfo.historyId, message: 'An administrator has stopped your stream.' });
            broadcastAdminUpdate();
            return res.json({ success: true, message: `Redirect stream terminated for user ${redirectInfo.username}.` });
        } catch (e) {
            console.error(`[ADMIN_API] Error terminating redirect stream ${streamKey}: ${e.message}`);
            return res.status(500).json({ error: "Failed to terminate redirect stream." });
        }
    }

    res.status(404).json({ error: "Active stream not found." });
});

//-- ENHANCEMENT: New endpoint for admins to change a user's live stream.
router.post('/api/admin/change-stream', requireAuth, requireAdmin, (req, res) => {
    // FIX: Parse userId from the request body as an integer to prevent type mismatch.
    const { userId: userIdString, streamKey, channel } = req.body;
    const userId = parseInt(userIdString, 10);

    if (!userId || !streamKey || !channel) {
        return res.status(400).json({ error: "User ID, stream key, and channel data are required." });
    }

    const streamInfo = activeStreamProcesses.get(streamKey) || activeRedirectStreams.get(streamKey);
    // The comparison below will now work correctly because userId is a number.
    if (!streamInfo || streamInfo.userId !== userId) {
        return res.status(404).json({ error: "The specified stream is not active for this user." });
    }

    console.log(`[ADMIN_API] Admin ${req.session.username} is changing channel for user ${streamInfo.username} to "${channel.name}".`);

    // Send the change-channel event to the target user's client(s)
    // Use the parsed numeric userId to find the correct SSE client
    sendSseEvent(userId, 'change-channel', { channel });

    res.json({ success: true, message: `Change channel command sent to user ${streamInfo.username}.` });
});

// NEW: Endpoint for system health metrics
router.get('/api/admin/system-health', requireAuth, requireAdmin, async (req, res) => {
    try {
        const [cpu, mem, fs] = await Promise.all([
            si.currentLoad(),
            si.mem(),
            si.fsSize()
        ]);

        const dataDisk = fs.find(d => d.mount === DATA_DIR) || {};
        const dvrDisk = fs.find(d => d.mount === DVR_DIR) || {};

        res.json({
            cpu: {
                load: cpu.currentLoad.toFixed(2)
            },
            memory: {
                total: mem.total,
                used: mem.active,
                percent: ((mem.active / mem.total) * 100).toFixed(2)
            },
            disks: {
                data: {
                    total: dataDisk.size || 0,
                    used: dataDisk.used || 0,
                    percent: dataDisk.use || 0
                },
                dvr: {
                    total: dvrDisk.size || 0,
                    used: dvrDisk.used || 0,
                    percent: dvrDisk.use || 0
                }
            }
        });
    } catch (e) {
        console.error('[ADMIN_API] Error fetching system health:', e);
        res.status(500).json({ error: 'Could not retrieve system health information.' });
    }
});

// MODIFIED: Endpoint for analytics widgets supporting dynamic date and filter ranges
router.get('/api/admin/analytics', requireAuth, requireAdmin, async (req, res) => {
    try {
        const { whereClauses, queryParams } = buildStreamHistoryFilter(req.query);

        const chClauses = [...whereClauses, `channel_name IS NOT NULL`, `duration_seconds IS NOT NULL`];
        const chWhere = `WHERE ${chClauses.join(' AND ')}`;
        const topChannelsQuery = `
            SELECT channel_name, COUNT(*) as play_count, SUM(duration_seconds) as total_duration
            FROM stream_history
            ${chWhere}
            GROUP BY channel_name
            ORDER BY total_duration DESC
            LIMIT 5`;

        const usrClauses = [...whereClauses, `duration_seconds IS NOT NULL`];
        const usrWhere = `WHERE ${usrClauses.join(' AND ')}`;
        const topUsersQuery = `
            SELECT username, COUNT(*) as play_count, SUM(duration_seconds) as total_duration
            FROM stream_history
            ${usrWhere}
            GROUP BY username
            ORDER BY total_duration DESC
            LIMIT 5`;

        const topChannels = await new Promise((resolve, reject) => {
            db.all(topChannelsQuery, queryParams, (err, rows) => err ? reject(err) : resolve(rows || []));
        });

        const topUsers = await new Promise((resolve, reject) => {
            db.all(topUsersQuery, queryParams, (err, rows) => err ? reject(err) : resolve(rows || []));
        });

        res.json({ topChannels, topUsers });

    } catch (e) {
        console.error('[ADMIN_API] Error fetching analytics data:', e);
        res.status(500).json({ error: 'Could not retrieve analytics data.' });
    }
});

// NEW: Endpoint for broadcasting messages
router.post('/api/admin/broadcast', requireAuth, requireAdmin, (req, res) => {
    const { message } = req.body;
    if (!message || message.trim().length === 0) {
        return res.status(400).json({ error: 'Message cannot be empty.' });
    }

    broadcastSseToAll('broadcast-message', {
        message: message.trim(),
        sender: req.session.username,
    });

    res.json({ success: true, message: 'Broadcast sent successfully.' });
});

module.exports = router;
