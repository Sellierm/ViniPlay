// Channel logo store: download, validation, matching and sync.
'use strict';

const crypto = require('crypto');
const http = require('http');
const https = require('https');
const fs = require('fs');
const path = require('path');
const xmlJS = require('xml-js');
const { LIVE_CHANNELS_M3U_PATH, LOGOS_DIR, RAW_CACHE_DIR, SOURCES_DIR } = require('./config');
const { db, dbAll, dbReady, dbRun } = require('./db');
const { broadcastSseToAll } = require('./events');
const { cachedLogoSettings, getSettings, saveSettings } = require('./settings');
const { fetchUrlContent } = require('./utils');

// --- SMART CHANNEL LOGO STORE ENGINE ---
const inFlightLogoDownloads = new Map();
const recentFailedLogoChannels = new Map(); // channelKey -> timestampMs
const LOGO_RETRY_COOLDOWN_MS = 20 * 1000;   // 20s server cooldown (shorter than client 60s retry window so client retries are never blocked)
const inFlightPosterDownloads = new Map();

const logoHttpAgent = new http.Agent({ keepAlive: true, maxSockets: 4 });
const logoHttpsAgent = new https.Agent({ keepAlive: true, maxSockets: 4 });
const MAX_CONCURRENT_LOGO_FETCHES = 3;
let activeLogoFetches = 0;
const logoFetchWaitQueue = [];

function acquireLogoFetchSlot() {
    if (activeLogoFetches < MAX_CONCURRENT_LOGO_FETCHES) {
        activeLogoFetches++;
        return Promise.resolve();
    }
    return new Promise((resolve) => {
        logoFetchWaitQueue.push(resolve);
    });
}

function releaseLogoFetchSlot() {
    setTimeout(() => {
        if (logoFetchWaitQueue.length > 0) {
            const nextResolve = logoFetchWaitQueue.shift();
            nextResolve();
        } else {
            activeLogoFetches = Math.max(0, activeLogoFetches - 1);
        }
    }, 60);
}

const logoSyncState = {
    inProgress: false,
    cancelRequested: false,
    processed: 0,
    total: 0,
    updated: 0,
    matched: 0,
    keptSafe: 0,
    failed: 0,
    lastCompletedAt: null
};

/**
 * Normalizes a channel name for smart logo matching across sources and quality variants.
 * Strips country/category prefixes (e.g., "4K-IT - ", "IT | ") and quality/feed suffixes
 * (e.g., "FHD", "HD", "4K", "HEVC", "(Backup)") while preserving channel numbers and "+1"/"+24".
 */
function normalizeChannelNameForLogo(name) {
    if (!name || typeof name !== 'string') return '';
    let s = name
        .normalize('NFD')
        .replace(/[\u0300-\u036f]/g, '')
        .toLowerCase()
        .trim();

    // 1. Strip leading channel number prefixes like "[101] ", "101 - ", "101. "
    s = s.replace(/^(?:\[\s*\d+\s*\]|\(\s*\d+\s*\)|\d{1,4}\s*[-.:|])\s*/, '');

    // 2. Strip leading bracketed tags like "[IT] ", "(VIP) ", "[4K-IT] "
    s = s.replace(/^(?:(?:\[[^\]]+\]|\([^)]+\))\s*)+/, '');

    // 3. Strip country/quality prefixes before "|", ":", or " - " (e.g. "4K-IT - ", "IT | ", "UK: ")
    s = s.replace(/^(?:(?:4k|uhd|fhd|hd|sd|raw|hevc|vip|[a-z]{2,3})(?:[-_/\s](?:4k|uhd|fhd|hd|sd|raw|hevc|vip|[a-z]{2,3}))*\s*(?:\||:|\s-\s)\s*)+/i, '');

    // 4. Preserve time-shift markers inside parentheses/brackets like "(+1)" or "[+24]" before stripping tags
    s = s.replace(/\(\s*(\+\d+)\s*\)/g, ' $1 ').replace(/\[\s*(\+\d+)\s*\]/g, ' $1 ');

    // 5. Strip remaining bracketed/parenthesized metadata like "[FHD]", "(Backup)", "(1080p)"
    s = s.replace(/\[[^\]]*\]/g, ' ').replace(/\([^)]*\)/g, ' ');

    // 6. Strip standalone quality/codec/feed tokens
    s = s.replace(/\b(?:uhd|4k|fhd|fullhd|full\s*hd|hd|sd|hevc|h265|h\.265|h264|h\.264|raw|50fps|60fps|1080p|1080i|720p|2160p|backup|bk|bkp|alt|feed|low|lq|hq|vip|hdr|sdr|dvb|sat)\b/gi, ' ');

    // 7. Strip trailing country code suffix like " - IT", " | IT"
    s = s.replace(/\s+(?:[-|]\s*)?(?:it|ita|uk|us|usa|de|fr|es|pt|nl)$/i, '');

    // 8. Collapse to alphanumeric + '+'
    const cleaned = s.replace(/[^a-z0-9+]/g, '');
    if (cleaned.length >= 2) return cleaned;

    return name.toLowerCase().replace(/[^a-z0-9+]/g, '');
}

/**
 * Validates that a downloaded buffer is a genuine, non-corrupted image via magic bytes / SVG inspection.
 */
function detectValidImageFormat(buffer, contentTypeHeader = '') {
    if (!Buffer.isBuffer(buffer) || buffer.length < 64) {
        return { valid: false, reason: 'Payload too small or empty' };
    }

    // PNG: 89 50 4E 47 0D 0A 1A 0A
    if (buffer[0] === 0x89 && buffer[1] === 0x50 && buffer[2] === 0x4E && buffer[3] === 0x47) {
        return { valid: true, mime: 'image/png', ext: '.png' };
    }
    // JPEG: FF D8 FF
    if (buffer[0] === 0xFF && buffer[1] === 0xD8 && buffer[2] === 0xFF) {
        return { valid: true, mime: 'image/jpeg', ext: '.jpg' };
    }
    // GIF: GIF87a / GIF89a
    if (buffer[0] === 0x47 && buffer[1] === 0x49 && buffer[2] === 0x46 && buffer[3] === 0x38) {
        return { valid: true, mime: 'image/gif', ext: '.gif' };
    }
    // WEBP: RIFF....WEBP
    if (buffer.slice(0, 4).toString('ascii') === 'RIFF' && buffer.slice(8, 12).toString('ascii') === 'WEBP') {
        return { valid: true, mime: 'image/webp', ext: '.webp' };
    }
    // BMP: BM
    if (buffer[0] === 0x42 && buffer[1] === 0x4D && buffer.length > 100) {
        return { valid: true, mime: 'image/bmp', ext: '.bmp' };
    }
    // ICO: 00 00 01 00 or 00 00 02 00
    if (buffer[0] === 0x00 && buffer[1] === 0x00 && (buffer[2] === 0x01 || buffer[2] === 0x02) && buffer[3] === 0x00) {
        return { valid: true, mime: 'image/x-icon', ext: '.ico' };
    }
    // AVIF: ....ftypavif / ....ftypavis
    if (buffer.length > 12 && buffer.slice(4, 8).toString('ascii') === 'ftyp') {
        const brand = buffer.slice(8, 12).toString('ascii');
        if (['avif', 'avis', 'mif1'].includes(brand)) {
            return { valid: true, mime: 'image/avif', ext: '.avif' };
        }
    }
    // SVG: Check text header (up to 4KB to allow XML/Illustrator metadata blocks)
    const headStr = buffer.slice(0, Math.min(buffer.length, 4096)).toString('utf8').trim().toLowerCase();
    if (headStr.includes('<svg') && !headStr.includes('<!doctype html') && !headStr.includes('<html')) {
        return { valid: true, mime: 'image/svg+xml', ext: '.svg' };
    }

    return { valid: false, reason: `Unrecognized image magic bytes (Content-Type: ${contentTypeHeader || 'none'})` };
}

/**
 * Performs a single HTTP/HTTPS fetch and validation attempt for a logo URL.
 */
function fetchLogoOnce(rawUrl, timeoutMs = 12000) {
    return new Promise((resolve) => {
        const MAX_LOGO_BYTES = 8 * 1024 * 1024; // 8MB safety cap

        const fetchWithRedirect = (url, redirectCount = 0) => {
            if (redirectCount > 5) {
                return resolve({ success: false, error: 'Too many redirects', retryable: false });
            }

            let parsedUrl;
            try {
                parsedUrl = new URL(url);
            } catch (e) {
                return resolve({ success: false, error: 'Malformed URL', retryable: false });
            }

            const isHttps = parsedUrl.protocol === 'https:';
            const protocol = isHttps ? https : http;
            const reqOptions = {
                hostname: parsedUrl.hostname,
                port: parsedUrl.port || (isHttps ? 443 : 80),
                path: parsedUrl.pathname + parsedUrl.search,
                agent: isHttps ? logoHttpsAgent : logoHttpAgent,
                headers: {
                    'User-Agent': 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/122.0.0.0 Safari/537.36',
                    'Accept': 'image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8',
                    'Accept-Language': 'en-US,en;q=0.9'
                }
            };

            const req = protocol.get(reqOptions, (res) => {
                if ([301, 302, 303, 307, 308].includes(res.statusCode) && res.headers.location) {
                    res.resume();
                    let nextUrl;
                    try {
                        nextUrl = res.headers.location.startsWith('http')
                            ? res.headers.location
                            : new URL(res.headers.location, url).href;
                    } catch (e) {
                        return resolve({ success: false, error: 'Invalid redirect URL', retryable: false });
                    }
                    return fetchWithRedirect(nextUrl, redirectCount + 1);
                }

                if (res.statusCode !== 200) {
                    res.resume();
                    const isRetryableHttp = res.statusCode === 429 || res.statusCode === 408 || res.statusCode >= 500;
                    return resolve({ success: false, error: `HTTP ${res.statusCode}`, retryable: isRetryableHttp });
                }

                const chunks = [];
                let totalBytes = 0;
                let aborted = false;

                res.on('data', (chunk) => {
                    totalBytes += chunk.length;
                    if (totalBytes > MAX_LOGO_BYTES) {
                        aborted = true;
                        req.destroy();
                        return resolve({ success: false, error: 'Logo exceeds maximum size limit', retryable: false });
                    }
                    chunks.push(chunk);
                });

                res.on('end', () => {
                    if (aborted) return;
                    if (!res.complete) {
                        return resolve({ success: false, error: 'Incomplete HTTP response stream', retryable: true });
                    }
                    const buffer = Buffer.concat(chunks);
                    const format = detectValidImageFormat(buffer, res.headers['content-type']);
                    if (!format.valid) {
                        return resolve({ success: false, error: format.reason, retryable: false });
                    }

                    const contentHash = crypto.createHash('sha256').update(buffer).digest('hex');
                    const fileName = `${contentHash}${format.ext}`;
                    const filePath = path.join(LOGOS_DIR, fileName);

                    try {
                        if (!fs.existsSync(LOGOS_DIR)) {
                            fs.mkdirSync(LOGOS_DIR, { recursive: true });
                        }
                        if (!fs.existsSync(filePath)) {
                            const tmpPath = `${filePath}.tmp.${process.pid}.${Date.now()}.${Math.random().toString(36).slice(2, 6)}`;
                            fs.writeFileSync(tmpPath, buffer);
                            fs.renameSync(tmpPath, filePath);
                        }
                        return resolve({
                            success: true,
                            fileName,
                            contentType: format.mime,
                            contentHash,
                            fileSize: buffer.length
                        });
                    } catch (writeErr) {
                        return resolve({ success: false, error: `Disk write error: ${writeErr.message}`, retryable: false });
                    }
                });

                res.on('error', (err) => {
                    if (!aborted) resolve({ success: false, error: err.message, retryable: true });
                });
            });

            req.setTimeout(timeoutMs, () => {
                req.destroy(new Error('Logo request timed out'));
            });

            req.on('error', (err) => {
                resolve({ success: false, error: err.message, retryable: true });
            });
        };

        fetchWithRedirect(rawUrl);
    });
}

/**
 * Downloads, validates, and atomically stores a channel logo by its SHA-256 content hash.
 * Deduplicates concurrent requests to the same upstream URL, throttles concurrency via a shared queue
 * so Guide scroll bursts or background syncs never overwhelm upstream servers (like Dispatcharr),
 * and retries transient network/5xx/429 errors with backoff.
 */
function downloadAndValidateLogo(rawUrl, timeoutMs = 12000) {
    if (!rawUrl || typeof rawUrl !== 'string' || !rawUrl.startsWith('http')) {
        return Promise.resolve({ success: false, error: 'Invalid URL' });
    }
    if (inFlightLogoDownloads.has(rawUrl)) {
        return inFlightLogoDownloads.get(rawUrl);
    }

    const downloadPromise = (async () => {
        const MAX_RETRIES = 2;
        let lastResult = { success: false, error: 'Unknown error' };

        for (let attempt = 0; attempt <= MAX_RETRIES; attempt++) {
            if (attempt > 0) {
                await new Promise(r => setTimeout(r, attempt * 450));
            }
            await acquireLogoFetchSlot();
            try {
                lastResult = await fetchLogoOnce(rawUrl, timeoutMs);
            } finally {
                releaseLogoFetchSlot();
            }
            if (lastResult.success || !lastResult.retryable) {
                break;
            }
        }
        return lastResult;
    })().finally(() => {
        inFlightLogoDownloads.delete(rawUrl);
    });

    inFlightLogoDownloads.set(rawUrl, downloadPromise);
    return downloadPromise;
}

/**
 * Matches channels missing a stored logo with other channels sharing the same tvg_id or normalized_name.
 */
async function applySmartLogoMatchesInDb() {
    if (cachedLogoSettings.smartLogoMatching === false) {
        await dbRun(db, `UPDATE channel_logos SET file_name = NULL, content_type = NULL, content_hash = NULL, file_size = 0, match_type = NULL WHERE match_type = 'smart'`);
        return 0;
    }

    const rows = await dbAll(db, `SELECT * FROM channel_logos`);
    const byTvgId = new Map();
    const byNormName = new Map();

    // Build lookup tables from verified direct/epg logos that exist on disk
    for (const row of rows) {
        if (row.file_name && row.match_type !== 'smart') {
            const fullPath = path.join(LOGOS_DIR, row.file_name);
            if (fs.existsSync(fullPath)) {
                if (row.tvg_id && !row.tvg_id.startsWith('no-tvg-id-') && !byTvgId.has(row.tvg_id)) {
                    byTvgId.set(row.tvg_id, row);
                }
                if (row.normalized_name && row.normalized_name.length >= 2 && !byNormName.has(row.normalized_name)) {
                    byNormName.set(row.normalized_name, row);
                }
            }
        }
    }

    const updatesToApply = [];
    for (const row of rows) {
        const hasValidFile = row.file_name && fs.existsSync(path.join(LOGOS_DIR, row.file_name));
        if (hasValidFile) continue;

        let donor = null;
        if (row.tvg_id && !row.tvg_id.startsWith('no-tvg-id-')) {
            donor = byTvgId.get(row.tvg_id);
        }
        if (!donor && row.normalized_name && row.normalized_name.length >= 2) {
            donor = byNormName.get(row.normalized_name);
        }

        if (donor) {
            updatesToApply.push({
                fileName: donor.file_name,
                contentType: donor.content_type,
                contentHash: donor.content_hash,
                fileSize: donor.file_size,
                channelKey: row.channel_key
            });
        }
    }

    if (updatesToApply.length > 0) {
        let inTx = false;
        let stmt = null;
        try {
            await dbRun(db, "BEGIN TRANSACTION");
            inTx = true;
            stmt = db.prepare(`UPDATE channel_logos SET file_name = ?, content_type = ?, content_hash = ?, file_size = ?, match_type = 'smart', updated_at = CURRENT_TIMESTAMP WHERE channel_key = ?`);
            for (const u of updatesToApply) {
                await new Promise((resolve, reject) => {
                    stmt.run(u.fileName, u.contentType, u.contentHash, u.fileSize, u.channelKey, (err) => err ? reject(err) : resolve());
                });
            }
            await new Promise(resolve => stmt.finalize(resolve));
            stmt = null;
            await dbRun(db, "COMMIT");
            inTx = false;
        } catch (err) {
            if (stmt) await new Promise(resolve => stmt.finalize(resolve));
            if (inTx) {
                try { await dbRun(db, "ROLLBACK"); } catch (e) { }
            }
            console.error('[LOGO_STORE] Error applying smart logo matches:', err.message);
        }
    }

    return updatesToApply.length;
}

/**
 * Rewrites tvg-logo attributes in LIVE_CHANNELS_M3U_PATH based on current settings and stored logos.
 */
async function rewriteLiveM3uLogosFromStore(inputM3uContent = null) {
    try {
        const m3uRaw = inputM3uContent !== null
            ? inputM3uContent
            : (fs.existsSync(LIVE_CHANNELS_M3U_PATH) ? fs.readFileSync(LIVE_CHANNELS_M3U_PATH, 'utf-8') : '');
        if (!m3uRaw) return '';

        const settings = getSettings();
        const storeInternally = cachedLogoSettings.storeLogosInternally !== false;
        const smartMatching = cachedLogoSettings.smartLogoMatching !== false;
        const fallbackVTag = settings.logoCacheClearedAt ? String(settings.logoCacheClearedAt).slice(-8) : '1';

        const rows = await dbAll(db, `SELECT * FROM channel_logos`);
        const logoMap = new Map();
        const normAvailable = new Set();
        const tvgAvailable = new Set();

        for (const r of rows) {
            logoMap.set(r.channel_key, r);
            if (r.file_name && (smartMatching || r.match_type !== 'smart') && fs.existsSync(path.join(LOGOS_DIR, r.file_name))) {
                if (r.normalized_name && r.normalized_name.length >= 2) normAvailable.add(r.normalized_name);
                if (r.tvg_id && !r.tvg_id.startsWith('no-tvg-id-')) tvgAvailable.add(r.tvg_id);
            }
        }

        const lines = m3uRaw.split('\n');
        const outLines = [];

        for (let i = 0; i < lines.length; i++) {
            let line = lines[i];
            if (line.startsWith('#EXTINF:')) {
                const idMatch = line.match(/tvg-id="([^"]*)"/);
                const channelKey = idMatch ? idMatch[1] : '';
                const origMatch = line.match(/vini-orig-logo="([^"]*)"/);
                const logoMatch = line.match(/tvg-logo="([^"]*)"/);
                const currentLogoVal = logoMatch ? logoMatch[1] : '';

                const row = logoMap.get(channelKey);
                const rawFromM3u = origMatch
                    ? origMatch[1]
                    : (!currentLogoVal.startsWith('/api/logos/') ? currentLogoVal : '');

                // Prefer latest non-empty source_url from channel_logos, falling back to M3U's vini-orig-logo
                const origLogo = (row && row.source_url) ? row.source_url : rawFromM3u;
                const safeOrig = (origLogo || '').replace(/"/g, '');

                // Keep vini-orig-logo synchronized with the latest upstream source_url
                if (origMatch) {
                    line = line.replace(/vini-orig-logo="[^"]*"/, `vini-orig-logo="${safeOrig}"`);
                } else {
                    const idAttr = `tvg-id="${channelKey}"`;
                    const idx = line.indexOf(idAttr);
                    if (idx !== -1) {
                        const insertPos = idx + idAttr.length;
                        line = line.slice(0, insertPos) + ` vini-orig-logo="${safeOrig}"` + line.slice(insertPos);
                    }
                }

                let targetLogo = '';

                if (!storeInternally) {
                    targetLogo = origLogo || row?.source_url || row?.epg_icon_url || '';
                } else {
                    const hasStoredFile = row && row.file_name && (smartMatching || row.match_type !== 'smart') && fs.existsSync(path.join(LOGOS_DIR, row.file_name));
                    const hasCandidateUrl = Boolean(origLogo || row?.source_url || row?.epg_icon_url);
                    const hasSmartDonor = smartMatching && row && (
                        (row.tvg_id && tvgAvailable.has(row.tvg_id)) ||
                        (row.normalized_name && normAvailable.has(row.normalized_name))
                    );

                    if (hasStoredFile || hasCandidateUrl || hasSmartDonor) {
                        const vTag = (hasStoredFile && row.content_hash) ? row.content_hash.substring(0, 10) : fallbackVTag;
                        targetLogo = `/api/logos/channel/${encodeURIComponent(channelKey)}?v=${vTag}`;
                    }
                }

                if (/tvg-logo="[^"]*"/.test(line)) {
                    line = line.replace(/tvg-logo="[^"]*"/, `tvg-logo="${targetLogo}"`);
                } else {
                    const colonIdx = line.indexOf(':');
                    const insertAt = colonIdx !== -1 ? colonIdx + 1 : 8;
                    line = line.slice(0, insertAt) + ` tvg-logo="${targetLogo}"` + line.slice(insertAt);
                }
            }
            outLines.push(line);
        }

        const finalM3u = outLines.join('\n');
        fs.writeFileSync(LIVE_CHANNELS_M3U_PATH, finalM3u);
        return finalM3u;
    } catch (err) {
        console.error('[LOGO_STORE] Error rewriting M3U logos:', err.message);
        return inputM3uContent || '';
    }
}

/**
 * Removes any logo files in LOGOS_DIR that are no longer referenced by any row in channel_logos.
 */
async function pruneOrphanedLogoFiles() {
    try {
        if (!fs.existsSync(LOGOS_DIR)) return 0;
        const rows = await dbAll(db, `SELECT DISTINCT file_name FROM channel_logos WHERE file_name IS NOT NULL AND file_name != ''`);
        const activeFiles = new Set(rows.map(r => r.file_name));
        const diskFiles = fs.readdirSync(LOGOS_DIR);
        let prunedCount = 0;
        for (const f of diskFiles) {
            if (f.includes('.tmp')) continue;
            if (!activeFiles.has(f)) {
                try {
                    fs.unlinkSync(path.join(LOGOS_DIR, f));
                    prunedCount++;
                } catch (e) { }
            }
        }
        if (prunedCount > 0) {
            console.log(`[LOGO_STORE] Pruned ${prunedCount} replaced/orphaned logo file(s) from disk.`);
        }
        return prunedCount;
    } catch (err) {
        console.error('[LOGO_STORE] Error pruning orphaned logo files:', err.message);
        return 0;
    }
}

/**
 * Fetches fresh live channel metadata from all active M3U and Xtream Codes sources (and cached EPG XMLs)
 * to discover new upstream logo URLs (e.g. when logos are uploaded/replaced in Dispatcharr).
 * Preserves existing source_url / epg_icon_url values whenever a logo is missing ("") in the updated source.
 */
async function refreshUpstreamChannelLogoUrls() {
    const changedKeys = new Set();
    try {
        const settings = getSettings();
        const activeM3uSources = (settings.m3uSources || []).filter(s => s && s.isActive);
        if (activeM3uSources.length === 0) return changedKeys;

        const freshMetaMap = new Map();
        const epgChannelIcons = new Map();
        const groupTitleRegex = /group-title="([^"]*)"/;

        // 1. Extract EPG channel icons from cached EPG XML files on disk if available
        const activeEpgSources = (settings.epgSources || []).filter(s => s && s.isActive);
        for (const epgSource of activeEpgSources) {
            try {
                const epgFilePath = epgSource.type === 'file'
                    ? epgSource.path
                    : path.join(SOURCES_DIR, `epg_${epgSource.id}.xml`);
                if (epgFilePath && fs.existsSync(epgFilePath)) {
                    const xmlString = fs.readFileSync(epgFilePath, 'utf-8');
                    const epgJson = xmlJS.xml2js(xmlString, { compact: true });
                    const epgChannels = epgJson.tv && epgJson.tv.channel ? [].concat(epgJson.tv.channel) : [];
                    for (const ch of epgChannels) {
                        const rawChId = ch._attributes?.id;
                        if (!rawChId) continue;
                        const iconNode = Array.isArray(ch.icon) ? ch.icon[0] : ch.icon;
                        const iconSrc = iconNode?._attributes?.src || '';
                        if (iconSrc && iconSrc.startsWith('http') && !epgChannelIcons.has(rawChId)) {
                            epgChannelIcons.set(rawChId, iconSrc.trim());
                        }
                    }
                }
            } catch (epgErr) {
                console.warn(`[LOGO_STORE] Warning reading cached EPG icons for "${epgSource.name}":`, epgErr.message);
            }
        }

        // 2. Fetch fresh live channel lists from active M3U / XC sources
        for (const source of activeM3uSources) {
            try {
                let content = '';
                if (source.type === 'file') {
                    const sourceFilePath = path.join(SOURCES_DIR, path.basename(source.path));
                    if (fs.existsSync(sourceFilePath)) {
                        content = fs.readFileSync(sourceFilePath, 'utf-8');
                    }
                } else if (source.type === 'url') {
                    content = await fetchUrlContent(source.path);
                    try {
                        const cacheFilePath = path.join(RAW_CACHE_DIR, `raw_${source.id}.m3u_cache`);
                        fs.writeFileSync(cacheFilePath, content);
                    } catch (e) { }
                } else if (source.type === 'xc' && source.xc_data) {
                    const xcInfo = JSON.parse(source.xc_data);
                    const { server, username, password } = xcInfo;
                    const liveExt = xcInfo.liveFormat === 'm3u8' ? 'm3u8' : 'ts';
                    if (server && username && password) {
                        const activeUserAgent = (settings.userAgents || []).find(ua => ua.id === settings.activeUserAgentId)?.value || 'VLC/3.0.20 (Linux; x86_64)';
                        const m3uFetchOptions = { headers: { 'User-Agent': activeUserAgent } };
                        const liveCategoriesUrl = `${server}/player_api.php?username=${username}&password=${password}&action=get_live_categories`;
                        const liveStreamsUrl = `${server}/player_api.php?username=${username}&password=${password}&action=get_live_streams`;

                        let liveCategories = [];
                        try {
                            const catResp = await fetchUrlContent(liveCategoriesUrl, m3uFetchOptions);
                            liveCategories = JSON.parse(catResp);
                        } catch (catErr) { }

                        const streamsResp = await fetchUrlContent(liveStreamsUrl, m3uFetchOptions);
                        const liveStreams = JSON.parse(streamsResp);
                        let liveM3uContent = '';
                        if (Array.isArray(liveStreams)) {
                            for (const stream of liveStreams) {
                                if (stream.stream_type === 'live') {
                                    const streamUrl = `${server}/live/${username}/${password}/${stream.stream_id}.${liveExt}`;
                                    const categoryName = Array.isArray(liveCategories)
                                        ? liveCategories.find(cat => cat.category_id == stream.category_id)?.category_name || 'Live'
                                        : 'Live';
                                    const tvgId = stream.epg_channel_id || stream.stream_id;
                                    liveM3uContent += `#EXTINF:-1 tvg-id="${tvgId}" tvg-name="${stream.name}" tvg-logo="${stream.stream_icon || ''}" group-title="${categoryName}",${stream.name}\n${streamUrl}\n`;
                                }
                            }
                        }
                        content = liveM3uContent;
                        try {
                            const cacheFilePath = path.join(RAW_CACHE_DIR, `raw_${source.id}.m3u_cache`);
                            fs.writeFileSync(cacheFilePath, content);
                        } catch (e) { }
                    }
                }

                if (!content) continue;

                const selectedGroups = Array.isArray(source.selectedGroups) ? source.selectedGroups : [];
                const isGroupFilteringActive = selectedGroups.length > 0;
                const lines = content.split('\n');
                let currentExtInf = '';

                for (let i = 0; i < lines.length; i++) {
                    const line = lines[i].trim();
                    if (line.startsWith('#EXTINF:')) {
                        currentExtInf = line;
                        continue;
                    }
                    if (line.startsWith('http') && currentExtInf) {
                        const groupMatch = currentExtInf.match(groupTitleRegex);
                        const groupTitle = (groupMatch && groupMatch[1]) ? groupMatch[1] : 'Uncategorized';
                        if (isGroupFilteringActive && !selectedGroups.includes(groupTitle)) {
                            currentExtInf = '';
                            continue;
                        }
                        const idMatch = currentExtInf.match(/tvg-id="([^"]*)"/);
                        const nameMatch = currentExtInf.match(/tvg-name="([^"]*)"/);
                        const logoMatch = currentExtInf.match(/tvg-logo="([^"]*)"/);
                        const rawLogoUrl = (logoMatch && logoMatch[1]) ? logoMatch[1].trim() : '';
                        const commaIndex = currentExtInf.lastIndexOf(',');
                        const name = (nameMatch && nameMatch[1]) ? nameMatch[1] : ((commaIndex !== -1) ? currentExtInf.substring(commaIndex + 1).trim() : 'Unknown');
                        const originalTvgId = (idMatch && idMatch[1]) ? idMatch[1] : `no-tvg-id-${name.replace(/[^a-zA-Z0-9]/g, '')}`;
                        const finalUniqueChannelId = `${source.id}_${originalTvgId}`;

                        freshMetaMap.set(finalUniqueChannelId, {
                            channelKey: finalUniqueChannelId,
                            tvgId: originalTvgId,
                            channelName: name,
                            normalizedName: normalizeChannelNameForLogo(name),
                            sourceUrl: rawLogoUrl,
                            epgIconUrl: epgChannelIcons.get(originalTvgId) || ''
                        });
                        currentExtInf = '';
                    }
                }
            } catch (srcErr) {
                console.warn(`[LOGO_STORE] Could not refresh upstream channel list for source "${source.name}" during logo sync:`, srcErr.message);
            }
        }

        if (freshMetaMap.size === 0) return changedKeys;

        const existingRows = await dbAll(db, `SELECT * FROM channel_logos`);
        const updates = [];
        for (const row of existingRows) {
            const fresh = freshMetaMap.get(row.channel_key);
            if (!fresh) continue;

            // Rule: If a logo is now missing from the source (""), keep the existing URL
            const effectiveSourceUrl = (fresh.sourceUrl && fresh.sourceUrl.startsWith('http'))
                ? fresh.sourceUrl
                : (row.source_url || '');
            const effectiveEpgIconUrl = (fresh.epgIconUrl && fresh.epgIconUrl.startsWith('http'))
                ? fresh.epgIconUrl
                : (row.epg_icon_url || '');

            const urlChanged = (effectiveSourceUrl !== (row.source_url || '')) || (effectiveEpgIconUrl !== (row.epg_icon_url || ''));
            if (urlChanged) {
                changedKeys.add(row.channel_key);
                updates.push([effectiveSourceUrl, effectiveEpgIconUrl, row.channel_key]);
            }
        }

        if (updates.length > 0) {
            let inTx = false;
            let stmt = null;
            try {
                await dbRun(db, 'BEGIN TRANSACTION');
                inTx = true;
                stmt = db.prepare(`UPDATE channel_logos SET source_url = ?, epg_icon_url = ?, updated_at = CURRENT_TIMESTAMP WHERE channel_key = ?`);
                for (const params of updates) {
                    await new Promise((resolve, reject) => {
                        stmt.run(params, (err) => err ? reject(err) : resolve());
                    });
                }
                await new Promise(resolve => stmt.finalize(resolve));
                stmt = null;
                await dbRun(db, 'COMMIT');
                inTx = false;
                console.log(`[LOGO_STORE] Refreshed upstream logo URLs from active sources: ${updates.length} channel(s) have new logo URLs.`);
            } catch (txErr) {
                if (stmt) await new Promise(resolve => stmt.finalize(resolve));
                if (inTx) {
                    try { await dbRun(db, 'ROLLBACK'); } catch (e) { }
                }
                console.error('[LOGO_STORE] Error updating refreshed upstream logo URLs:', txErr.message);
            }
        }
    } catch (err) {
        console.warn('[LOGO_STORE] Error in refreshUpstreamChannelLogoUrls:', err.message);
    }
    return changedKeys;
}

/**
 * Seeds channel_logos table from LIVE_CHANNELS_M3U_PATH if needed (e.g., after cache reset or upgrade)
 * and removes any orphaned rows that are no longer present in LIVE_CHANNELS_M3U_PATH.
 */
async function ensureChannelLogosSeededFromM3u() {
    if (!fs.existsSync(LIVE_CHANNELS_M3U_PATH)) return;
    const m3uContent = fs.readFileSync(LIVE_CHANNELS_M3U_PATH, 'utf-8');
    const lines = m3uContent.split('\n');
    const existingRows = await dbAll(db, `SELECT channel_key FROM channel_logos`);
    const existingSet = new Set(existingRows.map(r => r.channel_key));
    const activeM3uKeys = new Set();

    const rowsToInsert = [];
    for (let i = 0; i < lines.length; i++) {
        const line = lines[i].trim();
        if (!line.startsWith('#EXTINF:')) continue;
        const idMatch = line.match(/tvg-id="([^"]*)"/);
        if (!idMatch || !idMatch[1]) continue;
        const channelKey = idMatch[1];
        activeM3uKeys.add(channelKey);
        if (existingSet.has(channelKey)) continue;

        const origMatch = line.match(/vini-orig-logo="([^"]*)"/);
        const logoMatch = line.match(/tvg-logo="([^"]*)"/);
        const rawLogo = origMatch ? origMatch[1] : ((logoMatch && !logoMatch[1].startsWith('/api/logos/')) ? logoMatch[1] : '');
        const nameMatch = line.match(/tvg-name="([^"]*)"/);
        const commaIdx = line.lastIndexOf(',');
        const name = (nameMatch && nameMatch[1]) ? nameMatch[1] : (commaIdx !== -1 ? line.substring(commaIdx + 1).trim() : 'Unknown');
        const usIdx = channelKey.indexOf('_');
        const originalTvgId = usIdx !== -1 ? channelKey.substring(usIdx + 1) : channelKey;
        const normName = normalizeChannelNameForLogo(name);

        rowsToInsert.push([channelKey, channelKey, originalTvgId, normName, name, rawLogo]);
        existingSet.add(channelKey);
    }

    const keysToPrune = existingRows
        .map(r => r.channel_key)
        .filter(k => !activeM3uKeys.has(k));

    if (rowsToInsert.length > 0 || keysToPrune.length > 0) {
        let inTx = false;
        let stmt = null;
        let delStmt = null;
        try {
            await dbRun(db, "BEGIN TRANSACTION");
            inTx = true;
            if (rowsToInsert.length > 0) {
                stmt = db.prepare(`INSERT OR IGNORE INTO channel_logos (channel_key, channel_id, tvg_id, normalized_name, channel_name, source_url) VALUES (?, ?, ?, ?, ?, ?)`);
                for (const params of rowsToInsert) {
                    await new Promise((resolve, reject) => {
                        stmt.run(...params, (err) => err ? reject(err) : resolve());
                    });
                }
                await new Promise(resolve => stmt.finalize(resolve));
                stmt = null;
            }
            if (keysToPrune.length > 0) {
                delStmt = db.prepare(`DELETE FROM channel_logos WHERE channel_key = ?`);
                for (const key of keysToPrune) {
                    await new Promise((resolve, reject) => {
                        delStmt.run(key, (err) => err ? reject(err) : resolve());
                    });
                }
                await new Promise(resolve => delStmt.finalize(resolve));
                delStmt = null;
            }
            await dbRun(db, "COMMIT");
            inTx = false;
        } catch (err) {
            if (stmt) await new Promise(resolve => stmt.finalize(resolve));
            if (delStmt) await new Promise(resolve => delStmt.finalize(resolve));
            if (inTx) {
                try { await dbRun(db, "ROLLBACK"); } catch (e) { }
            }
            console.error('[LOGO_STORE] Error seeding/pruning channel_logos from M3U:', err.message);
        }
    }
}

/**
 * Synchronizes and validates channel logos in a throttled worker queue.
 * - When forceVerify === false (normal sync): Fetches logos that are missing on disk ("?") or whose upstream URL changed (`changedChannelKeys`),
 *   for sources with preDownloadLogos enabled. Channels that already have a valid stored logo on disk and unchanged URL are kept locked.
 * - When forceVerify === true ("Check & Update Logos Now"): First refreshes upstream channel logo URLs from active sources, then re-verifies
 *   all upstream URLs, updates any new/changed SHA-256 content hashes, skips identical hashes, and preserves existing stored logos if upstream is missing/broken.
 */
async function syncChannelLogos({ forceVerify = false, req = null, changedChannelKeys = new Set() } = {}) {
    await dbReady;
    if (logoSyncState.inProgress) {
        console.log('[LOGO_STORE] Sync already in progress, skipping duplicate trigger.');
        return { alreadyRunning: true, ...logoSyncState };
    }

    const settings = getSettings();
    if (settings.storeLogosInternally === false && !forceVerify) {
        return { skipped: true };
    }

    recentFailedLogoChannels.clear();

    logoSyncState.inProgress = true;
    logoSyncState.cancelRequested = false;
    logoSyncState.processed = 0;
    logoSyncState.total = 0;
    logoSyncState.updated = 0;
    logoSyncState.matched = 0;
    logoSyncState.keptSafe = 0;
    logoSyncState.failed = 0;

    try {
        await ensureChannelLogosSeededFromM3u();

        // When manually checking & updating logos, query active sources first so new logo URLs (e.g. in Dispatcharr) are picked up
        if (forceVerify) {
            broadcastSseToAll('logo-sync-status', { status: 'running', ...logoSyncState }, true);
            const refreshedKeys = await refreshUpstreamChannelLogoUrls();
            for (const k of refreshedKeys) {
                changedChannelKeys.add(k);
            }
        }

        const allRows = await dbAll(db, `SELECT * FROM channel_logos`);

        // Build set of source IDs that allow background pre-downloading
        const enabledPreDownloadSourceIds = new Set(
            (settings.m3uSources || [])
                .filter(s => s.isActive && s.preDownloadLogos !== false)
                .map(s => s.id)
        );

        const candidates = allRows.filter(row => {
            const hasUrl = Boolean((row.source_url && row.source_url.startsWith('http')) || (row.epg_icon_url && row.epg_icon_url.startsWith('http')));
            if (!hasUrl) return false;
            if (forceVerify) return true;
            if (changedChannelKeys && changedChannelKeys.has(row.channel_key)) return true;

            // Respect per-source preDownloadLogos toggle for background sync
            const usIdx = row.channel_key ? row.channel_key.indexOf('_') : -1;
            const srcId = usIdx !== -1 ? row.channel_key.substring(0, usIdx) : null;
            if (srcId && !enabledPreDownloadSourceIds.has(srcId)) {
                return false;
            }

            // Once a direct/epg logo is stored on disk, keep it locked until manual "Check & Update Logos Now" or URL change
            const hasStoredDirectFile = Boolean(row.file_name && row.match_type !== 'smart' && fs.existsSync(path.join(LOGOS_DIR, row.file_name)));
            if (hasStoredDirectFile) {
                return false;
            }

            return true;
        });

        logoSyncState.total = candidates.length;
        console.log(`[LOGO_STORE] Starting logo sync (forceVerify=${forceVerify}). Candidates: ${candidates.length} / ${allRows.length} channels.`);
        broadcastSseToAll('logo-sync-status', { status: 'running', ...logoSyncState }, true);

        const CONCURRENCY = 2;
        let index = 0;
        const failureReasons = new Map();

        const worker = async () => {
            while (index < candidates.length && !logoSyncState.cancelRequested) {
                const currentIdx = index++;
                const row = candidates[currentIdx];
                const hadExistingValidFile = Boolean(row.file_name && fs.existsSync(path.join(LOGOS_DIR, row.file_name)));

                let dlResult = null;
                let usedMatchType = 'direct';

                if (row.source_url && row.source_url.startsWith('http')) {
                    dlResult = await downloadAndValidateLogo(row.source_url, 12000);
                }
                if ((!dlResult || !dlResult.success) && row.epg_icon_url && row.epg_icon_url.startsWith('http')) {
                    dlResult = await downloadAndValidateLogo(row.epg_icon_url, 12000);
                    usedMatchType = 'epg';
                }

                if (logoSyncState.cancelRequested) break;

                if (dlResult && dlResult.success) {
                    const isChangedOrNew = !hadExistingValidFile || row.content_hash !== dlResult.contentHash || row.match_type === 'smart';
                    if (isChangedOrNew || row.file_name !== dlResult.fileName || row.match_type !== usedMatchType) {
                        await dbRun(
                            db,
                            `UPDATE channel_logos SET file_name = ?, content_type = ?, content_hash = ?, file_size = ?, match_type = ?, updated_at = CURRENT_TIMESTAMP WHERE channel_key = ?`,
                            [dlResult.fileName, dlResult.contentType, dlResult.contentHash, dlResult.fileSize, usedMatchType, row.channel_key]
                        );
                    }
                    if (isChangedOrNew) {
                        logoSyncState.updated++;
                    } else {
                        logoSyncState.keptSafe++;
                    }
                } else {
                    if (hadExistingValidFile) {
                        logoSyncState.keptSafe++;
                    } else {
                        logoSyncState.failed++;
                        const reason = dlResult?.error || 'Unknown error';
                        failureReasons.set(reason, (failureReasons.get(reason) || 0) + 1);
                    }
                }

                logoSyncState.processed++;
                if (logoSyncState.processed % 10 === 0 || logoSyncState.processed === logoSyncState.total) {
                    broadcastSseToAll('logo-sync-status', { status: 'running', ...logoSyncState }, true);
                }
            }
        };

        const workers = Array.from({ length: Math.min(CONCURRENCY, Math.max(1, candidates.length)) }, () => worker());
        await Promise.all(workers);

        if (!logoSyncState.cancelRequested) {
            const newlyMatched = await applySmartLogoMatchesInDb();
            logoSyncState.matched = newlyMatched;

            await pruneOrphanedLogoFiles();
            await rewriteLiveM3uLogosFromStore();

            // Bump sourcesLastUpdated if any logos were updated or matched so clients refresh guide cache
            if (logoSyncState.updated > 0 || logoSyncState.matched > 0 || forceVerify) {
                const currentSettings = getSettings();
                currentSettings.sourcesLastUpdated = new Date().toISOString();
                saveSettings(currentSettings);
            }
        }

        logoSyncState.inProgress = false;
        logoSyncState.lastCompletedAt = new Date().toISOString();
        const failureSummary = failureReasons.size > 0
            ? ` | Failure reasons: ${Array.from(failureReasons.entries()).map(([k, v]) => `${k} (${v})`).join(', ')}`
            : '';
        console.log(`[LOGO_STORE] Logo sync complete: checked=${logoSyncState.processed}, updated=${logoSyncState.updated}, smartMatched=${logoSyncState.matched}, keptSafe=${logoSyncState.keptSafe}, failed=${logoSyncState.failed}${failureSummary}`);
        broadcastSseToAll('logo-sync-status', { status: 'completed', ...logoSyncState }, true);
        return { ...logoSyncState };
    } catch (err) {
        logoSyncState.inProgress = false;
        console.error('[LOGO_STORE] Error during logo sync:', err.message);
        broadcastSseToAll('logo-sync-status', { status: 'error', error: err.message, ...logoSyncState }, true);
        return { error: err.message, ...logoSyncState };
    } finally {
        logoSyncState.inProgress = false;
    }
}

module.exports = { recentFailedLogoChannels, logoSyncState, applySmartLogoMatchesInDb, rewriteLiveM3uLogosFromStore, ensureChannelLogosSeededFromM3u, syncChannelLogos, normalizeChannelNameForLogo, LOGO_RETRY_COOLDOWN_MS, inFlightPosterDownloads, detectValidImageFormat, downloadAndValidateLogo };
