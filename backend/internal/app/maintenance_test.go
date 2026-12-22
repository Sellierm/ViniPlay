package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// newTestApp returns an App on an empty database. settings lists the keys a test cares about.
func newTestApp(t *testing.T, settings string) *App {
	t.Helper()
	dir := t.TempDir()
	db, err := OpenDB(filepath.Join(dir, "viniplay.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	path := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(path, []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	return &App{db: db, st: newEngineState(), cfg: &Config{SettingsPath: path, ImageCacheDir: filepath.Join(dir, "images")}}
}

func count(t *testing.T, a *App, query string) int64 {
	t.Helper()
	row, err := a.db.Get("SELECT COUNT(*) AS n FROM " + query)
	if err != nil {
		t.Fatal(err)
	}
	return Int64(row.Get("n"))
}

func TestPurgeUnusedVod(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	old, recent := isoTime(now.AddDate(0, -5, 0)), isoTime(now.AddDate(0, 0, -3))
	a := newTestApp(t, `{"streamProfiles":[],"m3uSources":[{"id":"on","isActive":true},{"id":"off-old","isActive":false},{"id":"off-recent","isActive":false}]}`)
	for i, p := range []struct{ id, seen string }{{"on", old}, {"off-old", old}, {"off-recent", recent}, {"gone", old}} {
		for _, q := range []string{
			"INSERT INTO movies (id, name, provider_unique_id) VALUES (?, 'm' || ?2, ?2)",
			"INSERT INTO series (id, name, provider_unique_id) VALUES (?, 's' || ?2, ?2)",
		} {
			if _, _, err := a.db.Run(q, i+1, p.id); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := a.db.Run("INSERT INTO provider_movie_relations (provider_id, movie_id, stream_id, last_seen) VALUES (?, ?, ?, ?)", p.id, i+1, i+1, p.seen); err != nil {
			t.Fatal(err)
		}
		if _, _, err := a.db.Run("INSERT INTO provider_series_relations (provider_id, series_id, external_series_id, last_seen) VALUES (?, ?, ?, ?)", p.id, i+1, i+1, p.seen); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.purgeUnusedVod(now); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"provider_movie_relations", "provider_series_relations"} {
		if n := count(t, a, table+" WHERE provider_id IN ('on', 'off-recent')"); n != 2 {
			t.Errorf("%s: %d rows kept for the sources in use, want 2", table, n)
		}
		if n := count(t, a, table); n != 2 {
			t.Errorf("%s: %d rows left, want 2", table, n)
		}
	}
	for _, table := range []string{"movies", "series"} {
		if n := count(t, a, table); n != 2 {
			t.Errorf("%s: %d rows left, want 2", table, n)
		}
	}
}

// Without a readable list of sources, every catalogue would look unused.
func TestPurgeUnusedVodNeedsSources(t *testing.T) {
	for name, settings := range map[string]string{"no source": `{"streamProfiles":[],"m3uSources":[]}`, "unreadable settings": `{"m3uSources":[{"id":"x"`} {
		t.Run(name, func(t *testing.T) {
			a := newTestApp(t, settings)
			if _, _, err := a.db.Run("INSERT INTO provider_movie_relations (provider_id, movie_id, stream_id, last_seen) VALUES ('x', 1, 1, '2020-01-01T00:00:00.000Z')"); err != nil {
				t.Fatal(err)
			}
			if err := a.purgeUnusedVod(time.Now()); err != nil {
				t.Fatal(err)
			}
			if n := count(t, a, "provider_movie_relations"); n != 1 {
				t.Fatalf("%d rows left, want 1", n)
			}
		})
	}
}

func TestHistoryIsClosedOnStopAndStart(t *testing.T) {
	a := newTestApp(t, `{}`)
	start := isoTime(time.Now().Add(-90 * time.Second))
	add := func() int64 {
		id, _, err := a.db.Run("INSERT INTO stream_history (user_id, username, start_time, status) VALUES (1, 'u', ?, 'playing')", start)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	a.st.setStream("k", &streamProc{HistoryID: add(), StartTime: start})
	a.endAllStreams()
	if n := count(t, a, "stream_history WHERE status = 'stopped' AND end_time IS NOT NULL AND duration_seconds BETWEEN 89 AND 95"); n != 1 {
		t.Fatal("a stream running at shutdown did not get its real end")
	}
	if len(a.st.streams) != 0 {
		t.Fatal("stream still registered after shutdown")
	}

	add() // left by a crash
	a.closeInterruptedHistory()
	if n := count(t, a, "stream_history WHERE status = 'playing'"); n != 0 {
		t.Fatalf("%d entries still playing after startup", n)
	}
	if n := count(t, a, "stream_history WHERE status = 'stopped' AND end_time IS NULL AND duration_seconds IS NULL"); n != 1 {
		t.Fatal("an interrupted entry got an invented end")
	}
}
