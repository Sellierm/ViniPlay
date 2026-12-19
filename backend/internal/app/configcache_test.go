package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestConfigETagFollowsInputs(t *testing.T) {
	dir := t.TempDir()
	epg := filepath.Join(dir, "epg.json")
	if err := os.WriteFile(epg, []byte(`{"a":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	files := []string{epg, filepath.Join(dir, "missing.json")}
	settings := Obj("theme", "dark")
	base := configETag(files, settings, nil)
	if base != configETag(files, Obj("theme", "dark"), nil) {
		t.Fatal("same inputs must give the same ETag")
	}
	if base == configETag(files, Obj("theme", "light"), nil) {
		t.Fatal("a settings change must change the ETag")
	}
	if base == configETag(files, settings, Obj("src1", Obj("allowed", true))) {
		t.Fatal("permissions must change the ETag")
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(epg, later, later); err != nil {
		t.Fatal(err)
	}
	if base == configETag(files, settings, nil) {
		t.Fatal("a rewritten data file must change the ETag")
	}
}

func TestETagMatches(t *testing.T) {
	const tag = `W/"abc"`
	for header, want := range map[string]bool{
		``:              false,
		`W/"abc"`:       true,
		`"abc"`:         true,
		`"x", W/"abc"`:  true,
		`*`:             true,
		`W/"abcd"`:      false,
		`W/"x" , W/"y"`: false,
	} {
		if got := etagMatches(header, tag); got != want {
			t.Errorf("etagMatches(%q) = %t, want %t", header, got, want)
		}
	}
}

func TestConfigCacheKeepsRecentEntries(t *testing.T) {
	var cc configCache
	for i := 0; i < configCacheEntries+2; i++ {
		cc.put(itoa(int64(i)), []byte{byte(i)})
	}
	if cc.get("0") != nil || cc.get("1") != nil {
		t.Fatal("oldest entries must be evicted")
	}
	if g := cc.get("2"); len(g) != 1 || g[0] != 2 {
		t.Fatal("recent entry missing")
	}
	cc.put("new", []byte{9}) // "2" was just used: "3" is now the oldest
	if cc.get("3") != nil || cc.get("2") == nil {
		t.Fatal("eviction must follow recent use")
	}
}
