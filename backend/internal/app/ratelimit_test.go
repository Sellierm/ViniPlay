package app

import (
	"testing"
	"time"
)

func newTestLimiter(window time.Duration, max int) (*failureLimiter, *time.Time) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	l := newFailureLimiter(window, max)
	l.now = func() time.Time { return now }
	return l, &now
}

func TestFailureLimiterBlocksAfterMaxFailures(t *testing.T) {
	l, now := newTestLimiter(15*time.Minute, 3)
	for i := 0; i < 3; i++ {
		if d := l.retryAfter("1.2.3.4"); d != 0 {
			t.Fatalf("blocked after %d failures (retry %v), want allowed", i, d)
		}
		l.fail("1.2.3.4")
		*now = now.Add(time.Minute)
	}
	// Failures at 12:00, 12:01, 12:02; now 12:03: blocked until 12:15, when the first ages out.
	if d := l.retryAfter("1.2.3.4"); d != 12*time.Minute {
		t.Fatalf("retryAfter = %v, want 12m", d)
	}
	if d := l.retryAfter("5.6.7.8"); d != 0 {
		t.Fatalf("other key blocked (retry %v)", d)
	}
	*now = now.Add(12 * time.Minute)
	if d := l.retryAfter("1.2.3.4"); d != 0 {
		t.Fatalf("still blocked once the oldest failure left the window (retry %v)", d)
	}
}

func TestFailureLimiterResetClearsFailures(t *testing.T) {
	l, _ := newTestLimiter(15*time.Minute, 2)
	l.fail("admin")
	l.fail("admin")
	if l.retryAfter("admin") == 0 {
		t.Fatal("not blocked after max failures")
	}
	l.reset("admin")
	if d := l.retryAfter("admin"); d != 0 {
		t.Fatalf("blocked after reset (retry %v)", d)
	}
}

func TestFailureLimiterBoundsKeys(t *testing.T) {
	l, now := newTestLimiter(time.Minute, 5)
	for i := 0; i < failureLimiterMaxKeys; i++ {
		l.fail(string(rune('a'+i%26)) + time.Duration(i).String())
	}
	if len(l.fails) != failureLimiterMaxKeys {
		t.Fatalf("len = %d, want %d", len(l.fails), failureLimiterMaxKeys)
	}
	// All entries are live: a new key resets the map instead of growing it.
	l.fail("new")
	if len(l.fails) != 1 {
		t.Fatalf("len after overflow = %d, want 1", len(l.fails))
	}
	// Expired entries are pruned first.
	for i := 0; i < failureLimiterMaxKeys-1; i++ {
		l.fail(time.Duration(i).String())
	}
	*now = now.Add(2 * time.Minute)
	l.fail("after")
	if len(l.fails) != 1 {
		t.Fatalf("len after pruning = %d, want 1", len(l.fails))
	}
}
