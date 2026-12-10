// Routes: image proxy, channel logos and image caches.
'use strict';

const express = require('express');
const crypto = require('crypto');
const http = require('http');
const https = require('https');
const fs = require('fs');
const path = require('path');
const { IMAGE_CACHE_DIR, LOGOS_DIR } = require('../config');
const { db, dbAll, dbGet, dbRun } = require('../db');
const { LOGO_RETRY_COOLDOWN_MS, detectValidImageFormat, downloadAndValidateLogo, ensureChannelLogosSeededFromM3u, inFlightPosterDownloads, logoSyncState, recentFailedLogoChannels, rewriteLiveM3uLogosFromStore, syncChannelLogos } = require('../logos');
const { allowLocalOrAuth, requireAdmin, requireAuth } = require('../middleware/auth');
const { cachedLogoSettings, getSettings, saveSettings } = require('../settings');

const router = express.Router();

// --- Image Proxy Endpoint (for VOD posters) ---
// Proxies HTTP/HTTPS images to avoid mixed content warnings
// Now with validated server-side disk caching and in-flight request deduplication
router.get('/api/image-proxy', allowLocalOrAuth, async (req, res) => {
    const imageUrl = req.query.url;

    if (!imageUrl) {
        return res.status(400).send('Missing url parameter');
    }

    // Validate URL
    try {
        new URL(imageUrl);
    } catch (err) {
        return res.status(400).send('Invalid URL');
    }

    // Generate a cache filename based on the URL hash
    const urlHash = crypto.createHash('sha256').update(imageUrl).digest('hex');
    const cacheFilePath = path.join(IMAGE_CACHE_DIR, urlHash);
    const cacheMetaPath = path.join(IMAGE_CACHE_DIR, `${urlHash}.meta`);

    // Check if image exists in cache and is non-empty
    if (fs.existsSync(cacheFilePath) && fs.existsSync(cacheMetaPath)) {
        try {
            const stat = fs.statSync(cacheFilePath);
            if (stat.size >= 64) {
                const meta = JSON.parse(fs.readFileSync(cacheMetaPath, 'utf-8'));
                res.setHeader('Content-Type', meta.contentType || 'image/jpeg');
                res.setHeader('Cache-Control', 'public, max-age=2592000'); // 30 days for cached images
                res.setHeader('X-Cache', 'HIT');

                const fileStream = fs.createReadStream(cacheFilePath);
                fileStream.pipe(res);

                fileStream.on('error', (err) => {
                    console.error(`[IMAGE_PROXY] Error reading cached file:`, err.message);
                    try {
                        fs.unlinkSync(cacheFilePath);
                        fs.unlinkSync(cacheMetaPath);
                    } catch (e) { }
                    if (!res.headersSent) res.status(500).send('Cache read error');
                });

                return;
            } else {
                try {
                    fs.unlinkSync(cacheFilePath);
                    fs.unlinkSync(cacheMetaPath);
                } catch (e) { }
            }
        } catch (err) {
            console.error(`[IMAGE_PROXY] Error reading cache metadata:`, err.message);
        }
    }

    let downloadPromise = inFlightPosterDownloads.get(urlHash);
    if (!downloadPromise) {
        downloadPromise = new Promise((resolve, reject) => {
            const fetchImage = (url, redirectCount = 0) => {
                if (redirectCount > 5) {
                    return reject({ status: 400, message: 'Too many redirects' });
                }

                const protocol = url.startsWith('https') ? https : http;
                let parsedUrl;
                try {
                    parsedUrl = new URL(url);
                } catch (parseErr) {
                    return reject({ status: 400, message: 'Invalid image URL' });
                }

                const requestOptions = {
                    hostname: parsedUrl.hostname,
                    port: parsedUrl.port || (protocol === https ? 443 : 80),
                    path: parsedUrl.pathname + parsedUrl.search,
                    headers: {
                        'User-Agent': 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36',
                        'Accept': 'image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8',
                        'Accept-Language': 'en-US,en;q=0.9',
                        'Referer': parsedUrl.origin + '/'
                    }
                };

                const imageReq = protocol.get(requestOptions, (imageRes) => {
                    if ([301, 302, 303, 307, 308].includes(imageRes.statusCode) && imageRes.headers.location) {
                        imageRes.resume();
                        const redirectUrl = imageRes.headers.location.startsWith('http')
                            ? imageRes.headers.location
                            : new URL(imageRes.headers.location, url).href;
                        return fetchImage(redirectUrl, redirectCount + 1);
                    }

                    if (imageRes.statusCode !== 200) {
                        imageRes.resume();
                        return reject({ status: imageRes.statusCode || 404, message: 'Upstream image not found' });
                    }

                    const chunks = [];
                    let totalBytes = 0;
                    const MAX_IMAGE_BYTES = 15 * 1024 * 1024; // 15 MB cap
                    let aborted = false;

                    imageRes.on('data', (chunk) => {
                        totalBytes += chunk.length;
                        if (totalBytes > MAX_IMAGE_BYTES) {
                            aborted = true;
                            imageReq.destroy();
                            return reject({ status: 413, message: 'Image too large' });
                        }
                        chunks.push(chunk);
                    });

                    imageRes.on('end', () => {
                        if (aborted) return;
                        if (!imageRes.complete) {
                            return reject({ status: 502, message: 'Incomplete upstream image' });
                        }

                        const buffer = Buffer.concat(chunks);
                        const format = detectValidImageFormat(buffer, imageRes.headers['content-type']);
                        if (!format.valid) {
                            return reject({ status: 400, message: 'Invalid image payload' });
                        }

                        try {
                            if (!fs.existsSync(IMAGE_CACHE_DIR)) {
                                fs.mkdirSync(IMAGE_CACHE_DIR, { recursive: true });
                            }
                            const tmpPath = `${cacheFilePath}.tmp.${process.pid}.${Date.now()}`;
                            fs.writeFileSync(tmpPath, buffer);
                            fs.renameSync(tmpPath, cacheFilePath);
                            fs.writeFileSync(cacheMetaPath, JSON.stringify({
                                url: imageUrl,
                                contentType: format.mime,
                                cachedAt: new Date().toISOString()
                            }, null, 2));
                        } catch (err) {
                            console.error(`[IMAGE_PROXY] Failed to write image cache:`, err.message);
                        }

                        resolve({ buffer, mime: format.mime });
                    });

                    imageRes.on('error', (err) => {
                        reject({ status: 500, message: 'Error reading image stream' });
                    });
                });

                imageReq.setTimeout(15000, () => {
                    imageReq.destroy(new Error('Image fetch timeout'));
                });

                imageReq.on('error', (err) => {
                    reject({ status: 500, message: 'Failed to fetch image' });
                });
            };

            fetchImage(imageUrl);
        }).finally(() => {
            inFlightPosterDownloads.delete(urlHash);
        });

        inFlightPosterDownloads.set(urlHash, downloadPromise);
    }

    try {
        const result = await downloadPromise;
        if (!res.headersSent) {
            res.setHeader('Content-Type', result.mime);
            res.setHeader('Cache-Control', 'public, max-age=2592000');
            res.setHeader('X-Cache', 'MISS');
            res.send(result.buffer);
        }
    } catch (errObj) {
        if (!res.headersSent) {
            res.status(errObj?.status || 500).send(errObj?.message || 'Failed to fetch image');
        }
    }
});

// --- Smart Channel Logo Store & Image Cache Management Endpoints ---

/**
 * GET /api/logos/channel/:channelId
 * Serves the internally stored logo for a channel (locked once stored until manual sync).
 * If a channel currently has no stored logo on disk ("?"), attempts an on-demand download with a 60s failure cooldown
 * so visible Guide channels load immediately and broken logos auto-heal when scrolling later once upstream fixes them.
 */
router.get('/api/logos/channel/:channelId', allowLocalOrAuth, async (req, res) => {
    const channelKey = req.params.channelId;
    if (!channelKey) {
        return res.status(400).send('Missing channelId');
    }

    try {
        const storeInternally = cachedLogoSettings.storeLogosInternally !== false;
        const smartMatching = cachedLogoSettings.smartLogoMatching !== false;

        const row = await dbGet(
            db,
            `SELECT channel_key, channel_id, tvg_id, normalized_name, file_name, content_type, match_type, source_url, epg_icon_url
             FROM channel_logos WHERE channel_key = ? OR channel_id = ? LIMIT 1`,
            [channelKey, channelKey]
        );

        if (!storeInternally) {
            const upstreamUrl = row ? (row.source_url || row.epg_icon_url) : '';
            if (upstreamUrl && upstreamUrl.startsWith('http')) {
                return res.redirect(302, upstreamUrl);
            }
            res.setHeader('Cache-Control', 'no-store');
            return res.status(404).send('Internal logo store disabled and no upstream URL found');
        }

        // 1. If a valid logo file is already stored on disk, serve it immediately (locked until manual update)
        if (row && row.file_name && (smartMatching || row.match_type !== 'smart')) {
            const fullPath = path.join(LOGOS_DIR, row.file_name);
            if (fs.existsSync(fullPath)) {
                try {
                    const stat = fs.statSync(fullPath);
                    if (stat.size >= 64) {
                        res.setHeader('Content-Type', row.content_type || 'image/png');
                        res.setHeader('Cache-Control', 'public, max-age=604800'); // 7 days (versioned by ?v=hash)
                        res.setHeader('X-Logo-Match', row.match_type || 'direct');
                        fs.createReadStream(fullPath).pipe(res);
                        return;
                    }
                } catch (e) { }
            }
        }

        // 2. No stored logo on disk yet ("?"): attempt lazy on-demand fetch if not in 60s failure cooldown
        if (row) {
            const lastFailedAt = recentFailedLogoChannels.get(channelKey) || (row.channel_key ? recentFailedLogoChannels.get(row.channel_key) : 0) || 0;
            if (!lastFailedAt || (Date.now() - lastFailedAt) >= LOGO_RETRY_COOLDOWN_MS) {
                const candidateUrls = [];
                if (row.source_url && row.source_url.startsWith('http')) {
                    candidateUrls.push({ url: row.source_url, matchType: 'direct' });
                }
                if (smartMatching && row.epg_icon_url && row.epg_icon_url.startsWith('http') && row.epg_icon_url !== row.source_url) {
                    candidateUrls.push({ url: row.epg_icon_url, matchType: 'epg' });
                }

                for (const candidate of candidateUrls) {
                    const dl = await downloadAndValidateLogo(candidate.url, 10000);
                    const dlPath = (dl && dl.success && dl.fileName) ? path.join(LOGOS_DIR, dl.fileName) : null;
                    if (dlPath && fs.existsSync(dlPath)) {
                        try {
                            await dbRun(
                                db,
                                `UPDATE channel_logos SET file_name = ?, content_type = ?, content_hash = ?, file_size = ?, match_type = ?, updated_at = CURRENT_TIMESTAMP WHERE channel_key = ?`,
                                [dl.fileName, dl.contentType, dl.contentHash, dl.fileSize, candidate.matchType, row.channel_key]
                            );
                            if (smartMatching && (row.tvg_id || row.normalized_name)) {
                                await dbRun(
                                    db,
                                    `UPDATE channel_logos SET file_name = ?, content_type = ?, content_hash = ?, file_size = ?, match_type = 'smart', updated_at = CURRENT_TIMESTAMP
                                     WHERE (file_name IS NULL OR file_name = '')
                                       AND ((? != '' AND tvg_id = ?) OR (? != '' AND normalized_name = ?))`,
                                    [dl.fileName, dl.contentType, dl.contentHash, dl.fileSize, row.tvg_id || '', row.tvg_id || '', row.normalized_name || '', row.normalized_name || '']
                                );
                            }
                        } catch (dbErr) {
                            console.warn(`[LOGO_STORE] On-demand DB update warning for ${row.channel_key}:`, dbErr.message);
                        }

                        recentFailedLogoChannels.delete(channelKey);
                        if (row.channel_key) recentFailedLogoChannels.delete(row.channel_key);

                        res.setHeader('Content-Type', dl.contentType || 'image/png');
                        res.setHeader('Cache-Control', 'public, max-age=604800');
                        res.setHeader('X-Logo-Match', candidate.matchType);
                        fs.createReadStream(dlPath).pipe(res);
                        return;
                    }
                }

                // Record cooldown so virtual scrolling does not hammer dead upstream URLs
                const failTs = Date.now();
                recentFailedLogoChannels.set(channelKey, failTs);
                if (row.channel_key) recentFailedLogoChannels.set(row.channel_key, failTs);
            }
        }

        res.setHeader('Cache-Control', 'no-store');
        return res.status(404).send('Logo not available');
    } catch (err) {
        console.error(`[LOGO_STORE] Error serving logo for ${channelKey}:`, err.message);
        if (!res.headersSent) res.status(500).send('Internal server error');
    }
});

/**
 * GET /api/logos/stats
 * Returns storage and matching metrics for both Stored Channel Logos and Cached VOD Posters.
 */
router.get('/api/logos/stats', requireAuth, requireAdmin, async (req, res) => {
    try {
        await ensureChannelLogosSeededFromM3u();
        const smartMatching = cachedLogoSettings.smartLogoMatching !== false;

        // 1. Channel Logo disk files
        let logoFileCount = 0;
        let logoTotalSize = 0;
        const existingLogoFiles = new Set();
        if (fs.existsSync(LOGOS_DIR)) {
            const files = fs.readdirSync(LOGOS_DIR);
            for (const f of files) {
                if (f.includes('.tmp')) continue;
                try {
                    const st = fs.statSync(path.join(LOGOS_DIR, f));
                    if (st.isFile()) {
                        logoFileCount++;
                        logoTotalSize += st.size;
                        existingLogoFiles.add(f);
                    }
                } catch (e) { }
            }
        }

        // 2. Channel Logo DB rows
        const rows = await dbAll(db, `SELECT file_name, match_type FROM channel_logos`);
        const totalChannels = rows.length;
        let storedChannels = 0;
        let directMatches = 0;
        let smartMatches = 0;

        for (const r of rows) {
            if (r.file_name && existingLogoFiles.has(r.file_name)) {
                if (r.match_type === 'smart') {
                    if (smartMatching) {
                        storedChannels++;
                        smartMatches++;
                    }
                } else {
                    storedChannels++;
                    directMatches++;
                }
            }
        }

        // 3. VOD Poster Cache disk files
        let posterFileCount = 0;
        let posterTotalSize = 0;
        if (fs.existsSync(IMAGE_CACHE_DIR)) {
            const files = fs.readdirSync(IMAGE_CACHE_DIR);
            for (const f of files) {
                if (f.includes('.tmp')) continue;
                try {
                    const st = fs.statSync(path.join(IMAGE_CACHE_DIR, f));
                    if (st.isFile()) {
                        posterTotalSize += st.size;
                        if (!f.endsWith('.meta')) {
                            posterFileCount++;
                        }
                    }
                } catch (e) { }
            }
        }

        res.json({
            logos: {
                fileCount: logoFileCount,
                totalSize: logoTotalSize,
                totalChannels,
                storedChannels,
                directMatches,
                smartMatches,
                missingLogos: Math.max(0, totalChannels - storedChannels),
                syncState: logoSyncState
            },
            posters: {
                fileCount: posterFileCount,
                totalSize: posterTotalSize
            }
        });
    } catch (error) {
        console.error('[LOGO_STORE] Error getting logo & poster cache stats:', error.message);
        res.status(500).json({ error: 'Failed to retrieve logo & poster cache statistics.' });
    }
});

/**
 * POST /api/logos/sync
 * Manually triggers a full verification & update check of all channel logos against upstream sources.
 */
router.post('/api/logos/sync', requireAuth, requireAdmin, async (req, res) => {
    try {
        if (logoSyncState.inProgress) {
            return res.json({
                success: true,
                alreadyRunning: true,
                runningInBackground: true,
                syncState: logoSyncState
            });
        }

        await ensureChannelLogosSeededFromM3u();
        const syncPromise = syncChannelLogos({ forceVerify: true, req });

        const raceResult = await Promise.race([
            syncPromise.then(r => ({ finished: true, result: r })),
            new Promise(resolve => setTimeout(() => resolve({ finished: false }), 3500))
        ]);

        if (raceResult.finished) {
            return res.json({
                success: true,
                completed: true,
                result: raceResult.result,
                syncState: logoSyncState
            });
        } else {
            return res.json({
                success: true,
                runningInBackground: true,
                syncState: logoSyncState
            });
        }
    } catch (error) {
        console.error('[LOGO_STORE] Error triggering manual logo sync:', error.message);
        res.status(500).json({ error: 'Failed to start channel logo sync.' });
    }
});

/**
 * DELETE /api/logos/cache
 * Wipes all stored channel logo files in /data/logos and resets stored file bindings in channel_logos
 * (while preserving upstream/EPG URLs). Does not auto-trigger a background download so behavior is
 * consistent with Clear VOD Poster Cache; admins can click "Check & Update Logos Now" when ready.
 */
router.delete('/api/logos/cache', requireAuth, requireAdmin, async (req, res) => {
    try {
        if (logoSyncState.inProgress) {
            logoSyncState.cancelRequested = true;
            await new Promise(resolve => setTimeout(resolve, 450));
        }
        recentFailedLogoChannels.clear();

        let deletedFiles = 0;
        if (fs.existsSync(LOGOS_DIR)) {
            const files = fs.readdirSync(LOGOS_DIR);
            for (const f of files) {
                try {
                    fs.unlinkSync(path.join(LOGOS_DIR, f));
                    if (!f.includes('.tmp')) deletedFiles++;
                } catch (e) {
                    console.error(`[LOGO_STORE] Failed to delete logo file ${f}:`, e.message);
                }
            }
        }

        // Reset sync status badge state so UI reflects the clean reset
        logoSyncState.inProgress = false;
        logoSyncState.cancelRequested = false;
        logoSyncState.processed = 0;
        logoSyncState.total = 0;
        logoSyncState.updated = 0;
        logoSyncState.matched = 0;
        logoSyncState.keptSafe = 0;
        logoSyncState.failed = 0;
        logoSyncState.lastCompletedAt = null;

        await ensureChannelLogosSeededFromM3u();
        await dbRun(
            db,
            `UPDATE channel_logos SET file_name = NULL, content_type = NULL, content_hash = NULL, file_size = 0, match_type = NULL, updated_at = CURRENT_TIMESTAMP`
        );

        const settings = getSettings();
        settings.logoCacheClearedAt = Date.now();
        settings.sourcesLastUpdated = new Date().toISOString();
        saveSettings(settings);

        await rewriteLiveM3uLogosFromStore();

        console.log(`[LOGO_STORE] Admin ${req.session.username} cleared ${deletedFiles} stored channel logo files.`);
        res.json({
            success: true,
            deletedFiles,
            message: `Cleared ${deletedFiles} stored channel logo files.`
        });
    } catch (error) {
        console.error('[LOGO_STORE] Error clearing channel logo cache:', error.message);
        res.status(500).json({ error: 'Failed to clear channel logo cache.' });
    }
});

/**
 * DELETE /api/image-cache
 * Wipes all cached VOD poster files in /data/image_cache and records posterCacheClearedAt to bust browser cache.
 */
router.delete('/api/image-cache', requireAuth, requireAdmin, (req, res) => {
    try {
        let deletedFiles = 0;
        if (fs.existsSync(IMAGE_CACHE_DIR)) {
            const files = fs.readdirSync(IMAGE_CACHE_DIR);
            for (const f of files) {
                try {
                    fs.unlinkSync(path.join(IMAGE_CACHE_DIR, f));
                    if (!f.endsWith('.meta') && !f.includes('.tmp')) {
                        deletedFiles++;
                    }
                } catch (e) {
                    console.error(`[IMAGE_PROXY] Failed to delete cached poster file ${f}:`, e.message);
                }
            }
        }

        const posterCacheClearedAt = Date.now();
        const settings = getSettings();
        settings.posterCacheClearedAt = posterCacheClearedAt;
        saveSettings(settings);

        console.log(`[IMAGE_PROXY] Admin ${req.session.username} cleared ${deletedFiles} cached VOD posters.`);
        res.json({
            success: true,
            deletedFiles,
            posterCacheClearedAt,
            message: `Cleared ${deletedFiles} cached VOD poster images.`
        });
    } catch (error) {
        console.error('[IMAGE_PROXY] Error clearing VOD poster cache:', error.message);
        res.status(500).json({ error: 'Failed to clear VOD poster cache.' });
    }
});

module.exports = router;
