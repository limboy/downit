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
	a.detectedStreams = []detectedStream{{URL: "https://cdn.example.com/master.m3u8", Kind: "hls"}}
	a.streamDrawer = true
	tt.Frame()
	if !tt.HasText("Detected Media (1)") || !tt.HasText("master.m3u8") {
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
}
