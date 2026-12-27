package app

import (
	"encoding/base64"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"downit/internal/config"
	"downit/internal/core"
	"downit/internal/media"
	"downit/internal/store"
	dui "downit/internal/ui"
)

func testItem(a *App, url string, st status, opts core.Options) *item {
	return &item{key: a.newKey(), url: url, title: url, status: st, frac: -1, when: time.Now(), job: &job{opts: opts, cancel: func() {}}}
}

func TestChoicesBeatSettings(t *testing.T) {
	a := newTestApp(t)
	a.settings.DownloadAs, a.settings.Quality, a.settings.Subs = "audio", "720", "en"
	a.audioIdx, a.quality, a.subLangs = 0, "best", ""
	s := a.engineSettings()
	if s.DownloadAs != "video" || s.Quality != "best" || s.Subs != "" {
		t.Errorf("settings override what the window shows: %+v", s)
	}
	if opts := a.barOptions(); opts.Audio || opts.Quality != "best" || opts.SubLangs != "" {
		t.Errorf("bar options %+v", opts)
	}
	if a.settings.DownloadAs != "audio" || a.settings.Quality != "720" {
		t.Error("changed the settings themselves")
	}
}

func TestOptionsForAnotherTry(t *testing.T) {
	a := newTestApp(t)
	// An item of a playlist goes by its own link, but keeps its folder.
	it := testItem(a, "https://example.com/3", stFailed, core.Options{Items: "1,3", Quality: "720"})
	it.playlist, it.index = "Series", 3
	if o := a.optionsFor(it); o.Items != "" || o.Playlist != "Series" || o.Index != 3 || o.Quality != "720" {
		t.Errorf("playlist item: %+v", o)
	}
	// The library knows a file was audio, whatever is chosen now.
	lib := &item{url: "https://example.com/a", status: stDone, quality: "audio", path: "/x/a.mp3"}
	if o := a.optionsFor(lib); !o.Audio {
		t.Errorf("library audio: %+v", o)
	}
}

func TestSameDownload(t *testing.T) {
	a := newTestApp(t)
	opts := a.barOptions()
	it := testItem(a, "https://example.com/v", stDownloading, opts)
	a.items = []*item{it}
	if a.sameDownload(it.url, opts) != it {
		t.Error("missed the running download")
	}
	if started, running := a.download(it.url); started != 0 || running != 1 || len(a.items) != 1 {
		t.Errorf("started %d, running %d, rows %d", started, running, len(a.items))
	}
	audio := opts
	audio.Audio = true
	if a.sameDownload(it.url, audio) != nil {
		t.Error("audio of a running video is another download")
	}
	it.status = stDone
	if a.sameDownload(it.url, opts) != nil {
		t.Error("a finished download isn't running")
	}

	// Choices that change nothing about the files don't make it another one.
	it.status = stDownloading
	same := opts
	same.Quality, same.Force, same.Thumbnail, same.Headers = "", true, "https://example.com/c.jpg", map[string]string{"Referer": "https://example.com/"}
	if a.sameDownload(it.url, same) != it {
		t.Error("the browser's headers and cover made it another download")
	}
	it.job.opts.Audio, it.job.opts.Quality = true, "720"
	audio.Quality = "1080"
	if a.sameDownload(it.url, audio) != it {
		t.Error("audio has no resolution to differ by")
	}

	// A playlist runs while its items do, though its own row is gone.
	it.url, it.playlist, it.index = "https://example.com/v/1", "Series", 1
	it.job.url, it.job.opts = "https://example.com/list", opts
	if a.sameDownload("https://example.com/list", opts) != it {
		t.Error("missed the running playlist")
	}
	it.status = stStopped
	if a.sameDownload("https://example.com/list", opts) != nil {
		t.Error("one paused item isn't the whole playlist")
	}
}

func TestPausedPicksUpInPlace(t *testing.T) {
	a := newTestApp(t)
	a.settings.BrowserCookies = false
	paused := testItem(a, "https://example.com/v", stStopped, a.barOptions())
	paused.frac, paused.done, paused.total = 0.4, 40, 100
	above := testItem(a, "https://example.com/other", stDone, core.Options{})
	a.items = []*item{above, paused}
	if started, running := a.download(paused.url); started != 1 || running != 0 {
		t.Errorf("started %d, running %d", started, running)
	}
	if len(a.items) != 2 || a.items[1] != paused || paused.status != stLooking {
		t.Fatalf("%d rows, status %v", len(a.items), paused.status)
	}
	if paused.frac != 0.4 || paused.done != 40 || paused.total != 100 {
		t.Errorf("lost its progress: %v, %d of %d", paused.frac, paused.done, paused.total)
	}

	// One that failed starts over.
	failed := testItem(a, "https://example.com/f", stFailed, a.barOptions())
	failed.frac, failed.done, failed.total = 0.9, 90, 100
	a.items = []*item{failed}
	a.retry(failed)
	if failed.frac != -1 || failed.done != 0 || failed.total != 0 {
		t.Errorf("kept old progress: %v, %d of %d", failed.frac, failed.done, failed.total)
	}
}

func TestInspectedLinkStartsOnce(t *testing.T) {
	a := newTestApp(t)
	opts := a.barOptions()
	a.items = []*item{testItem(a, "https://example.com/v", stDownloading, opts)}
	a.page = "browser"
	a.downloadInspected("https://example.com/v", opts)
	if len(a.items) != 1 || len(a.toasts) != 1 || a.page != "downloads" {
		t.Errorf("%d rows, toasts %q, page %s", len(a.items), a.toasts, a.page)
	}
}

func TestStopLeavesTheRestOfABatch(t *testing.T) {
	a := newTestApp(t)
	r, err := core.New(a.settings, core.Options{}, &dui.Collector{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		task    int
		batch   bool
		cancels bool
	}{
		{task: 1, cancels: true},  // a single link, not announced yet
		{task: 2, cancels: false}, // an item of a playlist that just ended
		{task: 1, batch: true, cancels: false},
	} {
		canceled := false
		it := testItem(a, "https://example.com/", stDownloading, core.Options{})
		it.taskID = c.task
		it.job.runner, it.job.batch, it.job.cancel = r, c.batch, func() { canceled = true }
		a.stop(it)
		if canceled != c.cancels {
			t.Errorf("task %d, batch %v: canceled all is %v", c.task, c.batch, canceled)
		}
	}
}

func TestQuitAsksOnceAndWaits(t *testing.T) {
	a := newTestApp(t)
	it := testItem(a, "https://example.com/live", stDownloading, core.Options{})
	it.live = true
	a.items = []*item{it}
	quit := func(ending bool) (asks, held bool) {
		e := &mygo.QuitEvent{SessionEnding: ending}
		asks = a.beforeQuit(e)
		return asks, e.DefaultPrevented()
	}
	if asks, held := quit(false); !asks || !held {
		t.Errorf("first: asks %v, held %v", asks, held)
	}
	if asks, held := quit(false); asks || !held {
		t.Errorf("with the question up: asks %v, held %v", asks, held)
	}
	a.stopAll() // the answer was to quit; the recording is being saved
	if asks, held := quit(false); asks || !held {
		t.Errorf("while saving: asks %v, held %v", asks, held)
	}
	if _, held := quit(true); held {
		t.Error("held back the end of the session")
	}
	it.status = stDone
	if asks, held := quit(false); asks || held {
		t.Errorf("once saved: asks %v, held %v", asks, held)
	}
}

func TestForgetOnlyItsOwnEntry(t *testing.T) {
	a := newTestApp(t)
	const path, link = "/x/a.mp4", "https://example.com/a"
	now := time.Now()
	entries := map[string]store.Download{
		"old":   {URL: link, Path: path, Status: "done", Time: now.Add(-time.Hour)},
		"own":   {URL: link, Path: path, Status: "done", Time: now.Add(-time.Second)},
		"later": {URL: link, Path: path, Status: "done", Time: now.Add(time.Hour)},
		"other": {URL: link, Path: "/x/b.mp4", Status: "done", Time: now.Add(-time.Second)},
	}
	check := func(what string, it *item, want string) {
		t.Helper()
		is := libraryEntry(it)
		for name, d := range entries {
			if is(d) != (name == want) {
				t.Errorf("%s: %s is %v", what, name, is(d))
			}
		}
	}
	ran := testItem(a, link, stDone, core.Options{})
	ran.path, ran.when = path, now.Add(-time.Minute)
	check("a row that ran here", ran, "own")
	check("a row from the library", &item{url: link, path: path, status: stDone, fromLib: entries["old"].Time}, "old")

	for name, d := range entries {
		d.Status, d.Error = "failed", "boom"
		entries[name] = d
	}
	delete(entries, "other")
	bad := testItem(a, link, stFailed, core.Options{})
	bad.errMsg, bad.when = "boom", now.Add(-time.Minute)
	check("a failed row", bad, "own")
}

func TestDeletedFileSaysWhatHappened(t *testing.T) {
	a := newTestApp(t)
	row := func(path string) *item {
		it := testItem(a, "https://example.com/", stDone, core.Options{})
		it.path = path
		a.items, a.toasts = []*item{it}, nil
		return it
	}
	a.deleteFile(row(""))
	if len(a.items) != 0 || len(a.toasts) != 0 {
		t.Errorf("no file: %d rows, toasts %q", len(a.items), a.toasts)
	}
	for _, c := range []struct {
		gone bool
		err  error
		rows int
		says string
	}{
		{true, os.ErrNotExist, 0, "already gone"},
		{false, os.ErrPermission, 1, "Couldn't move"},
		{false, nil, 0, "Moved"},
	} {
		a.fileDeleted(row("/x/a.mp4"), "/x/a.mp4", c.gone, c.err)
		if len(a.items) != c.rows || len(a.toasts) != 1 || !strings.Contains(a.toasts[0], c.says) {
			t.Errorf("%+v: %d rows, toasts %q", c, len(a.items), a.toasts)
		}
	}
}

func TestSharedChangesReachTheWindow(t *testing.T) {
	a := newTestApp(t)
	draft := "nonsense"
	a.proxyDraft, a.proxyErr = &draft, "bad"
	a.rateDraft, a.rateErr = &draft, "bad"
	a.quality, a.subLangs = "best", "fr"
	s := *a.settings
	s.DownloadAs, s.Quality, s.Proxy = "audio", "720", "socks5://127.0.0.1:1080"
	if !a.takeShared(&s, nil) {
		t.Error("nothing changed")
	}
	if a.audioIdx != 1 || a.quality != "720" || a.subLangs != "fr" {
		t.Errorf("audio %d, quality %s, subtitles %s", a.audioIdx, a.quality, a.subLangs)
	}
	if a.proxyDraft != nil || a.proxyErr != "" || a.rateDraft == nil || a.rateErr == "" {
		t.Error("only the changed field gives way")
	}

	subs := []store.Subscription{{URL: "https://example.com/a", Title: "A"}}
	if !a.takeShared(nil, subs) || a.takeShared(nil, slices.Clone(subs)) {
		t.Error("subscriptions")
	}
	if !a.takeShared(nil, []store.Subscription{{URL: "https://example.com/b", Title: "B"}}) || a.subs[0].Title != "B" {
		t.Error("missed one subscription in place of another")
	}
}

func TestInspectKeepsSubtitlesOff(t *testing.T) {
	a := newTestApp(t)
	a.settings.BrowserCookies = false
	a.settings.Subs, a.subLangs = "en", ""
	a.openInspect("http://127.0.0.1:1/")
	defer a.closeInspect()
	if a.inspect.subs != "" {
		t.Errorf("subtitles %q, though they're off above the list", a.inspect.subs)
	}
}

func TestQueueSurvivesRestart(t *testing.T) {
	a := newTestApp(t)
	paused := testItem(a, "https://example.com/p", stStopped, core.Options{Quality: "720", Section: "0:10-0:20", Headers: map[string]string{"Referer": "https://example.com/"}, Source: "app"})
	paused.title, paused.titled, paused.frac, paused.done, paused.total = "Paused", true, 0.4, 40, 100
	child := testItem(a, "https://example.com/c", stDownloading, core.Options{Items: "2", Source: "app"})
	child.playlist, child.index = "Series", 2
	live := testItem(a, "https://example.com/live", stDownloading, core.Options{Source: "app"})
	live.live = true
	sub := testItem(a, "https://example.com/sub", stDownloading, core.Options{Source: "subs"})
	done := testItem(a, "https://example.com/done", stDone, core.Options{Source: "app"})
	a.items = []*item{paused, child, live, sub, done}
	a.saveQueue()

	b := &App{settings: a.settings}
	b.restoreQueue()
	if len(b.items) != 2 {
		t.Fatalf("restored %d rows", len(b.items))
	}
	p, c := b.items[0], b.items[1]
	if p.status != stStopped || p.title != "Paused" || !p.titled || p.frac != 0.4 || p.job.opts.Section != "0:10-0:20" || p.job.opts.Headers["Referer"] == "" {
		t.Errorf("paused row %+v, options %+v", p, p.job.opts)
	}
	if c.playlist != "Series" || c.index != 2 || c.job.opts.Items != "" {
		t.Errorf("playlist row %+v, options %+v", c, c.job.opts)
	}
	if b.activeCount() != 0 {
		t.Error("restored downloads start by themselves")
	}

	if err := os.WriteFile(config.File(queueFile), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	(&App{settings: a.settings}).restoreQueue() // doesn't panic
}

func TestClearFinishedKeepsPaused(t *testing.T) {
	a := newTestApp(t)
	for _, st := range []status{stWaiting, stDownloading, stStopped, stDone, stFailed} {
		a.items = append(a.items, testItem(a, "https://example.com/", st, core.Options{}))
	}
	tt := ui.NewTester(a.view, 980, 640)
	filter, _ := tt.Access("All")
	button, ok := tt.Access("Clear Finished")
	if !ok || button.Bounds.Y > filter.Bounds.Y+filter.Bounds.H {
		t.Errorf("Clear Finished isn't beside the filters: %+v, %+v", button.Bounds, filter.Bounds)
	}
	if err := tt.Click("Clear Finished"); err != nil {
		t.Fatal(err)
	}
	if len(a.items) != 3 || a.items[2].status != stStopped {
		t.Errorf("%d rows left", len(a.items))
	}
}

func TestPlaylistReadsInOrder(t *testing.T) {
	a := newTestApp(t)
	j := &job{id: 1, cancel: func() {}}
	a.jobs = map[int64]*job{1: j}
	old := testItem(a, "https://example.com/old", stDone, core.Options{})
	a.items = []*item{old}
	for i := 1; i <= 3; i++ {
		a.apply(1, dui.Event{Kind: "start", Task: i + 1, URL: "https://example.com/" + string(rune('0'+i)), Playlist: "Series", Index: i})
	}
	a.apply(1, dui.Event{Kind: "waiting", Task: 4})
	for i, it := range a.items[:3] {
		if it.index != i+1 || it.playlist != "Series" {
			t.Errorf("row %d is item %d", i, it.index)
		}
	}
	if a.items[3] != old || a.items[2].status != stWaiting || a.activeCount() != 3 {
		t.Errorf("last status %v, active %d", a.items[2].status, a.activeCount())
	}
}

func TestStopAllSavesRecordingsOnce(t *testing.T) {
	a := newTestApp(t)
	it := testItem(a, "https://example.com/live", stDownloading, core.Options{})
	it.live, it.job.discard = true, make(chan struct{})
	stops := 0
	it.job.cancel = func() { stops++ }
	a.items = []*item{it}
	a.stopAll()
	if stops != 1 {
		t.Error("the recording goes on")
	}
	a.stopAll() // as quitting does
	if it.stage != "Saving recording" {
		t.Errorf("stage %q", it.stage)
	}
	select {
	case <-it.job.discard:
		t.Error("threw the recording away")
	default:
	}
}

func TestInvalidNetworkSettingsAreNotKept(t *testing.T) {
	a := newTestApp(t)
	a.page = "settings"
	tt := ui.NewTester(a.view, 980, 2600)
	r, ok := tt.AccessByRole(ui.RoleTextField, "Proxy")
	if !ok {
		t.Fatal("no proxy field")
	}
	tt.ClickAt(r.Bounds.X+r.Bounds.W/2, r.Bounds.Y+r.Bounds.H/2)
	tt.Type("nonsense")
	tt.Frame()
	if a.settings.Proxy != "" || a.proxyErr == "" || a.proxyDraft == nil || *a.proxyDraft != "nonsense" {
		t.Errorf("proxy %q, error %q", a.settings.Proxy, a.proxyErr)
	}
}

func TestDecodePageFetch(t *testing.T) {
	b, err := decodePageFetch(`{"ok":true,"status":200,"b64":"` + base64.StdEncoding.EncodeToString([]byte("#EXTM3U")) + `"}`)
	if err != nil || string(b) != "#EXTM3U" {
		t.Errorf("%q, %v", b, err)
	}
	if _, err := decodePageFetch(`{"ok":false,"status":403,"b64":""}`); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("refused: %v", err)
	}
	// The decoder takes text, so that is what the script has to answer.
	if n := strings.Count(pageFetchJS, "return JSON.stringify("); n != 2 {
		t.Errorf("%d answers in JSON text", n)
	}
}

func TestFriendlyError(t *testing.T) {
	for in, want := range map[string]string{
		"boom": "Boom",
		"joining video and sound needs FFmpeg; run `downit ffmpeg install`":                                                                                                     "Joining video and sound needs FFmpeg; install it in Settings",
		"HTTP 403 Forbidden: site requires browser verification (Cloudflare challenge); open it with `downit browse`":                                                           "HTTP 403 Forbidden: site requires browser verification (Cloudflare challenge); open it in the Browser tab, play the video, and download from Media",
		"YouTube asks this network to sign in to prove it's not a bot; pass --cookies with your youtube.com cookies":                                                            "YouTube asks this network to sign in to prove it's not a bot; sign in with the Browser tab, then try again",
		"Vimeo encrypts this video with DRM for signed-out viewers; sign in by exporting your vimeo.com cookies and passing --cookies FILE (or `downit settings cookies FILE`)": "Vimeo encrypts this video with DRM for signed-out viewers; sign in with the Browser tab, then try again",
		"--to needs FFmpeg; run `downit ffmpeg install`":                                                                                                                        "Converting needs FFmpeg; install it in Settings",
		"example.com: no such host": "example.com: no such host",
		"":                          "",
	} {
		if got := friendlyError(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestCloudflareChallengeOpenInBrowserTab(t *testing.T) {
	const target = "https://example.com/protected-video"
	const challengeErr = "HTTP 403 Forbidden: site requires browser verification (Cloudflare challenge); open it with `downit browse`"

	// 1. Error details modal shows Open in Browser Tab and navigates to Browser.
	a := newTestApp(t)
	it := testItem(a, target, stFailed, core.Options{})
	it.errMsg = challengeErr
	a.items = []*item{it}
	a.errModal = it
	a.errOpen = true
	tt := ui.NewTester(a.view, 980, 640)
	if !tt.HasText("Open in Browser Tab") {
		t.Fatalf("error modal missing Open in Browser Tab: %q", tt.Texts())
	}
	if err := tt.Click("Open in Browser Tab"); err != nil {
		t.Fatalf("click error modal Open in Browser Tab: %v", err)
	}
	tt.Frame()
	if a.errOpen || a.page != "browser" || a.browserURL != target {
		t.Fatalf("modal browse failed: open=%v page=%q url=%q", a.errOpen, a.page, a.browserURL)
	}

	// 2. Failed row exposes Open in Browser Tab icon button.
	a.page = "downloads"
	a.browserURL = ""
	tt.Frame()
	if _, ok := tt.Access("Open in Browser Tab"); !ok {
		t.Fatalf("failed row missing Open in Browser Tab action")
	}
	if err := tt.Click("Open in Browser Tab"); err != nil {
		t.Fatalf("click row Open in Browser Tab: %v", err)
	}
	tt.Frame()
	if a.page != "browser" || a.browserURL != target {
		t.Fatalf("row browse failed: page=%q url=%q", a.page, a.browserURL)
	}

	// 3. Inspect modal error state shows Open in Browser Tab and navigates to Browser.
	a.page = "downloads"
	a.browserURL = ""
	a.inspect = inspectState{open: true, url: target, errMsg: challengeErr}
	tt.Frame()
	if !tt.HasText("Open in Browser Tab") {
		t.Fatalf("inspect modal missing Open in Browser Tab: %q", tt.Texts())
	}
	if err := tt.Click("Open in Browser Tab"); err != nil {
		t.Fatalf("click inspect modal Open in Browser Tab: %v", err)
	}
	tt.Frame()
	if a.inspect.open || a.page != "browser" || a.browserURL != target {
		t.Fatalf("inspect browse failed: open=%v page=%q url=%q", a.inspect.open, a.page, a.browserURL)
	}
}

// Everything stays within reach in the smallest window.
func TestSmallestWindow(t *testing.T) {
	const w, h = 700, 440
	a := newTestApp(t)
	for _, st := range []status{stDownloading, stDownloading, stStopped, stFailed, stDone} {
		a.items = append(a.items, testItem(a, "https://example.com/", st, core.Options{}))
	}
	inside := func(tt *ui.Tester, name string) ui.Rect {
		t.Helper()
		x, ok := tt.Access(name)
		if !ok {
			t.Fatalf("%q isn't there", name)
		}
		b := x.Bounds
		if b.X < 0 || b.Y < 0 || b.X+b.W > w || b.Y+b.H > h {
			t.Errorf("%q is at %+v, outside of the window", name, b)
		}
		return b
	}
	tt := ui.NewTester(a.view, w, h)
	if b := inside(tt, "Link"); b.W < 200 {
		t.Errorf("the link field is %v wide", b.W)
	}
	inside(tt, "Clear Finished")
	inside(tt, "Open the downloads folder")
	for _, long := range []struct {
		quality, subs  string
		audio, subOnly bool
	}{{quality: "best"}, {quality: "2160", subs: "en,de,fr"}, {quality: "2160", subs: "en,de,fr,es,it,pt-BR,zh-Hans,ja,ko"},
		{subs: "en,de,fr", audio: true}, {quality: "2160", subs: "en,de,fr,es,it,pt-BR,zh-Hans", subOnly: true}} {
		a.quality, a.subLangs, a.subsOnly, a.audioIdx = long.quality, long.subs, long.subOnly, 0
		if long.audio {
			a.audioIdx = 1
		}
		tt := ui.NewTester(a.view, w, h)
		for _, name := range []string{"Link", "Format", "Subtitles", "Inspect", "Download"} {
			inside(tt, name)
		}
	}
	a.quality, a.subLangs, a.subsOnly, a.audioIdx = "best", "", false, 0

	med := &media.Media{Title: "Clip", Site: "YouTube", Duration: 60, Subtitles: []media.Subtitle{{Lang: "en"}},
		Formats: []media.Format{{ID: "1", Ext: "mp4", Height: 1080, VCodec: "avc1", ACodec: "mp4a"}}}
	a.items = nil
	a.inspect = inspectState{open: true, url: "https://example.com/", media: med, quality: "best", to: "auto", sponsors: "keep"}
	a.buildFormatOptions(med)
	tt = ui.NewTester(a.view, w, h)
	inside(tt, "Cancel")
	a.inspect.media = &media.Media{Title: "List", IsPlaylist: true, Entries: make([]media.Entry, 40)}
	a.inspect.checked = make([]bool, 40)
	a.inspect.checked[0] = true
	tt = ui.NewTester(a.view, w, h)
	inside(tt, "Download (1)")
}

func TestSidebarToggle(t *testing.T) {
	a := newTestApp(t)
	bar := ui.TitleBar{Height: 66, Left: 80, Bottom: 33}
	tt := ui.NewTester(a.view, 700, 440)
	tt.SetTitleBar(bar)
	tt.Frame()

	hide, ok := tt.Access("Hide Sidebar")
	if !ok {
		t.Fatalf("Hide Sidebar button missing")
	}
	if hide.Bounds.X < bar.Left {
		t.Errorf("toggle %+v overlaps traffic lights (left=%v)", hide.Bounds, bar.Left)
	}
	toggleCY := hide.Bounds.Y + hide.Bounds.H/2
	lightsCY := bar.Bottom - 7
	if d := toggleCY - lightsCY; d < -1 || d > 1 {
		t.Errorf("toggle center y=%v does not align with traffic lights center y=%v", toggleCY, lightsCY)
	}
	if tt.HasText("Downit") {
		t.Errorf("Downit section title should be removed from sidebar")
	}
	if !tt.HasText("Subscriptions") {
		t.Fatalf("sidebar missing before toggle: %q", tt.Texts())
	}

	if err := tt.Click("Hide Sidebar"); err != nil {
		t.Fatalf("click Hide Sidebar: %v", err)
	}
	tt.Advance(sidebarAnimDur / 2)
	if a.sidebarShown <= 0 || a.sidebarShown >= 1 {
		t.Errorf("expected sidebar mid-animation, got shown=%v", a.sidebarShown)
	}
	tt.Advance(sidebarAnimDur)
	if !a.sidebarHidden || a.sidebarShown != 0 || tt.HasText("Subscriptions") {
		t.Fatalf("sidebar still visible after hide: hidden=%v shown=%v texts=%q", a.sidebarHidden, a.sidebarShown, tt.Texts())
	}

	show, ok := tt.Access("Show Sidebar")
	if !ok {
		t.Fatalf("Show Sidebar button missing")
	}
	if show.Bounds != hide.Bounds {
		t.Errorf("toggle moved when collapsing: %+v -> %+v", hide.Bounds, show.Bounds)
	}
	minContentX := show.Bounds.X + show.Bounds.W

	// On every page, header controls/titles clear both the traffic lights and the toggle button.
	for _, tc := range []struct {
		page, name string
	}{
		{"downloads", "Link"},
		{"browser", "Back"},
		{"subs", "Subscriptions"},
		{"settings", "Settings"},
	} {
		a.page = tc.page
		tt.Frame()
		el, ok := tt.Access(tc.name)
		if !ok {
			t.Fatalf("%s: %q missing", tc.page, tc.name)
		}
		if el.Bounds.X < minContentX {
			t.Errorf("%s: %q at x=%v overlaps toggle ending at %v", tc.page, tc.name, el.Bounds.X, minContentX)
		}
	}

	if err := tt.Click("Show Sidebar"); err != nil {
		t.Fatalf("click Show Sidebar: %v", err)
	}
	tt.Advance(sidebarAnimDur + 50*time.Millisecond)
	if a.sidebarHidden || a.sidebarShown != 1 || !tt.HasText("Downloads") {
		t.Fatalf("sidebar missing after show: hidden=%v shown=%v texts=%q", a.sidebarHidden, a.sidebarShown, tt.Texts())
	}
}
