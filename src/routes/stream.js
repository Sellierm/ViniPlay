// Routes: stream proxy/transcode, cast tokens, stream stop and redirect activity.
'use strict';

const express = require('express');
const crypto = require('crypto');
const { spawn } = require('child_process');
const fs = require('fs');
const { LIVE_CHANNELS_M3U_PATH } = require('../config');
const { db } = require('../db');
const { broadcastAdminUpdate } = require('../events');
const { allowLocalOrAuth, requireAuth } = require('../middleware/auth');
const { buildSafeFfmpegArgs, isValidHttpStreamUrl } = require('../security');
const { getSettings } = require('../settings');
const { parseM3U } = require('../sources/process');
const { activeCastTokens, activeRedirectStreams, activeStreamProcesses } = require('../state');
const { cleanClientIp, inferStreamMediaType, parseClientPlatform } = require('../utils');

const router = express.Router();

// MODIFIED: Stream endpoint now allows local network access for Chromecast and supports fast input seeking
router.get('/stream', allowLocalOrAuth, async (req, res) => {
    const { url: streamUrl, profileId, userAgentId, vodName, vodLogo, mediaType: rawMediaType, startTime: seekParam } = req.query;
    if (!streamUrl || !isValidHttpStreamUrl(streamUrl)) {
        return res.status(400).send('Error: Valid http(s) `url` query parameter is required.');
    }
    const userId = req.session.userId;
    const username = req.session.username;
    const clientIp = cleanClientIp(req.clientIp);
    const clientInfo = parseClientPlatform(req.headers['user-agent']);

    const seekSec = parseFloat(seekParam);
    const isSeek = seekParam !== undefined && !isNaN(seekSec);

    // Include profileId and seek offset in stream key so seeked streams don't collide with position 0
    const baseStreamKey = `${userId}::${streamUrl}::${profileId}`;
    const streamKey = isSeek ? `${baseStreamKey}::${Math.floor(seekSec)}` : baseStreamKey;

    // If seeking, terminate any existing stream for this user/URL to cleanly switch position
    if (isSeek) {
        for (const [key, info] of activeStreamProcesses.entries()) {
            if (key.startsWith(baseStreamKey) && key !== streamKey) {
                console.log(`[STREAM] User seeking to ${seekSec}s. Terminating previous stream: ${key}`);
                try {
                    info.process.kill('SIGKILL');
                } catch (kErr) {
                    console.error(`[STREAM] Error killing previous stream on seek:`, kErr.message);
                }
                activeStreamProcesses.delete(key);
            }
        }
    }

    const activeStreamInfo = activeStreamProcesses.get(streamKey);

    if (activeStreamInfo) {
        activeStreamInfo.references++;
        activeStreamInfo.lastAccess = Date.now();
        console.log(`[STREAM] Existing stream requested. Key: ${streamKey}. New ref count: ${activeStreamInfo.references}.`);
        activeStreamInfo.process.stdout.pipe(res);

        req.on('close', () => {
            console.log(`[STREAM] Client closed connection for existing stream ${streamKey}. Decrementing ref count.`);
            activeStreamInfo.references--;
            activeStreamInfo.lastAccess = Date.now();
            if (activeStreamInfo.references <= 0) {
                console.log(`[STREAM] Last client disconnected. Ref count is 0. Process for PID: ${activeStreamInfo.process.pid} will be cleaned up by the janitor.`);
            }
        });
        return;
    }

    console.log(`[STREAM] New request: URL=${streamUrl}, ProfileID=${profileId}, UserAgentID=${userAgentId}`);
    if (!streamUrl) return res.status(400).send('Error: `url` query parameter is required.');

    let settings = getSettings();
    // Check both streamProfiles and castProfiles arrays
    let profile = (settings.streamProfiles || []).find(p => p.id === profileId);
    if (!profile) {
        profile = (settings.castProfiles || []).find(p => p.id === profileId);
    }

    if (!profile) {
        console.error(`[STREAM] Stream profile with ID "${profileId}" not found in settings.`);
        return res.status(404).send(`Error: Stream profile with ID "${profileId}" not found.`);
    }

    // NEW: Determine if this is a transcoding or direct stream
    const isTranscoded = profile.command !== 'redirect';

    if (!isTranscoded) {
        console.log(`[STREAM] Redirecting to stream URL: ${streamUrl}`);
        return res.redirect(302, streamUrl);
    }

    const userAgent = (settings.userAgents || []).find(ua => ua.id === userAgentId);
    if (!userAgent) {
        console.error(`[STREAM] User agent with ID "${userAgentId}" not found in settings.`);
        return res.status(404).send(`Error: User agent with ID "${userAgentId}" not found.`);
    }

    // --- NEW: VOD-aware Activity Logging ---
    let channelName, channelId, channelLogo;
    if (vodName) {
        // It's a VOD stream
        channelName = vodName;
        channelLogo = vodLogo || null;
        channelId = null; // VODs don't have a channel ID in the same way live channels do
        console.log(`[STREAM] VOD stream detected for logging: Name='${channelName}'`);
    } else {
        // It's a live channel stream, use existing M3U parsing logic
        const allChannels = parseM3U(fs.existsSync(LIVE_CHANNELS_M3U_PATH) ? fs.readFileSync(LIVE_CHANNELS_M3U_PATH, 'utf-8') : '');
        const channel = allChannels.find(c => c.url === streamUrl);
        channelName = channel ? channel.displayName || channel.name : 'Direct Stream';
        channelId = channel ? channel.id : null;
        channelLogo = channel ? channel.logo : null;
    }
    const streamProfileName = profile ? profile.name : 'Unknown Profile';
    // --- END NEW ---

    console.log(`[STREAM] Using Profile='${profile.name}' (ID=${profile.id}), UserAgent='${userAgent.name}'`);

    // Prefix ffmpeg command with "-v level+{playerLoglevel}" here to control log spamming.
    // Using warning loglevel limits messages to actual warnings and errors.
    // playerLogLevel is configured via settings page pulldown.
    let profileCommand = profile.command;
    if (isSeek && seekSec > 0) {
        // Prepend -ss before input for fast keyframe seeking over HTTP
        const floorSec = Math.floor(seekSec);
        if (profileCommand.includes('-i "{streamUrl}"')) {
            profileCommand = profileCommand.replace('-i "{streamUrl}"', `-ss ${floorSec} -i "{streamUrl}"`);
        } else if (profileCommand.includes('{streamUrl}')) {
            profileCommand = profileCommand.replace('{streamUrl}', `-ss ${floorSec} {streamUrl}`);
        }
    }

    const commandTemplate = `-v level+${settings.playerLogLevel} ` + profileCommand;
    const args = buildSafeFfmpegArgs(commandTemplate, {
        '{streamUrl}': streamUrl,
        '{userAgent}': userAgent.value,
        '{clientUserAgent}': userAgent.value,
    });

    console.log(`[STREAM] FFmpeg command args: ffmpeg ${args.join(' ')}`);
    const ffmpeg = spawn('ffmpeg', args);

    //-- ENHANCEMENT: Log richer stream start data to history.
    const startTime = new Date().toISOString();
    const mediaType = inferStreamMediaType({ mediaType: rawMediaType, vodName, channelId, channelName, streamUrl });
    db.run(
        `INSERT INTO stream_history (user_id, username, channel_id, channel_name, start_time, status, client_ip, channel_logo, stream_profile_name, media_type, client_info) VALUES (?, ?, ?, ?, ?, 'playing', ?, ?, ?, ?, ?)`,
        [userId, username, channelId, channelName, startTime, clientIp, channelLogo, streamProfileName, mediaType, clientInfo],
        function (err) {
            if (err) {
                console.error('[STREAM_HISTORY] Error logging stream start:', err.message);
            } else {
                const historyId = this.lastID;
                console.log(`[STREAM_HISTORY] Logged stream start with history ID: ${historyId}`);

                // Now that we have the history ID, store it with the process
                const newStreamInfo = {
                    process: ffmpeg,
                    references: 1,
                    lastAccess: Date.now(),
                    userId,
                    username,
                    channelId,
                    channelName,
                    channelLogo, // Store logo
                    streamProfileName, // Store profile name
                    startTime,
                    historyId,
                    clientIp,
                    clientInfo,
                    mediaType,
                    streamKey,
                    isTranscoded, // NEW: Store transcoding status
                };
                activeStreamProcesses.set(streamKey, newStreamInfo);
                console.log(`[STREAM] Started FFMPEG process with PID: ${ffmpeg.pid} for user ${userId} for stream key: ${streamKey}.`);
                //-- ENHANCEMENT: Notify admins that a new stream has started.
                broadcastAdminUpdate();
            }
        }
    );

    // Set appropriate Content-Type based on output format
    if (profile.command.includes('-f mp4')) {
        res.setHeader('Content-Type', 'video/mp4');
        console.log(`[STREAM] Setting Content-Type: video/mp4`);
    } else {
        res.setHeader('Content-Type', 'video/mp2t');
    }
    ffmpeg.stdout.pipe(res);

    ffmpeg.stderr.on('data', (data) => {
        const text = data.toString().trim();
        if (!text) return;
        // Profiles usually run ffmpeg with -loglevel warning: lines tagged [warning] are not failures.
        const onlyWarnings = text.split('\n').every(line => /\[(warning|info|verbose)\]/i.test(line));
        if (onlyWarnings) console.warn(`[FFMPEG] Stream: ${streamKey} - ${text}`);
        else console.error(`[FFMPEG_ERROR] Stream: ${streamKey} - ${text}`);
    });

    const cleanupOnExit = () => {
        const info = activeStreamProcesses.get(streamKey);
        if (info && info.historyId) {
            const endTime = new Date().toISOString();
            const duration = Math.round((new Date(endTime).getTime() - new Date(info.startTime).getTime()) / 1000);
            db.run("UPDATE stream_history SET end_time = ?, duration_seconds = ?, status = 'stopped' WHERE id = ? AND status = 'playing'",
                [endTime, duration, info.historyId]);
        }
        activeStreamProcesses.delete(streamKey);
        //-- ENHANCEMENT: Notify admins that a stream has ended.
        broadcastAdminUpdate();
    };

    ffmpeg.on('close', (code) => {
        console.log(`[STREAM] ffmpeg process for ${streamKey} exited with code ${code}`);
        cleanupOnExit();
        if (!res.headersSent) res.status(500).send('FFmpeg stream ended unexpectedly or failed to start.');
        else res.end();
    });
    ffmpeg.on('error', (err) => {
        console.error(`[STREAM] Failed to start ffmpeg process for ${streamKey}: ${err.message}`);
        cleanupOnExit();
        if (!res.headersSent) res.status(500).send('Failed to start streaming service. Check server logs.');
    });

    req.on('close', () => {
        const info = activeStreamProcesses.get(streamKey);
        if (info) {
            console.log(`[STREAM] Client closed connection for new stream ${streamKey}. Decrementing ref count.`);
            info.references--;
            info.lastAccess = Date.now();
            if (info.references <= 0) {
                console.log(`[STREAM] Last client disconnected. Ref count is 0. Process for PID: ${info.process.pid} will be cleaned up by the janitor.`);
            }
        } else {
            console.log(`[STREAM] Client closed connection for ${streamKey}, but no process was found in the map.`);
        }
    });
});

// HEAD request handler for Shaka Player compatibility
// Shaka Player sends HEAD requests to probe streams before loading
router.head('/stream', allowLocalOrAuth, async (req, res) => {
    const { profileId } = req.query;

    // Determine content type based on profile
    let settings = getSettings();
    let profile = (settings.streamProfiles || []).find(p => p.id === profileId);
    if (!profile) {
        profile = (settings.castProfiles || []).find(p => p.id === profileId);
    }

    if (!profile) {
        return res.status(404).end();
    }

    // Set appropriate Content-Type header for HEAD request
    if (profile.command.includes('-f mp4')) {
        res.setHeader('Content-Type', 'video/mp4');
    } else {
        res.setHeader('Content-Type', 'video/mp2t');
    }

    // Set CORS headers for Shaka Player
    res.setHeader('Access-Control-Allow-Origin', '*');
    res.setHeader('Access-Control-Expose-Headers', 'Content-Type, Content-Length');

    res.status(200).end();
});

// ============================================================
// CAST: Generate authentication token for Chromecast
// ============================================================
router.post('/api/cast/generate-token', requireAuth, (req, res) => {
    try {
        const { streamUrl } = req.body;
        const userId = req.session.userId;

        if (!streamUrl) {
            return res.status(400).json({ error: 'streamUrl is required' });
        }

        // Generate secure random token
        const token = crypto.randomBytes(32).toString('hex');
        const expiresAt = Date.now() + (5 * 60 * 1000); // 5 minutes

        // Store token
        activeCastTokens.set(token, {
            userId,
            streamUrl,
            expiresAt,
            createdAt: Date.now()
        });

        // Auto-cleanup after expiry
        setTimeout(() => {
            activeCastTokens.delete(token);
            console.log(`[CAST_TOKEN] Token expired and removed: ${token.substring(0, 8)}...`);
        }, 5 * 60 * 1000);

        console.log(`[CAST_TOKEN] Generated token for user ${userId}, expires in 5 minutes`);

        res.json({ token });
    } catch (error) {
        console.error('[CAST_TOKEN] Error generating token:', error);
        res.status(500).json({ error: 'Failed to generate cast token' });
    }
});

// ============================================================
// STREAM STOP: Manually stop a stream
// ============================================================
router.post('/api/stream/stop', requireAuth, (req, res) => {
    const { url: streamUrl, profileId } = req.body;
    let streamKey;

    if (!streamUrl) {
        return res.status(400).json({ error: "Stream URL is required to stop the stream." });
    }

    // If profileId is provided, construct the specific key and support seeked streams with timestamp suffix
    if (profileId) {
        const fullKey = `${req.session.userId}::${streamUrl}::${profileId}`;
        if (activeStreamProcesses.has(fullKey)) {
            streamKey = fullKey;
        } else {
            for (const key of activeStreamProcesses.keys()) {
                if (key.startsWith(fullKey)) {
                    streamKey = key;
                    break;
                }
            }
        }
        if (!streamKey) {
            streamKey = fullKey;
        }
    } else {
        // If no profileId, try to find a matching key for this user and URL
        // The key format is either "userId::url" (old) or "userId::url::profileId" (new)
        const partialKey = `${req.session.userId}::${streamUrl}`;

        // Check for exact match first (legacy format or redirect)
        if (activeStreamProcesses.has(partialKey)) {
            streamKey = partialKey;
        } else {
            // Search for keys starting with the partial key
            for (const key of activeStreamProcesses.keys()) {
                if (key.startsWith(partialKey + '::')) {
                    streamKey = key;
                    break; // Stop at the first match
                }
            }
        }

        // If still not found, default to the partial key so the error message is consistent
        if (!streamKey) {
            streamKey = partialKey;
        }
    }

    const activeStreamInfo = activeStreamProcesses.get(streamKey);

    if (activeStreamInfo) {
        console.log(`[STREAM_STOP_API] Received request to stop stream for user ${req.session.userId}. Key: ${streamKey}`);

        // --- NEW: Smart Termination Logic ---
        // If there are other active references (e.g., another device), DO NOT kill the process.
        if (activeStreamInfo.references > 1) {
            console.log(`[STREAM_STOP_API] Stream ${streamKey} has ${activeStreamInfo.references} active references. NOT terminating process.`);
            // We still return success because from the client's perspective, *their* session is done.
            // The server just keeps the underlying process alive for the other client(s).
            return res.json({ success: true, message: 'Stream kept alive for other active clients.' });
        }
        // --- END NEW ---

        console.log(`[STREAM_STOP_API] No other references. Terminating process for key: ${streamKey}`);
        try {
            if (activeStreamInfo.historyId) {
                const endTime = new Date().toISOString();
                const duration = Math.round((new Date(endTime).getTime() - new Date(activeStreamInfo.startTime).getTime()) / 1000);
                db.run("UPDATE stream_history SET end_time = ?, duration_seconds = ?, status = 'stopped' WHERE id = ? AND status = 'playing'",
                    [endTime, duration, activeStreamInfo.historyId]);
            }
            activeStreamInfo.process.kill('SIGKILL');
            activeStreamProcesses.delete(streamKey);
            //-- ENHANCEMENT: Notify admins that a stream has ended.
            broadcastAdminUpdate();
            console.log(`[STREAM_STOP_API] Successfully terminated process for key: ${streamKey}`);
        } catch (e) {
            console.warn(`[STREAM_STOP_API] Could not kill process for key: ${streamKey}. It might have already exited. Error: ${e.message}`);
        }
        res.json({ success: true, message: `Stream process for ${streamKey} terminated.` });
    } else {
        console.log(`[STREAM_STOP_API] Received stop request for user ${req.session.userId}, but no active stream was found for key (or partial match): ${streamKey}`);
        res.json({ success: true, message: 'No active stream to stop.' });
    }
});

router.post('/api/activity/start-redirect', requireAuth, (req, res) => {
    const { streamUrl, channelId, channelName, channelLogo, mediaType: rawMediaType } = req.body;
    const userId = req.session.userId;
    const username = req.session.username;
    const clientIp = cleanClientIp(req.clientIp);
    const clientInfo = parseClientPlatform(req.headers['user-agent']);
    const startTime = new Date().toISOString();
    const mediaType = inferStreamMediaType({ mediaType: rawMediaType, channelId, channelName, streamUrl });

    db.run(
        `INSERT INTO stream_history (user_id, username, channel_id, channel_name, start_time, status, client_ip, channel_logo, stream_profile_name, media_type, client_info) VALUES (?, ?, ?, ?, ?, 'playing', ?, ?, ?, ?, ?)`,
        [userId, username, channelId, channelName, startTime, clientIp, channelLogo, 'Redirect', mediaType, clientInfo],
        function (err) {
            if (err) {
                console.error('[REDIRECT_LOG] Error logging redirect stream start:', err.message);
                return res.status(500).json({ error: 'Could not log stream start.' });
            }
            const historyId = this.lastID;
            console.log(`[REDIRECT_LOG] Logged redirect stream start for user ${username} with history ID: ${historyId}`);

            // --- NEW: Add to live tracking ---
            const streamKey = `${userId}::${historyId}`;
            activeRedirectStreams.set(streamKey, {
                streamKey,
                userId,
                username,
                channelId,
                channelName,
                channelLogo,
                streamProfileName: 'Redirect',
                startTime,
                lastHeartbeat: Date.now(),
                clientIp,
                clientInfo,
                mediaType,
                isTranscoded: false,
                historyId,
            });
            broadcastAdminUpdate(); // Notify admins
            // --- END NEW ---

            res.status(201).json({ success: true, historyId });
        }
    );
});

// NEW: Heartbeat endpoint for active redirect streams
router.post('/api/activity/heartbeat', requireAuth, (req, res) => {
    const { historyId } = req.body;
    if (!historyId) {
        return res.status(400).json({ error: 'History ID is required for heartbeat.' });
    }

    const streamKey = `${req.session.userId}::${historyId}`;
    const streamInfo = activeRedirectStreams.get(streamKey);
    if (streamInfo) {
        streamInfo.lastHeartbeat = Date.now();
        return res.json({ success: true, active: true });
    } else {
        return res.json({ success: true, active: false });
    }
});

router.post('/api/activity/stop-redirect', requireAuth, (req, res) => {
    const { historyId } = req.body;
    if (!historyId) {
        return res.status(400).json({ error: 'History ID is required.' });
    }

    // --- NEW: Remove from live tracking ---
    const streamKey = `${req.session.userId}::${historyId}`;
    if (activeRedirectStreams.has(streamKey)) {
        activeRedirectStreams.delete(streamKey);
        broadcastAdminUpdate(); // Notify admins
    }
    // --- END NEW ---

    const endTime = new Date().toISOString();
    const userId = req.session.userId;

    const updateHistoryWithRetry = (startTimeIso, attempt = 0) => {
        const duration = Math.round((new Date(endTime).getTime() - new Date(startTimeIso).getTime()) / 1000);
        db.run(
            "UPDATE stream_history SET end_time = ?, duration_seconds = ?, status = 'stopped' WHERE id = ? AND end_time IS NULL",
            [endTime, duration, historyId],
            (updateErr) => {
                if (updateErr) {
                    const retryDelays = [250, 600, 1200];
                    if (attempt < retryDelays.length) {
                        setTimeout(() => updateHistoryWithRetry(startTimeIso, attempt + 1), retryDelays[attempt]);
                        return;
                    }
                    console.warn(`[REDIRECT_LOG] Could not update stream_history after retries for history ID ${historyId}: ${updateErr.message}`);
                    return res.status(200).json({ success: true, warning: 'Stream stopped; history log deferred.' });
                }
                console.log(`[REDIRECT_LOG] Logged redirect stream end for history ID: ${historyId}`);
                res.json({ success: true });
            }
        );
    };

    db.get("SELECT start_time FROM stream_history WHERE id = ? AND user_id = ?", [historyId, userId], (err, row) => {
        if (err || !row) {
            // Even if history isn't found or SQLite is busy, respond successfully as activeRedirectStreams was already cleared.
            return res.status(200).json({ success: true, message: 'Stream stopped, history record not found.' });
        }
        updateHistoryWithRetry(row.start_time, 0);
    });
});

module.exports = router;
