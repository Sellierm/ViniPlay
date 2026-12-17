package app

import (
	"sync"
	"time"
)

// failureLimiter counts failed attempts per key (an IP, a username) over a sliding window.
// Only failures are recorded: a key is blocked once it reaches max failures inside the window,
// and unblocks as its oldest failures age out.
type failureLimiter struct {
	mu     sync.Mutex
	window time.Duration
	max    int
	now    func() time.Time
	fails  map[string][]time.Time
}

// failureLimiterMaxKeys bounds memory when many distinct keys are seen (spoofed IPs, random usernames).
const failureLimiterMaxKeys = 10000

func newFailureLimiter(window time.Duration, max int) *failureLimiter {
	return &failureLimiter{window: window, max: max, now: time.Now, fails: map[string][]time.Time{}}
}

// recent drops the failures of key that are outside the window. Caller holds mu.
func (l *failureLimiter) recent(key string, now time.Time) []time.Time {
	list := l.fails[key]
	kept := list[:0]
	for _, t := range list {
		if now.Sub(t) < l.window {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(l.fails, key)
		return nil
	}
	l.fails[key] = kept
	return kept
}

// retryAfter returns how long key stays blocked, or 0 if it may try again now.
func (l *failureLimiter) retryAfter(key string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	list := l.recent(key, now)
	if len(list) < l.max {
		return 0
	}
	// Unblocked once enough failures have aged out to fall back under max.
	return l.window - now.Sub(list[len(list)-l.max])
}

// fail records a failed attempt for key.
func (l *failureLimiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if _, ok := l.fails[key]; !ok && len(l.fails) >= failureLimiterMaxKeys {
		for k := range l.fails {
			l.recent(k, now)
		}
		if len(l.fails) >= failureLimiterMaxKeys {
			l.fails = map[string][]time.Time{}
		}
	}
	l.fails[key] = append(l.recent(key, now), now)
}

// reset forgets the failures of key (after a successful login).
func (l *failureLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, key)
}
