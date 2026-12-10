// DVR live timeshift (chase play) HLS sessions.
'use strict';

const { spawn } = require('child_process');
const fs = require('fs');
const path = require('path');
const { DVR_DIR } = require('../config');

// --- DVR API Endpoints (MODIFIED & NEW) ---
// ... existing DVR API Endpoints ...

// --- DVR Live Timeshift & Chase Play Session Manager ---
const activeTimeshiftSessions = new Map(); // jobId -> { tailProc, ffmpegProc, dir, playlistPath, lastAccess }

function cleanupTimeshiftSession(jobId, deleteDirectory = false) {
    const session = activeTimeshiftSessions.get(jobId);
    if (!session) {
        if (deleteDirectory) {
            const sessionDir = path.join(DVR_DIR, '.timeshift', String(jobId));
            try {
                if (fs.existsSync(sessionDir)) {
                    fs.rmSync(sessionDir, { recursive: true, force: true });
                    console.log(`[DVR_TIMESHIFT] Removed timeshift directory on completion/deletion: ${sessionDir}`);
                }
            } catch (e) { }
        }
        return;
    }

    console.log(`[DVR_TIMESHIFT] Cleaning up timeshift session for job ${jobId} (deleteDirectory: ${deleteDirectory})`);
    try {
        if (session.tailProc) {
            session.tailProc.kill('SIGTERM');
            try { session.tailProc.kill('SIGKILL'); } catch (e) { }
        }
        if (session.ffmpegProc) {
            session.ffmpegProc.kill('SIGTERM');
            try { session.ffmpegProc.kill('SIGKILL'); } catch (e) { }
        }
    } catch (e) { }

    activeTimeshiftSessions.delete(jobId);

    if (deleteDirectory) {
        setTimeout(() => {
            try {
                if (session.dir && fs.existsSync(session.dir)) {
                    fs.rmSync(session.dir, { recursive: true, force: true });
                    console.log(`[DVR_TIMESHIFT] Removed temporary timeshift directory: ${session.dir}`);
                }
            } catch (e) {
                console.warn(`[DVR_TIMESHIFT] Could not remove timeshift dir ${session.dir}:`, e.message);
            }
        }, 1500);
    }
}

async function getOrCreateTimeshiftSession(jobId, filePath) {
    let session = activeTimeshiftSessions.get(jobId);
    if (session) {
        session.lastAccess = Date.now();
        return session;
    }

    const sessionDir = path.join(DVR_DIR, '.timeshift', String(jobId));
    try {
        // ALWAYS purge any stale files before starting a brand new timeshift session
        if (fs.existsSync(sessionDir)) {
            fs.rmSync(sessionDir, { recursive: true, force: true });
            console.log(`[DVR_TIMESHIFT] Purged stale directory before creating session: ${sessionDir}`);
        }
        fs.mkdirSync(sessionDir, { recursive: true, mode: 0o777 });
    } catch (e) {
        console.warn(`[DVR_TIMESHIFT] Error creating clean sessionDir ${sessionDir}:`, e.message);
    }

    const sessionToken = Date.now().toString(36);
    const playlistPath = path.join(sessionDir, 'stream.m3u8');
    const segmentPattern = path.join(sessionDir, `seg_${sessionToken}_%05d.ts`);

    console.log(`[DVR_TIMESHIFT] Spawning timeshift HLS session for job ${jobId} (token: ${sessionToken}) from ${filePath}...`);

    // Use tail -c +1 -f to follow the growing TS file from the beginning
    const tailProc = spawn('tail', ['-c', '+1', '-f', filePath]);
    const ffmpegArgs = [
        '-y',
        '-f', 'mpegts',
        '-i', 'pipe:0',
        '-c', 'copy',
        '-f', 'hls',
        '-hls_time', '4',
        '-hls_list_size', '0',
        '-hls_playlist_type', 'event',
        '-hls_flags', 'append_list+omit_endlist',
        '-hls_segment_filename', segmentPattern,
        playlistPath
    ];
    const ffmpegProc = spawn('ffmpeg', ffmpegArgs);
    tailProc.stdout.pipe(ffmpegProc.stdin);

    tailProc.on('error', (err) => console.error(`[DVR_TIMESHIFT][${jobId}] Tail error:`, err.message));
    ffmpegProc.on('error', (err) => console.error(`[DVR_TIMESHIFT][${jobId}] FFmpeg error:`, err.message));

    session = {
        jobId,
        sessionToken,
        tailProc,
        ffmpegProc,
        dir: sessionDir,
        playlistPath,
        lastAccess: Date.now()
    };
    activeTimeshiftSessions.set(jobId, session);

    // Wait until stream.m3u8 is created and has initial playlist content (up to 4000ms)
    const startTime = Date.now();
    while (Date.now() - startTime < 4000) {
        if (fs.existsSync(playlistPath)) {
            try {
                const stat = fs.statSync(playlistPath);
                if (stat.size > 50) break;
            } catch (e) { }
        }
        await new Promise(r => setTimeout(r, 100));
    }

    return session;
}

// Janitor: reap inactive timeshift sessions after 5 minutes of no client activity (stop processes, keep directory)
setInterval(() => {
    const now = Date.now();
    for (const [jobId, session] of activeTimeshiftSessions.entries()) {
        if (now - session.lastAccess > 300000) {
            console.log(`[DVR_TIMESHIFT] Timeshift session for job ${jobId} idle for > 5 min. Stopping background processes.`);
            cleanupTimeshiftSession(jobId, false);
        }
    }
}, 30000);

// Helper to format and serve M3U8 with #EXT-X-START:TIME-OFFSET=0
function sendFormattedTimeshiftPlaylist(playlistPath, res) {
    try {
        let playlist = fs.readFileSync(playlistPath, 'utf-8');
        if (!playlist.includes('#EXT-X-START')) {
            playlist = playlist.replace(/(#EXT-X-PLAYLIST-TYPE:EVENT\r?\n)/, '$1#EXT-X-START:TIME-OFFSET=0,PRECISE=YES\n');
        }
        res.setHeader('Content-Type', 'application/vnd.apple.mpegurl');
        res.setHeader('Cache-Control', 'no-cache, no-store, must-revalidate');
        res.setHeader('Pragma', 'no-cache');
        res.setHeader('Expires', '0');
        res.setHeader('Access-Control-Allow-Origin', '*');
        res.send(playlist);
    } catch (e) {
        res.status(500).send('Error reading timeshift playlist.');
    }
}

module.exports = { cleanupTimeshiftSession, activeTimeshiftSessions, getOrCreateTimeshiftSession, sendFormattedTimeshiftPlaylist };
