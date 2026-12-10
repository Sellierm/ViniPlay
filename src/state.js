// In-memory runtime state shared across modules (active streams, SSE clients, DVR jobs...).
'use strict';

Object.defineProperties(module.exports, {
    activeRedirectStreams: { enumerable: true, get: () => activeRedirectStreams },
    activeStreamProcesses: { enumerable: true, get: () => activeStreamProcesses },
    sseClients: { enumerable: true, get: () => sseClients },
    activeCastTokens: { enumerable: true, get: () => activeCastTokens },
    notificationCheckInterval: { enumerable: true, get: () => notificationCheckInterval, set: (value) => { notificationCheckInterval = value; } },
    sourceRefreshTimers: { enumerable: true, get: () => sourceRefreshTimers },
    activeDvrJobs: { enumerable: true, get: () => activeDvrJobs },
    runningFFmpegProcesses: { enumerable: true, get: () => runningFFmpegProcesses },
    activeDvrSupervisors: { enumerable: true, get: () => activeDvrSupervisors },
    detectedHardware: { enumerable: true, get: () => detectedHardware },
});


// --- NEW: Live Activity Tracking for Redirects ---
const activeRedirectStreams = new Map(); // Tracks live redirect streams for the admin UI
// Initialize global variables at the top-level scope
let notificationCheckInterval = null;
const sourceRefreshTimers = new Map();
let detectedHardware = { nvidia: null, intel_qsv: null, intel_vaapi: null, radeon_vaapi: null }; // MODIFIED: To store specific Intel GPU info

// --- ENHANCEMENT: For Server-Sent Events (SSE) ---
// This map will store active client connections for real-time updates.
const sseClients = new Map();

// --- CAST: Token-based authentication ---
// Stores short-lived tokens for Chromecast authentication
const activeCastTokens = new Map(); // token -> { userId, streamUrl, expiresAt }

// --- NEW: DVR State ---
const activeDvrJobs = new Map(); // Stores active node-schedule jobs
const runningFFmpegProcesses = new Map(); // Stores PIDs of running ffmpeg recordings
const activeDvrSupervisors = new Map(); // Stores active DvrSupervisor instances

// --- MODIFIED: Active Stream Management ---
// Now maps a unique stream key (URL + UserID) to its process info
const activeStreamProcesses = new Map();
