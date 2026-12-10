package app

import (
	"log"
	"math"
	"sync"
	"time"
)

const (
	maxTimerDelayMs            = 2147483647
	minScheduledRefreshDelayMs = 60 * 1000
)

type sourceScheduler struct {
	mu          sync.Mutex
	timers      map[string]*time.Timer
	lastAttempt map[string]int64
	running     *sync.WaitGroup
	runMu       sync.Mutex
}

func newSourceScheduler() *sourceScheduler {
	return &sourceScheduler{timers: map[string]*time.Timer{}, lastAttempt: map[string]int64{}}
}

// notifyClientsSourcesUpdated broadcasts sources-updated to every client.
func (a *App) notifyClientsSourcesUpdated(trigger string) {
	var last any
	if v := a.getSettings().Get("sourcesLastUpdated"); Truthy(v) {
		last = v
	}
	a.broadcastSseToAll("sources-updated", Obj("sourcesLastUpdated", last, "trigger", trigger), false)
}

// runScheduledSourceProcessing runs (or joins) one background processAndMergeSources.
func (a *App) runScheduledSourceProcessing() {
	s := a.sched
	s.runMu.Lock()
	if s.running != nil {
		wg := s.running
		s.runMu.Unlock()
		wg.Wait()
		return
	}
	wg := &sync.WaitGroup{}
	wg.Add(1)
	s.running = wg
	s.runMu.Unlock()
	defer func() {
		s.runMu.Lock()
		s.running = nil
		s.runMu.Unlock()
		wg.Done()
	}()
	settings := a.processAndMergeSources(nil)
	if err := a.writeSettingsFile(settings); err == nil {
		a.notifyClientsSourcesUpdated("scheduled")
	}
}

func parseDateMs(v any) int64 {
	s, ok := v.(string)
	if !ok || s == "" {
		return 0
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UnixMilli()
	}
	return 0
}

// updateAndScheduleSourceRefreshes mirrors src/sources/scheduler.js.
func (a *App) updateAndScheduleSourceRefreshes() {
	log.Println("[SCHEDULER] Updating and scheduling all source refreshes...")
	s := a.sched
	settings := a.getSettings()
	all := append(sourceList(settings, "m3uSources"), sourceList(settings, "epgSources")...)
	active := map[string]bool{}
	findCurrent := func(id any) OM {
		cur := a.getSettings()
		for _, src := range append(sourceList(cur, "m3uSources"), sourceList(cur, "epgSources")...) {
			if src.Get("id") == id {
				return src
			}
		}
		return nil
	}
	lastUpdated := func(src OM) int64 {
		return max(parseDateMs(src.Get("lastUpdated")), parseDateMs(a.getSettings().Get("sourcesLastUpdated")))
	}
	computeDelay := func(src OM, period int64) int64 {
		s.mu.Lock()
		attempt := s.lastAttempt[JSString(src.Get("id"))]
		s.mu.Unlock()
		last := max(lastUpdated(src), attempt)
		remaining := int64(minScheduledRefreshDelayMs)
		if last != 0 {
			remaining = last + period - nowMs()
		}
		return min(int64(maxTimerDelayMs), max(int64(minScheduledRefreshDelayMs), remaining))
	}
	for _, src := range all {
		hours, _ := JSNumber(src.Get("refreshHours"))
		if src.Get("type") != "url" || !Truthy(src.Get("isActive")) || !(hours > 0) {
			continue
		}
		src := src
		id := JSString(src.Get("id"))
		name := JSString(src.Get("name"))
		active[id] = true
		s.mu.Lock()
		if t, ok := s.timers[id]; ok {
			t.Stop()
		}
		s.mu.Unlock()
		period := int64(hours * 3600 * 1000)
		var scheduleNext func(delay int64)
		scheduleNext = func(delay int64) {
			t := time.AfterFunc(time.Duration(delay)*time.Millisecond, func() {
				cur := findCurrent(src.Get("id"))
				if cur == nil {
					cur = src
				}
				remaining := computeDelay(cur, period)
				if lu := lastUpdated(cur); lu != 0 && nowMs()-lu < period-minScheduledRefreshDelayMs {
					log.Printf("[SCHEDULER_RUN] %q was refreshed recently, next check in %d min.", name, int64(math.Round(float64(remaining)/60000)))
					scheduleNext(remaining)
					return
				}
				log.Printf("[SCHEDULER_RUN] Auto-refresh triggered for %q.", name)
				s.mu.Lock()
				s.lastAttempt[id] = nowMs()
				s.mu.Unlock()
				a.runScheduledSourceProcessing()
				log.Printf("[SCHEDULER_RUN] Successfully refreshed and processed sources for %q.", name)
				scheduleNext(min(int64(maxTimerDelayMs), period))
			})
			s.mu.Lock()
			s.timers[id] = t
			s.mu.Unlock()
		}
		initial := computeDelay(src, period)
		log.Printf("[SCHEDULER] Scheduling refresh for %q (ID: %s) every %s hours, next run in %d min.", name, id, JSString(src.Get("refreshHours")), int64(math.Round(float64(initial)/60000)))
		scheduleNext(initial)
	}
	s.mu.Lock()
	for id, t := range s.timers {
		if !active[id] {
			log.Printf("[SCHEDULER] Clearing obsolete refresh timer for source ID: %s", id)
			t.Stop()
			delete(s.timers, id)
		}
	}
	n := len(s.timers)
	s.mu.Unlock()
	log.Printf("[SCHEDULER] Finished scheduling. Active timers: %d", n)
}
