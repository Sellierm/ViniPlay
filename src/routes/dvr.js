// Routes: DVR timeshift, scheduling, jobs, recordings and storage.
'use strict';

const express = require('express');
const fs = require('fs');
const path = require('path');
const disk = require('diskusage');
const { DVR_DIR } = require('../config');
const { db } = require('../db');
const { broadcastDvrUpdate, checkForConflicts, remuxTsToMp4, scheduleDvrJob, stopRecording } = require('../dvr/recorder');
const { activeTimeshiftSessions, cleanupTimeshiftSession, getOrCreateTimeshiftSession, sendFormattedTimeshiftPlaylist } = require('../dvr/timeshift');
const { requireAuth, requireDvrAccess } = require('../middleware/auth');
const { getSettings } = require('../settings');
const { activeDvrJobs } = require('../state');

const router = express.Router();

// HEAD request handler for HLS probe
router.head('/api/dvr/timeshift/:jobId/stream.m3u8', requireAuth, requireDvrAccess, (req, res) => {
    res.setHeader('Content-Type', 'application/vnd.apple.mpegurl');
    res.setHeader('Cache-Control', 'no-cache, no-store, must-revalidate');
    res.setHeader('Pragma', 'no-cache');
    res.setHeader('Expires', '0');
    res.setHeader('Access-Control-Allow-Origin', '*');
    res.status(200).end();
});

// Primary HLS Playlist endpoint
router.get('/api/dvr/timeshift/:jobId/stream.m3u8', requireAuth, requireDvrAccess, async (req, res) => {
    const { jobId } = req.params;
    const userId = req.session.userId;
    const query = req.session.isAdmin
        ? "SELECT filePath, status FROM dvr_jobs WHERE id = ?"
        : "SELECT filePath, status FROM dvr_jobs WHERE id = ? AND user_id = ?";
    const params = req.session.isAdmin ? [jobId] : [jobId, userId];

    db.get(query, params, async (err, job) => {
        if (err || !job) {
            return res.status(404).send('Recording job not found or not authorized.');
        }
        if (job.status !== 'recording' && job.status !== 'reconnecting') {
            return res.status(400).send('Cannot timeshift a recording that is not in progress.');
        }
        if (!job.filePath || !fs.existsSync(job.filePath)) {
            return res.status(404).send('Recording file not found on disk.');
        }

        try {
            const session = await getOrCreateTimeshiftSession(jobId, job.filePath);
            session.lastAccess = Date.now();
            if (!fs.existsSync(session.playlistPath)) {
                return res.status(503).send('Timeshift stream initializing, please retry.');
            }
            sendFormattedTimeshiftPlaylist(session.playlistPath, res);
        } catch (sessionErr) {
            console.error(`[DVR_TIMESHIFT] Error creating session for job ${jobId}:`, sessionErr);
            res.status(500).send('Error creating timeshift session.');
        }
    });
});

// Endpoint to serve segments (seg_*.ts) and stream.m3u8
router.get('/api/dvr/timeshift/:jobId/:file', requireAuth, requireDvrAccess, (req, res) => {
    const { jobId, file } = req.params;
    const session = activeTimeshiftSessions.get(jobId);
    const sessionDir = session ? session.dir : path.join(DVR_DIR, '.timeshift', String(jobId));

    if (session) {
        session.lastAccess = Date.now();
    }

    if (file === 'stream.m3u8') {
        const playlistPath = path.join(sessionDir, 'stream.m3u8');
        if (!fs.existsSync(playlistPath)) {
            return res.status(404).send('Timeshift stream not found.');
        }
        return sendFormattedTimeshiftPlaylist(playlistPath, res);
    }

    if (!/^seg_.*\.ts$/.test(file)) {
        return res.status(400).send('Invalid segment filename.');
    }

    const segPath = path.join(sessionDir, file);
    if (!fs.existsSync(segPath)) {
        return res.status(404).send('Segment not found.');
    }

    res.setHeader('Content-Type', 'video/mp2t');
    res.setHeader('Cache-Control', 'no-cache, no-store, must-revalidate');
    res.setHeader('Pragma', 'no-cache');
    res.setHeader('Expires', '0');
    res.setHeader('Access-Control-Allow-Origin', '*');
    fs.createReadStream(segPath).pipe(res);
});

// Endpoint to explicitly stop/clean up a timeshift session (stops processes, preserves directory)
router.post('/api/dvr/timeshift/:jobId/stop', requireAuth, requireDvrAccess, (req, res) => {
    const { jobId } = req.params;
    cleanupTimeshiftSession(jobId, false);
    res.json({ success: true });
});

// Legacy redirect for any old timeshift calls
router.get('/api/dvr/timeshift/:jobId', requireAuth, requireDvrAccess, (req, res) => {
    const { jobId } = req.params;
    res.redirect(`/api/dvr/timeshift/${jobId}/stream.m3u8`);
});


router.post('/api/dvr/schedule', requireAuth, requireDvrAccess, async (req, res) => {
    const { channelId, channelName, programTitle, programStart, programStop } = req.body;
    const settings = getSettings();
    const dvrSettings = settings.dvr || {};
    const preBuffer = (dvrSettings.preBufferMinutes || 0) * 60 * 1000;
    const postBuffer = (dvrSettings.postBufferMinutes || 0) * 60 * 1000;

    const plannedStart = new Date(new Date(programStart).getTime() - preBuffer).toISOString();
    const nowMs = Date.now();
    // If the program already started (or is starting right now), actual start time of recording is now!
    const effectiveStartTime = (new Date(plannedStart).getTime() < nowMs) ? new Date(nowMs).toISOString() : plannedStart;

    const newJob = {
        user_id: req.session.userId,
        channelId,
        channelName,
        programTitle,
        startTime: effectiveStartTime,
        programStart: programStart,
        endTime: new Date(new Date(programStop).getTime() + postBuffer).toISOString(),
        status: 'scheduled',
        profileId: dvrSettings.activeRecordingProfileId,
        userAgentId: settings.activeUserAgentId,
        preBufferMinutes: dvrSettings.preBufferMinutes || 0,
        postBufferMinutes: dvrSettings.postBufferMinutes || 0
    };

    const conflictingJobs = await checkForConflicts(newJob, req.session.userId);
    if (conflictingJobs.length > 0) {
        return res.status(409).json({ error: 'Recording conflict detected.', newJob, conflictingJobs });
    }

    db.run(`INSERT INTO dvr_jobs (user_id, channelId, channelName, programTitle, startTime, endTime, status, profileId, userAgentId, preBufferMinutes, postBufferMinutes, programStart)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
        [newJob.user_id, newJob.channelId, newJob.channelName, newJob.programTitle, newJob.startTime, newJob.endTime, newJob.status, newJob.profileId, newJob.userAgentId, newJob.preBufferMinutes, newJob.postBufferMinutes, newJob.programStart],
        function (err) {
            if (err) {
                console.error('[DVR_API] Error scheduling new recording:', err);
                return res.status(500).json({ error: 'Could not schedule recording.' });
            }
            const jobWithId = { ...newJob, id: this.lastID };
            scheduleDvrJob(jobWithId);
            res.status(201).json({ success: true, job: jobWithId });
        }
    );
});

router.post('/api/dvr/schedule/manual', requireAuth, requireDvrAccess, async (req, res) => {
    const { channelId, channelName, startTime, endTime } = req.body;
    const settings = getSettings();
    const dvrSettings = settings.dvr || {};

    const newJob = {
        user_id: req.session.userId,
        channelId,
        channelName,
        programTitle: `Manual Recording: ${channelName}`,
        startTime,
        endTime,
        status: 'scheduled',
        profileId: dvrSettings.activeRecordingProfileId,
        userAgentId: settings.activeUserAgentId,
        preBufferMinutes: 0,
        postBufferMinutes: 0
    };

    const conflictingJobs = await checkForConflicts(newJob, req.session.userId);
    if (conflictingJobs.length > 0) {
        return res.status(409).json({ error: 'Recording conflict detected.', newJob, conflictingJobs });
    }

    db.run(`INSERT INTO dvr_jobs (user_id, channelId, channelName, programTitle, startTime, endTime, status, profileId, userAgentId, preBufferMinutes, postBufferMinutes)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
        [newJob.user_id, newJob.channelId, newJob.channelName, newJob.programTitle, newJob.startTime, newJob.endTime, newJob.status, newJob.profileId, newJob.userAgentId, newJob.preBufferMinutes, newJob.postBufferMinutes],
        function (err) {
            if (err) return res.status(500).json({ error: 'Could not schedule recording.' });
            const jobWithId = { ...newJob, id: this.lastID };
            scheduleDvrJob(jobWithId);
            res.status(201).json({ success: true, job: jobWithId });
        }
    );
});

// MODIFIED: Endpoint logic to show all jobs to admin, or user's jobs to them.
router.get('/api/dvr/jobs', requireAuth, (req, res) => {
    if (req.session.isAdmin) {
        // Admins see all jobs, with username and recordedDuration if available
        const query = `
            SELECT j.*, u.username, r.durationSeconds as recordedDuration 
            FROM dvr_jobs j 
            JOIN users u ON j.user_id = u.id 
            LEFT JOIN dvr_recordings r ON r.job_id = j.id 
            ORDER BY j.startTime DESC`;
        db.all(query, [], (err, rows) => {
            if (err) return res.status(500).json({ error: 'Failed to retrieve all recording jobs.' });
            res.json(rows);
        });
    } else if (req.session.canUseDvr) {
        // Users with DVR access see only their own jobs
        const query = `
            SELECT j.*, r.durationSeconds as recordedDuration 
            FROM dvr_jobs j 
            LEFT JOIN dvr_recordings r ON r.job_id = j.id 
            WHERE j.user_id = ? 
            ORDER BY j.startTime DESC`;
        db.all(query, [req.session.userId], (err, rows) => {
            if (err) return res.status(500).json({ error: 'Failed to retrieve your recording jobs.' });
            // Add a username to be consistent with admin view
            const jobsWithUser = rows.map(r => ({ ...r, username: req.session.username }));
            res.json(jobsWithUser);
        });
    } else {
        // Users without DVR access see an empty list of scheduled jobs
        res.json([]);
    }
});

// MODIFIED: Endpoint to show all completed recordings to everyone.
router.get('/api/dvr/recordings', requireAuth, (req, res) => {
    // All authenticated users can see all completed recordings, with username
    const query = "SELECT r.*, u.username FROM dvr_recordings r JOIN users u ON r.user_id = u.id ORDER BY r.startTime DESC";
    db.all(query, [], (err, rows) => {
        if (err) return res.status(500).json({ error: 'Failed to retrieve recordings.' });
        const recordingsWithFilename = rows.map(r => ({ ...r, filename: path.basename(r.filePath) }));
        res.json(recordingsWithFilename);
    });
});

// Endpoint to on-demand remux a legacy .ts recording to seekable .mp4
router.post('/api/dvr/recordings/:id/remux', requireAuth, requireDvrAccess, async (req, res) => {
    const recordingId = req.params.id;
    db.get("SELECT * FROM dvr_recordings WHERE id = ?", [recordingId], async (err, recording) => {
        if (err || !recording) {
            return res.status(404).json({ error: 'Recording not found.' });
        }
        if (!recording.filePath.endsWith('.ts')) {
            return res.json({ success: true, filename: path.basename(recording.filePath), alreadyMp4: true });
        }
        if (!fs.existsSync(recording.filePath)) {
            return res.status(404).json({ error: 'Recording file missing on disk.' });
        }

        console.log(`[DVR_REMUX_API] Remuxing requested for recording #${recordingId} (${recording.filePath})`);
        const remuxRes = await remuxTsToMp4(recording.filePath);
        if (!remuxRes.success) {
            return res.status(500).json({ error: 'Failed to remux recording: ' + remuxRes.error });
        }

        db.run("UPDATE dvr_recordings SET filePath = ?, fileSizeBytes = ?, durationSeconds = COALESCE(?, durationSeconds) WHERE id = ?",
            [remuxRes.mp4Path, remuxRes.fileSizeBytes, remuxRes.durationSeconds, recordingId]);
        db.run("UPDATE dvr_jobs SET filePath = ? WHERE filePath = ?", [remuxRes.mp4Path, recording.filePath]);

        const newFilename = path.basename(remuxRes.mp4Path);
        res.json({
            success: true,
            filename: newFilename,
            durationSeconds: remuxRes.durationSeconds,
            fileSizeBytes: remuxRes.fileSizeBytes
        });
    });
});


// MODIFIED: Loosened permission to requireAuth, as non-DVR users now see the DVR page.
router.get('/api/dvr/storage', requireAuth, (req, res) => {
    // Only return storage info if user has DVR access, otherwise return empty state.
    if (!req.session.canUseDvr && !req.session.isAdmin) {
        return res.json({ total: 0, used: 0, percentage: 0 });
    }
    try {
        disk.check(DVR_DIR, (err, info) => {
            if (err) {
                console.error('[DVR_STORAGE] Error checking disk usage:', err);
                return res.status(500).json({ error: 'Could not get storage information.' });
            }
            const used = info.total - info.free;
            const percentage = Math.round((used / info.total) * 100);
            res.json({
                total: info.total,
                used: used,
                percentage: percentage
            });
        });
    } catch (e) {
        console.error('[DVR_STORAGE] Unhandled error in diskusage:', e);
        res.status(500).json({ error: 'Server error checking storage.' });
    }
});

router.delete('/api/dvr/jobs/all', requireAuth, requireDvrAccess, (req, res) => {
    const userId = req.session.userId;
    console.log(`[DVR_API] Clearing all scheduled/historical jobs for user ${userId}.`);

    db.all("SELECT id FROM dvr_jobs WHERE user_id = ? AND status = 'scheduled'", [userId], (err, scheduledJobs) => {
        if (err) {
            return res.status(500).json({ error: 'Could not fetch jobs to cancel.' });
        }
        scheduledJobs.forEach(job => {
            if (activeDvrJobs.has(job.id)) {
                activeDvrJobs.get(job.id)?.cancel();
                activeDvrJobs.delete(job.id);
            }
        });

        db.run("DELETE FROM dvr_jobs WHERE user_id = ?", [userId], function (err) {
            if (err) {
                return res.status(500).json({ error: 'Could not clear jobs from database.' });
            }
            res.json({ success: true, deletedCount: this.changes });
        });
    });
});

router.delete('/api/dvr/recordings/all', requireAuth, requireDvrAccess, (req, res) => {
    const userId = req.session.userId;
    console.log(`[DVR_API] Deleting all completed recordings for user ${userId}.`);

    db.all("SELECT id, filePath FROM dvr_recordings WHERE user_id = ?", [userId], (err, recordings) => {
        if (err) {
            return res.status(500).json({ error: 'Could not fetch recordings to delete.' });
        }

        recordings.forEach(rec => {
            if (fs.existsSync(rec.filePath)) {
                fs.unlink(rec.filePath, (unlinkErr) => {
                    if (unlinkErr) console.error(`[DVR_API] Failed to delete file ${rec.filePath}:`, unlinkErr);
                });
            }
        });

        db.run("DELETE FROM dvr_recordings WHERE user_id = ?", [userId], function (err) {
            if (err) {
                return res.status(500).json({ error: 'Could not clear recordings from database.' });
            }
            res.json({ success: true, deletedCount: this.changes });
        });
    });
});


router.delete('/api/dvr/jobs/:id', requireAuth, requireDvrAccess, (req, res) => {
    const { id } = req.params;
    const jobId = parseInt(id, 10);
    if (activeDvrJobs.has(jobId)) {
        activeDvrJobs.get(jobId)?.cancel();
        activeDvrJobs.delete(jobId);
    }
    stopRecording(jobId);
    // MODIFIED: Admin can cancel any job, user can only cancel their own.
    const query = req.session.isAdmin ? "UPDATE dvr_jobs SET status = 'cancelled' WHERE id = ?" : "UPDATE dvr_jobs SET status = 'cancelled' WHERE id = ? AND user_id = ?";
    const params = req.session.isAdmin ? [jobId] : [jobId, req.session.userId];

    db.run(query, params, function (err) {
        if (err) return res.status(500).json({ error: 'Could not cancel job.' });
        if (this.changes === 0) return res.status(404).json({ error: 'Job not found or not authorized to cancel.' });
        console.log(`[DVR_API] Cancelled job ${jobId}.`);
        res.json({ success: true });
    });
});

router.delete('/api/dvr/recordings/:id', requireAuth, requireDvrAccess, (req, res) => {
    const { id } = req.params;
    // MODIFIED: Admin can delete any recording, user can only delete their own.
    const query = req.session.isAdmin ? "SELECT filePath FROM dvr_recordings WHERE id = ?" : "SELECT filePath FROM dvr_recordings WHERE id = ? AND user_id = ?";
    const params = req.session.isAdmin ? [id] : [id, req.session.userId];

    db.get(query, params, (err, row) => {
        if (err || !row) return res.status(404).json({ error: 'Recording not found or not authorized.' });

        if (fs.existsSync(row.filePath)) {
            fs.unlink(row.filePath, (unlinkErr) => {
                if (unlinkErr) console.error(`[DVR_API] Failed to delete file ${row.filePath}:`, unlinkErr);
            });
        }
        db.run("DELETE FROM dvr_recordings WHERE id = ?", [id], (deleteErr) => {
            if (deleteErr) return res.status(500).json({ error: 'Failed to delete recording record.' });
            res.json({ success: true });
        });
    });
});

router.post('/api/dvr/jobs/:id/stop', requireAuth, requireDvrAccess, (req, res) => {
    const { id } = req.params;
    const jobId = parseInt(id, 10);
    console.log(`[DVR_API] Received request to stop recording for job ${jobId}.`);
    stopRecording(jobId);

    const actualEndTime = new Date().toISOString();
    // MODIFIED: Admin can stop any job, user can only stop their own.
    const query = req.session.isAdmin
        ? "UPDATE dvr_jobs SET status = 'completed', endTime = ? WHERE id = ?"
        : "UPDATE dvr_jobs SET status = 'completed', endTime = ? WHERE id = ? AND user_id = ?";
    const params = req.session.isAdmin ? [actualEndTime, jobId] : [actualEndTime, jobId, req.session.userId];

    db.run(query, params, function (err) {
        if (err) return res.status(500).json({ error: 'Could not update job status after stop.' });
        if (this.changes === 0) return res.status(404).json({ error: 'Job not found or not authorized to stop.' });
        broadcastDvrUpdate(req.session.userId, { jobId, status: 'completed', endTime: actualEndTime });
        res.json({ success: true, endTime: actualEndTime });
    });
});

router.put('/api/dvr/jobs/:id', requireAuth, requireDvrAccess, (req, res) => {
    const { id } = req.params;
    const { startTime, endTime } = req.body;
    if (!startTime || !endTime) {
        return res.status(400).json({ error: 'Both startTime and endTime are required.' });
    }

    // MODIFIED: Admin can edit any job, user can only edit their own.
    const getQuery = req.session.isAdmin ? "SELECT * from dvr_jobs WHERE id = ?" : "SELECT * from dvr_jobs WHERE id = ? AND user_id = ?";
    const getParams = req.session.isAdmin ? [id] : [id, req.session.userId];

    db.get(getQuery, getParams, (err, job) => {
        if (err) return res.status(500).json({ error: 'DB error fetching job.' });
        if (!job) return res.status(404).json({ error: 'Job not found or unauthorized.' });
        if (job.status !== 'scheduled') return res.status(400).json({ error: 'Only scheduled jobs can be modified.' });

        db.run("UPDATE dvr_jobs SET startTime = ?, endTime = ? WHERE id = ?", [startTime, endTime, id], function (err) {
            if (err) return res.status(500).json({ error: 'Could not update job.' });

            const updatedJob = { ...job, startTime, endTime };
            scheduleDvrJob(updatedJob);

            console.log(`[DVR_API] Updated and rescheduled job ${id}.`);
            res.json({ success: true, job: updatedJob });
        });
    });
});

router.delete('/api/dvr/jobs/:id/history', requireAuth, requireDvrAccess, (req, res) => {
    const { id } = req.params;
    // MODIFIED: Admin can delete any job history, user can only delete their own.
    const query = req.session.isAdmin ? "SELECT status FROM dvr_jobs WHERE id = ?" : "SELECT status FROM dvr_jobs WHERE id = ? AND user_id = ?";
    const params = req.session.isAdmin ? [id] : [id, req.session.userId];

    db.get(query, params, (err, job) => {
        if (err || !job) {
            return res.status(404).json({ error: 'Job not found or unauthorized.' });
        }
        if (['error', 'cancelled', 'completed'].includes(job.status)) {
            db.run("DELETE FROM dvr_jobs WHERE id = ?", [id], function (err) {
                if (err) return res.status(500).json({ error: 'Could not delete job history.' });
                console.log(`[DVR_API] Deleted job history for job ${id}.`);
                res.json({ success: true });
            });
        } else {
            return res.status(400).json({ error: 'Only completed, cancelled, or error jobs can be removed from history.' });
        }
    });
});

module.exports = router;
