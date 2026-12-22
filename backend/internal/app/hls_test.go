package app

import (
	"os"
	"path/filepath"
	"testing"
)

// A viewer who restarts a stream within 30 s gets a session with the same id. The delayed cleanup of
// the first session used to delete the directory the second one was writing to.
func TestHLSCleanupKeepsRestartedSession(t *testing.T) {
	root, id := filepath.Join(t.TempDir(), "hls"), "357709054952d73f"
	reg := newHLSRegistry()
	first, err := reg.newDir(root, id)
	if err != nil {
		t.Fatal(err)
	}
	second, err := reg.newDir(root, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(second, "seg_00000.ts"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	reg.removeDir(id, first)
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Fatalf("first session directory still there: %v", err)
	}
	if got := reg.segmentDir(id); got != second {
		t.Fatalf("segmentDir = %q, want %q", got, second)
	}
	if _, err := os.Stat(filepath.Join(second, "seg_00000.ts")); err != nil {
		t.Fatalf("segment of the running session was removed: %v", err)
	}

	reg.removeDir(id, second)
	if got := reg.segmentDir(id); got != "" {
		t.Fatalf("segmentDir = %q after the last cleanup, want none", got)
	}
}
