package app

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"downit/internal/config"
	"downit/internal/media"
	dui "downit/internal/ui"
)

func newTestApp(t *testing.T) *App {
	t.Setenv("DOWNIT_HOME", t.TempDir())
	s := config.Defaults()
	s.Folder = t.TempDir()
	a := &App{settings: &s, page: "downloads", quality: "best", byTask: map[[2]int64]*item{}, thumbs: map[string]*ui.Bitmap{}}
	a.list.Key = func(i int) any {
		list := a.visible
		if list == nil {
			list = a.items
		}
		return list[i].key
	}
	return a
}

func TestPages(t *testing.T) {
	a := newTestApp(t)
	tt := ui.NewTester(a.view, 980, 640)
	if !tt.HasText("Paste a link to download it") {
		t.Fatalf("empty state missing: %q", tt.Texts())
	}
	for _, page := range []string{"Browser", "Subscriptions", "Settings", "Downloads"} {
		if err := tt.Click(page); err != nil {
			t.Fatalf("click %s: %v", page, err)
		}
		tt.Frame()
	}
	a.page = "browser"
	a.detectedStreams = []detectedStream{{URL: "https://cdn.example.com/master.m3u8", Kind: "hls", Duration: 7883}}
	a.streamDrawer = true
	tt.Frame()
	if !tt.HasText("Detected Media (1)") || !tt.HasText("master.m3u8") || !tt.HasText("02:11:23") {
		t.Errorf("browser texts %q", tt.Texts())
	}
	a.page = "settings"
	tt.Frame()
	if !tt.HasText("Save to") || !tt.HasText("Connections per download") || !tt.HasText("Keep the computer awake") {
		t.Errorf("settings texts %q", tt.Texts())
	}
	a.page = "subs"
	tt.Frame()
	if !tt.HasText("No subscriptions yet") {
		t.Errorf("subs texts %q", tt.Texts())
	}
}

func TestRowsFollowEvents(t *testing.T) {
	a := newTestApp(t)
	j := &job{id: 1, cancel: func() {}}
	it := &item{key: a.newKey(), url: "https://example.com/v", title: "example.com/v", status: stLooking, job: j, when: time.Now(), frac: -1}
	a.items = []*item{it}
	a.byTask[[2]int64{1, 1}] = it
	tt := ui.NewTester(a.view, 980, 640)
	if !tt.HasText("Looking at the link…") {
		t.Fatalf("texts %q", tt.Texts())
	}
	a.apply(1, dui.Event{Kind: "info", Task: 1, Title: "A Video", Site: "Vimeo", Quality: "1080p", Path: "/tmp/A Video.mp4"})
	a.apply(1, dui.Event{Kind: "progress", Task: 1, Fraction: 0.5, Downloaded: 50e6, Total: 100e6, Speed: 5e6, ETA: 10})
	tt.Frame()
	var line string
	for _, s := range tt.Texts() {
		if strings.Contains(s, "50%") {
			line = s
		}
	}
	if line == "" || !tt.HasText("A Video") {
		t.Fatalf("progress not shown: %q", tt.Texts())
	}
	// A playlist item arrives as a new task of the same job.
	a.apply(1, dui.Event{Kind: "start", Task: 2, URL: "https://example.com/2"})
	a.apply(1, dui.Event{Kind: "error", Task: 2, URL: "https://example.com/2", Error: "boom"})
	a.apply(1, dui.Event{Kind: "done", Task: 1, Path: "/tmp/A Video.mp4", Size: 100e6})
	tt.Frame()
	if len(a.items) != 2 || a.items[0].status != stFailed || it.status != stDone {
		t.Fatalf("items %d, first %v, done %v", len(a.items), a.items[0].status, it.status)
	}
	if !tt.HasText("boom") || a.activeCount() != 0 {
		t.Errorf("texts %q active %d", tt.Texts(), a.activeCount())
	}

	// Filter by Failed.
	a.filterMode = 3
	tt.Frame()
	if len(a.visible) != 1 || a.visible[0].status != stFailed {
		t.Errorf("failed filter got %d items", len(a.visible))
	}

	// Error modal displays full message.
	a.errModal = a.items[0]
	a.errOpen = true
	tt.Frame()
	if !tt.HasText("Download Failed") || !tt.HasText("Copy Error") {
		t.Errorf("error modal missing: %q", tt.Texts())
	}
	a.errOpen = false
	a.filterMode = 0

	// Paused download preserves and shows its progress percentage.
	a.apply(1, dui.Event{Kind: "start", Task: 3, URL: "https://example.com/3"})
	a.apply(1, dui.Event{Kind: "info", Task: 3, Title: "Paused Clip", Site: "YouTube", Quality: "1080p", Path: "/tmp/Paused Clip.mp4"})
	a.apply(1, dui.Event{Kind: "progress", Task: 3, Fraction: 0.42, Downloaded: 42e6, Total: 100e6, Speed: 1e6, ETA: 58})
	a.apply(1, dui.Event{Kind: "stopped", Task: 3, URL: "https://example.com/3"})
	tt.Frame()
	if !tt.HasText("Paused at 42%") {
		t.Errorf("paused progress missing: %q", tt.Texts())
	}
}

func TestInspectModal(t *testing.T) {
	a := newTestApp(t)
	med := &media.Media{
		Title:    "Sample Clip",
		Site:     "YouTube",
		Author:   "Channel",
		Duration: 125,
		Formats: []media.Format{
			{ID: "137", Ext: "mp4", Height: 1080, VCodec: "avc1", ACodec: "none", Size: 50e6},
			{ID: "140", Ext: "m4a", VCodec: "none", ACodec: "mp4a", ABR: 128, Size: 5e6},
		},
		Subtitles: []media.Subtitle{{Lang: "en", Ext: "vtt"}},
	}
	a.inspect = inspectState{
		open:     true,
		url:      "https://youtube.com/watch?v=abc",
		media:    med,
		quality:  "best",
		to:       "auto",
		sponsors: "keep",
	}
	a.buildFormatOptions(med)
	tt := ui.NewTester(a.view, 980, 640)
	if !tt.HasText("Inspect & Download") || !tt.HasText("Sample Clip") || !tt.HasText("Available: en") {
		t.Errorf("inspect modal texts %q", tt.Texts())
	}

	// Switch to playlist inspection.
	a.inspect.media = &media.Media{
		Title:      "My Playlist",
		Site:       "YouTube",
		IsPlaylist: true,
		Entries: []media.Entry{
			{Title: "First Video", URL: "https://example.com/1", Duration: 30},
			{Title: "Second Video", URL: "https://example.com/2", Duration: 45},
		},
	}
	a.inspect.checked = []bool{true, false}
	tt.Frame()
	if !tt.HasText("Download (1)") || !tt.HasText("1. First Video (00:30)") {
		t.Errorf("playlist inspect texts %q", tt.Texts())
	}
}

func TestTopSelectsAndSubHelpers(t *testing.T) {
	a := newTestApp(t)
	a.link = "https://youtu.be/abc"
	a.peekURL = "https://youtu.be/abc"
	a.peekSubs = []media.Subtitle{
		{Lang: "en", Ext: "vtt"},
		{Lang: "de", Ext: "vtt"},
		{Lang: "fr", Ext: "vtt", Auto: true},
	}
	tt := ui.NewTester(a.view, 980, 640)
	if !tt.HasText("Video · Best") || !tt.HasText("Subtitles (3)") {
		t.Fatalf("top selects missing: %q", tt.Texts())
	}
	// Open the universal Video/Audio select and pick Audio.
	if err := tt.Click("Video · Best"); err != nil {
		t.Fatalf("open media menu: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Audio only (M4A)"); err != nil {
		t.Fatalf("pick audio: %v", err)
	}
	tt.Frame()
	if a.audioIdx != 1 || !tt.HasText("Audio (M4A)") {
		t.Fatalf("expected Audio (M4A), got audioIdx=%d (%q)", a.audioIdx, tt.Texts())
	}

	// Open the Subtitles select and pick en.
	if err := tt.Click("Subtitles (3)"); err != nil {
		t.Fatalf("open subs menu: %v", err)
	}
	tt.Frame()
	if err := tt.Click("en"); err != nil {
		t.Fatalf("pick en: %v", err)
	}
	tt.Frame()
	if a.subLangs != "en" || !tt.HasText("Subtitles: en") {
		t.Fatalf("expected Subtitles: en, got %q (%q)", a.subLangs, tt.Texts())
	}

	if got := toggleSubLang("en,de", "ja"); got != "en,de,ja" {
		t.Errorf("toggleSubLang add: %q", got)
	}
	if got := toggleSubLang("en,de", "en"); got != "de" {
		t.Errorf("toggleSubLang remove: %q", got)
	}
	if got := toggleSubLang("en", "all"); got != "all" {
		t.Errorf("toggleSubLang all: %q", got)
	}
}

func TestHelpers(t *testing.T) {
	got := links("see https://youtu.be/abc, and\nhttps://vimeo.com/1 https://youtu.be/abc")
	if len(got) != 2 || got[0] != "https://youtu.be/abc" || got[1] != "https://vimeo.com/1" {
		t.Errorf("links %q", got)
	}
	if u := normalizeBrowserURL("vimeo.com/123"); u != "https://vimeo.com/123" {
		t.Errorf("normalize domain: %q", u)
	}
	if u := normalizeBrowserURL("live jazz concert"); !strings.HasPrefix(u, "https://duckduckgo.com/?q=") {
		t.Errorf("normalize search: %q", u)
	}
	if got := formatStreamDuration(7883); got != "02:11:23" {
		t.Errorf("formatStreamDuration: %q", got)
	}
	if got := formatStreamDuration(95); got != "00:01:35" {
		t.Errorf("formatStreamDuration 95: %q", got)
	}
	// Minimal v0 mvhd box (108 bytes): timescale=1000, duration=7883000 -> 7883s.
	mvhd := make([]byte, 108)
	mvhd[3] = 108
	copy(mvhd[4:8], "mvhd")
	mvhd[20], mvhd[21], mvhd[22], mvhd[23] = 0, 0, 0x03, 0xe8 // 1000
	mvhd[24], mvhd[25], mvhd[26], mvhd[27] = 0x00, 0x78, 0x48, 0x78 // 7882872
	if d := parseMVHDDuration(mvhd); int(d+0.5) != 7883 {
		t.Errorf("parseMVHDDuration: %v", d)
	}
}
