// Routes: cross-device watch progress.
'use strict';

const express = require('express');
const bodyParser = require('body-parser');
const { db } = require('../db');
const { requireAuth } = require('../middleware/auth');

const router = express.Router();

// --- NEW: Watch Progress Endpoints (Cross-Device Resume) ---
router.get('/api/progress/:contentType/:contentId', requireAuth, (req, res) => {
    const { contentType, contentId } = req.params;
    const userId = req.session.userId;

    db.get(
        `SELECT progress_seconds, duration_seconds, updated_at FROM watch_progress WHERE user_id = ? AND content_type = ? AND content_id = ?`,
        [userId, contentType, String(contentId)],
        (err, row) => {
            if (err) {
                console.error('[WATCH_PROGRESS] Error querying progress:', err);
                return res.status(500).json({ error: 'Database error' });
            }
            if (row) {
                return res.json(row);
            }
            // Fallback for DVR completed recordings: check if user watched it previously as an in-progress live timeshift job
            if (contentType === 'dvr_recording') {
                db.get("SELECT job_id FROM dvr_recordings WHERE id = ? OR filePath LIKE ?", [contentId, `%${contentId}%`], (jErr, rec) => {
                    if (!jErr && rec && rec.job_id) {
                        db.get(
                            `SELECT progress_seconds, duration_seconds, updated_at FROM watch_progress WHERE user_id = ? AND content_type = 'dvr_job' AND content_id = ?`,
                            [userId, String(rec.job_id)],
                            (tjErr, jobRow) => {
                                if (!tjErr && jobRow) {
                                    return res.json(jobRow);
                                }
                                return res.json(null);
                            }
                        );
                    } else {
                        return res.json(null);
                    }
                });
            } else {
                res.json(null);
            }
        }
    );
});

router.post('/api/progress', requireAuth, bodyParser.text({ type: ['text/*', 'application/json'] }), (req, res) => {
    const userId = req.session.userId;
    let data = req.body;
    if (typeof data === 'string') {
        try {
            data = JSON.parse(data);
        } catch (e) {
            return res.status(400).json({ error: 'Invalid JSON payload' });
        }
    }
    if (!data) return res.status(400).json({ error: 'Payload missing' });

    const { contentType, contentId, progressSeconds, durationSeconds } = data;
    if (!contentType || !contentId) {
        return res.status(400).json({ error: 'contentType and contentId are required' });
    }

    const progSec = Math.max(0, parseFloat(progressSeconds) || 0);
    const durSec = Math.max(0, parseFloat(durationSeconds) || 0);

    // If progress is 0 or completed (>95% of total duration), remove record so it starts fresh next time
    if (progSec <= 0 || (durSec > 0 && (progSec / durSec) >= 0.95)) {
        db.run(
            `DELETE FROM watch_progress WHERE user_id = ? AND content_type = ? AND content_id = ?`,
            [userId, contentType, String(contentId)],
            (err) => {
                if (err) console.error('[WATCH_PROGRESS] Error clearing progress:', err);
                res.json({ success: true, cleared: true });
            }
        );
    } else {
        db.run(
            `INSERT INTO watch_progress (user_id, content_type, content_id, progress_seconds, duration_seconds, updated_at)
             VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
             ON CONFLICT(user_id, content_type, content_id) DO UPDATE SET
                progress_seconds = excluded.progress_seconds,
                duration_seconds = excluded.duration_seconds,
                updated_at = CURRENT_TIMESTAMP`,
            [userId, contentType, String(contentId), progSec, durSec],
            (err) => {
                if (err) {
                    console.error('[WATCH_PROGRESS] Error saving progress:', err);
                    return res.status(500).json({ error: 'Database error' });
                }
                res.json({ success: true, progressSeconds: progSec, durationSeconds: durSec });
            }
        );
    }
});

router.delete('/api/progress/:contentType/:contentId', requireAuth, (req, res) => {
    const { contentType, contentId } = req.params;
    const userId = req.session.userId;
    db.run(
        `DELETE FROM watch_progress WHERE user_id = ? AND content_type = ? AND content_id = ?`,
        [userId, contentType, String(contentId)],
        (err) => {
            if (err) {
                console.error('[WATCH_PROGRESS] Error deleting progress:', err);
                return res.status(500).json({ error: 'Database error' });
            }
            res.json({ success: true });
        }
    );
});

module.exports = router;
