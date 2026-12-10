// Routes: log files info, download, cleanup and client log upload.
'use strict';

const express = require('express');
const fs = require('fs');
const path = require('path');
const { LOGS_DIR } = require('../config');
const loggerModule = require('../logger');
const { requireAdmin, requireAuth } = require('../middleware/auth');

const router = express.Router();

// --- LOG MANAGEMENT API ENDPOINTS ---

/**
 * GET /api/logs/info
 * Returns statistics about current log files.
 */
router.get('/api/logs/info', requireAuth, requireAdmin, (req, res) => {
    try {
        const logFiles = fs.readdirSync(LOGS_DIR)
            .filter(file => file.startsWith('viniplay-') && file.endsWith('.log'))
            .map(file => {
                const filePath = path.join(LOGS_DIR, file);
                const stats = fs.statSync(filePath);
                return {
                    name: file,
                    size: stats.size,
                    mtime: stats.mtime
                };
            })
            .sort((a, b) => b.mtime - a.mtime);

        const totalSize = logFiles.reduce((sum, file) => sum + file.size, 0);
        const oldestFile = logFiles.length > 0 ? logFiles[logFiles.length - 1] : null;

        res.json({
            fileCount: logFiles.length,
            totalSize: totalSize,
            oldestDate: oldestFile ? oldestFile.mtime : null,
            files: logFiles
        });
    } catch (error) {
        console.error('[API] Error getting log info:', error);
        res.status(500).json({ error: 'Failed to get log information.' });
    }
});

/**
 * GET /api/logs/download
 * Downloads all log files combined into a single text file.
 */
router.get('/api/logs/download', requireAuth, requireAdmin, (req, res) => {
    try {
        const logFiles = fs.readdirSync(LOGS_DIR)
            .filter(file => file.startsWith('viniplay-') && file.endsWith('.log'))
            .map(file => ({
                name: file,
                path: path.join(LOGS_DIR, file),
                mtime: fs.statSync(path.join(LOGS_DIR, file)).mtime
            }))
            .sort((a, b) => a.mtime - b.mtime); // Sort by oldest first

        if (logFiles.length === 0) {
            return res.status(404).json({ error: 'No log files found.' });
        }

        // Combine all log files
        let combinedLogs = `ViniPlay Application Logs\n`;
        combinedLogs += `Generated: ${new Date().toISOString()}\n`;
        combinedLogs += `Total Files: ${logFiles.length}\n`;
        combinedLogs += `${'='.repeat(80)}\n\n`;

        logFiles.forEach(file => {
            combinedLogs += `\n${'='.repeat(80)}\n`;
            combinedLogs += `File: ${file.name}\n`;
            combinedLogs += `Modified: ${file.mtime.toISOString()}\n`;
            combinedLogs += `${'='.repeat(80)}\n\n`;

            try {
                const content = fs.readFileSync(file.path, 'utf-8');
                combinedLogs += content;
                combinedLogs += '\n\n';
            } catch (err) {
                combinedLogs += `[ERROR] Could not read file: ${err.message}\n\n`;
            }
        });

        const filename = `viniplay-logs-${new Date().toISOString().replace(/[:.]/g, '-')}.txt`;
        res.setHeader('Content-Type', 'text/plain');
        res.setHeader('Content-Disposition', `attachment; filename="${filename}"`);
        res.send(combinedLogs);

        console.log(`[API] User ${req.session.userId} downloaded logs.`);
    } catch (error) {
        console.error('[API] Error downloading logs:', error);
        res.status(500).json({ error: 'Failed to download logs.' });
    }
});

/**
 * POST /api/logs/cleanup
 * Deletes all log files.
 */
router.post('/api/logs/cleanup', requireAuth, requireAdmin, (req, res) => {
    try {
        const logFiles = fs.readdirSync(LOGS_DIR)
            .filter(file => file.startsWith('viniplay-') && file.endsWith('.log'));

        let deletedCount = 0;
        logFiles.forEach(file => {
            try {
                fs.unlinkSync(path.join(LOGS_DIR, file));
                deletedCount++;
            } catch (err) {
                console.error(`[API] Error deleting log file ${file}:`, err);
            }
        });

        // Close current log stream and reset
        if (loggerModule.currentLogStream) {
            loggerModule.currentLogStream.end();
            loggerModule.currentLogStream = null;
        }
        loggerModule.currentLogFilePath = null;
        loggerModule.currentLogSize = 0;

        console.log(`[API] User ${req.session.userId} cleared ${deletedCount} log files.`);
        res.json({ success: true, deletedCount });
    } catch (error) {
        console.error('[API] Error cleaning up logs:', error);
        res.status(500).json({ error: 'Failed to cleanup logs.' });
    }
});

/**
 * POST /api/logs/client
 * Ingestion endpoint for client-side debug telemetry (mobile & desktop).
 * Accepts JSON or text beacons and writes them directly into the server log stream.
 */
router.post('/api/logs/client', requireAuth, express.text({ type: ['text/*', 'application/json'] }), (req, res) => {
    try {
        let payload = req.body;
        if (typeof payload === 'string') {
            try { payload = JSON.parse(payload); } catch (e) {}
        }
        if (!payload || typeof payload !== 'object') {
            return res.sendStatus(204);
        }

        const deviceId = payload.deviceId || 'unknown';
        const logs = Array.isArray(payload.logs) ? payload.logs : (payload.entry ? [payload.entry] : []);

        logs.forEach(entry => {
            const tag = entry.tag || 'CLIENT';
            const msg = entry.message || '';
            const meta = entry.data ? ` | ${typeof entry.data === 'object' ? JSON.stringify(entry.data) : entry.data}` : '';
            console.log(`[CLIENT:${deviceId}] [${tag}] ${msg}${meta}`);
        });

        res.sendStatus(204);
    } catch (e) {
        console.error('[CLIENT_TELEMETRY] Error logging client telemetry:', e.message);
        res.sendStatus(204);
    }
});

module.exports = router;
