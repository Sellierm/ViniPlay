// M3U / EPG / VOD source download, parsing and merging.
'use strict';

const fs = require('fs');
const path = require('path');
const xmlJS = require('xml-js');
const zlib = require('zlib');
const { refreshVodContent, processM3uVod } = require('../../vodProcessor');
const { LIVE_CHANNELS_M3U_PATH, LIVE_EPG_JSON_PATH, RAW_CACHE_DIR, SOURCES_DIR } = require('../config');
const { db, dbAll, dbGet, dbReady, dbRun } = require('../db');
const { sendProcessingStatus } = require('../events');
const { applySmartLogoMatchesInDb, normalizeChannelNameForLogo, recentFailedLogoChannels, rewriteLiveM3uLogosFromStore, syncChannelLogos } = require('../logos');
const { getSettings } = require('../settings');
const { fetchUrlContent } = require('../utils');

/**
 * Initiates the VOD refresh process for a given XC provider.
 * @param {object} provider - The M3U source object (must be type 'xc').
 * @param {sqlite3.Database} dbInstance - The active database connection.
 * @param {function} sendStatus - Function to send status updates.
 */
async function triggerVodRefreshForProvider(provider, dbInstance, sendStatus = () => { }) {
    if (!provider || provider.type !== 'xc' || !provider.xc_data) {
        console.error(`[VOD Trigger] Invalid provider object passed for VOD refresh. ID: ${provider?.id}`);
        return;
    }

    console.log(`[VOD Trigger] Starting VOD refresh for provider: ${provider.name} (ID: ${provider.id})`);
    sendStatus(`Triggering VOD refresh for ${provider.name}...`, 'info');

    try {
        const settings = getSettings();
        const activeUserAgent = settings.userAgents.find(ua => ua.id === settings.activeUserAgentId)?.value || 'VLC/3.0.20 (Linux; x86_64)';
        // Call the main processing function from vodProcessor.js
        await refreshVodContent(dbInstance, dbGet, dbAll, dbRun, provider, sendStatus, activeUserAgent);

        console.log(`[VOD Trigger] Successfully finished VOD refresh for provider: ${provider.name}`);

    } catch (error) {
        console.error(`[VOD Trigger] Error during VOD refresh for ${provider.name}: ${error.message}`);
        sendStatus(`VOD refresh FAILED for ${provider.name}: ${error.message}`, 'error');
    }
}
// --- END SMART CHANNEL LOGO STORE ENGINE ---


// --- EPG Parsing and Caching Logic ---
const parseEpgTime = (timeStr, offsetHours = 0) => {
    if (!timeStr || typeof timeStr !== 'string') {
        return new Date();
    }
    const match = timeStr.match(/(\d{4})(\d{2})(\d{2})(\d{2})(\d{2})(\d{2})\s*(([+-])(\d{2})(\d{2}))?/);
    if (!match) {
        console.warn(`[EPG_PARSE] Invalid time format encountered: ${timeStr}`);
        return new Date();
    }

    const [, year, month, day, hours, minutes, seconds, , sign, tzHours, tzMinutes] = match;
    let date;
    if (sign && tzHours && tzMinutes) {
        const epgOffsetMinutes = (parseInt(tzHours, 10) * 60 + parseInt(tzMinutes, 10)) * (sign === '+' ? 1 : -1);
        date = new Date(Date.UTC(year, parseInt(month, 10) - 1, day, hours, minutes, seconds));
        date.setUTCMinutes(date.getUTCMinutes() - epgOffsetMinutes);
    } else {
        date = new Date(Date.UTC(year, parseInt(month, 10) - 1, day, hours, minutes, seconds));
        if (offsetHours === 'auto') {
            // No zone in the EPG and automatic mode: interpret the time in the server's time zone (TZ env),
            // using the offset in force at that date so daylight saving time changes are respected.
            date.setUTCMinutes(date.getUTCMinutes() + date.getTimezoneOffset());
        } else {
            date.setUTCHours(date.getUTCHours() - (Number(offsetHours) || 0));
        }
    }
    return date;
};

async function processAndMergeSources(req) {
    await dbReady;
    console.log('[PROCESS] Starting to process and merge all active sources.');
    sendProcessingStatus(req, 'Starting to process sources...', 'info');
    const settings = getSettings();

    // --- NEW: Data holders for separated content ---
    let mergedLiveM3uContent = '#EXTM3U\n';
    //let mergedVodMovies = [];
    //let mergedVodSeries = [];
    let liveChannelIdSet = new Set(); // To track which channels need EPG
    const liveChannelsMeta = new Map(); // channelKey -> metadata for Smart Logo Store
    const epgChannelIcons = new Map(); // originalTvgId -> iconUrl from XMLTV <channel><icon/></channel>
    const groupTitleRegex = /group-title="([^"]*)"/;
    // ---

    const activeM3uSources = settings.m3uSources.filter(s => s.isActive);
    const activeEpgSources = settings.epgSources.filter(s => s.isActive);

    if (activeM3uSources.length === 0) {
        console.log('[PROCESS] No active M3U sources found.');
        sendProcessingStatus(req, 'No active M3U sources found.', 'info');
    }

    for (const source of activeM3uSources) {
        console.log(`[M3U] Processing source: "${source.name}" (ID: ${source.id}, Type: ${source.type}, Path: ${source.path})`);
        sendProcessingStatus(req, `Processing M3U source: "${source.name}"...`, 'info');

        // --- NEW: Group Filter Logic ---
        const selectedGroups = source.selectedGroups || [];
        const isGroupFilteringActive = selectedGroups.length > 0;
        if (isGroupFilteringActive) {
            sendProcessingStatus(req, ` -> Applying group filter. ${selectedGroups.length} groups selected.`, 'info');
        }
        // ---

        let staleFallbackReason = null;
        try {
            let content = '';
            let sourcePathForLog = source.path;
            let m3uFetchOptions = {}; // NEW: For XC User-Agent

            if (source.type === 'file') {
                const sourceFilePath = path.join(SOURCES_DIR, path.basename(source.path));
                if (fs.existsSync(sourceFilePath)) {
                    content = fs.readFileSync(sourceFilePath, 'utf-8');
                    sourcePathForLog = sourceFilePath;
                } else {
                    const errorMsg = `File not found for source "${source.name}". Skipping.`;
                    sendProcessingStatus(req, `Error: ${errorMsg}`, 'error');
                    source.status = 'Error';
                    source.statusMessage = 'File not found.';
                    continue;
                }
            } else if (source.type === 'url') {
                sendProcessingStatus(req, ` -> Fetching content from URL...`, 'info');
                try {
                    content = await fetchUrlContent(source.path);
                } catch (fetchError) {
                    // Keep the channel list alive when the provider is temporarily unreachable
                    // (e.g. container started before its upstream): reuse the last downloaded copy.
                    const fallbackPath = path.join(RAW_CACHE_DIR, `raw_${source.id}.m3u_cache`);
                    if (!fs.existsSync(fallbackPath)) throw fetchError;
                    content = fs.readFileSync(fallbackPath, 'utf-8');
                    staleFallbackReason = fetchError.message;
                    console.warn(`[M3U] Fetch failed for "${source.name}" (${fetchError.message}). Using last downloaded copy.`);
                    sendProcessingStatus(req, ` -> Warning: download failed (${fetchError.message}). Using the last downloaded copy.`, 'error');
                }
                // Save raw content to cache (URL) ---
                if (!staleFallbackReason) try {
                    // Define cache path (ensure it's unique per source)
                    const cacheFileName = `raw_${source.id}.m3u_cache`; // Use a distinct extension
                    const cacheFilePath = path.join(RAW_CACHE_DIR, cacheFileName);

                    // Write the fetched content to the cache file
                    fs.writeFileSync(cacheFilePath, content);
                    console.log(`[PROCESS_CACHE] Saved raw content for source "${source.name}" to ${cacheFilePath}`);

                    // Store the path in the source object (this will be saved later when settings are saved)
                    source.cachedRawPath = cacheFilePath;

                } catch (cacheWriteError) {
                    console.error(`[PROCESS_CACHE] Failed to write raw cache for source "${source.name}" (URL):`, cacheWriteError.message);
                    // Clear any potentially stale cache path if writing failed
                    delete source.cachedRawPath;
                }
                sendProcessingStatus(req, ` -> Successfully fetched M3U content.`, 'info');
            } else if (source.type === 'xc') {
                if (!source.xc_data) {
                    throw new Error("XC source is missing credential data (xc_data).");
                }
                const xcInfo = JSON.parse(source.xc_data);
                const { server, username, password } = xcInfo;
                // Live stream container: 'ts' (default, raw MPEG-TS) or 'm3u8' (HLS).
                // Some providers close raw .ts connections after a few seconds but
                // serve the same channel fine as HLS.
                const liveExt = xcInfo.liveFormat === 'm3u8' ? 'm3u8' : 'ts';

                if (!server || !username || !password) {
                    throw new Error("XC source is missing server, username, or password.");
                }

                const activeUserAgent = settings.userAgents.find(ua => ua.id === settings.activeUserAgentId)?.value || 'VLC/3.0.20 (Linux; x86_64)';
                m3uFetchOptions = { headers: { 'User-Agent': activeUserAgent } };

                // Fetch live streams from XC API
                const liveStreamsUrl = `${server}/player_api.php?username=${username}&password=${password}&action=get_live_streams`;
                try {
                    sendProcessingStatus(req, ` -> Fetching live categories from XC server...`, 'info');
                    const liveCategoriesUrl = `${server}/player_api.php?username=${username}&password=${password}&action=get_live_categories`;
                    console.log(`[M3U] Constructed XC Categories URL for "${source.name}": ${liveCategoriesUrl}`);
                    const liveCategoriesResponse = await fetchUrlContent(liveCategoriesUrl, m3uFetchOptions);
                    const liveCategories = JSON.parse(liveCategoriesResponse);

                    sendProcessingStatus(req, ` -> Fetching live streams from XC server...`, 'info');
                    console.log(`[M3U] Constructed XC Streams URL for "${source.name}": ${liveCategoriesUrl}`);
                    const liveStreamsResponse = await fetchUrlContent(liveStreamsUrl, m3uFetchOptions);
                    const liveStreams = JSON.parse(liveStreamsResponse);

                    // Filter and convert live streams to M3U format
                    let liveM3uContent = '';
                    let liveStreamCount = 0;

                    if (Array.isArray(liveStreams)) {
                        for (const stream of liveStreams) {
                            if (stream.stream_type === 'live') {
                                liveStreamCount++;
                                const streamUrl = `${server}/live/${username}/${password}/${stream.stream_id}.${liveExt}`;

                                // Find category name from categories array
                                const categoryName = Array.isArray(liveCategories)
                                    ? liveCategories.find(cat => cat.category_id == stream.category_id)?.category_name || 'Live'
                                    : 'Live';

                                // Use epg_channel_id if available, otherwise use stream_id
                                const tvgId = stream.epg_channel_id || stream.stream_id;

                                liveM3uContent += `#EXTINF:-1 tvg-id="${tvgId}" tvg-name="${stream.name}" tvg-logo="${stream.stream_icon || ''}" group-title="${categoryName}",${stream.name}\n`;
                                liveM3uContent += `${streamUrl}\n`;
                            }
                        }
                    }

                    if (liveStreamCount > 0) {
                        content += '\n' + liveM3uContent;
                        sendProcessingStatus(req, ` -> Added ${liveStreamCount} live streams to content.`, 'info');
                    } else {
                        sendProcessingStatus(req, ` -> No live streams found with stream_type = 'live'.`, 'info');
                    }
                } catch (liveError) {
                    console.error(`[XC Live] Error fetching live streams for "${source.name}": ${liveError.message}`);
                    sendProcessingStatus(req, ` -> Warning: Could not fetch live streams: ${liveError.message}`, 'warning');
                }

                // Save raw content to cache (XC) ---
                try {
                    // Define cache path (ensure it's unique per source)
                    const cacheFileName = `raw_${source.id}.m3u_cache`; // Use a distinct extension
                    const cacheFilePath = path.join(RAW_CACHE_DIR, cacheFileName);

                    // Write the fetched content to the cache file
                    fs.writeFileSync(cacheFilePath, content);
                    console.log(`[PROCESS_CACHE] Saved raw content for source "${source.name}" to ${cacheFilePath}`);

                    // Store the path in the source object (this will be saved later when settings are saved)
                    source.cachedRawPath = cacheFilePath;

                } catch (cacheWriteError) {
                    console.error(`[PROCESS_CACHE] Failed to write raw cache for source "${source.name}" (XC):`, cacheWriteError.message);
                    // Clear any potentially stale cache path if writing failed
                    delete source.cachedRawPath;
                }

                sourcePathForLog = liveStreamsUrl;
                sendProcessingStatus(req, ` -> Successfully fetched M3U content from XC server.`, 'info');
            }

            // --- NEW: Trigger VOD Refresh for all non-XC Sources ---
            if (source.type === 'file' || source.type === 'url') {
                console.log(`[PROCESS] Source "${source.name}" is a non-XC M3U. Triggering VOD processing.`);
                sendProcessingStatus(req, ` -> Triggering VOD content processing for M3U source "${source.name}"...`, 'info');
                await processM3uVod(db, dbGet, dbAll, dbRun, content, source, (msg, type) => sendProcessingStatus(req, msg, type));
            }
            // --- END VOD Trigger ---

            const lines = content.split('\n');
            let currentExtInf = '';
            let liveStreamCount = 0;
            let movieCount = 0;
            let seriesCount = 0;

            for (let i = 0; i < lines.length; i++) {
                let line = lines[i].trim();
                if (line.startsWith('#EXTINF:')) {
                    currentExtInf = line;
                    continue;
                }

                if (line.startsWith('http') && currentExtInf) {
                    const streamUrl = line;


                    // --- GROUP FILTER LOGIC ---
                    const groupMatch = currentExtInf.match(groupTitleRegex);
                    const groupTitle = (groupMatch && groupMatch[1]) ? groupMatch[1] : 'Uncategorized';
                    if (isGroupFilteringActive && !selectedGroups.includes(groupTitle)) {
                        currentExtInf = ''; // Reset for next entry
                        continue; // Skip this entry - not in selected groups
                    }
                    // --- END GROUP FILTER ---

                    // --- LIVE CHANNEL PROCESSING (Only Live Channels here now) ---
                    liveStreamCount++;
                    let processedExtInf = currentExtInf;
                    const idMatch = currentExtInf.match(/tvg-id="([^"]*)"/); // Still needed for unique ID
                    const nameMatch = currentExtInf.match(/tvg-name="([^"]*)"/); // Get name if available
                    const logoMatch = currentExtInf.match(/tvg-logo="([^"]*)"/);
                    const rawLogoUrl = (logoMatch && logoMatch[1]) ? logoMatch[1].trim() : '';
                    const commaIndex = currentExtInf.lastIndexOf(',');
                    const name = (nameMatch && nameMatch[1]) ? nameMatch[1] : ((commaIndex !== -1) ? currentExtInf.substring(commaIndex + 1).trim() : 'Unknown');

                    // Consistent Unique Channel ID Generation
                    // Treat an empty tvg-id="" the same as a missing attribute: otherwise
                    // every channel with an empty tvg-id collapses to the same generated ID
                    // (src-<sourceId>_), which breaks favorites and recents (they key on this
                    // ID). idMatch is truthy for tvg-id="", so guard on the captured value.
                    const originalTvgId = (idMatch && idMatch[1]) ? idMatch[1] : `no-tvg-id-${name.replace(/[^a-zA-Z0-9]/g, '')}`;
                    const finalUniqueChannelId = `${source.id}_${originalTvgId}`;

                    // Inject the *corrected* unique ID into the #EXTINF line
                    if (idMatch) {
                        processedExtInf = processedExtInf.replace(/tvg-id="[^"]*"/, `tvg-id="${finalUniqueChannelId}"`);
                    } else {
                        const extinfEnd = processedExtInf.indexOf(':') + 1;
                        processedExtInf = processedExtInf.slice(0, extinfEnd) + ` tvg-id="${finalUniqueChannelId}"` + processedExtInf.slice(extinfEnd);
                    }

                    // Inject source name and original logo reference
                    const tvgIdAttrEnd = processedExtInf.indexOf(`tvg-id="${finalUniqueChannelId}"`) + `tvg-id="${finalUniqueChannelId}"`.length;
                    processedExtInf = processedExtInf.slice(0, tvgIdAttrEnd) + ` vini-source="${source.name}" vini-orig-logo="${rawLogoUrl.replace(/"/g, '')}"` + processedExtInf.slice(tvgIdAttrEnd);

                    mergedLiveM3uContent += processedExtInf + '\n' + streamUrl + '\n';
                    liveChannelIdSet.add(finalUniqueChannelId);
                    liveChannelsMeta.set(finalUniqueChannelId, {
                        channelKey: finalUniqueChannelId,
                        channelId: finalUniqueChannelId,
                        tvgId: originalTvgId,
                        channelName: name,
                        normalizedName: normalizeChannelNameForLogo(name),
                        sourceUrl: rawLogoUrl,
                        epgIconUrl: ''
                    });
                    // --- END LIVE CHANNEL PROCESSING ---

                    currentExtInf = ''; // Reset for next entry
                }
            }

            source.status = 'Success';
            source.statusMessage = `Processed ${liveStreamCount} Live channels.`;
            if (staleFallbackReason) {
                source.status = 'Warning';
                source.statusMessage = `Download failed (${staleFallbackReason.substring(0, 80)}). Using last downloaded copy: ${liveStreamCount} Live channels.`;
            }
            console.log(`[M3U] Source "${source.name}" processed successfully from ${sourcePathForLog}.`);
            sendProcessingStatus(req, ` -> Processed ${liveStreamCount} Live channels from "${source.name}".`, 'info');

            // --- NEW: Trigger VOD Refresh for XC Sources ---
            if (source.type === 'xc') {
                console.log(`[PROCESS] Source "${source.name}" is XC. Triggering VOD refresh.`);
                sendProcessingStatus(req, ` -> Triggering VOD content refresh for XC source "${source.name}"...`, 'info');
                // Use setImmediate to run the VOD refresh *after* the current M3U processing finishes
                // Pass the source object and the global db instance
                await triggerVodRefreshForProvider(source, db, (msg, type) => sendProcessingStatus(req, msg, type));
            }
            // --- END VOD Trigger ---

        } catch (error) {
            const errorMsg = `Failed to process source "${source.name}" from ${source.path}: ${error.message}`;
            console.error(`[M3U] ${errorMsg}`);
            sendProcessingStatus(req, `Error: ${errorMsg}`, 'error');
            source.status = 'Error';
            source.statusMessage = `Processing failed: ${error.message.substring(0, 100)}...`;
        }
        source.lastUpdated = new Date().toISOString();
    }

    // --- EPG Processing (now filtered) ---
    const mergedProgramData = {};
    const timezoneOffset = settings.timezoneOffset === 'auto' ? 'auto' : (Number(settings.timezoneOffset) || 0);

    if (activeEpgSources.length === 0) {
        console.log('[PROCESS] No active EPG sources found.');
        sendProcessingStatus(req, 'No active EPG sources found.', 'info');
    }

    for (const source of activeEpgSources) {
        console.log(`[EPG] Processing source: "${source.name}" (ID: ${source.id}, Type: ${source.type}, Path: ${source.path})`);
        sendProcessingStatus(req, `Processing EPG source: "${source.name}"...`, 'info');
        let epgStaleFallbackReason = null;
        try {
            let xmlString = '';
            let epgFilePath = path.join(SOURCES_DIR, `epg_${source.id}.xml`);

            if (source.type === 'file') {
                if (fs.existsSync(source.path)) {
                    xmlString = fs.readFileSync(source.path, 'utf-8');
                } else {
                    const errorMsg = `File not found for source "${source.name}". Skipping.`;
                    sendProcessingStatus(req, `Error: ${errorMsg}`, 'error');
                    source.status = 'Error';
                    source.statusMessage = 'File not found.';
                    continue;
                }
            } else if (source.type === 'url') {
                sendProcessingStatus(req, ` -> Fetching content from URL...`, 'info');

                try {
                    // Use a different function to fetch raw buffer for compressed files
                    if (source.path.endsWith('.gz')) {
                        const buffer = await fetchUrlContent(source.path, source.fetchOptions || {}, true); // Fetch as buffer
                        xmlString = zlib.gunzipSync(buffer).toString('utf-8');
                        sendProcessingStatus(req, ` -> Successfully fetched and decompressed EPG content.`, 'info');
                    } else {
                        xmlString = await fetchUrlContent(source.path, source.fetchOptions || {});
                        sendProcessingStatus(req, ` -> Successfully fetched EPG content.`, 'info');
                    }
                } catch (fetchError) {
                    // Keep the guide populated when the EPG provider is temporarily unreachable.
                    if (!fs.existsSync(epgFilePath)) throw fetchError;
                    xmlString = fs.readFileSync(epgFilePath, 'utf-8');
                    epgStaleFallbackReason = fetchError.message;
                    console.warn(`[EPG] Fetch failed for "${source.name}" (${fetchError.message}). Using last downloaded copy.`);
                    sendProcessingStatus(req, ` -> Warning: download failed (${fetchError.message}). Using the last downloaded EPG.`, 'error');
                }

                if (!epgStaleFallbackReason) try {
                    fs.writeFileSync(epgFilePath, xmlString);
                    console.log(`[EPG] Downloaded EPG for "${source.name}" saved to ${epgFilePath}.`);
                } catch (writeErr) {
                    console.error(`[EPG] Error saving EPG file from URL for "${source.name}": ${writeErr.message}`);
                }
            }

            const epgJson = xmlJS.xml2js(xmlString, { compact: true });

            // --- Extract <channel><icon src="..."/></channel> from XMLTV EPG ---
            const epgChannels = epgJson.tv && epgJson.tv.channel ? [].concat(epgJson.tv.channel) : [];
            for (const ch of epgChannels) {
                const rawChId = ch._attributes?.id;
                if (!rawChId) continue;
                let iconSrc = '';
                if (ch.icon) {
                    const iconNode = Array.isArray(ch.icon) ? ch.icon[0] : ch.icon;
                    iconSrc = iconNode?._attributes?.src || '';
                }
                if (iconSrc && iconSrc.startsWith('http') && !epgChannelIcons.has(rawChId)) {
                    epgChannelIcons.set(rawChId, iconSrc.trim());
                }
            }

            const programs = epgJson.tv && epgJson.tv.programme ? [].concat(epgJson.tv.programme) : [];
            let programCount = 0;
            let epgAddedCount = 0; // NEW: Count only added programs

            if (programs.length === 0) {
                sendProcessingStatus(req, `Warning: No programs found in "${source.name}".`, 'info');
            }

            const m3uSourceProviders = settings.m3uSources.filter(m3u => m3u.isActive);

            for (const prog of programs) {
                const originalChannelId = prog._attributes?.channel;
                if (!originalChannelId) continue;
                programCount++;

                const startDate = parseEpgTime(prog._attributes.start, timezoneOffset);
                const stopDate = parseEpgTime(prog._attributes.stop, timezoneOffset);
                if (isNaN(startDate.getTime()) || isNaN(stopDate.getTime())) {
                    continue;
                }
                const startIso = startDate.toISOString();
                const stopIso = stopDate.toISOString();
                const titleNode = prog.title && prog.title._cdata ? prog.title._cdata : (prog.title?._text || 'No Title');
                const descNode = prog.desc && prog.desc._cdata ? prog.desc._cdata : (prog.desc?._text || '');
                const titleText = String(titleNode).trim();
                const descText = String(descNode).trim();

                for (const m3uSource of m3uSourceProviders) {
                    const uniqueChannelId = `${m3uSource.id}_${originalChannelId}`;

                    // --- NEW: EPG FILTERING ---
                    // Only add EPG data if the channel is in our live channel list
                    if (!liveChannelIdSet.has(uniqueChannelId)) {
                        continue;
                    }
                    // ---

                    if (!mergedProgramData[uniqueChannelId]) {
                        mergedProgramData[uniqueChannelId] = [];
                    }

                    epgAddedCount++; // Increment count of *added* programs

                    mergedProgramData[uniqueChannelId].push({
                        start: startIso,
                        stop: stopIso,
                        title: titleText,
                        desc: descText
                    });
                }
            }
            if (!source.isXcEpg) {
                source.status = 'Success';
                source.statusMessage = `Processed ${programCount} programs, added ${epgAddedCount} to live guide.`;
                if (epgStaleFallbackReason) {
                    source.status = 'Warning';
                    source.statusMessage = `Download failed (${epgStaleFallbackReason.substring(0, 80)}). Using last downloaded EPG: ${programCount} programs.`;
                }
                console.log(`[EPG] Source "${source.name}" processed successfully from ${source.path}.`);
            }
            sendProcessingStatus(req, ` -> Processed ${programCount} programs, added ${epgAddedCount} to live guide from "${source.name}".`, 'info');

        } catch (error) {
            const errorMsg = `Failed to process source "${source.name}" from ${source.path}: ${error.message}`;
            console.error(`[EPG] ${errorMsg}`);
            sendProcessingStatus(req, `Error: ${errorMsg}`, 'error');
            if (!source.isXcEpg) {
                source.status = 'Error';
                source.statusMessage = `Processing failed: ${error.message.substring(0, 100)}...`;
            }
        }
        if (!source.isXcEpg) {
            source.lastUpdated = new Date().toISOString();
        }
    }

    // --- Sync Live Channel Metadata to Internal Logo Store & Save M3U ---
    const changedLogoChannelKeys = new Set();
    recentFailedLogoChannels.clear();
    try {
        const existingLogoRows = await dbAll(db, `SELECT * FROM channel_logos`);
        const existingLogoMap = new Map(existingLogoRows.map(r => [r.channel_key, r]));

        const failedSourcePrefixes = (settings.m3uSources || [])
            .filter(s => s && s.isActive && s.status === 'Error' && s.id)
            .map(s => `${s.id}_`);

        let inTx = false;
        let insertStmt = null;
        let updateStmt = null;
        let deleteStmt = null;
        try {
            await dbRun(db, 'BEGIN TRANSACTION');
            inTx = true;
            insertStmt = db.prepare(`INSERT INTO channel_logos (channel_key, channel_id, tvg_id, normalized_name, channel_name, source_url, epg_icon_url) VALUES (?, ?, ?, ?, ?, ?, ?)`);
            updateStmt = db.prepare(`UPDATE channel_logos SET tvg_id = ?, normalized_name = ?, channel_name = ?, source_url = ?, epg_icon_url = ? WHERE channel_key = ?`);
            deleteStmt = db.prepare(`DELETE FROM channel_logos WHERE channel_key = ?`);

            for (const [channelKey, meta] of liveChannelsMeta.entries()) {
                if (meta.tvgId && epgChannelIcons.has(meta.tvgId)) {
                    meta.epgIconUrl = epgChannelIcons.get(meta.tvgId);
                }
                const existing = existingLogoMap.get(channelKey);
                if (!existing) {
                    await new Promise((resolve, reject) => {
                        insertStmt.run([channelKey, meta.channelId, meta.tvgId, meta.normalizedName, meta.channelName, meta.sourceUrl, meta.epgIconUrl], (err) => err ? reject(err) : resolve());
                    });
                    if (meta.sourceUrl || meta.epgIconUrl) {
                        changedLogoChannelKeys.add(channelKey);
                    }
                } else {
                    // Preserve existing source_url / epg_icon_url if upstream sent an empty value
                    const effectiveSourceUrl = meta.sourceUrl || existing.source_url || '';
                    const effectiveEpgIconUrl = meta.epgIconUrl || existing.epg_icon_url || '';
                    if ((meta.sourceUrl && meta.sourceUrl !== existing.source_url) ||
                        (meta.epgIconUrl && meta.epgIconUrl !== existing.epg_icon_url)) {
                        changedLogoChannelKeys.add(channelKey);
                    }
                    await new Promise((resolve, reject) => {
                        updateStmt.run([meta.tvgId, meta.normalizedName, meta.channelName, effectiveSourceUrl, effectiveEpgIconUrl, channelKey], (err) => err ? reject(err) : resolve());
                    });
                }
            }

            // Prune stale channel_logos rows from deleted sources or removed channels (preserve rows for sources that had a temporary fetch error)
            for (const existingRow of existingLogoRows) {
                if (!liveChannelsMeta.has(existingRow.channel_key)) {
                    const belongsToFailedSource = failedSourcePrefixes.some(prefix => existingRow.channel_key.startsWith(prefix));
                    if (!belongsToFailedSource) {
                        await new Promise((resolve, reject) => {
                            deleteStmt.run([existingRow.channel_key], (err) => err ? reject(err) : resolve());
                        });
                    }
                }
            }

            await dbRun(db, 'COMMIT');
            inTx = false;
        } catch (txErr) {
            if (inTx) {
                try { await dbRun(db, 'ROLLBACK'); } catch (rbErr) { }
            }
            throw txErr;
        } finally {
            if (insertStmt) await new Promise(resolve => insertStmt.finalize(resolve));
            if (updateStmt) await new Promise(resolve => updateStmt.finalize(resolve));
            if (deleteStmt) await new Promise(resolve => deleteStmt.finalize(resolve));
        }

        await applySmartLogoMatchesInDb();
        mergedLiveM3uContent = await rewriteLiveM3uLogosFromStore(mergedLiveM3uContent);
        console.log(`[M3U] Merged LIVE CHANNELS content saved to ${LIVE_CHANNELS_M3U_PATH}.`);
        sendProcessingStatus(req, `Successfully merged all live channels and linked stored logos.`, 'success');

        if (settings.storeLogosInternally !== false) {
            setImmediate(() => {
                syncChannelLogos({ forceVerify: false, req, changedChannelKeys: changedLogoChannelKeys })
                    .catch(err => console.error('[LOGO_STORE] Background logo sync error:', err.message));
            });
        }
    } catch (writeErr) {
        console.error(`[PROCESS] Error syncing logos or writing LIVE M3U file: ${writeErr.message}`);
        try { fs.writeFileSync(LIVE_CHANNELS_M3U_PATH, mergedLiveM3uContent); } catch (e) { }
        sendProcessingStatus(req, `Error writing live channels file: ${writeErr.message}`, 'error');
    }

    for (const channelId in mergedProgramData) {
        mergedProgramData[channelId].sort((a, b) => new Date(a.start) - new Date(b.start));
    }
    try { // Try block for saving EPG JSON
        fs.writeFileSync(LIVE_EPG_JSON_PATH, JSON.stringify(mergedProgramData));
        console.log(`[EPG] Merged EPG JSON content saved to ${LIVE_EPG_JSON_PATH}.`);
        sendProcessingStatus(req, `Successfully merged all EPG data for live channels.`, 'success');
    } catch (writeErr) { // Catch block for saving EPG JSON
        console.error(`[EPG] Error writing merged EPG JSON file: ${writeErr.message}`);
        sendProcessingStatus(req, `Error writing merged EPG JSON file: ${writeErr.message}`, 'error');
    }

    settings.sourcesLastUpdated = new Date().toISOString();
    console.log(`[PROCESS] Finished processing. New 'sourcesLastUpdated' timestamp: ${settings.sourcesLastUpdated}`);
    sendProcessingStatus(req, 'All sources processed successfully!', 'final_success');

    return { success: true, message: 'Sources merged successfully.', updatedSettings: settings };
}

// --- Helper Functions (Full Implementation) ---
function parseM3U(data) {
    if (!data) return [];
    const lines = data.split('\n');
    const channels = [];
    for (let i = 0; i < lines.length; i++) {
        const line = lines[i].trim();
        if (line.startsWith('#EXTINF:')) {
            const nextLine = lines[i + 1]?.trim();
            // Ensure the next line is a valid URL
            if (nextLine && (nextLine.startsWith('http') || nextLine.startsWith('rtp'))) {
                const idMatch = line.match(/tvg-id="([^"]*)"/);
                const logoMatch = line.match(/tvg-logo="([^"]*)"/);
                const nameMatch = line.match(/tvg-name="([^"]*)"/);
                const groupMatch = line.match(/group-title="([^"]*)"/);
                const chnoMatch = line.match(/tvg-chno="([^"]*)"/);
                const sourceMatch = line.match(/vini-source="([^"]*)"/);
                const commaIndex = line.lastIndexOf(',');
                const displayName = (commaIndex !== -1) ? line.substring(commaIndex + 1).trim() : 'Unknown';

                channels.push({
                    id: idMatch ? idMatch[1] : `unknown-${Math.random()}`,
                    logo: logoMatch ? logoMatch[1] : '',
                    name: nameMatch ? nameMatch[1] : displayName,
                    group: groupMatch ? groupMatch[1] : 'Uncategorized',
                    chno: chnoMatch ? chnoMatch[1] : null,
                    source: sourceMatch ? sourceMatch[1] : 'Default',
                    displayName: displayName,
                    url: nextLine
                });
                i++; // Skip the URL line in the next iteration
            }
        }
    }
    return channels;
}

module.exports = { parseM3U, processAndMergeSources };
