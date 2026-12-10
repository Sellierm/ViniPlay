// Automatic source refresh scheduling.
'use strict';

const fs = require('fs');
const { SETTINGS_PATH } = require('../config');
const { broadcastSseToAll } = require('../events');
const { getSettings } = require('../settings');
const { processAndMergeSources } = require('./process');
const { sourceRefreshTimers } = require('../state');

// Max delay accepted by setTimeout (~24.8 days). Larger values overflow and fire immediately.
const MAX_TIMER_DELAY_MS = 2147483647;
// Minimum delay before a scheduled refresh, so a restart or settings save never causes a burst of refreshes.
const MIN_SCHEDULED_REFRESH_DELAY_MS = 60 * 1000;
// In-memory record of the last scheduled refresh attempt per source (successful or not).
const sourceLastRefreshAttempt = new Map();
// Shared promise so several sources due at the same time trigger a single full re-processing.
let scheduledSourceProcessing = null;

/**
 * Notifies every connected browser that the merged M3U/EPG changed, so open guides reload their data.
 */
function notifyClientsSourcesUpdated(trigger) {
    try {
        const sourcesLastUpdated = getSettings().sourcesLastUpdated || null;
        broadcastSseToAll('sources-updated', { sourcesLastUpdated, trigger });
    } catch (e) {
        console.warn('[SSE] Could not broadcast sources-updated event:', e.message);
    }
}

const runScheduledSourceProcessing = () => {
    if (!scheduledSourceProcessing) {
        scheduledSourceProcessing = (async () => {
            try {
                const result = await processAndMergeSources();
                if (result.success) {
                    fs.writeFileSync(SETTINGS_PATH, JSON.stringify(result.updatedSettings, null, 2));
                    notifyClientsSourcesUpdated('scheduled');
                }
                return result;
            } finally {
                scheduledSourceProcessing = null;
            }
        })();
    }
    return scheduledSourceProcessing;
};

const updateAndScheduleSourceRefreshes = () => {
    console.log('[SCHEDULER] Updating and scheduling all source refreshes...');
    const settings = getSettings();
    const allSources = [...(settings.m3uSources || []), ...(settings.epgSources || [])];
    const activeUrlSources = new Set();

    const findCurrentSource = (sourceId) => {
        const current = getSettings();
        return [...(current.m3uSources || []), ...(current.epgSources || [])].find(s => s.id === sourceId);
    };

    // Time remaining before the source is due, based on its persisted lastUpdated timestamp
    // (survives restarts) and the last in-memory attempt (avoids retry loops on failing sources).
    // Every processing run re-processes all sources, so the global timestamp also counts as a refresh.
    // Needed for sources that never update their own timestamp (e.g. Xtream EPG).
    const getLastUpdated = (source) => Math.max(
        Date.parse(source.lastUpdated || '') || 0,
        Date.parse(getSettings().sourcesLastUpdated || '') || 0
    );

    const computeDelay = (source, periodMs) => {
        const lastUpdated = getLastUpdated(source);
        const lastAttempt = sourceLastRefreshAttempt.get(source.id) || 0;
        const lastRun = Math.max(lastUpdated, lastAttempt);
        const remaining = lastRun ? (lastRun + periodMs) - Date.now() : MIN_SCHEDULED_REFRESH_DELAY_MS;
        return Math.min(MAX_TIMER_DELAY_MS, Math.max(MIN_SCHEDULED_REFRESH_DELAY_MS, remaining));
    };

    allSources.forEach(source => {
        if (source.type === 'url' && source.isActive && source.refreshHours > 0) {
            activeUrlSources.add(source.id);
            if (sourceRefreshTimers.has(source.id)) {
                clearTimeout(sourceRefreshTimers.get(source.id));
            }

            const periodMs = source.refreshHours * 3600 * 1000;

            const scheduleNext = (delayMs) => {
                const timeoutId = setTimeout(async () => {
                    const current = findCurrentSource(source.id) || source;
                    // Another source's refresh may already have re-processed everything recently.
                    const remaining = computeDelay(current, periodMs);
                    const lastUpdated = getLastUpdated(current);
                    if (lastUpdated && Date.now() - lastUpdated < periodMs - MIN_SCHEDULED_REFRESH_DELAY_MS) {
                        console.log(`[SCHEDULER_RUN] "${source.name}" was refreshed recently, next check in ${Math.round(remaining / 60000)} min.`);
                        scheduleNext(remaining);
                        return;
                    }

                    console.log(`[SCHEDULER_RUN] Auto-refresh triggered for "${source.name}".`);
                    sourceLastRefreshAttempt.set(source.id, Date.now());
                    try {
                        const result = await runScheduledSourceProcessing();
                        if (result && result.success) {
                            console.log(`[SCHEDULER_RUN] Successfully refreshed and processed sources for "${source.name}".`);
                        } else {
                            console.error(`[SCHEDULER_RUN] Auto-refresh for "${source.name}" did not succeed:`, result?.message || 'unknown error');
                        }
                    } catch (error) {
                        console.error(`[SCHEDULER_RUN] Auto-refresh for "${source.name}" failed:`, error.message);
                    }
                    scheduleNext(Math.min(MAX_TIMER_DELAY_MS, periodMs));
                }, delayMs);

                sourceRefreshTimers.set(source.id, timeoutId);
            };

            const initialDelay = computeDelay(source, periodMs);
            console.log(`[SCHEDULER] Scheduling refresh for "${source.name}" (ID: ${source.id}) every ${source.refreshHours} hours, next run in ${Math.round(initialDelay / 60000)} min.`);
            scheduleNext(initialDelay);
        }
    });

    for (const [sourceId, timeoutId] of sourceRefreshTimers.entries()) {
        if (!activeUrlSources.has(sourceId)) {
            console.log(`[SCHEDULER] Clearing obsolete refresh timer for source ID: ${sourceId}`);
            clearTimeout(timeoutId);
            sourceRefreshTimers.delete(sourceId);
        }
    }
    console.log(`[SCHEDULER] Finished scheduling. Active timers: ${sourceRefreshTimers.size}`);
};

module.exports = { updateAndScheduleSourceRefreshes, notifyClientsSourcesUpdated };
