package app

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"time"

	_ "modernc.org/sqlite"
)

// DB wraps the shared SQLite database (same file and schema as the Node server).
type DB struct{ *sql.DB }

// OpenDB opens viniplay.db with WAL and a busy timeout, then creates/migrates the schema.
// journal_size_limit truncates the WAL back to 16 MiB once a checkpoint resets it: without it the
// file keeps the size of the largest write burst (a VOD import left it at ~94 MiB).
func OpenDB(path string) (*DB, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(8000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=journal_size_limit(16777216)&_txlock=immediate", path)
	sqldb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	sqldb.SetMaxOpenConns(8)
	db := &DB{sqldb}
	if err := db.Ping(); err != nil {
		return nil, err
	}
	log.Println("[DB] Connected to the SQLite database.")
	db.migrate()
	log.Println("[DB] Database schema and tables initialized.")
	return db, nil
}

// All runs a query and returns ordered rows.
func (db *DB) All(query string, args ...any) ([]OM, error) {
	rows, err := db.QueryContext(context.Background(), query, args...)
	if err != nil {
		return nil, err
	}
	return scanRows(rows)
}

// Get returns the first row or nil.
func (db *DB) Get(query string, args ...any) (OM, error) {
	rows, err := db.All(query, args...)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

// Run executes a statement and returns lastID and changes, like node-sqlite3's `this`.
func (db *DB) Run(query string, args ...any) (lastID int64, changes int64, err error) {
	res, err := db.ExecContext(context.Background(), query, args...)
	if err != nil {
		return 0, 0, err
	}
	lastID, _ = res.LastInsertId()
	changes, _ = res.RowsAffected()
	return lastID, changes, nil
}

// Tx is a write transaction (BEGIN IMMEDIATE) with the same helpers as DB.
type Tx struct{ *sql.Tx }

// Begin starts an immediate transaction.
func (db *DB) Begin() (*Tx, error) {
	tx, err := db.DB.Begin()
	if err != nil {
		return nil, err
	}
	return &Tx{tx}, nil
}

func (tx *Tx) All(query string, args ...any) ([]OM, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	return scanRows(rows)
}

func (tx *Tx) Run(query string, args ...any) (lastID int64, changes int64, err error) {
	res, err := tx.Exec(query, args...)
	if err != nil {
		return 0, 0, err
	}
	lastID, _ = res.LastInsertId()
	changes, _ = res.RowsAffected()
	return lastID, changes, nil
}

// try executes a migration statement whose failure is expected when already applied.
func (db *DB) try(query string) int64 {
	_, n, _ := db.Run(query)
	return n
}

func (db *DB) mustExec(name, query string) bool {
	if _, err := db.Exec(query); err != nil {
		log.Printf("[DB] Error creating '%s' table: %v", name, err)
		return false
	}
	return true
}

// migrate mirrors the schema setup of src/db.js (idempotent, safe to run beside Node).
func (db *DB) migrate() {
	if db.mustExec("users", `CREATE TABLE IF NOT EXISTS users (id INTEGER PRIMARY KEY AUTOINCREMENT, username TEXT UNIQUE, password TEXT, password_plain TEXT, isAdmin INTEGER DEFAULT 0, canUseDvr INTEGER DEFAULT 0, allowed_sources TEXT, allowed_tabs TEXT, created_at TEXT, last_login TEXT)`) {
		db.try("ALTER TABLE users ADD COLUMN canUseDvr INTEGER DEFAULT 0")
		db.try("ALTER TABLE users ADD COLUMN allowed_sources TEXT")
		db.try("ALTER TABLE users ADD COLUMN password_plain TEXT")
		if n := db.try("UPDATE users SET password_plain = NULL WHERE password_plain IS NOT NULL"); n > 0 {
			log.Printf("[DB] Removed %d stored plaintext password(s).", n)
		}
		db.try("ALTER TABLE users ADD COLUMN allowed_tabs TEXT")
		db.try("ALTER TABLE users ADD COLUMN created_at TEXT")
		db.try("UPDATE users SET created_at = datetime('now') WHERE created_at IS NULL")
		db.try("ALTER TABLE users ADD COLUMN last_login TEXT")
		db.try("UPDATE users SET allowed_sources = NULL WHERE allowed_sources = '{}' OR isAdmin = 1 OR id = 1")
	}
	db.mustExec("user_settings", `CREATE TABLE IF NOT EXISTS user_settings (user_id INTEGER NOT NULL, key TEXT NOT NULL, value TEXT, FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE, PRIMARY KEY (user_id, key))`)
	db.mustExec("multiview_layouts", `CREATE TABLE IF NOT EXISTS multiview_layouts (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, name TEXT NOT NULL, layout_data TEXT NOT NULL, FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE)`)
	db.mustExec("notifications", `CREATE TABLE IF NOT EXISTS notifications (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, channelId TEXT NOT NULL, channelName TEXT NOT NULL, channelLogo TEXT, programTitle TEXT NOT NULL, programDesc TEXT, programStart TEXT NOT NULL, programStop TEXT NOT NULL, notificationTime TEXT NOT NULL, programId TEXT NOT NULL, status TEXT DEFAULT 'pending', triggeredAt TEXT, FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE)`)
	db.mustExec("push_subscriptions", `CREATE TABLE IF NOT EXISTS push_subscriptions (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, endpoint TEXT UNIQUE NOT NULL, p256dh TEXT NOT NULL, auth TEXT NOT NULL, FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE)`)
	db.mustExec("notification_deliveries", `CREATE TABLE IF NOT EXISTS notification_deliveries (id INTEGER PRIMARY KEY AUTOINCREMENT, notification_id INTEGER NOT NULL, subscription_id INTEGER NOT NULL, status TEXT NOT NULL DEFAULT 'pending', updatedAt TEXT NOT NULL, FOREIGN KEY (notification_id) REFERENCES notifications(id) ON DELETE CASCADE, FOREIGN KEY (subscription_id) REFERENCES push_subscriptions(id) ON DELETE CASCADE)`)
	db.mustExec("dvr_jobs", `CREATE TABLE IF NOT EXISTS dvr_jobs (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, channelId TEXT NOT NULL, channelName TEXT NOT NULL, programTitle TEXT NOT NULL, startTime TEXT NOT NULL, endTime TEXT NOT NULL, status TEXT NOT NULL, ffmpeg_pid INTEGER, filePath TEXT, profileId TEXT, userAgentId TEXT, preBufferMinutes INTEGER, postBufferMinutes INTEGER, errorMessage TEXT, isConflicting INTEGER DEFAULT 0, FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE)`)
	db.try("ALTER TABLE dvr_jobs ADD COLUMN programStart TEXT")
	db.try("ALTER TABLE dvr_jobs ADD COLUMN actualStartTime TEXT")
	db.mustExec("dvr_recordings", `CREATE TABLE IF NOT EXISTS dvr_recordings (id INTEGER PRIMARY KEY AUTOINCREMENT, job_id INTEGER, user_id INTEGER NOT NULL, channelName TEXT NOT NULL, programTitle TEXT NOT NULL, startTime TEXT NOT NULL, durationSeconds INTEGER, fileSizeBytes INTEGER, filePath TEXT UNIQUE NOT NULL, FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE, FOREIGN KEY (job_id) REFERENCES dvr_jobs(id) ON DELETE SET NULL)`)

	if db.mustExec("movies", `CREATE TABLE IF NOT EXISTS movies (
		id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, year INTEGER, description TEXT, logo TEXT,
		tmdb_id TEXT, imdb_id TEXT, category_name TEXT, provider_unique_id TEXT UNIQUE,
		created_at TEXT DEFAULT CURRENT_TIMESTAMP, updated_at TEXT DEFAULT CURRENT_TIMESTAMP)`) {
		for _, c := range []string{"director TEXT", "cast TEXT", "genre TEXT", "rating TEXT", "duration TEXT", "duration_secs INTEGER", "release_date TEXT", "country TEXT", "backdrop_url TEXT", "youtube_trailer TEXT"} {
			db.try("ALTER TABLE movies ADD COLUMN " + c)
		}
	}
	if db.mustExec("series", `CREATE TABLE IF NOT EXISTS series (
		id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, year INTEGER, description TEXT, logo TEXT,
		tmdb_id TEXT, imdb_id TEXT, category_name TEXT, provider_unique_id TEXT UNIQUE, director TEXT, cast TEXT,
		created_at TEXT DEFAULT CURRENT_TIMESTAMP, updated_at TEXT DEFAULT CURRENT_TIMESTAMP)`) {
		for _, c := range []string{"director TEXT", "cast TEXT", "genre TEXT", "rating TEXT", "release_date TEXT", "country TEXT", "backdrop_url TEXT", "youtube_trailer TEXT"} {
			db.try("ALTER TABLE series ADD COLUMN " + c)
		}
	}
	if db.mustExec("episodes", `CREATE TABLE IF NOT EXISTS episodes (
		id INTEGER PRIMARY KEY AUTOINCREMENT, series_id INTEGER NOT NULL, season_num INTEGER NOT NULL, episode_num INTEGER NOT NULL,
		name TEXT, description TEXT, air_date TEXT, duration TEXT, duration_secs INTEGER, tmdb_id TEXT, imdb_id TEXT,
		created_at TEXT DEFAULT CURRENT_TIMESTAMP, updated_at TEXT DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY (series_id) REFERENCES series(id) ON DELETE CASCADE)`) {
		db.try("ALTER TABLE episodes ADD COLUMN duration TEXT")
		db.try("ALTER TABLE episodes ADD COLUMN duration_secs INTEGER")
	}
	db.mustExec("vod_categories", `CREATE TABLE IF NOT EXISTS vod_categories (
		id INTEGER PRIMARY KEY AUTOINCREMENT, category_id TEXT UNIQUE NOT NULL, category_name TEXT NOT NULL,
		created_at TEXT DEFAULT CURRENT_TIMESTAMP, updated_at TEXT DEFAULT CURRENT_TIMESTAMP)`)
	db.mustExec("provider_movie_relations", `CREATE TABLE IF NOT EXISTS provider_movie_relations (
		provider_id TEXT NOT NULL, movie_id INTEGER NOT NULL, stream_id TEXT NOT NULL, container_extension TEXT, last_seen TEXT NOT NULL,
		FOREIGN KEY (movie_id) REFERENCES movies(id) ON DELETE CASCADE, PRIMARY KEY (provider_id, stream_id))`)
	db.mustExec("provider_series_relations", `CREATE TABLE IF NOT EXISTS provider_series_relations (
		provider_id TEXT NOT NULL, series_id INTEGER NOT NULL, external_series_id TEXT NOT NULL, last_seen TEXT NOT NULL,
		FOREIGN KEY (series_id) REFERENCES series(id) ON DELETE CASCADE, PRIMARY KEY (provider_id, external_series_id))`)
	if db.mustExec("provider_episode_relations", `CREATE TABLE IF NOT EXISTS provider_episode_relations (
		provider_id TEXT NOT NULL, episode_id INTEGER NOT NULL, provider_stream_id TEXT NOT NULL, container_extension TEXT, last_seen TEXT NOT NULL,
		FOREIGN KEY (episode_id) REFERENCES episodes(id) ON DELETE CASCADE, PRIMARY KEY (provider_id, episode_id))`) {
		db.try("ALTER TABLE provider_episode_relations ADD COLUMN container_extension TEXT")
	}
	if db.mustExec("stream_history", `CREATE TABLE IF NOT EXISTS stream_history (
		id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, username TEXT NOT NULL, channel_id TEXT, channel_name TEXT,
		start_time TEXT NOT NULL, end_time TEXT, duration_seconds INTEGER, status TEXT NOT NULL, client_ip TEXT, channel_logo TEXT,
		stream_profile_name TEXT, media_type TEXT DEFAULT 'live', client_info TEXT)`) {
		db.try("ALTER TABLE stream_history ADD COLUMN channel_logo TEXT")
		db.try("ALTER TABLE stream_history ADD COLUMN stream_profile_name TEXT")
		db.try("ALTER TABLE stream_history ADD COLUMN client_info TEXT")
		db.try("ALTER TABLE stream_history ADD COLUMN media_type TEXT DEFAULT 'live'")
		db.try(`UPDATE stream_history SET client_ip = SUBSTR(client_ip, 8) WHERE client_ip LIKE '::ffff:%'`)
		db.try(`UPDATE stream_history SET media_type = CASE
			WHEN channel_name LIKE '%S0%E0%' OR channel_name LIKE '%S0%E1%' OR channel_name LIKE '%S1%E0%' OR channel_name LIKE '%Season %' THEN 'series'
			WHEN channel_id IS NULL AND channel_name IS NOT NULL AND channel_name != 'Direct Stream' THEN 'movie'
			ELSE 'live' END WHERE media_type IS NULL OR media_type = ''`)
	}
	db.mustExec("watch_progress", `CREATE TABLE IF NOT EXISTS watch_progress (
		user_id INTEGER NOT NULL, content_type TEXT NOT NULL, content_id TEXT NOT NULL,
		progress_seconds REAL NOT NULL DEFAULT 0, duration_seconds REAL NOT NULL DEFAULT 0, updated_at TEXT DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE, PRIMARY KEY (user_id, content_type, content_id))`)
	db.mustExec("channel_logos", `CREATE TABLE IF NOT EXISTS channel_logos (
		channel_key TEXT PRIMARY KEY, channel_id TEXT, tvg_id TEXT, normalized_name TEXT, channel_name TEXT, source_url TEXT,
		epg_icon_url TEXT, file_name TEXT, content_type TEXT, content_hash TEXT, file_size INTEGER DEFAULT 0,
		match_type TEXT DEFAULT 'direct', updated_at TEXT DEFAULT CURRENT_TIMESTAMP)`)
	db.try("ALTER TABLE channel_logos ADD COLUMN epg_icon_url TEXT")
	db.try("ALTER TABLE channel_logos ADD COLUMN match_type TEXT DEFAULT 'direct'")
	db.try("CREATE INDEX IF NOT EXISTS idx_channel_logos_tvg_id ON channel_logos(tvg_id)")
	db.try("CREATE INDEX IF NOT EXISTS idx_channel_logos_norm_name ON channel_logos(normalized_name)")
	// express-session store (connect-sqlite3 layout), shared with the Node server during migration.
	db.try("CREATE TABLE IF NOT EXISTS sessions (sid PRIMARY KEY, expired, sess)")
}

// nowMs returns the current Unix time in milliseconds (JavaScript Date.now()).
func nowMs() int64 { return time.Now().UnixMilli() }
