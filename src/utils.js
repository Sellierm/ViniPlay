// Small helpers: client IP/platform parsing, media type inference, URL fetching.
'use strict';

const http = require('http');
const https = require('https');

function cleanClientIp(ip) {
    if (!ip) return 'Unknown';
    let cleaned = String(ip).trim();
    if (cleaned.startsWith('::ffff:')) {
        cleaned = cleaned.substring(7);
    }
    if (cleaned === '::1') return '127.0.0.1';
    return cleaned;
}

function parseClientPlatform(ua = '') {
    if (!ua) return 'Web Client';
    const s = String(ua);
    let os = 'Web';
    if (/Android\s+TV|BRAVIA|AFTM|AFTT|AFTS|AFTB|Shield/i.test(s)) os = 'Android TV';
    else if (/CrKey|Chromecast/i.test(s)) os = 'Chromecast';
    else if (/iPhone|iPod/i.test(s)) os = 'iOS';
    else if (/iPad/i.test(s)) os = 'iPadOS';
    else if (/Android/i.test(s)) os = 'Android';
    else if (/Macintosh|Mac OS X/i.test(s)) os = 'macOS';
    else if (/Windows NT/i.test(s)) os = 'Windows';
    else if (/CrOS/i.test(s)) os = 'ChromeOS';
    else if (/Linux/i.test(s)) os = 'Linux';

    let browser = '';
    if (/VLC/i.test(s)) browser = 'VLC';
    else if (/Lavf|FFmpeg/i.test(s)) browser = 'FFmpeg';
    else if (/Edg\//i.test(s)) browser = 'Edge';
    else if (/OPR\/|Opera/i.test(s)) browser = 'Opera';
    else if (/Firefox\//i.test(s)) browser = 'Firefox';
    else if (/Chrome\//i.test(s) && !/Edg\//i.test(s)) browser = 'Chrome';
    else if (/Safari\//i.test(s) && !/Chrome\//i.test(s)) browser = 'Safari';

    return browser ? `${os} • ${browser}` : os;
}

function inferStreamMediaType({ mediaType, vodName, channelId, channelName, streamUrl }) {
    const valid = ['live', 'movie', 'series', 'dvr'];
    if (mediaType && valid.includes(String(mediaType).toLowerCase())) {
        return String(mediaType).toLowerCase();
    }
    const urlStr = String(streamUrl || '');
    const titleStr = String(vodName || channelName || '');
    if (urlStr.startsWith('/dvr/') || urlStr.includes('/api/dvr/timeshift/')) return 'dvr';
    if (/S\d{1,2}\s*E\d{1,3}/i.test(titleStr) || /\/series\//i.test(urlStr)) return 'series';
    if (vodName || /\/movie\//i.test(urlStr) || (!channelId && /\.(mp4|mkv|avi|m4v)(\?|$)/i.test(urlStr))) return 'movie';
    return 'live';
}


// ... existing helper functions (fetchUrlContent, parseEpgTime, processAndMergeSources) remain the same ...

function fetchUrlContent(url, options = {}, asBuffer = false) { // <-- MODIFIED
    return new Promise((resolve, reject) => {
        const protocol = url.startsWith('https') ? https : http;
        const TIMEOUT_DURATION = 60000;
        console.log(`[FETCH] Attempting to fetch URL content: ${url} (Timeout: ${TIMEOUT_DURATION / 1000}s)`);

        const request = protocol.get(url, { timeout: TIMEOUT_DURATION, ...options }, (res) => { // <-- MODIFIED
            if (res.statusCode >= 300 && res.statusCode < 400 && res.headers.location) {
                console.log(`[FETCH] Redirecting to: ${res.headers.location}`);
                request.abort();
                // Pass the asBuffer flag through redirects
                return fetchUrlContent(new URL(res.headers.location, url).href, options, asBuffer).then(resolve, reject);
            }
            if (res.statusCode !== 200) {
                console.error(`[FETCH] Failed to fetch ${url}: Status Code ${res.statusCode}`);
                return reject(new Error(`Failed to fetch: Status Code ${res.statusCode}`));
            }

            if (asBuffer) {
                const chunks = [];
                res.on('data', (chunk) => chunks.push(chunk));
                res.on('end', () => {
                    console.log(`[FETCH] Successfully fetched content as buffer from: ${url}`);
                    resolve(Buffer.concat(chunks));
                });
            } else {
                let data = '';
                res.setEncoding('utf8');
                res.on('data', (chunk) => { data += chunk; });
                res.on('end', () => {
                    console.log(`[FETCH] Successfully fetched content from: ${url}`);
                    resolve(data);
                });
            }
        });

        request.on('timeout', () => {
            request.destroy();
            const timeoutError = new Error(`Request to ${url} timed out after ${TIMEOUT_DURATION / 1000} seconds.`);
            console.error(`[FETCH] ${timeoutError.message}`);
            reject(timeoutError);
        });

        request.on('error', (err) => {
            console.error(`[FETCH] Network error fetching ${url}: ${err.message}`);
            reject(err);
        });
    });
}

module.exports = { cleanClientIp, parseClientPlatform, inferStreamMediaType, fetchUrlContent };
