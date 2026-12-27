package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTouchDownload(t *testing.T) {
	t.Setenv("DOWNIT_HOME", t.TempDir())
	dir := t.TempDir()
	p := filepath.Join(dir, "63378.mp4")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := AddDownload(Download{ID: "63378", URL: "https://cdn.example/hls/63378.m3u8", Title: "63378",
		Site: "Cdn Example", Quality: "best", Path: p, Size: 10, Status: "done", Time: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err := TouchDownload(p, "", "https://assets.example/cover.jpg"); err != nil {
		t.Fatal(err)
	}
	all, err := Downloads()
	if err != nil || len(all) != 1 {
		t.Fatalf("downloads: %v %d", err, len(all))
	}
	if all[0].Thumb != "https://assets.example/cover.jpg" || all[0].Title != "63378" {
		t.Errorf("record not touched: %+v", all[0])
	}

	// A title refresh lands too; an unknown path changes nothing.
	if err := TouchDownload(p, "Page Title", ""); err != nil {
		t.Fatal(err)
	}
	all, _ = Downloads()
	if all[0].Title != "Page Title" {
		t.Errorf("title not updated: %+v", all[0])
	}
	if err := TouchDownload(filepath.Join(dir, "nope.mp4"), "X", "Y"); err != nil {
		t.Fatal(err)
	}
	all, _ = Downloads()
	if len(all) != 1 || all[0].Title != "Page Title" {
		t.Errorf("unknown path touched the library: %+v", all)
	}

	// FindDone hits the cached index and stays consistent after RemoveWhere.
	if found := FindDone("cdn example", "63378", "best"); found == nil || found.Path != p {
		t.Fatalf("FindDone cached lookup failed: %+v", found)
	}
	if n, err := RemoveWhere(func(d Download) bool { return d.ID == "63378" }); err != nil || n != 1 {
		t.Fatalf("RemoveWhere: n=%d err=%v", n, err)
	}
	if found := FindDone("cdn example", "63378", "best"); found != nil {
		t.Fatalf("FindDone returned stale cache entry: %+v", found)
	}
}
