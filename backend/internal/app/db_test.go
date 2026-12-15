package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// After a write burst larger than journal_size_limit, a checkpoint followed by a new write
// must bring the WAL file back under the limit instead of keeping the burst's size.
func TestOpenDBLimitsWALSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "viniplay.db")
	db, err := OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const limit = 16 << 20
	row, err := db.Get("PRAGMA journal_size_limit")
	if err != nil {
		t.Fatal(err)
	}
	if got := row.Get("journal_size_limit"); got != int64(limit) {
		t.Fatalf("journal_size_limit = %v, want %d", got, limit)
	}

	if _, _, err := db.Run("CREATE TABLE burst (data BLOB)"); err != nil {
		t.Fatal(err)
	}
	// ~32 MiB in one transaction: the WAL cannot be checkpointed mid-transaction, so it grows past the limit.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	blob := []byte(strings.Repeat("x", 64<<10))
	for i := 0; i < 512; i++ {
		if _, err := tx.Exec("INSERT INTO burst (data) VALUES (?)", blob); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	wal := path + "-wal"
	if fi, err := os.Stat(wal); err != nil || fi.Size() <= limit {
		t.Fatalf("burst should have grown the WAL past %d bytes (size %v, err %v)", limit, fi.Size(), err)
	}

	if _, err := db.Exec("PRAGMA wal_checkpoint(PASSIVE)"); err != nil {
		t.Fatal(err)
	}
	// The first write after a complete checkpoint resets the WAL and truncates it to the limit.
	if _, _, err := db.Run("INSERT INTO burst (data) VALUES (x'00')"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(wal)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() > limit {
		t.Fatalf("WAL is %d bytes after checkpoint and reset, want <= %d", fi.Size(), limit)
	}
}
