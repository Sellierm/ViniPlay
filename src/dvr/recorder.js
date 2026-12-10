// DVR engine: recording supervisor, scheduling, conflicts and cleanup.
'use strict';

const { spawn, execFile } = require('child_process');
const fs = require('fs');
const path = require('path');
const schedule = require('node-schedule');
const { DVR_DIR, LIVE_CHANNELS_M3U_PATH } = require('../config');
const { db } = require('../db');
const { cleanupTimeshiftSession } = require('./timeshift');
const { sendSseEvent } = require('../events');
const { buildSafeFfmpegArgs, isValidHttpStreamUrl } = require('../security');
const { getSettings } = require('../settings');
const { parseM3U } = require('../sources/process');
const { activeDvrJobs, activeDvrSupervisors, activeRedirectStreams, activeStreamProcesses, runningFFmpegProcesses, sseClients } = require('../state');

// --- DVR Engine & Resilient Supervisor ---

async function getMediaDurationSeconds(filePath) {
    return new Promise((resolve) => {
        if (!filePath || typeof filePath !== 'string' || !fs.existsSync(filePath)) return resolve(null);
        const args = [
            '-v', 'error',
            '-show_entries', 'format=duration',
            '-of', 'default=noprint_wrappers=1:nokey=1',
            '-i', filePath
        ];
        execFile('ffprobe', args, { timeout: 10000, windowsHide: true }, (error, stdout) => {
            if (error || !stdout) {
                return resolve(null);
            }
            const duration = parseFloat(stdout.trim());
            if (!isNaN(duration) && duration > 0) {
                resolve(Math.round(duration));
            } else {
                resolve(null);
            }
        });
    });
}

async function remuxTsToMp4(tsFilePath) {
    return new Promise((resolve) => {
        if (!tsFilePath || !fs.existsSync(tsFilePath)) {
            return resolve({ success: false, error: 'File does not exist' });
        }
        if (!tsFilePath.endsWith('.ts')) {
            return resolve({ success: false, error: 'File is not a TS file' });
        }

        const mp4Path = tsFilePath.replace(/\.ts$/i, '.mp4');
        console.log(`[DVR_REMUX] Starting fast remux: ${tsFilePath} -> ${mp4Path}`);
        const startTime = Date.now();

        // -c:v copy (zero video transcoding, 100% speed, 0% CPU)
        // -c:a aac (universal browser audio playback compatibility for MP2/AC3 audio)
        // -movflags +faststart (places moov index at start for instant HTTP Range scrubbing)
        const args = [
            '-y',
            '-i', tsFilePath,
            '-c:v', 'copy',
            '-c:a', 'aac',
            '-movflags', '+faststart',
            mp4Path
        ];

        const ffmpegProcess = spawn('ffmpeg', args);
        let stderrOutput = '';

        ffmpegProcess.stderr.on('data', (data) => {
            stderrOutput += data.toString();
        });

        ffmpegProcess.on('error', (err) => {
            console.error(`[DVR_REMUX] FFmpeg process error:`, err.message);
            resolve({ success: false, error: err.message });
        });

        ffmpegProcess.on('close', async (code) => {
            const elapsedSec = ((Date.now() - startTime) / 1000).toFixed(1);
            if (code === 0 && fs.existsSync(mp4Path)) {
                try {
                    const stats = fs.statSync(mp4Path);
                    if (stats.size > 1024 * 1024) { // > 1MB
                        fs.chmodSync(mp4Path, 0o666);
                        // Delete the original TS file to guarantee zero duplicate storage
                        try {
                            fs.unlinkSync(tsFilePath);
                            console.log(`[DVR_REMUX] Successfully remuxed in ${elapsedSec}s and unlinked original TS file: ${tsFilePath}`);
                        } catch (unlinkErr) {
                            console.warn(`[DVR_REMUX] Failed to delete original TS file:`, unlinkErr.message);
                        }
                        const probedDuration = await getMediaDurationSeconds(mp4Path);
                        return resolve({
                            success: true,
                            mp4Path,
                            fileSizeBytes: stats.size,
                            durationSeconds: probedDuration
                        });
                    }
                } catch (statErr) {
                    console.error(`[DVR_REMUX] Stat error on remuxed MP4:`, statErr.message);
                }
            }

            console.error(`[DVR_REMUX] Remux failed with code ${code}. Stderr: ${stderrOutput.slice(-300)}`);
            // Cleanup partial mp4 if it exists
            if (fs.existsSync(mp4Path)) {
                try { fs.unlinkSync(mp4Path); } catch (e) { }
            }
            resolve({ success: false, error: `FFmpeg exited with code ${code}` });
        });
    });
}

function broadcastDvrUpdate(userId, data) {
    try {
        if (userId) {
            sendSseEvent(userId, 'dvr-update', data);
        }
        for (const clientUserId of sseClients.keys()) {
            if (clientUserId !== userId) {
                sendSseEvent(clientUserId, 'dvr-update', data);
            }
        }
    } catch (e) {
        console.warn('[DVR] Error broadcasting dvr-update:', e.message);
    }
}

class DvrSupervisor {
    constructor(job, channel, recProfile, userAgent, fullFilePath, settings) {
        this.job = job;
        this.channel = channel;
        this.recProfile = recProfile;
        this.userAgent = userAgent;
        this.fullFilePath = fullFilePath;
        this.settings = settings;
        this.isTs = !recProfile.command.includes('-f mp4');

        this.ffmpegProcess = null;
        this.fileWriteStream = null;
        this.isStoppedIntentionally = false;
        this.retryCount = 0;
        this.maxRetries = 5;
        this.retryTimer = null;
        this.watchdogInterval = null;
        this.lastDataReceivedAt = Date.now();
        this.totalBytesWritten = 0;
        this.actualStartTime = new Date();
        this.lastErrorOutput = '';
        this.isReconnecting = false;
    }

    async start() {
        if (!fs.existsSync(DVR_DIR)) {
            fs.mkdirSync(DVR_DIR, { recursive: true });
        }

        // Clean up any stale timeshift directory for this job ID so no old segments persist
        const staleTimeshiftDir = path.join(DVR_DIR, '.timeshift', String(this.job.id));
        try {
            if (fs.existsSync(staleTimeshiftDir)) {
                fs.rmSync(staleTimeshiftDir, { recursive: true, force: true });
                console.log(`[DVR_SUPERVISOR][${this.job.id}] Purged stale timeshift directory: ${staleTimeshiftDir}`);
            }
        } catch (e) { }

        // If this is a fresh start (not a smart restart recovery on server reboot), ensure the target file is clean
        const isRestartRecovery = this.job.status === 'recording' || this.job.status === 'reconnecting';
        if (!isRestartRecovery && fs.existsSync(this.fullFilePath)) {
            try {
                fs.unlinkSync(this.fullFilePath);
                console.log(`[DVR_SUPERVISOR][${this.job.id}] Removed stale target file prior to fresh start: ${this.fullFilePath}`);
            } catch (e) { }
        }

        if (this.isTs) {
            try {
                this.fileWriteStream = fs.createWriteStream(this.fullFilePath, { flags: 'a', mode: 0o666 });
                this.fileWriteStream.on('error', (err) => {
                    console.error(`[DVR_SUPERVISOR][${this.job.id}] WriteStream error:`, err.message);
                });
            } catch (err) {
                console.error(`[DVR_SUPERVISOR][${this.job.id}] Could not create write stream:`, err.message);
            }
        }

        this.startWatchdog();
        await this.spawnProcess();
    }

    resolveStreamUrl() {
        try {
            if (fs.existsSync(LIVE_CHANNELS_M3U_PATH)) {
                const channels = parseM3U(fs.readFileSync(LIVE_CHANNELS_M3U_PATH, 'utf-8'));
                const freshChannel = channels.find(c => c.id === this.job.channelId);
                if (freshChannel && freshChannel.url) {
                    return freshChannel.url;
                }
            }
        } catch (e) {
            console.warn(`[DVR_SUPERVISOR][${this.job.id}] Could not re-read channels M3U:`, e.message);
        }
        return this.channel.url;
    }

    async spawnProcess() {
        if (this.isStoppedIntentionally) return;

        const currentUrl = this.resolveStreamUrl();

        // Check if there are any active stream processes or redirect sessions for this streamUrl
        // that could cause tuner contention / cross-talk with IPTV proxies like Dispatcharr
        let hadConflictingStream = false;
        for (const [streamKey, streamInfo] of activeStreamProcesses.entries()) {
            if (streamKey.includes(currentUrl)) {
                console.log(`[DVR_SUPERVISOR][${this.job.id}] Found active conflicting stream for URL ${currentUrl}. Terminating to free upstream tuner.`);
                try {
                    streamInfo.process.kill('SIGKILL');
                    activeStreamProcesses.delete(streamKey);
                    hadConflictingStream = true;
                } catch (e) { }
            }
        }
        for (const [streamKey, redirectInfo] of activeRedirectStreams.entries()) {
            if (streamKey.includes(currentUrl)) {
                console.log(`[DVR_SUPERVISOR][${this.job.id}] Found active conflicting redirect stream for URL ${currentUrl}. Closing.`);
                activeRedirectStreams.delete(streamKey);
                hadConflictingStream = true;
            }
        }

        if (hadConflictingStream) {
            // Brief yield to allow upstream IPTV proxy / socket to close cleanly
            await new Promise(r => setTimeout(r, 400));
        }

        if (!isValidHttpStreamUrl(currentUrl)) {
            console.error(`[DVR_SUPERVISOR][${this.job.id}] Refusing to spawn FFmpeg for invalid stream URL.`);
            this.handleProcessExit(1);
            return;
        }

        const fullCommand = `-v level+${this.settings.dvrLogLevel || 'warning'} ` + this.recProfile.command;
        const args = buildSafeFfmpegArgs(fullCommand, {
            '{streamUrl}': currentUrl,
            '{userAgent}': this.userAgent.value,
            '{filePath}': this.isTs ? 'pipe:1' : this.fullFilePath,
        });

        console.log(`[DVR_SUPERVISOR][${this.job.id}] Spawning FFmpeg (attempt ${this.retryCount + 1}/${this.maxRetries + 1}): ffmpeg ${args.join(' ')}`);

        try {
            this.ffmpegProcess = spawn('ffmpeg', args);
        } catch (err) {
            console.error(`[DVR_SUPERVISOR][${this.job.id}] Failed to spawn FFmpeg:`, err.message);
            this.handleProcessExit(1);
            return;
        }

        runningFFmpegProcesses.set(this.job.id, this.ffmpegProcess.pid);
        this.lastDataReceivedAt = Date.now();

        if (!this.actualStartTime) {
            this.actualStartTime = new Date();
        }
        const actualStartIso = this.actualStartTime.toISOString();
        db.run("UPDATE dvr_jobs SET status = 'recording', startTime = ?, actualStartTime = ?, ffmpeg_pid = ?, filePath = ? WHERE id = ?",
            [actualStartIso, actualStartIso, this.ffmpegProcess.pid, this.fullFilePath, this.job.id]);
        broadcastDvrUpdate(this.job.user_id, { jobId: this.job.id, status: 'recording', startTime: actualStartIso, actualStartTime: actualStartIso });

        if (this.isTs && this.ffmpegProcess.stdout && this.fileWriteStream) {
            this.ffmpegProcess.stdout.on('data', (chunk) => {
                this.lastDataReceivedAt = Date.now();
                this.totalBytesWritten += chunk.length;
                if (this.isReconnecting) {
                    this.isReconnecting = false;
                    db.run("UPDATE dvr_jobs SET status = 'recording' WHERE id = ?", [this.job.id]);
                    broadcastDvrUpdate(this.job.user_id, { jobId: this.job.id, status: 'recording' });
                }
            });
            this.ffmpegProcess.stdout.pipe(this.fileWriteStream, { end: false });
        }

        this.lastErrorOutput = '';
        this.ffmpegProcess.stderr.on('data', (data) => {
            const line = data.toString().trim();
            if (this.settings.dvrLogLevel === 'debug' || line.includes('Error') || line.includes('failed')) {
                console.log(`[FFMPEG_DVR][${this.job.id}] ${line}`);
            }
            this.lastErrorOutput += line + '\n';
        });

        this.ffmpegProcess.on('error', (err) => {
            console.error(`[DVR_SUPERVISOR][${this.job.id}] Process error:`, err.message);
            this.lastErrorOutput += `Process error: ${err.message}\n`;
        });

        this.ffmpegProcess.on('close', (code) => {
            console.log(`[DVR_SUPERVISOR][${this.job.id}] FFmpeg exited with code ${code}.`);
            runningFFmpegProcesses.delete(this.job.id);
            this.ffmpegProcess = null;
            this.handleProcessExit(code);
        });
    }

    startWatchdog() {
        this.stopWatchdog();
        this.watchdogInterval = setInterval(() => {
            if (this.isStoppedIntentionally || !this.ffmpegProcess) return;

            if (!this.isTs) {
                try {
                    if (fs.existsSync(this.fullFilePath)) {
                        const currentSize = fs.statSync(this.fullFilePath).size;
                        if (currentSize > this.totalBytesWritten) {
                            this.totalBytesWritten = currentSize;
                            this.lastDataReceivedAt = Date.now();
                        }
                    }
                } catch (e) { }
            }

            const timeSinceLastData = Date.now() - this.lastDataReceivedAt;
            if (timeSinceLastData > 25000) {
                console.warn(`[DVR_WATCHDOG][${this.job.id}] Silent stream stall detected! No data received for ${Math.round(timeSinceLastData / 1000)}s. Terminating stalled process to trigger reconnect...`);
                try {
                    this.ffmpegProcess.kill('SIGKILL');
                } catch (e) {
                    console.error(`[DVR_WATCHDOG][${this.job.id}] Error killing stalled process:`, e.message);
                }
            }
        }, 10000);
    }

    stopWatchdog() {
        if (this.watchdogInterval) {
            clearInterval(this.watchdogInterval);
            this.watchdogInterval = null;
        }
    }

    handleProcessExit(code) {
        if (this.isStoppedIntentionally) {
            this.finalizeRecording('completed');
            return;
        }

        const now = Date.now();
        const endTimeMs = new Date(this.job.endTime).getTime();

        if (now >= endTimeMs) {
            console.log(`[DVR_SUPERVISOR][${this.job.id}] Scheduled end time reached.`);
            this.finalizeRecording('completed');
            return;
        }

        const wasNormalExit = code === 0 || code === 255 || this.lastErrorOutput.includes('Exiting normally');
        if (wasNormalExit && now >= endTimeMs - 15000) {
            this.finalizeRecording('completed');
            return;
        }

        if (this.isTs && this.retryCount < this.maxRetries) {
            this.retryCount++;
            this.isReconnecting = true;
            const delayMs = Math.min(3000 * Math.pow(1.5, this.retryCount - 1), 15000);

            console.log(`[DVR_SUPERVISOR][${this.job.id}] Stream dropped unexpectedly. Reconnect attempt ${this.retryCount}/${this.maxRetries} in ${Math.round(delayMs / 1000)}s...`);

            db.run("UPDATE dvr_jobs SET status = 'reconnecting', ffmpeg_pid = NULL WHERE id = ?", [this.job.id]);
            broadcastDvrUpdate(this.job.user_id, { jobId: this.job.id, status: 'reconnecting' });

            this.retryTimer = setTimeout(() => {
                if (!this.isStoppedIntentionally) {
                    this.spawnProcess();
                }
            }, delayMs);
            return;
        }

        console.warn(`[DVR_SUPERVISOR][${this.job.id}] Stream dropped and maximum reconnect attempts (${this.maxRetries}) reached.`);
        this.finalizeRecording('interrupted');
    }

    async finalizeRecording(reason) {
        this.stopWatchdog();
        if (this.retryTimer) {
            clearTimeout(this.retryTimer);
            this.retryTimer = null;
        }
        activeDvrSupervisors.delete(this.job.id);
        cleanupTimeshiftSession(this.job.id, true);

        if (this.fileWriteStream) {
            try {
                this.fileWriteStream.end();
            } catch (e) { }
            this.fileWriteStream = null;
        }

        try {
            if (fs.existsSync(this.fullFilePath)) {
                fs.chmodSync(this.fullFilePath, 0o666);
            }
        } catch (e) {
            console.error(`[DVR_SUPERVISOR][${this.job.id}] Failed to set permissions:`, e.message);
        }

        let stats = null;
        try {
            if (fs.existsSync(this.fullFilePath)) {
                stats = fs.statSync(this.fullFilePath);
            }
        } catch (e) {
            console.error(`[DVR_SUPERVISOR][${this.job.id}] File stat failed:`, e.message);
        }

        if (stats && stats.size > 2 * 1024 * 1024) {
            let finalFilePath = this.fullFilePath;
            let finalSizeBytes = stats.size;
            let durationSeconds = await getMediaDurationSeconds(this.fullFilePath);
            const wallClockDuration = Math.max(1, Math.round((Date.now() - new Date(this.job.startTime).getTime()) / 1000));

            // If recorded in TS format, fast-remux to MP4 for native browser seeking & zero duplicate storage
            if (this.isTs && this.fullFilePath.endsWith('.ts')) {
                console.log(`[DVR_SUPERVISOR][${this.job.id}] Remuxing completed TS recording to seekable MP4...`);
                const remuxResult = await remuxTsToMp4(this.fullFilePath);
                if (remuxResult.success) {
                    finalFilePath = remuxResult.mp4Path;
                    finalSizeBytes = remuxResult.fileSizeBytes;
                    if (remuxResult.durationSeconds) {
                        durationSeconds = remuxResult.durationSeconds;
                    }
                    console.log(`[DVR_SUPERVISOR][${this.job.id}] Remux complete: ${finalFilePath}`);
                } else {
                    console.warn(`[DVR_SUPERVISOR][${this.job.id}] Remux failed (${remuxResult.error}), retaining original TS file.`);
                }
            }

            if (!durationSeconds) durationSeconds = wallClockDuration;

            // Calculate actualEndTime and actualStartTime accurately
            const scheduledEndMs = new Date(this.job.endTime).getTime();
            const nowMs = Date.now();
            let actualEndTime = this.job.endTime;
            if (reason === 'manual' || reason === 'stopped' || reason === 'interrupted' || nowMs < scheduledEndMs) {
                actualEndTime = new Date(nowMs).toISOString();
            }

            let actualStartTime = (this.actualStartTime instanceof Date) ? this.actualStartTime.toISOString() : (this.job.startTime || new Date().toISOString());
            if (durationSeconds > 0) {
                const endMs = new Date(actualEndTime).getTime();
                actualStartTime = new Date(endMs - (durationSeconds * 1000)).toISOString();
            }

            console.log(`[DVR_SUPERVISOR][${this.job.id}] Preserving recording (${(finalSizeBytes / (1024 * 1024)).toFixed(1)} MB, ${durationSeconds}s, reason: ${reason}, window: ${actualStartTime} -> ${actualEndTime}).`);

            db.run(`INSERT INTO dvr_recordings (job_id, user_id, channelName, programTitle, startTime, durationSeconds, fileSizeBytes, filePath) 
                    VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
                [this.job.id, this.job.user_id, this.job.channelName, this.job.programTitle, actualStartTime, durationSeconds, finalSizeBytes, finalFilePath],
                (insertErr) => {
                    if (insertErr) {
                        console.error(`[DVR_SUPERVISOR][${this.job.id}] Failed to insert into dvr_recordings:`, insertErr.message);
                    } else {
                        console.log(`[DVR_SUPERVISOR][${this.job.id}] Successfully logged to dvr_recordings.`);
                    }
                }
            );

            const finalStatus = 'completed';
            const errorMsg = reason === 'interrupted'
                ? `Recording completed partially (Stream dropped after ${this.retryCount} reconnect attempts).`
                : null;

            db.run("UPDATE dvr_jobs SET status = ?, startTime = ?, endTime = ?, ffmpeg_pid = NULL, filePath = ?, errorMessage = ? WHERE id = ?", [finalStatus, actualStartTime, actualEndTime, finalFilePath, errorMsg, this.job.id]);
            broadcastDvrUpdate(this.job.user_id, { jobId: this.job.id, status: finalStatus, startTime: actualStartTime, endTime: actualEndTime, errorMessage: errorMsg });
        } else {
            const errMsg = `Recording failed or file too small (<2MB). Reason: ${reason}. Output: ${this.lastErrorOutput.slice(-500)}`;
            console.error(`[DVR_SUPERVISOR][${this.job.id}] ${errMsg}`);
            db.run("UPDATE dvr_jobs SET status = 'error', ffmpeg_pid = NULL, errorMessage = ? WHERE id = ?", [errMsg, this.job.id]);
            broadcastDvrUpdate(this.job.user_id, { jobId: this.job.id, status: 'error', errorMessage: errMsg });

            if (stats && stats.size <= 2 * 1024 * 1024) {
                try {
                    fs.unlinkSync(this.fullFilePath);
                    console.log(`[DVR_SUPERVISOR][${this.job.id}] Cleaned up small/failed file: ${this.fullFilePath}`);
                } catch (e) { }
            }
        }
    }

    stop() {
        console.log(`[DVR_SUPERVISOR][${this.job.id}] Stopping supervisor intentionally.`);
        this.isStoppedIntentionally = true;
        this.stopWatchdog();
        if (this.retryTimer) {
            clearTimeout(this.retryTimer);
            this.retryTimer = null;
        }

        if (this.ffmpegProcess) {
            try {
                this.ffmpegProcess.kill('SIGINT');
            } catch (e) {
                try { this.ffmpegProcess.kill('SIGKILL'); } catch (e2) { }
            }
        } else {
            this.finalizeRecording('stopped');
        }
    }
}

function stopRecording(jobId) {
    cleanupTimeshiftSession(jobId, true);
    const supervisor = activeDvrSupervisors.get(jobId);
    if (supervisor) {
        console.log(`[DVR] Stopping active supervisor for job ${jobId}.`);
        supervisor.stop();
    } else {
        const pid = runningFFmpegProcesses.get(jobId);
        if (pid) {
            console.log(`[DVR] Gracefully stopping recording for job ${jobId} (PID: ${pid}). Sending SIGINT.`);
            try {
                process.kill(pid, 'SIGINT');
            } catch (e) {
                console.error(`[DVR] Error sending SIGINT to ffmpeg process for job ${jobId}: ${e.message}. Trying SIGKILL.`);
                try { process.kill(pid, 'SIGKILL'); } catch (e2) { }
            }
        } else {
            console.warn(`[DVR] Cannot stop job ${jobId}: No running supervisor or ffmpeg process found.`);
        }
    }
}

async function startRecording(job) {
    console.log(`[DVR] Starting recording for job ${job.id}: "${job.programTitle}"`);
    const settings = getSettings();
    const allChannels = parseM3U(fs.existsSync(LIVE_CHANNELS_M3U_PATH) ? fs.readFileSync(LIVE_CHANNELS_M3U_PATH, 'utf-8') : '');
    const channel = allChannels.find(c => c.id === job.channelId);

    if (!channel) {
        const errorMsg = `Channel ID ${job.channelId} not found in M3U.`;
        console.error(`[DVR] Cannot start recording job ${job.id}: ${errorMsg}`);
        db.run("UPDATE dvr_jobs SET status = 'error', ffmpeg_pid = NULL, errorMessage = ? WHERE id = ?", [errorMsg, job.id]);
        broadcastDvrUpdate(job.user_id, { jobId: job.id, status: 'error', errorMessage: errorMsg });
        return;
    }

    const recProfile = (settings.dvr.recordingProfiles || []).find(p => p.id === job.profileId);
    if (!recProfile) {
        const errorMsg = `Recording profile ID "${job.profileId}" not found.`;
        console.error(`[DVR] Cannot start recording job ${job.id}: ${errorMsg}`);
        db.run("UPDATE dvr_jobs SET status = 'error', ffmpeg_pid = NULL, errorMessage = ? WHERE id = ?", [errorMsg, job.id]);
        broadcastDvrUpdate(job.user_id, { jobId: job.id, status: 'error', errorMessage: errorMsg });
        return;
    }

    const userAgent = (settings.userAgents || []).find(ua => ua.id === job.userAgentId) || { id: 'default', value: 'ViniPlay/1.0' };

    console.log(`[DVR] Using recording profile: "${recProfile.name}"`);

    const fileExtension = recProfile.command.includes('-f mp4') ? '.mp4' : '.ts';
    const safeFilename = `${job.id}_${job.programTitle.replace(/[^a-z0-9]/gi, '_').toLowerCase()}${fileExtension}`;
    const fullFilePath = path.join(DVR_DIR, safeFilename);

    if (activeDvrSupervisors.has(job.id)) {
        activeDvrSupervisors.get(job.id).stop();
    }

    const supervisor = new DvrSupervisor(job, channel, recProfile, userAgent, fullFilePath, settings);
    activeDvrSupervisors.set(job.id, supervisor);
    supervisor.start();
}

function scheduleDvrJob(job) {
    if (activeDvrJobs.has(job.id)) {
        const existing = activeDvrJobs.get(job.id);
        if (existing) {
            if (typeof existing.cancel === 'function') existing.cancel();
            if (existing.startJob) existing.startJob.cancel();
            if (existing.stopJob) existing.stopJob.cancel();
        }
        activeDvrJobs.delete(job.id);
    }

    const startTime = new Date(job.startTime);
    const endTime = new Date(job.endTime);
    const now = new Date();

    if (endTime <= now) {
        console.log(`[DVR] Job ${job.id} for "${job.programTitle}" is already in the past. Skipping schedule.`);
        if (job.status === 'scheduled') {
            db.run("UPDATE dvr_jobs SET status = 'error', errorMessage = 'Job was scheduled for a time in the past.' WHERE id = ?", [job.id]);
        }
        return;
    }

    let startJob = null;
    let stopJob = null;

    if (startTime > now) {
        startJob = schedule.scheduleJob(startTime, () => startRecording(job));
        console.log(`[DVR] Scheduled recording start for job ${job.id} at ${startTime}`);
    } else {
        startRecording(job);
    }

    stopJob = schedule.scheduleJob(endTime, () => stopRecording(job.id));
    console.log(`[DVR] Scheduled recording stop for job ${job.id} at ${endTime}`);

    activeDvrJobs.set(job.id, {
        startJob,
        stopJob,
        cancel: () => {
            if (startJob) startJob.cancel();
            if (stopJob) stopJob.cancel();
        }
    });
}


// ... existing functions ...

async function checkForConflicts(newJob, userId) {
    return new Promise((resolve, reject) => {
        const settings = getSettings();
        const maxConcurrent = settings.dvr?.maxConcurrentRecordings || 1;

        db.all("SELECT * FROM dvr_jobs WHERE user_id = ? AND status = 'scheduled'", [userId], (err, scheduledJobs) => {
            if (err) return reject(err);

            const newStart = new Date(newJob.startTime).getTime();
            const newEnd = new Date(newJob.endTime).getTime();

            const conflictingJobs = scheduledJobs.filter(existingJob => {
                const existingStart = new Date(existingJob.startTime).getTime();
                const existingEnd = new Date(existingJob.endTime).getTime();
                return newStart < existingEnd && newEnd > existingStart;
            });

            if (conflictingJobs.length >= maxConcurrent) {
                resolve(conflictingJobs);
            } else {
                resolve([]);
            }
        });
    });
}

async function autoDeleteOldRecordings() {
    console.log('[DVR_STORAGE] Running daily check for old recordings to delete.');
    db.all("SELECT id FROM users", [], (err, users) => {
        if (err) return console.error('[DVR_STORAGE] Could not fetch users for auto-delete check:', err);

        users.forEach(user => {
            db.get("SELECT value FROM user_settings WHERE user_id = ? AND key = 'dvr'", [user.id], (err, row) => {
                const settings = getSettings();
                const userDvrSettings = row ? { ...settings.dvr, ...JSON.parse(row.value) } : settings.dvr;

                const deleteDays = userDvrSettings.autoDeleteDays;
                if (!deleteDays || deleteDays <= 0) {
                    return;
                }

                const cutoffDate = new Date();
                cutoffDate.setDate(cutoffDate.getDate() - deleteDays);

                db.all("SELECT id, filePath FROM dvr_recordings WHERE user_id = ? AND startTime < ?", [user.id, cutoffDate.toISOString()], (err, recordingsToDelete) => {
                    if (err) return console.error(`[DVR_STORAGE] Error fetching old recordings for user ${user.id}:`, err);
                    if (recordingsToDelete.length > 0) {
                        console.log(`[DVR_STORAGE] Found ${recordingsToDelete.length} old recording(s) to delete for user ${user.id}.`);
                    }

                    recordingsToDelete.forEach(rec => {
                        if (fs.existsSync(rec.filePath)) {
                            fs.unlink(rec.filePath, (unlinkErr) => {
                                if (unlinkErr) {
                                    console.error(`[DVR_STORAGE] Failed to delete file ${rec.filePath}:`, unlinkErr);
                                } else {
                                    db.run("DELETE FROM dvr_recordings WHERE id = ?", [rec.id]);
                                    console.log(`[DVR_STORAGE] Deleted old recording file and DB record: ${rec.filePath}`);
                                }
                            });
                        } else {
                            db.run("DELETE FROM dvr_recordings WHERE id = ?", [rec.id]);
                        }
                    });
                });
            });
        });
    });
}

module.exports = { autoDeleteOldRecordings, remuxTsToMp4, broadcastDvrUpdate, stopRecording, scheduleDvrJob, checkForConflicts, getMediaDurationSeconds };
