package app

import (
	"log"
	"time"
)

// A disabled source keeps its VOD catalogue this long, so turning it back on soon costs nothing.
const unusedVodRetention = 30 * 24 * time.Hour

// deleteProviderVod removes the VOD entries of the given sources, then the titles no source lists.
func (a *App) deleteProviderVod(ids ...string) error {
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range ids {
		for _, q := range []string{
			`DELETE FROM provider_movie_relations WHERE provider_id = ?`,
			`DELETE FROM provider_series_relations WHERE provider_id = ?`,
			`DELETE FROM provider_episode_relations WHERE provider_id = ?`,
		} {
			if _, _, err := tx.Run(q, id); err != nil {
				return err
			}
		}
	}
	for _, q := range []string{
		`DELETE FROM movies WHERE id NOT IN (SELECT DISTINCT movie_id FROM provider_movie_relations)`,
		`DELETE FROM series WHERE id NOT IN (SELECT DISTINCT series_id FROM provider_series_relations)`,
		`DELETE FROM episodes WHERE id NOT IN (SELECT DISTINCT episode_id FROM provider_episode_relations)`,
	} {
		if _, _, err := tx.Run(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// purgeUnusedVod drops the VOD catalogue of sources that are disabled or gone and were not refreshed
// for unusedVodRetention, then gives the space back to the disk. Nobody can see these titles: the
// library only lists active sources, and enabling a source imports its catalogue again.
func (a *App) purgeUnusedVod(now time.Time) error {
	sources := sourceList(a.getSettings(), "m3uSources")
	if len(sources) == 0 {
		return nil // no source at all: more likely unreadable settings than a wish to drop everything
	}
	active := map[string]bool{}
	for _, s := range sources {
		if Truthy(s.Get("isActive")) {
			active[JSString(s.Get("id"))] = true
		}
	}
	rows, err := a.db.All(`SELECT provider_id, MAX(last_seen) AS seen FROM (
		SELECT provider_id, last_seen FROM provider_movie_relations
		UNION ALL SELECT provider_id, last_seen FROM provider_series_relations) GROUP BY provider_id`)
	if err != nil {
		return err
	}
	cutoff := isoTime(now.Add(-unusedVodRetention))
	var unused []string
	for _, r := range rows {
		if id := JSString(r.Get("provider_id")); !active[id] && strOrEmpty(r.Get("seen")) < cutoff {
			unused = append(unused, id)
		}
	}
	if len(unused) == 0 {
		return nil
	}
	if err := a.deleteProviderVod(unused...); err != nil {
		return err
	}
	if len(unused) == len(rows) {
		if _, _, err := a.db.Run("DELETE FROM vod_categories"); err != nil {
			return err
		}
	}
	log.Printf("[DB] Removed the VOD catalogue of %d unused source(s).", len(unused))
	if _, _, err := a.db.Run("VACUUM"); err != nil {
		return err
	}
	_, err = a.db.All("PRAGMA wal_checkpoint(TRUNCATE)")
	return err
}

func (a *App) runVodPurge() {
	if err := a.purgeUnusedVod(time.Now()); err != nil {
		log.Printf("[DB] Could not remove unused VOD data: %v", err)
	}
}

// closeInterruptedHistory runs before the server takes requests: an entry still marked as playing
// belongs to a process that died, so its real end is unknown and stays empty.
func (a *App) closeInterruptedHistory() {
	_, n, err := a.db.Run("UPDATE stream_history SET status = 'stopped' WHERE status = 'playing'")
	if err != nil {
		log.Printf("[STREAM_HISTORY] Could not close interrupted entries: %v", err)
	} else if n > 0 {
		log.Printf("[STREAM_HISTORY] Closed %d entries interrupted by a previous shutdown.", n)
	}
}

// endAllStreams stops every session when the server shuts down, so the history keeps their real end.
func (a *App) endAllStreams() {
	type entry struct {
		id    int64
		start string
	}
	var ends []entry
	a.st.mu.Lock()
	for _, k := range append([]string(nil), a.st.streamOrder...) {
		p := a.st.streams[k]
		ends = append(ends, entry{p.HistoryID, p.StartTime})
		p.kill()
		a.st.deleteStream(k)
	}
	for _, k := range append([]string(nil), a.st.redirectOrder...) {
		r := a.st.redirects[k]
		ends = append(ends, entry{r.HistoryID, r.StartTime})
		a.st.deleteRedirect(k)
	}
	a.st.mu.Unlock()
	now := time.Now()
	for _, e := range ends {
		a.endHistory(e.id, e.start, now)
	}
}
