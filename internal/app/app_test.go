package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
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
	if len(a.items) != 2 || a.items[1].status != stFailed || it.status != stDone {
		t.Fatalf("items %d, second %v, done %v", len(a.items), a.items[1].status, it.status)
	}
	if !tt.HasText("Boom") || a.activeCount() != 0 {
		t.Errorf("texts %q active %d", tt.Texts(), a.activeCount())
	}

	// Filter by Failed.
	a.filterMode = 3
	tt.Frame()
	if len(a.visible) != 1 || a.visible[0].status != stFailed {
		t.Errorf("failed filter got %d items", len(a.visible))
	}

	// Error modal displays full message.
	a.errModal = a.items[1]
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
	if !tt.HasText("Inspect & Download") || !tt.HasText("Sample Clip") || !tt.HasText("en") {
		t.Errorf("inspect modal texts %q", tt.Texts())
	}

	if !tt.HasText("Video · Best (1080p)") || !tt.HasText("Automatic (MP4)") {
		t.Errorf("quality and file type missing: %q", tt.Texts())
	}

	// An exact format is chosen from the quality menu, and names the file type.
	if err := tt.Click("Video · Best (1080p)"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText("Video · 720p") {
		t.Errorf("offers a quality the link doesn't have: %q", tt.Texts())
	}
	if err := tt.Click("Exact format"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if err := tt.Click(a.inspect.formats[1].label); err != nil {
		t.Fatalf("pick format: %v (%q)", err, tt.Texts())
	}
	tt.Frame()
	if a.inspect.formatID != "140" || !tt.HasText("Automatic (M4A)") {
		t.Errorf("format %q, texts %q", a.inspect.formatID, tt.Texts())
	}

	// A trim that can't be is said so.
	a.inspect.trimFrom, a.inspect.trimTo = "1:00", "0:30"
	tt.Frame()
	if !tt.HasText("The end has to come after the start") {
		t.Errorf("trim error missing: %q", tt.Texts())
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

func TestInspectHelpers(t *testing.T) {
	video := func(hs ...int) (fs []media.Format) {
		for _, h := range hs {
			fs = append(fs, media.Format{Height: h, VCodec: "avc1"})
		}
		return
	}
	for _, tc := range []struct {
		fs           []media.Format
		cur, want, q string
	}{
		{video(720), "1080", "Best (720p)", "best"},
		{video(1080, 720, 360), "480", "Best (1080p),720p,360p", "480"},
		{video(1080, 720), "360", "Best (1080p),720p", "720"},
		{video(0), "720", "Best,2160p (4K),1440p,1080p,720p,480p,360p", "720"},
	} {
		got, q := offeredQualities(tc.fs, tc.cur)
		var labels []string
		for _, ch := range got {
			labels = append(labels, ch.label)
		}
		if s := strings.Join(labels, ","); s != tc.want || q != tc.q {
			t.Errorf("offeredQualities(%v, %s) = %s, %s", tc.fs, tc.cur, s, q)
		}
	}
	for _, tc := range []struct{ from, to, section string }{
		{"", "", ""}, {"0:30", "1:45", "0:30-1:45"}, {"1:00", "", "1:00-"}, {"", "0:10", "-0:10"},
		{"x", "", "!"}, {"0:30", "0:20", "!"}, {"3:00", "", "!"},
	} {
		st := inspectState{trimFrom: tc.from, trimTo: tc.to}
		got, fromErr, toErr := st.trim(125)
		problem := fromErr + toErr
		if (problem != "") != (tc.section == "!") || (problem == "" && got != tc.section) {
			t.Errorf("trim(%q, %q) = %q, %q", tc.from, tc.to, got, problem)
		}
	}
	for _, tc := range [][3]string{
		{"Same text", "Same text", ""},
		{"Cut here…", "Cut here and more", "and more"},
		{"Longer title", "Longer", ""},
		{"Go", "Gophers are nice", "Gophers are nice"},
		{"Title", "Something else", "Something else"},
	} {
		if got := extraDescription(tc[0], tc[1]); got != tc[2] {
			t.Errorf("extraDescription(%q, %q) = %q", tc[0], tc[1], got)
		}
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

func TestBrowserDownloadKeepsTitleAndCover(t *testing.T) {
	a := newTestApp(t)
	a.browserTitle = "JUFE-632 · Page Title"
	a.detectedStreams = []detectedStream{{
		URL:    "https://cdn.example.com/hls/master.m3u8",
		Kind:   "hls",
		Poster: "https://cdn.example.com/cover.jpg",
	}}
	if got := a.posterFor("https://cdn.example.com/hls/master.m3u8"); got != "https://cdn.example.com/cover.jpg" {
		t.Errorf("posterFor = %q", got)
	}
	if got := a.streamTitle(a.detectedStreams[0]); got != "JUFE-632 · Page Title" {
		t.Errorf("streamTitle = %q", got)
	}

	// A row's own cover art survives the engine's info event.
	j := &job{id: 7, cancel: func() {}}
	it := &item{key: a.newKey(), url: "https://cdn.example.com/hls/master.m3u8", title: "Cover Clip", status: stLooking, job: j, when: time.Now(), frac: -1,
		thumbURL: "https://cdn.example.com/cover.jpg"}
	a.items = []*item{it}
	a.byTask[[2]int64{7, 1}] = it
	a.apply(7, dui.Event{Kind: "info", Task: 1, Title: "master", Site: "Example", Quality: "best", Path: "/tmp/master.ts"})
	if it.thumbURL != "https://cdn.example.com/cover.jpg" {
		t.Errorf("info event dropped the cover: %q", it.thumbURL)
	}
}

func TestFilterDetectedStreams(t *testing.T) {
	got := filterDetectedStreams([]detectedStream{
		{URL: "https://akuma-trstin.mushroomtrack.com/hls/H0yX6RBdk/63378.m3u8", Kind: "hls", Duration: 9274},
		{URL: "https://z6v2p9a8.bkcdn.net/library/994432/743aeccc159a01.mp4", Kind: "video", Duration: 10},
		{URL: "https://securepubads.g.doubleclick.net/openads/preroll.m3u8", Kind: "hls", Duration: 12},
		{URL: "https://ads.example.com/creative/1.mp4", Kind: "video"},
		{URL: "https://example.com/short-clip.mp4", Kind: "video", Duration: 8},
	}, nil)
	if len(got) != 1 {
		t.Fatalf("got %d streams: %+v", len(got), got)
	}
	if got[0].Duration != 9274 {
		t.Errorf("kept the wrong stream: %+v", got)
	}

	// Durations learned by probing count too: without them the ad stays.
	learned := map[string]*streamInfo{
		"https://akuma-trstin.mushroomtrack.com/hls/H0yX6RBdk/63378.m3u8": {duration: 9274},
		"https://z6v2p9a8.bkcdn.net/library/994432/0b75918501.mp4":        {duration: 10},
		"https://z6v2p9a8.bkcdn.net/library/984100/3161635139.mp4":        {duration: 5},
	}
	probed := filterDetectedStreams([]detectedStream{
		{URL: "https://akuma-trstin.mushroomtrack.com/hls/H0yX6RBdk/63378.m3u8", Kind: "hls"},
		{URL: "https://z6v2p9a8.bkcdn.net/library/994432/0b75918501.mp4", Kind: "video"},
		{URL: "https://z6v2p9a8.bkcdn.net/library/984100/3161635139.mp4", Kind: "video"},
	}, learned)
	if len(probed) != 1 || !strings.Contains(probed[0].URL, "63378.m3u8") {
		t.Errorf("probed ads not dropped: %+v", probed)
	}

	// HLS variant playlists declared by a master playlist collapse under the master,
	// and unknown-duration preview/clutter videos beside a long HLS stream are hidden.
	masterURL := "https://surrit.com/abc-123/playlist.m3u8"
	variantURL := "https://surrit.com/abc-123/1280x720/video.m3u8"
	missavMeta := map[string]*streamInfo{
		masterURL:  {duration: 4334, isMaster: true, height: 720, children: []string{variantURL}},
		variantURL: {duration: 4334},
		"https://fourhoi.com/other-001/preview.mp4":     {},
		"https://cdn.example.com/unknown-unprobed.mp4":  {size: 400 << 10},
		"https://cdn.example.com/blocked-hover.webm":    {},
		"https://cdn.example.com/real-full-movie.mp4":   {size: 50 << 20},
	}
	collapsed := filterDetectedStreams([]detectedStream{
		{URL: "https://fourhoi.com/other-001/preview.mp4", Kind: "video"},
		{URL: "https://fourhoi.com/other-002/clip.mp4", Kind: "video", Preview: true},
		{URL: "https://cdn.example.com/unknown-unprobed.mp4", Kind: "video"},
		{URL: "https://cdn.example.com/blocked-hover.webm", Kind: "video"},
		{URL: variantURL, Kind: "hls"},
		{URL: masterURL, Kind: "hls"},
	}, missavMeta)
	if len(collapsed) != 1 || collapsed[0].URL != masterURL {
		t.Fatalf("expected only master HLS playlist, got %+v", collapsed)
	}

	// Even before/without master probing, nested variant URLs under playlist.m3u8 collapse.
	unprobedMaster := filterDetectedStreams([]detectedStream{
		{URL: masterURL, Kind: "hls"},
		{URL: variantURL, Kind: "hls"},
	}, nil)
	if len(unprobedMaster) != 1 || unprobedMaster[0].URL != masterURL {
		t.Fatalf("expected nested variant to collapse under playlist.m3u8, got %+v", unprobedMaster)
	}

	// A large direct MP4 alternative (>=5MB) beside a long HLS stream is preserved.
	withAlt := filterDetectedStreams([]detectedStream{
		{URL: "https://cdn.example.com/real-full-movie.mp4", Kind: "video"},
		{URL: masterURL, Kind: "hls"},
	}, missavMeta)
	if len(withAlt) != 2 || withAlt[0].URL != masterURL {
		t.Fatalf("expected master first then large MP4, got %+v", withAlt)
	}

	// A lone direct MP4 with unknown duration (no long HLS stream) is kept.
	loneMP4 := filterDetectedStreams([]detectedStream{
		{URL: "https://example.com/movie.mp4", Kind: "video"},
	}, nil)
	if len(loneMP4) != 1 {
		t.Errorf("lone unknown-duration MP4 was dropped: %+v", loneMP4)
	}

	// Without a long stream beside it, a short clip stays.
	short := filterDetectedStreams([]detectedStream{{URL: "https://example.com/short.mp4", Kind: "video", Duration: 8}}, nil)
	if len(short) != 1 {
		t.Errorf("a lone short clip was dropped: %+v", short)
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
	mvhd[20], mvhd[21], mvhd[22], mvhd[23] = 0, 0, 0x03, 0xe8       // 1000
	mvhd[24], mvhd[25], mvhd[26], mvhd[27] = 0x00, 0x78, 0x48, 0x78 // 7882872
	if d := parseMVHDDuration(mvhd); int(d+0.5) != 7883 {
		t.Errorf("parseMVHDDuration: %v", d)
	}

	// pageDest numbers collisions cleanly: (2), (3), not (2) (3).
	dir := t.TempDir()
	s := config.Defaults()
	s.Folder = dir
	p1 := pageDest(s, "clip")
	if err := writeDummy(p1); err != nil {
		t.Fatal(err)
	}
	p2 := pageDest(s, "clip")
	if !strings.HasSuffix(p2, "clip (2).mp4") {
		t.Fatalf("p2 = %q", p2)
	}
	if err := writeDummy(p2); err != nil {
		t.Fatal(err)
	}
	p3 := pageDest(s, "clip")
	if !strings.HasSuffix(p3, "clip (3).mp4") {
		t.Fatalf("p3 = %q", p3)
	}
}

func writeDummy(p string) error {
	return os.WriteFile(p, []byte("x"), 0o644)
}

func TestProbeHLSMasterAndChildren(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v/playlist.m3u8":
			w.Write([]byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1500000,RESOLUTION=1280x720\n720p/video.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=3000000,RESOLUTION=1920x1080\n1080p/video.m3u8\n"))
		case "/v/720p/video.m3u8", "/v/1080p/video.m3u8":
			w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXTINF:10.0,\n0.ts\n#EXTINF:12.5,\n1.ts\n#EXT-X-ENDLIST\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dur, live, isMaster, children, finalURL, maxH := probeHLS(context.Background(), srv.Client(), srv.URL+"/v/playlist.m3u8", nil)
	if !isMaster || live || dur != 22.5 || maxH != 1080 || finalURL != srv.URL+"/v/playlist.m3u8" {
		t.Fatalf("unexpected master probe: dur=%v live=%v master=%v maxH=%d final=%q", dur, live, isMaster, maxH, finalURL)
	}
	want720 := srv.URL + "/v/720p/video.m3u8"
	want1080 := srv.URL + "/v/1080p/video.m3u8"
	if !slices.Contains(children, want720) || !slices.Contains(children, want1080) {
		t.Fatalf("missing children %q/%q in %q", want720, want1080, children)
	}
}
