// SQLite connection, schema creation/migrations and promise helpers.
'use strict';

const fs = require('fs');
const sqlite3 = require('sqlite3').verbose();
const { DB_PATH } = require('./config');

// --- Database Setup ---
let resolveDbReady;
const dbReady = new Promise((resolve) => {
    resolveDbReady = resolve;
});

const db = new sqlite3.Database(DB_PATH, (err) => {
    if (err) {
        console.error("[DB] Error opening database:", err.message);
        process.exit(1);
    } else {
        console.log("[DB] Connected to the SQLite database.");
        db.configure('busyTimeout', 5000);
        db.serialize(() => {
            db.run("PRAGMA journal_mode = WAL;");
            db.run("PRAGMA synchronous = NORMAL;");
            db.run(`CREATE TABLE IF NOT EXISTS users (id INTEGER PRIMARY KEY AUTOINCREMENT, username TEXT UNIQUE, password TEXT, password_plain TEXT, isAdmin INTEGER DEFAULT 0, canUseDvr INTEGER DEFAULT 0, allowed_sources TEXT, allowed_tabs TEXT, created_at TEXT, last_login TEXT)`, (err) => {
                if (err) {
                    console.error("[DB] Error creating 'users' table:", err.message);
                } else {
                    db.run("ALTER TABLE users ADD COLUMN canUseDvr INTEGER DEFAULT 0", () => { });
                    db.run("ALTER TABLE users ADD COLUMN allowed_sources TEXT", () => { });
                    db.run("ALTER TABLE users ADD COLUMN password_plain TEXT", () => {
                        // Plaintext passwords are no longer kept: wipe any copy stored by earlier versions.
                        db.run("UPDATE users SET password_plain = NULL WHERE password_plain IS NOT NULL", function () {
                            if (this && this.changes) console.log(`[DB] Removed ${this.changes} stored plaintext password(s).`);
                        });
                    });
                    db.run("ALTER TABLE users ADD COLUMN allowed_tabs TEXT", () => { });
                    db.run("ALTER TABLE users ADD COLUMN created_at TEXT", () => {
                        db.run("UPDATE users SET created_at = datetime('now') WHERE created_at IS NULL", () => { });
                    });
                    db.run("ALTER TABLE users ADD COLUMN last_login TEXT", () => { });
                    db.run("UPDATE users SET allowed_sources = NULL WHERE allowed_sources = '{}' OR isAdmin = 1 OR id = 1", () => { });
                }
            });
            db.run(`CREATE TABLE IF NOT EXISTS user_settings (user_id INTEGER NOT NULL, key TEXT NOT NULL, value TEXT, FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE, PRIMARY KEY (user_id, key))`);
            db.run(`CREATE TABLE IF NOT EXISTS multiview_layouts (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, name TEXT NOT NULL, layout_data TEXT NOT NULL, FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE)`);
            db.run(`CREATE TABLE IF NOT EXISTS notifications (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, channelId TEXT NOT NULL, channelName TEXT NOT NULL, channelLogo TEXT, programTitle TEXT NOT NULL, programDesc TEXT, programStart TEXT NOT NULL, programStop TEXT NOT NULL, notificationTime TEXT NOT NULL, programId TEXT NOT NULL, status TEXT DEFAULT 'pending', triggeredAt TEXT, FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE)`);
            db.run(`CREATE TABLE IF NOT EXISTS push_subscriptions (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, endpoint TEXT UNIQUE NOT NULL, p256dh TEXT NOT NULL, auth TEXT NOT NULL, FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE)`);
            db.run(`CREATE TABLE IF NOT EXISTS notification_deliveries (id INTEGER PRIMARY KEY AUTOINCREMENT, notification_id INTEGER NOT NULL, subscription_id INTEGER NOT NULL, status TEXT NOT NULL DEFAULT 'pending', updatedAt TEXT NOT NULL, FOREIGN KEY (notification_id) REFERENCES notifications(id) ON DELETE CASCADE, FOREIGN KEY (subscription_id) REFERENCES push_subscriptions(id) ON DELETE CASCADE)`);
            db.run(`CREATE TABLE IF NOT EXISTS dvr_jobs (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, channelId TEXT NOT NULL, channelName TEXT NOT NULL, programTitle TEXT NOT NULL, startTime TEXT NOT NULL, endTime TEXT NOT NULL, status TEXT NOT NULL, ffmpeg_pid INTEGER, filePath TEXT, profileId TEXT, userAgentId TEXT, preBufferMinutes INTEGER, postBufferMinutes INTEGER, errorMessage TEXT, isConflicting INTEGER DEFAULT 0, FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE)`);
            db.run("ALTER TABLE dvr_jobs ADD COLUMN programStart TEXT", () => { });
            db.run("ALTER TABLE dvr_jobs ADD COLUMN actualStartTime TEXT", () => { });
            db.run(`CREATE TABLE IF NOT EXISTS dvr_recordings (id INTEGER PRIMARY KEY AUTOINCREMENT, job_id INTEGER, user_id INTEGER NOT NULL, channelName TEXT NOT NULL, programTitle TEXT NOT NULL, startTime TEXT NOT NULL, durationSeconds INTEGER, fileSizeBytes INTEGER, filePath TEXT UNIQUE NOT NULL, FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE, FOREIGN KEY (job_id) REFERENCES dvr_jobs(id) ON DELETE SET NULL)`);

            // --- NEW: VOD Tables ---
            db.run(`CREATE TABLE IF NOT EXISTS movies (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				name TEXT NOT NULL,
				year INTEGER,
				description TEXT,
				logo TEXT,
				tmdb_id TEXT,
				imdb_id TEXT,
				category_name TEXT,
				provider_unique_id TEXT UNIQUE,
				created_at TEXT DEFAULT CURRENT_TIMESTAMP,
				updated_at TEXT DEFAULT CURRENT_TIMESTAMP
			)`, (err) => {
                if (err) console.error("[DB] Error creating 'movies' table:", err.message);
                else {
                    db.run("ALTER TABLE movies ADD COLUMN director TEXT", () => { });
                    db.run("ALTER TABLE movies ADD COLUMN cast TEXT", () => { });
                    db.run("ALTER TABLE movies ADD COLUMN genre TEXT", () => { });
                    db.run("ALTER TABLE movies ADD COLUMN rating TEXT", () => { });
                    db.run("ALTER TABLE movies ADD COLUMN duration TEXT", () => { });
                    db.run("ALTER TABLE movies ADD COLUMN duration_secs INTEGER", () => { });
                    db.run("ALTER TABLE movies ADD COLUMN release_date TEXT", () => { });
                    db.run("ALTER TABLE movies ADD COLUMN country TEXT", () => { });
                    db.run("ALTER TABLE movies ADD COLUMN backdrop_url TEXT", () => { });
                    db.run("ALTER TABLE movies ADD COLUMN youtube_trailer TEXT", () => { });
                }
            });

            db.run(`CREATE TABLE IF NOT EXISTS series (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				name TEXT NOT NULL,
				year INTEGER,
				description TEXT,
				logo TEXT,
				tmdb_id TEXT,
				imdb_id TEXT,
				category_name TEXT,
				provider_unique_id TEXT UNIQUE,
				director TEXT,
				cast TEXT,
				created_at TEXT DEFAULT CURRENT_TIMESTAMP,
				updated_at TEXT DEFAULT CURRENT_TIMESTAMP
			)`, (err) => {
                if (err) console.error("[DB] Error creating 'series' table:", err.message);
                else {
                    db.run("ALTER TABLE series ADD COLUMN director TEXT", () => { });
                    db.run("ALTER TABLE series ADD COLUMN cast TEXT", () => { });
                    db.run("ALTER TABLE series ADD COLUMN genre TEXT", () => { });
                    db.run("ALTER TABLE series ADD COLUMN rating TEXT", () => { });
                    db.run("ALTER TABLE series ADD COLUMN release_date TEXT", () => { });
                    db.run("ALTER TABLE series ADD COLUMN country TEXT", () => { });
                    db.run("ALTER TABLE series ADD COLUMN backdrop_url TEXT", () => { });
                    db.run("ALTER TABLE series ADD COLUMN youtube_trailer TEXT", () => { });
                }
            });

            db.run(`CREATE TABLE IF NOT EXISTS episodes (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				series_id INTEGER NOT NULL,
				season_num INTEGER NOT NULL,
				episode_num INTEGER NOT NULL,
				name TEXT,
				description TEXT,
				air_date TEXT,
				duration TEXT,
				duration_secs INTEGER,
				tmdb_id TEXT,
				imdb_id TEXT,
				created_at TEXT DEFAULT CURRENT_TIMESTAMP,
				updated_at TEXT DEFAULT CURRENT_TIMESTAMP,
				FOREIGN KEY (series_id) REFERENCES series(id) ON DELETE CASCADE
			)`, (err) => {
                if (err) console.error("[DB] Error creating 'episodes' table:", err.message);
                else {
                    db.run("ALTER TABLE episodes ADD COLUMN duration TEXT", () => { });
                    db.run("ALTER TABLE episodes ADD COLUMN duration_secs INTEGER", () => { });
                }
            });

            db.run(`CREATE TABLE IF NOT EXISTS vod_categories (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                category_id TEXT UNIQUE NOT NULL,
                category_name TEXT NOT NULL,
                created_at TEXT DEFAULT CURRENT_TIMESTAMP,
                updated_at TEXT DEFAULT CURRENT_TIMESTAMP
            )`, (err) => { if (err) console.error("[DB] Error creating 'vod_categories' table:", err.message); });

            // --- NEW: VOD Relation Tables (Linking Providers to Content) ---
            // Note: Assuming 'provider_id' refers to the ID of the M3U source entry in settings
            // We'll store the source ID (e.g., 'src-12345678') as TEXT for flexibility
            db.run(`CREATE TABLE IF NOT EXISTS provider_movie_relations (
                provider_id TEXT NOT NULL,
                movie_id INTEGER NOT NULL,
                stream_id TEXT NOT NULL,
                container_extension TEXT,
                last_seen TEXT NOT NULL,
                FOREIGN KEY (movie_id) REFERENCES movies(id) ON DELETE CASCADE,
                PRIMARY KEY (provider_id, stream_id)
            )`, (err) => { if (err) console.error("[DB] Error creating 'provider_movie_relations' table:", err.message); });

            db.run(`CREATE TABLE IF NOT EXISTS provider_series_relations (
                provider_id TEXT NOT NULL,
                series_id INTEGER NOT NULL,
                external_series_id TEXT NOT NULL,
                last_seen TEXT NOT NULL,
                FOREIGN KEY (series_id) REFERENCES series(id) ON DELETE CASCADE,
                PRIMARY KEY (provider_id, external_series_id)
            )`, (err) => { if (err) console.error("[DB] Error creating 'provider_series_relations' table:", err.message); });

            db.run(`CREATE TABLE IF NOT EXISTS provider_episode_relations (
                provider_id TEXT NOT NULL,
                episode_id INTEGER NOT NULL,
                provider_stream_id TEXT NOT NULL, -- The stream ID for the episode from XC
                container_extension TEXT,
                last_seen TEXT NOT NULL,
                FOREIGN KEY (episode_id) REFERENCES episodes(id) ON DELETE CASCADE,
                PRIMARY KEY (provider_id, episode_id)
             )`, (err) => {
                if (err) {
                    console.error("[DB] Error creating 'provider_episode_relations' table:", err.message);
                } else {
                    // Add new column non-destructively
                    db.run("ALTER TABLE provider_episode_relations ADD COLUMN container_extension TEXT", () => { });
                }
            });
            // --- END NEW VOD TABLES ---

            //-- ENHANCEMENT: Modify stream history table to include more data for the admin panel.
            db.run(`CREATE TABLE IF NOT EXISTS stream_history (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                user_id INTEGER NOT NULL,
                username TEXT NOT NULL,
                channel_id TEXT,
                channel_name TEXT,
                start_time TEXT NOT NULL,
                end_time TEXT,
                duration_seconds INTEGER,
                status TEXT NOT NULL,
                client_ip TEXT,
                channel_logo TEXT,
                stream_profile_name TEXT,
                media_type TEXT DEFAULT 'live',
                client_info TEXT
            )`, (err) => {
                if (!err) {
                    // Add new columns non-destructively if the table already exists
                    db.run("ALTER TABLE stream_history ADD COLUMN channel_logo TEXT", () => { });
                    db.run("ALTER TABLE stream_history ADD COLUMN stream_profile_name TEXT", () => { });
                    db.run("ALTER TABLE stream_history ADD COLUMN client_info TEXT", () => { });
                    db.run("ALTER TABLE stream_history ADD COLUMN media_type TEXT DEFAULT 'live'", () => {
                        // Clean up IPv6-mapped IPv4 addresses and backfill media_type on existing rows
                        db.run(`UPDATE stream_history SET client_ip = SUBSTR(client_ip, 8) WHERE client_ip LIKE '::ffff:%'`, () => { });
                        db.run(`UPDATE stream_history SET media_type = CASE
                            WHEN channel_name LIKE '%S0%E0%' OR channel_name LIKE '%S0%E1%' OR channel_name LIKE '%S1%E0%' OR channel_name LIKE '%Season %' THEN 'series'
                            WHEN channel_id IS NULL AND channel_name IS NOT NULL AND channel_name != 'Direct Stream' THEN 'movie'
                            ELSE 'live'
                        END WHERE media_type IS NULL OR media_type = ''`, () => { });
                    });
                }
            });

            // --- NEW: Watch Progress Table (Cross-device resume tracking per user) ---
            db.run(`CREATE TABLE IF NOT EXISTS watch_progress (
                user_id INTEGER NOT NULL,
                content_type TEXT NOT NULL,
                content_id TEXT NOT NULL,
                progress_seconds REAL NOT NULL DEFAULT 0,
                duration_seconds REAL NOT NULL DEFAULT 0,
                updated_at TEXT DEFAULT CURRENT_TIMESTAMP,
                FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
                PRIMARY KEY (user_id, content_type, content_id)
            )`, (err) => {
                if (err) console.error("[DB] Error creating 'watch_progress' table:", err.message);
            });

            // --- NEW: Internal Channel Logo Store Table ---
            db.run(`CREATE TABLE IF NOT EXISTS channel_logos (
                channel_key TEXT PRIMARY KEY,
                channel_id TEXT,
                tvg_id TEXT,
                normalized_name TEXT,
                channel_name TEXT,
                source_url TEXT,
                epg_icon_url TEXT,
                file_name TEXT,
                content_type TEXT,
                content_hash TEXT,
                file_size INTEGER DEFAULT 0,
                match_type TEXT DEFAULT 'direct',
                updated_at TEXT DEFAULT CURRENT_TIMESTAMP
            )`, (err) => {
                if (err) {
                    console.error("[DB] Error creating 'channel_logos' table:", err.message);
                }
            });
            db.run("ALTER TABLE channel_logos ADD COLUMN epg_icon_url TEXT", () => { });
            db.run("ALTER TABLE channel_logos ADD COLUMN match_type TEXT DEFAULT 'direct'", () => { });
            db.run("CREATE INDEX IF NOT EXISTS idx_channel_logos_tvg_id ON channel_logos(tvg_id)", () => { });
            db.run("CREATE INDEX IF NOT EXISTS idx_channel_logos_norm_name ON channel_logos(normalized_name)", () => { });
            db.get("SELECT 1", () => {
                console.log("[DB] Database schema and tables initialized.");
                if (typeof resolveDbReady === 'function') resolveDbReady();
            });
            // --- DVR Job Loading, Scheduling and Restart Recovery ---
            console.log('[DVR] Checking and recovering pending/active DVR jobs from database...');
            db.all("SELECT * FROM dvr_jobs WHERE status IN ('recording', 'reconnecting')", [], (err, activeJobs) => {
                if (err) {
                    console.error('[DVR] Error fetching interrupted DVR jobs on startup:', err.message);
                } else if (activeJobs && activeJobs.length > 0) {
                    console.log(`[DVR] Found ${activeJobs.length} in-progress recording job(s) from before restart.`);
                    activeJobs.forEach(async (job) => {
                        const now = Date.now();
                        const endTime = new Date(job.endTime).getTime();
                        if (now < endTime) {
                            console.log(`[DVR] Resuming in-progress recording for job ${job.id} ("${job.programTitle}").`);
                            require('./dvr/recorder').scheduleDvrJob(job);
                        } else {
                            console.log(`[DVR] Job ${job.id} ("${job.programTitle}") ended while server was down. Checking file on disk...`);
                            let stats = null;
                            if (job.filePath && fs.existsSync(job.filePath)) {
                                try { stats = fs.statSync(job.filePath); } catch (e) { }
                            }
                            if (stats && stats.size > 2 * 1024 * 1024) {
                                let finalFilePath = job.filePath;
                                let finalSizeBytes = stats.size;
                                let durationSeconds = await require('./dvr/recorder').getMediaDurationSeconds(job.filePath);
                                const wallClockDuration = Math.max(1, Math.round((endTime - new Date(job.startTime).getTime()) / 1000));

                                if (job.filePath.endsWith('.ts')) {
                                    const remuxRes = await require('./dvr/recorder').remuxTsToMp4(job.filePath);
                                    if (remuxRes.success) {
                                        finalFilePath = remuxRes.mp4Path;
                                        finalSizeBytes = remuxRes.fileSizeBytes;
                                        if (remuxRes.durationSeconds) durationSeconds = remuxRes.durationSeconds;
                                    }
                                }
                                if (!durationSeconds) durationSeconds = wallClockDuration;

                                db.run(`INSERT INTO dvr_recordings (job_id, user_id, channelName, programTitle, startTime, durationSeconds, fileSizeBytes, filePath) 
                                        VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
                                    [job.id, job.user_id, job.channelName, job.programTitle, job.startTime, durationSeconds, finalSizeBytes, finalFilePath],
                                    (insertErr) => {
                                        if (insertErr) {
                                            console.error(`[DVR] Error preserving interrupted recording for job ${job.id}:`, insertErr.message);
                                        } else {
                                            console.log(`[DVR] Preserved interrupted recording for job ${job.id} (${(finalSizeBytes / (1024 * 1024)).toFixed(1)} MB).`);
                                        }
                                    }
                                );
                                const actualEndTime = new Date(new Date(job.startTime).getTime() + (durationSeconds * 1000)).toISOString();
                                db.run("UPDATE dvr_jobs SET status = 'completed', endTime = ?, ffmpeg_pid = NULL, filePath = ?, errorMessage = 'Recording interrupted by server restart; partial file preserved.' WHERE id = ?", [actualEndTime, finalFilePath, job.id]);
                            } else {
                                db.run("UPDATE dvr_jobs SET status = 'error', ffmpeg_pid = NULL, errorMessage = 'Server restarted and recording file was empty or missing.' WHERE id = ?", [job.id]);
                            }
                        }
                    });
                }
            });

            db.all("SELECT * FROM dvr_jobs WHERE status = 'scheduled'", [], (err, jobs) => {
                if (err) {
                    console.error('[DVR] Error fetching pending DVR jobs:', err);
                    return;
                }
                jobs.forEach(job => {
                    require('./dvr/recorder').scheduleDvrJob(job);
                });
                console.log(`[DVR] Loaded and scheduled ${jobs.length} pending DVR jobs.`);
            });

            // Background migration: remux legacy .ts files in dvr_recordings to .mp4 for instant seeking
            db.all("SELECT id, filePath FROM dvr_recordings WHERE filePath LIKE '%.ts'", [], (err, rows) => {
                if (!err && rows && rows.length > 0) {
                    console.log(`[DVR_MIGRATION] Found ${rows.length} legacy .ts recording(s) to optimize for seekable MP4 playback.`);
                    (async () => {
                        for (const row of rows) {
                            if (fs.existsSync(row.filePath)) {
                                console.log(`[DVR_MIGRATION] Auto-remuxing recording #${row.id}: ${row.filePath}...`);
                                const res = await require('./dvr/recorder').remuxTsToMp4(row.filePath);
                                if (res.success) {
                                    db.run("UPDATE dvr_recordings SET filePath = ?, fileSizeBytes = ?, durationSeconds = COALESCE(?, durationSeconds) WHERE id = ?",
                                        [res.mp4Path, res.fileSizeBytes, res.durationSeconds, row.id]);
                                    db.run("UPDATE dvr_jobs SET filePath = ? WHERE filePath = ?", [res.mp4Path, row.filePath]);
                                    console.log(`[DVR_MIGRATION] Recording #${row.id} successfully updated to MP4.`);
                                }
                            }
                        }
                    })();
                }
            });

            // Self-heal: Align startTime and endTime for completed recordings to actual file modification time
            db.all("SELECT r.id, r.job_id, r.filePath, r.durationSeconds, r.startTime FROM dvr_recordings r", [], (err, rows) => {
                if (!err && rows && rows.length > 0) {
                    rows.forEach(row => {
                        if (row.filePath && fs.existsSync(row.filePath)) {
                            try {
                                const stats = fs.statSync(row.filePath);
                                const fileEndTime = stats.mtime; // Real timestamp when the file was written/finalized
                                const duration = row.durationSeconds || 0;
                                const fileStartTime = new Date(fileEndTime.getTime() - (duration * 1000));

                                const currentStartMs = new Date(row.startTime).getTime();
                                // If current startTime differs by more than 2 minutes from the file's real creation time,
                                // it was an on-air recording that used the EPG start time. Fix it!
                                if (Math.abs(fileStartTime.getTime() - currentStartMs) > 2 * 60 * 1000) {
                                    console.log(`[DVR_HEAL] Correcting recording #${row.id} start/end time to match real file creation: ${fileStartTime.toISOString()} - ${fileEndTime.toISOString()}`);
                                    db.run("UPDATE dvr_recordings SET startTime = ? WHERE id = ?", [fileStartTime.toISOString(), row.id]);
                                    if (row.job_id) {
                                        db.run("UPDATE dvr_jobs SET startTime = ?, endTime = ? WHERE id = ?", [fileStartTime.toISOString(), fileEndTime.toISOString(), row.job_id]);
                                    }
                                }
                            } catch (e) {
                                console.warn('[DVR_HEAL] Error reading file stats:', e);
                            }
                        }
                    });
                }
            });
            // --- End DVR Job Loading and Scheduling ---
        });
    }
});

// --- Database Helper Functions ---
/**
 * Promisified version of db.run
 * @param {sqlite3.Database} db - The database instance.
 * @param {string} sql - The SQL query.
 * @param {Array} params - Query parameters.
 * @returns {Promise<object>} - { lastID, changes }
 */
const dbRun = (db, sql, params = []) => {
    return new Promise((resolve, reject) => {
        db.run(sql, params, function (err) {
            if (err) return reject(err);
            resolve(this);
        });
    });
};

/**
 * Promisified version of db.get
 * @param {sqlite3.Database} db - The database instance.
 * @param {string} sql - The SQL query.
 * @param {Array} params - Query parameters.
 * @returns {Promise<object|null>} - The first row found.
 */
const dbGet = (db, sql, params = []) => {
    return new Promise((resolve, reject) => {
        db.get(sql, params, (err, row) => {
            if (err) return reject(err);
            resolve(row);
        });
    });
};

/**
 * Promisified version of db.all
 * @param {sqlite3.Database} db - The database instance.
 * @param {string} sql - The SQL query.
 * @param {Array} params - Query parameters.
 * @returns {Promise<Array>} - An array of rows.
 */
const dbAll = (db, sql, params = []) => {
    return new Promise((resolve, reject) => {
        db.all(sql, params, (err, rows) => {
            if (err) return reject(err);
            resolve(rows);
        });
    });
};

module.exports = { db, dbReady, dbGet, dbRun, dbAll };
