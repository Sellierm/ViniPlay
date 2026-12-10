// Janitor for inactive stream processes.
'use strict';

const { REDIRECT_HEARTBEAT_TIMEOUT, STREAM_INACTIVITY_TIMEOUT } = require('./config');
const { db } = require('./db');
const { broadcastAdminUpdate } = require('./events');
const { activeRedirectStreams, activeStreamProcesses } = require('./state');

// MODIFIED: This function is now mostly for multi-view scenarios.
// Single-user streams are handled more directly.
function cleanupInactiveStreams() {
    const now = Date.now();
    console.log(`[JANITOR] Running cleanup for inactive streams. Active transcoded: ${activeStreamProcesses.size}, Active redirects: ${activeRedirectStreams.size}`);

    let shouldBroadcast = false;

    activeStreamProcesses.forEach((streamInfo, streamKey) => {
        if (streamInfo.references <= 0 && (now - streamInfo.lastAccess > STREAM_INACTIVITY_TIMEOUT)) {
            console.log(`[JANITOR] Found stale stream process for key: ${streamKey}. Terminating PID: ${streamInfo.process.pid}.`);
            try {
                // Also update the history entry if it exists
                if (streamInfo.historyId) {
                    const endTime = new Date().toISOString();
                    const duration = Math.round((new Date(endTime).getTime() - new Date(streamInfo.startTime).getTime()) / 1000);
                    db.run("UPDATE stream_history SET end_time = ?, duration_seconds = ?, status = 'stopped' WHERE id = ? AND status = 'playing'",
                        [endTime, duration, streamInfo.historyId]);
                }
                streamInfo.process.kill('SIGKILL');
                activeStreamProcesses.delete(streamKey);
                shouldBroadcast = true;
            } catch (e) {
                console.warn(`[JANITOR] Error killing stale process for ${streamKey}: ${e.message}`);
                activeStreamProcesses.delete(streamKey);
                shouldBroadcast = true;
            }
        }
    });

    // NEW: Clean up stale redirect streams that stopped sending heartbeats
    activeRedirectStreams.forEach((info, streamKey) => {
        const lastHeartbeat = info.lastHeartbeat || new Date(info.startTime).getTime();
        if (now - lastHeartbeat > REDIRECT_HEARTBEAT_TIMEOUT) {
            const staleDurationSec = Math.round((now - lastHeartbeat) / 1000);
            console.log(`[JANITOR] Found stale redirect stream for key: ${streamKey} (no heartbeat for ${staleDurationSec}s). Closing session.`);
            try {
                if (info.historyId) {
                    const endTime = new Date(lastHeartbeat).toISOString();
                    const duration = Math.round((new Date(endTime).getTime() - new Date(info.startTime).getTime()) / 1000);
                    db.run("UPDATE stream_history SET end_time = ?, duration_seconds = ?, status = 'stopped' WHERE id = ? AND status = 'playing'",
                        [endTime, Math.max(0, duration), info.historyId],
                        (err) => {
                            if (err) console.error(`[JANITOR] Error updating stream_history for stale redirect stream ${info.historyId}:`, err.message);
                        }
                    );
                }
                activeRedirectStreams.delete(streamKey);
                shouldBroadcast = true;
            } catch (e) {
                console.warn(`[JANITOR] Error cleaning up stale redirect stream for ${streamKey}: ${e.message}`);
                activeRedirectStreams.delete(streamKey);
                shouldBroadcast = true;
            }
        }
    });

    if (shouldBroadcast) {
        broadcastAdminUpdate();
    }
}

module.exports = { cleanupInactiveStreams };
