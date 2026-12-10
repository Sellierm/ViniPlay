// Log files: console capture, rotation, retention and secret redaction.
'use strict';

Object.defineProperties(module.exports, {
    initializeLogSystem: { enumerable: true, get: () => initializeLogSystem },
    currentLogStream: { enumerable: true, get: () => currentLogStream, set: (value) => { currentLogStream = value; } },
    currentLogFilePath: { enumerable: true, get: () => currentLogFilePath, set: (value) => { currentLogFilePath = value; } },
    currentLogSize: { enumerable: true, get: () => currentLogSize, set: (value) => { currentLogSize = value; } },
});

const fs = require('fs');
const path = require('path');
const { LOGS_DIR } = require('./config');
const { getSettings } = require('./settings');

// --- LOG ROTATION SYSTEM ---
let currentLogStream = null;
let currentLogFilePath = null;
let currentLogSize = 0;
let cachedLogSettings = {
    maxFiles: 5,
    maxFileSizeBytes: 5 * 1024 * 1024,
    autoDeleteDays: 7
};

/**
 * Updates the cached log settings. Call this after settings are changed.
 */
function refreshLogSettings() {
    try {
        const settings = getSettings();
        if (settings.logs) {
            cachedLogSettings = settings.logs;
        }
    } catch (error) {
        // Silently fail to avoid recursion
    }
}

/**
 * Gets the current active log file path.
 * @returns {string} Path to the current log file.
 */
function getCurrentLogFilePath() {
    if (!currentLogFilePath) {
        const timestamp = new Date().toISOString().replace(/[:.]/g, '-');
        currentLogFilePath = path.join(LOGS_DIR, `viniplay-${timestamp}.log`);
    }
    return currentLogFilePath;
}

/**
 * Rotates the log file when size limit is reached.
 */
function rotateLogFile() {
    try {
        if (currentLogStream) {
            currentLogStream.end();
            currentLogStream = null;
        }

        // Create new log file
        const timestamp = new Date().toISOString().replace(/[:.]/g, '-');
        currentLogFilePath = path.join(LOGS_DIR, `viniplay-${timestamp}.log`);
        currentLogSize = 0;

        // Use original console.log to avoid recursion
        const originalLog = console.log.__original || console.log;
        originalLog.call(console, `[LOG_ROTATE] Created new log file: ${path.basename(currentLogFilePath)}`);

        // Clean up old log files based on maxFiles setting
        cleanupOldLogsByCount();
    } catch (error) {
        // Silently fail to avoid recursion
    }
}

/**
 * Cleans up old log files based on the maxFiles setting.
 */
function cleanupOldLogsByCount() {
    try {
        const maxFiles = cachedLogSettings.maxFiles || 5;

        const logFiles = fs.readdirSync(LOGS_DIR)
            .filter(file => file.startsWith('viniplay-') && file.endsWith('.log'))
            .map(file => ({
                name: file,
                path: path.join(LOGS_DIR, file),
                mtime: fs.statSync(path.join(LOGS_DIR, file)).mtime
            }))
            .sort((a, b) => b.mtime - a.mtime); // Sort by newest first

        // Delete files beyond maxFiles limit
        if (logFiles.length > maxFiles) {
            const filesToDelete = logFiles.slice(maxFiles);
            filesToDelete.forEach(file => {
                try {
                    fs.unlinkSync(file.path);
                    const originalLog = console.log.__original || console.log;
                    originalLog.call(console, `[LOG_CLEANUP] Deleted old log file: ${file.name}`);
                } catch (err) {
                    // Silently fail
                }
            });
        }
    } catch (error) {
        // Silently fail to avoid recursion
    }
}

/**
 * Cleans up log files older than the configured autoDeleteDays.
 */
function cleanupOldLogsByAge() {
    try {
        const autoDeleteDays = cachedLogSettings.autoDeleteDays || 0;

        if (autoDeleteDays === 0) {
            return; // Auto-delete disabled
        }

        const cutoffTime = Date.now() - (autoDeleteDays * 24 * 60 * 60 * 1000);

        const logFiles = fs.readdirSync(LOGS_DIR)
            .filter(file => file.startsWith('viniplay-') && file.endsWith('.log'));

        logFiles.forEach(file => {
            const filePath = path.join(LOGS_DIR, file);
            const stats = fs.statSync(filePath);

            if (stats.mtime.getTime() < cutoffTime) {
                try {
                    fs.unlinkSync(filePath);
                    const originalLog = console.log.__original || console.log;
                    originalLog.call(console, `[LOG_CLEANUP] Deleted old log file (age): ${file}`);
                } catch (err) {
                    // Silently fail
                }
            }
        });
    } catch (error) {
        // Silently fail to avoid recursion
    }
}

/**
 * Writes a log message to the current log file.
 * @param {string} message - The log message to write.
 */
function writeToLogFile(message) {
    try {
        const maxSize = cachedLogSettings.maxFileSizeBytes || (5 * 1024 * 1024);

        // Check if we need to rotate
        if (currentLogSize >= maxSize) {
            rotateLogFile();
        }

        // Create stream if it doesn't exist
        if (!currentLogStream) {
            const logPath = getCurrentLogFilePath();
            currentLogStream = fs.createWriteStream(logPath, { flags: 'a' });

            // Get current file size if file exists
            if (fs.existsSync(logPath)) {
                currentLogSize = fs.statSync(logPath).size;
            }
        }

        const logLine = `${message}\n`;
        currentLogStream.write(logLine);
        currentLogSize += Buffer.byteLength(logLine);

    } catch (error) {
        // Silently fail to avoid infinite loop
    }
}

/**
 * Masks provider credentials in a log line: Xtream Codes paths
 * (/live/USER/PASS/123.ts and the short /USER/PASS/123 form), credential
 * query parameters and user:pass@ in URLs.
 */
function redactSecrets(text) {
    return String(text)
        .replace(/(\w+:\/\/)[^\/\s:@]+:[^\/\s@]+@/g, '$1***:***@')
        .replace(/([?&](?:username|password|user|pass|token|api_key|apikey)=)[^&\s"']+/gi, '$1***')
        .replace(/(\/(?:live|movie|series|timeshift)\/)[^\/\s]+\/[^\/\s]+\//gi, '$1***/***/')
        .replace(/(https?:\/\/[^\/\s]+\/)(?!(?:live|movie|series|timeshift)\/)[^\/\s?]+\/[^\/\s?]+\/(\d+(?:\.\w+)?)(?=[\s"'?:,)]|$)/gi, '$1***/***/$2');
}

/**
 * Initializes the log system by overriding console methods. Every line is
 * passed through redactSecrets before it reaches stdout or the log files.
 */
function initializeLogSystem() {
    const originalLog = console.log;
    const originalError = console.error;
    const originalWarn = console.warn;

    // Store original functions for internal use
    console.log.__original = originalLog;
    console.error.__original = originalError;
    console.warn.__original = originalWarn;

    const redactArg = (arg) => {
        if (typeof arg === 'string') return redactSecrets(arg);
        if (arg instanceof Error) return redactSecrets(arg.stack || arg.message);
        if (arg && typeof arg === 'object') {
            try {
                const json = JSON.stringify(arg);
                const clean = redactSecrets(json);
                return clean === json ? arg : clean;
            } catch (e) { return arg; }
        }
        return arg;
    };

    const wrap = (original, level) => function (...args) {
        const safeArgs = args.map(redactArg);
        const message = safeArgs.map(arg =>
            typeof arg === 'object' ? JSON.stringify(arg) : String(arg)
        ).join(' ');
        original.apply(console, safeArgs);
        writeToLogFile(`[${level}] ${new Date().toISOString()} ${message}`);
    };

    console.log = wrap(originalLog, 'LOG');
    console.error = wrap(originalError, 'ERROR');
    console.warn = wrap(originalWarn, 'WARN');

    // Refresh settings cache initially
    refreshLogSettings();

    // Run age-based cleanup on startup and then every 24 hours
    cleanupOldLogsByAge();
    setInterval(cleanupOldLogsByAge, 24 * 60 * 60 * 1000);

    console.log('[LOG_SYSTEM] Log rotation system initialized.');
}
