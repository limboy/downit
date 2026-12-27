// Package app is downit's window: a queue of downloads, a built-in browser,
// subscriptions and settings, drawn with MyGo's native UI over the same
// engine as the CLI.
package app

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"downit/internal/config"
	"downit/internal/core"
	"downit/internal/ff"
	"downit/internal/media"
	"downit/internal/netx"
	"downit/internal/store"
	dui "downit/internal/ui"
)

// LaunchOptions select the initial page when opening the app window.
type LaunchOptions struct {
	Page      string // "", "downloads", "browser", "subs", "settings"
	BrowseURL string
}

type status int

const (
	stLooking status = iota
	stDownloading
	stProcessing
	stDone
	stFailed
	stStopped
)

func (s status) active() bool { return s <= stProcessing }

// item is one row of the downloads list.
type item struct {
	key      int64
	taskID   int
	url      string
	title    string
	site     string
	quality  string
	path     string
	missing  bool
	thumbURL string
	thumb    *ui.Bitmap
	thumbRef string // page to send as Referer when fetching the cover
	asked    bool // thumbnail requested
	titled   bool // title came from the page, not the file
	status   status
	stage    string
	errMsg   string
	note     string
	frac     float64
	done     int64
	total    int64
	speed    int64
	eta      int
	live     bool
	liveSecs float64
	size     int64
	skipped  bool
	when     time.Time
	job      *job
	fromLib  time.Time // the library entry it shows, to remove it
}

// job is one press of Download (or one subscription check): a runner with
// its own way to stop.
type job struct {
	id          int64
	url         string
	opts        core.Options
	runner      *core.Runner
	cancel      context.CancelFunc
	discard     chan struct{}
	discardOnce sync.Once
	stopped     atomic.Bool
}

func (j *job) stop() {
	j.cancel()
}

// App holds everything the window shows.
type App struct {
	win      *mygo.Window
	settings *config.Settings

	page     string // "downloads", "browser", "subs", "settings"
	link     string
	audioIdx int // 0 video, 1 audio
	quality  string

	subsOnly   bool
	subLangs   string
	subFiles   bool
	peekURL    string
	peekBusy   bool
	peekSubs   []media.Subtitle
	peekCancel context.CancelFunc

	items       []*item // newest first
	visible     []*item // filtered view of items
	byTask      map[[2]int64]*item
	jobs        map[int64]*job
	list        ui.ListState
	nextKey     int64
	jobSeq      atomic.Int64
	sem         chan struct{}
	semSize     int
	limiter     *netx.Limiter
	thumbs      map[string]*ui.Bitmap
	thumbAsk    map[string]bool
	toasts      []string
	clipOffer   string
	lastClip    string
	quitting    bool
	filterMode  int // 0 all, 1 active, 2 done, 3 failed
	search      string

	focusLink   bool
	focusAddr   bool
	focusSearch bool

	errModal  *item
	errOpen   bool
	deleteAsk *item
	deleteDlg bool

	inspect inspectState

	// Built-in browser
	browser           *mygo.WebView
	browserURL        string
	browserInput      string
	browserTitle      string
	browserLoading    bool
	browserCanBack    bool
	browserCanForward bool
	detectedStreams   []detectedStream
	browserPoster     string
	browserSite       string
	streamMeta        map[string]*streamInfo
	streamDrawer      bool
	sitesMenu         bool
	cookieMenu        bool
	browserCookieInfo string

	// Power & Dock state
	releaseAwake   func()
	releaseRunning func()
	lastBadge      int

	subs      []store.Subscription
	subLink   string
	subAudio  bool
	subBusy   bool
	checking  bool
	lastCheck time.Time

	ffPath     string
	ffVersion  string
	ffBusy     bool
	ffProgress float64
	ffErr      string

	cookieErr string
	rateErr   string
	proxyErr  string
	client    *httpClient
}

var qualities = []string{"best", "2160", "1440", "1080", "720", "480", "360"}

// Run opens the window and returns when the app quits.
func Run(opts LaunchOptions) error {
	s, err := config.Load()
	if err != nil {
		s = func() *config.Settings { d := config.Defaults(); return &d }()
	}
	page := "downloads"
	if opts.Page != "" {
		page = opts.Page
	}
	a := &App{
		settings:     s,
		page:         page,
		quality:      s.Quality,
		subLangs:     s.Subs,
		byTask:       map[[2]int64]*item{},
		jobs:         map[int64]*job{},
		thumbs:       map[string]*ui.Bitmap{},
		streamMeta:   map[string]*streamInfo{},
		browserURL:   opts.BrowseURL,
		browserInput: opts.BrowseURL,
		lastBadge:    -1,
	}
	if s.DownloadAs == "audio" {
		a.audioIdx = 1
	}
	a.list.Key = func(i int) any {
		list := a.visible
		if list == nil {
			list = a.items
		}
		if i < len(list) {
			return list[i].key
		}
		return i
	}
	a.loadLibrary()
	a.refreshMissingFiles()
	a.subs, _ = store.Subscriptions()
	a.refreshFFmpeg()
	a.client = newHTTPClient()
	rateBytes, _ := netx.ParseRate(s.Rate)
	a.limiter = netx.NewDynamicLimiter(rateBytes)

	if !mygo.App.RequestSingleInstanceLock() {
		return nil // the running app comes to the front
	}
	mygo.App.SetName("Downit")
	mygo.App.SetMenu(a.buildMenu())
	mygo.App.OnSecondInstance(func(args []string, _ string) {
		a.handleSecondInstance(args)
	})
	mygo.App.WhenReady(func() { a.openWindow() })
	mygo.App.OnActivate(func(hasVisible bool) {
		if !hasVisible {
			a.openWindow()
		}
	})
	mygo.App.OnWindowAllClosed(func() {
		if runtime.GOOS != "darwin" && a.activeCount() == 0 {
			mygo.App.Quit()
		}
	})
	mygo.App.OnDidBecomeActive(func() {
		a.offerClipboard()
		a.refreshMissingFiles()
	})
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		if a.quitting || e.SessionEnding || a.activeCount() == 0 {
			a.stopAll()
			a.releasePower()
			return
		}
		e.PreventDefault()
		active := a.activeCount()
		win := a.win
		go a.confirmQuit(win, active)
	})
	mygo.App.OnQuitCanceled(func() {
		a.quitting = false
	})
	go a.checkSubsEvery(time.Hour)
	go a.pollBrowserLoop()
	return mygo.App.Run()
}

func (a *App) handleSecondInstance(args []string) {
	a.openWindow()
	if len(args) >= 1 && args[0] == "browse" {
		a.page = "browser"
		if len(args) >= 2 && args[1] != "" {
			a.navigateBrowser(args[1])
		}
	}
	if a.win != nil {
		a.win.Restore()
		a.win.Focus()
		a.win.Invalidate()
	}
}

func (a *App) buildMenu() *mygo.Menu {
	goPage := func(p string) func(*mygo.MenuItem, *mygo.Window) {
		return func(*mygo.MenuItem, *mygo.Window) {
			a.openWindow()
			a.page = p
			if p == "browser" {
				a.focusAddr = true
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		}
	}
	return mygo.NewMenu([]*mygo.MenuItem{
		{Role: mygo.RoleAppMenu},
		{Label: "File", Submenu: []*mygo.MenuItem{
			{Label: "New Download", Accelerator: "CmdOrCtrl+N", Click: func(*mygo.MenuItem, *mygo.Window) {
				a.openWindow()
				a.page = "downloads"
				a.focusLink = true
				if a.win != nil {
					a.win.Invalidate()
				}
			}},
			{Label: "Paste & Download", Accelerator: "CmdOrCtrl+Shift+V", Click: func(*mygo.MenuItem, *mygo.Window) {
				go func() {
					text := strings.TrimSpace(mygo.Clipboard.ReadText())
					mygo.RunOnMain(func() {
						a.openWindow()
						a.page = "downloads"
						if n := a.download(text); n > 0 {
							a.clipOffer = ""
							a.toasts = append(a.toasts, fmt.Sprintf("Started %d download(s)", n))
						} else {
							a.toasts = append(a.toasts, "No link found in clipboard")
						}
						if a.win != nil {
							a.win.Invalidate()
						}
					})
				}()
			}},
			{Label: "Inspect Link…", Accelerator: "CmdOrCtrl+I", Click: func(*mygo.MenuItem, *mygo.Window) {
				a.openWindow()
				target := a.link
				if a.page == "browser" && a.browserURL != "" {
					target = a.browserURL
				}
				a.openInspect(target)
				if a.win != nil {
					a.win.Invalidate()
				}
			}},
			mygo.Separator(),
			{Label: "Open Downloads Folder", Accelerator: "CmdOrCtrl+O", Click: func(*mygo.MenuItem, *mygo.Window) {
				go mygo.Shell.OpenPath(a.settings.Folder)
			}},
			mygo.Separator(),
			{Role: mygo.RoleClose},
		}},
		{Role: mygo.RoleEditMenu},
		{Label: "View", Submenu: []*mygo.MenuItem{
			{Label: "Downloads", Accelerator: "CmdOrCtrl+1", Click: goPage("downloads")},
			{Label: "Browser", Accelerator: "CmdOrCtrl+2", Click: goPage("browser")},
			{Label: "Subscriptions", Accelerator: "CmdOrCtrl+3", Click: goPage("subs")},
			{Label: "Settings", Accelerator: "CmdOrCtrl+,", Click: goPage("settings")},
			mygo.Separator(),
			{Role: mygo.RoleToggleFullScreen},
		}},
		{Role: mygo.RoleWindowMenu},
	})
}

func (a *App) openWindow() {
	if a.win != nil {
		a.win.Restore()
		a.win.Focus()
		return
	}
	a.win = mygo.NewWindow(mygo.WindowOptions{
		Title:         "Downit",
		TitleBarStyle: mygo.TitleBarHiddenInset,
		Width:         980,
		Height:        640,
		MinWidth:  700,
		MinHeight: 440,
		StateKey:  "main",
		Content:   ui.View(a.view),
	})
	a.win.OnClose(func(*mygo.CloseEvent) {
		a.win = nil
		a.browser = nil
	})
	a.initBrowser()
	a.offerClipboard()
	a.syncRuntimeState()
}

// update runs fn on the main thread and redraws, when there's a window.
func (a *App) update(fn func()) {
	if w := a.win; w != nil {
		w.Update(fn)
		return
	}
	mygo.RunOnMain(fn)
}

func (a *App) loadLibrary() {
	all, _ := store.Downloads()
	for i := len(all) - 1; i >= 0 && len(a.items) < 500; i-- {
		d := all[i]
		it := &item{key: a.newKey(), url: d.URL, title: d.Title, site: d.Site, quality: d.Quality, path: d.Path,
			thumbURL: d.Thumb, size: d.Size, when: d.Time, fromLib: d.Time}
		if d.Status == "done" {
			it.status = stDone
		} else {
			it.status, it.errMsg = stFailed, d.Error
		}
		a.items = append(a.items, it)
	}
}

func (a *App) newKey() int64 { a.nextKey++; return a.nextKey }

func (a *App) activeCount() int {
	n := 0
	for _, it := range a.items {
		if it.status.active() {
			n++
		}
	}
	return n
}

func (a *App) syncRuntimeState() {
	if !mygo.App.IsReady() {
		return
	}
	n := a.activeCount()
	if n != a.lastBadge {
		a.lastBadge = n
		mygo.App.SetBadgeCount(n)
	}
	if n > 0 {
		if a.releaseRunning == nil {
			a.releaseRunning = mygo.Power.KeepRunning("Downloading media")
		}
		if a.settings.KeepAwake && a.releaseAwake == nil {
			a.releaseAwake = mygo.Power.KeepAwake("Downloading media", false)
		} else if !a.settings.KeepAwake && a.releaseAwake != nil {
			a.releaseAwake()
			a.releaseAwake = nil
		}
	} else {
		a.releasePower()
	}
}

func (a *App) releasePower() {
	if a.releaseAwake != nil {
		a.releaseAwake()
		a.releaseAwake = nil
	}
	if a.releaseRunning != nil {
		a.releaseRunning()
		a.releaseRunning = nil
	}
}

// ---- starting and stopping ---------------------------------------------------------

var reLinks = regexp.MustCompile(`https?://[^\s"'<>]+`)

// links finds the web links in pasted text.
func links(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, l := range reLinks.FindAllString(text, -1) {
		l = strings.TrimRight(l, ".,;)")
		if !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	return out
}

// schedulePeek extracts subtitle tracks for a single pasted link in the background.
func (a *App) schedulePeek(raw string) {
	ls := links(raw)
	if len(ls) != 1 {
		if a.peekCancel != nil {
			a.peekCancel()
			a.peekCancel = nil
		}
		a.peekURL = ""
		a.peekBusy = false
		a.peekSubs = nil
		return
	}
	u := ls[0]
	if u == a.peekURL {
		return
	}
	if a.peekCancel != nil {
		a.peekCancel()
		a.peekCancel = nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.peekURL = u
	a.peekBusy = true
	a.peekSubs = nil
	a.peekCancel = cancel
	s := *a.settings
	go func() {
		select {
		case <-time.After(300 * time.Millisecond):
		case <-ctx.Done():
			return
		}
		_, _, _ = syncBrowserCookies()
		r, err := core.New(&s, core.Options{Source: "app"}, &dui.Collector{})
		var subs []media.Subtitle
		if err == nil {
			if m, err := r.Extract(ctx, u); err == nil && m != nil {
				subs = m.Subtitles
			}
		}
		if ctx.Err() != nil {
			return
		}
		a.update(func() {
			if a.peekURL != u {
				return
			}
			a.peekBusy = false
			a.peekCancel = nil
			a.peekSubs = subs
		})
	}()
}

func (a *App) subFormat() string {
	if a.settings != nil && a.settings.SubFormat != "" {
		return a.settings.SubFormat
	}
	return "srt"
}

// refreshMissingFiles checks finished download paths off the UI thread so row()
// never performs synchronous os.Stat calls on every frame.
func (a *App) refreshMissingFiles() {
	type check struct {
		key  int64
		path string
		was  bool
	}
	var todo []check
	for _, it := range a.items {
		if it.status == stDone && it.path != "" {
			todo = append(todo, check{key: it.key, path: it.path, was: it.missing})
		}
	}
	if len(todo) == 0 {
		return
	}
	go func() {
		changed := map[int64]bool{}
		for _, c := range todo {
			_, err := os.Stat(c.path)
			miss := err != nil
			if miss != c.was {
				changed[c.key] = miss
			}
		}
		if len(changed) == 0 {
			return
		}
		a.update(func() {
			for _, it := range a.items {
				if miss, ok := changed[it.key]; ok {
					it.missing = miss
				}
			}
		})
	}()
}

// download starts every link in text with the options chosen above the list.
func (a *App) download(text string) int {
	ls := links(text)
	for _, l := range ls {
		opts := core.Options{
			Audio:     a.audioIdx == 1,
			SubsOnly:  a.subsOnly,
			Quality:   a.quality,
			SubLangs:  strings.TrimSpace(a.subLangs),
			SubFormat: a.subFormat(),
			SubFiles:  a.subFiles,
			Source:    "app",
		}
		if opts.Quality == "best" {
			opts.Quality = ""
		}
		a.startWithOptions(l, opts, nil)
	}
	return len(ls)
}

// start adds a row for a link and runs it.
func (a *App) start(link string, audio bool, quality string, onDone func(core.Result)) *item {
	opts := core.Options{
		Audio:     audio,
		SubsOnly:  a.subsOnly && !audio,
		Quality:   quality,
		SubLangs:  strings.TrimSpace(a.subLangs),
		SubFormat: a.subFormat(),
		SubFiles:  a.subFiles,
		Source:    "app",
	}
	if quality == "best" {
		opts.Quality = ""
	}
	return a.startWithOptions(link, opts, onDone)
}

func (a *App) startWithOptions(link string, opts core.Options, onDone func(core.Result)) *item {
	a.ensureSem()
	if opts.Source == "" {
		opts.Source = "app"
	}
	if a.jobs == nil {
		a.jobs = map[int64]*job{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	j := &job{id: a.jobSeq.Add(1), url: link, opts: opts, cancel: cancel, discard: make(chan struct{})}
	it := &item{key: a.newKey(), taskID: 1, url: link, title: shortLink(link), status: stLooking, when: time.Now(), job: j, frac: -1}
	a.items = append([]*item{it}, a.items...)
	a.byTask[[2]int64{j.id, 1}] = it
	a.jobs[j.id] = j
	a.syncRuntimeState()

	s := *a.settings // a copy: the window may change settings meanwhile
	sem := a.sem
	lim := a.limiter
	rep := &reporter{a: a, job: j.id}
	go func() {
		if s.BrowserCookies && s.Cookies == "" && opts.CookieFile == "" && !opts.NoCookies {
			_, _, _ = syncBrowserCookies()
		}
		r, err := core.New(&s, opts, rep)
		if err != nil {
			a.update(func() {
				it.status, it.errMsg = stFailed, err.Error()
				delete(a.byTask, [2]int64{j.id, 1})
				delete(a.jobs, j.id)
				a.syncRuntimeState()
			})
			return
		}
		r.ShareLimit(sem)
		r.ShareLimiter(lim)
		r.Discard = j.discard
		a.update(func() {
			j.runner = r
		})
		results := r.Run(ctx, []string{link})
		a.update(func() {
			delete(a.jobs, j.id)
		})
		if onDone != nil {
			for _, res := range results {
				onDone(res)
			}
		}
	}()
	return it
}

func (a *App) stop(it *item) {
	if it.job == nil {
		return
	}
	if it.live {
		if it.job.stopped.Swap(true) {
			// Second click while saving: discard the recording.
			it.stage = "Discarding recording"
			it.job.discardOnce.Do(func() { close(it.job.discard) })
			return
		}
		it.status = stProcessing
		it.stage = "Saving recording"
	}
	// If this item is one task inside a playlist or subscription batch,
	// cancel only this task so sibling items keep running.
	if it.taskID > 0 && it.job.runner != nil {
		if it.job.runner.CancelTask(it.taskID) {
			return
		}
	}
	it.job.stop()
}

func (a *App) retryAllFailed() {
	var failed []*item
	for _, it := range a.items {
		if it.status == stFailed {
			failed = append(failed, it)
		}
	}
	for _, it := range failed {
		a.retry(it)
	}
}

func (a *App) retry(it *item) {
	opts := core.Options{Audio: a.audioIdx == 1, Quality: a.quality, Source: "app"}
	if opts.Quality == "best" {
		opts.Quality = ""
	}
	if it.job != nil {
		opts = it.job.opts
	}
	u := it.url
	a.remove(it)
	a.startWithOptions(u, opts, nil)
}

// remove takes a row off the list; the file stays.
func (a *App) remove(it *item) {
	if it.status.active() {
		a.stop(it)
	}
	for i, x := range a.items {
		if x == it {
			a.items = append(a.items[:i], a.items[i+1:]...)
			break
		}
	}
	if !it.status.active() {
		when, path, u, errMsg := it.fromLib, it.path, it.url, it.errMsg
		go store.RemoveWhere(func(d store.Download) bool {
			if !when.IsZero() && d.Time.Equal(when) {
				return true
			}
			if path != "" && d.Path == path {
				return true
			}
			return path == "" && d.Status == "failed" && d.URL == u && d.Error == errMsg
		})
	}
	a.syncRuntimeState()
}

func (a *App) deleteFile(it *item) {
	if it.path != "" {
		if err := os.Remove(it.path); err != nil && !os.IsNotExist(err) {
			a.toasts = append(a.toasts, "Couldn't delete file: "+err.Error())
			return
		}
	}
	a.remove(it)
	a.toasts = append(a.toasts, "Deleted "+it.title)
}

// clearFinished removes every row that's no longer running; files stay.
func (a *App) clearFinished() {
	keep := a.items[:0]
	var cleared []struct {
		url, path, err string
		when           time.Time
	}
	for _, it := range a.items {
		if it.status.active() {
			keep = append(keep, it)
		} else {
			cleared = append(cleared, struct {
				url, path, err string
				when           time.Time
			}{it.url, it.path, it.errMsg, it.fromLib})
		}
	}
	a.items = keep
	if len(a.items) == 0 {
		go store.ClearDownloads(false)
		return
	}
	go store.RemoveWhere(func(d store.Download) bool {
		for _, c := range cleared {
			if !c.when.IsZero() && d.Time.Equal(c.when) {
				return true
			}
			if c.path != "" && d.Path == c.path {
				return true
			}
			if c.path == "" && d.Status == "failed" && d.URL == c.url && d.Error == c.err {
				return true
			}
		}
		return false
	})
}

func (a *App) stopAll() {
	for _, it := range a.items {
		if it.status.active() && it.job != nil {
			it.job.stop()
		}
	}
}

func (a *App) confirmQuit(win *mygo.Window, active int) {
	res, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent:             win,
		Type:               mygo.MessageWarning,
		Message:            fmt.Sprintf("%d downloads are still running", active),
		Detail:             "Quit anyway? They pick up where they left off when you download them again.",
		Buttons:            []string{"Cancel", "Quit"},
		DestructiveButtons: []int{1},
	})
	if err != nil || res.Button != 1 {
		return
	}
	mygo.RunOnMain(func() {
		a.quitting = true
		a.stopAll()
		a.releasePower()
	})
	time.Sleep(300 * time.Millisecond) // let parts be written
	mygo.App.Quit()
}

// offerClipboard suggests a link that was just copied.
func (a *App) offerClipboard() {
	if !a.settings.OfferClipboard {
		return
	}
	go func() {
		text := strings.TrimSpace(mygo.Clipboard.ReadText())
		ls := links(text)
		mygo.RunOnMain(func() {
			if len(ls) == 0 || text == a.lastClip {
				return
			}
			a.lastClip = text
			for _, it := range a.items {
				if it.url == ls[0] {
					return
				}
			}
			if a.link == "" {
				a.clipOffer = ls[0]
				if a.win != nil {
					a.win.Invalidate()
				}
			}
		})
	}()
}

func (a *App) handleDroppedFiles(paths []string) {
	added := 0
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() || fi.Size() > 2<<20 {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		added += a.download(string(b))
	}
	if added > 0 {
		a.toasts = append(a.toasts, fmt.Sprintf("Started %d download(s) from dropped file", added))
	} else {
		a.toasts = append(a.toasts, "Drop a text file containing web links to queue them")
	}
}

// ---- events from the engine -------------------------------------------------------------

// reporter turns the engine's events into changes of the rows.
type reporter struct {
	a   *App
	job int64
}

func (r *reporter) Emit(e dui.Event) {
	r.a.update(func() { r.a.apply(r.job, e) })
}

func (a *App) apply(jobID int64, e dui.Event) {
	k := [2]int64{jobID, int64(e.Task)}
	it := a.byTask[k]
	if it == nil {
		if e.Kind != "start" && e.Kind != "info" && e.Kind != "done" && e.Kind != "error" {
			return
		}
		// An item of a playlist or subscription batch: a row of its own.
		j := a.jobs[jobID]
		if j == nil {
			if parent := a.byTask[[2]int64{jobID, 1}]; parent != nil {
				j = parent.job
			}
		}
		it = &item{key: a.newKey(), taskID: e.Task, url: e.URL, title: shortLink(e.URL), status: stLooking, when: time.Now(), frac: -1, job: j}
		a.items = append([]*item{it}, a.items...)
		a.byTask[k] = it
	}
	if it.taskID == 0 {
		it.taskID = e.Task
	}
	switch e.Kind {
	case "info":
		if !it.titled {
			it.title = e.Title
		}
		it.site, it.quality, it.path, it.live, it.note = e.Site, e.Quality, e.Path, e.Live, e.Note
		if e.Thumbnail != "" {
			it.thumbURL = e.Thumbnail
		}
		it.status = stDownloading
	case "progress":
		if !it.live || it.job == nil || !it.job.stopped.Load() {
			it.status = stDownloading
		}
		it.frac, it.done, it.total, it.speed, it.eta = e.Fraction, e.Downloaded, e.Total, e.Speed, e.ETA
		it.live, it.liveSecs = it.live || e.Live, e.LiveSeconds
	case "process":
		it.status, it.stage = stProcessing, e.Stage
	case "done":
		it.status, it.path, it.size, it.skipped, it.missing = stDone, e.Path, e.Size, e.Skipped, false
		if e.Title != "" && !it.titled {
			it.title = e.Title
		}
		if e.Quality != "" {
			it.quality = e.Quality
		}
		it.stage = ""
		delete(a.byTask, k)
		a.notifyDone(it)
	case "error":
		it.status, it.errMsg = stFailed, e.Error
		if e.Title != "" && !it.titled {
			it.title = e.Title
		}
		delete(a.byTask, k)
	case "stopped":
		it.status = stStopped
		it.stage = ""
		if e.Path != "" { // a live recording, saved
			it.status, it.path, it.size, it.missing = stDone, e.Path, e.Size, false
		}
		delete(a.byTask, k)
	case "playlist":
		// The playlist's own row gives way to its items' rows.
		a.toasts = append(a.toasts, fmt.Sprintf("%s: downloading %d of %d items", e.Title, e.Downloaded, e.Total))
		for i, x := range a.items {
			if x == it {
				a.items = append(a.items[:i], a.items[i+1:]...)
				break
			}
		}
		delete(a.byTask, k)
	}
	a.syncRuntimeState()
}

func (a *App) notifyDone(it *item) {
	if it.skipped || a.win == nil || a.win.IsFocused() || !mygo.NotificationsSupported() {
		return
	}
	n := mygo.NewNotification(mygo.NotificationOptions{Title: "Downloaded", Body: it.title})
	path := it.path
	n.OnClick(func() { mygo.Shell.ShowItemInFolder(path) })
	go n.Show()
}

// ---- thumbnails -----------------------------------------------------------------------------

func (a *App) wantThumb(it *item) {
	if it.asked || it.thumbURL == "" {
		return
	}
	it.asked = true
	if b, ok := a.thumbs[it.thumbURL]; ok {
		it.thumb = b
		return
	}
	u := it.thumbURL
	ref := it.thumbRef
	fetch := func(withRef bool) bool {
		var data []byte
		var err error
		if withRef {
			data, err = a.client.getWithReferer(u, ref)
		} else {
			data, err = a.client.get(u)
		}
		if err != nil {
			return false
		}
		a.update(func() {
			b, err := ui.DecodeBitmap(data)
			if err != nil {
				return
			}
			a.thumbs[u] = b
			a.pruneThumbs()
			for _, x := range a.items {
				if x.thumbURL == u {
					x.thumb = b
				}
			}
		})
		return true
	}
	go func() {
		if fetch(false) {
			return
		}
		// Some covers open only with their page as the Referer.
		if ref != "" {
			fetch(true)
		}
	}()
}

// pruneThumbs bounds the decoded bitmap cache by evicting entries no longer
// referenced by any item in the list.
func (a *App) pruneThumbs() {
	const maxThumbs = 120
	if len(a.thumbs) <= maxThumbs {
		return
	}
	used := map[string]bool{}
	for _, it := range a.items {
		if it.thumbURL != "" {
			used[it.thumbURL] = true
		}
	}
	for u := range a.thumbs {
		if !used[u] {
			delete(a.thumbs, u)
			delete(a.thumbAsk, u)
		}
	}
}

// ---- subscriptions ---------------------------------------------------------------------------

func (a *App) subscribe(link string, audio bool) {
	a.subBusy = true
	s := *a.settings
	go func() {
		_, _, _ = syncBrowserCookies()
		r, err := core.New(&s, core.Options{Source: "subs"}, &dui.Collector{})
		var sub store.Subscription
		var n int
		if err == nil {
			sub, n, err = r.Subscribe(context.Background(), link, audio, false)
		}
		subs, _ := store.Subscriptions()
		a.update(func() {
			a.subBusy = false
			a.subs = subs
			if err != nil {
				a.toasts = append(a.toasts, err.Error())
				return
			}
			a.subLink = ""
			a.toasts = append(a.toasts, fmt.Sprintf("Subscribed to %s (%d items). New ones download as they come.", sub.Title, n))
		})
	}()
}

func (a *App) unsubscribe(i int) {
	_, err := core.Unsubscribe(fmt.Sprint(i + 1))
	subs, _ := store.Subscriptions()
	a.subs = subs
	if err != nil {
		a.toasts = append(a.toasts, err.Error())
	}
}

// checkSubs downloads what's new in every subscription; the downloads show
// in the list like any other.
func (a *App) checkSubs() {
	if a.checking || len(a.subs) == 0 {
		return
	}
	a.ensureSem()
	a.checking = true
	subs := append([]store.Subscription(nil), a.subs...)
	s := *a.settings
	sem := a.sem
	lim := a.limiter
	go func() {
		_, _, _ = syncBrowserCookies()
		total := 0
		for _, sub := range subs {
			ctx, cancel := context.WithCancel(context.Background())
			opts := core.Options{Audio: sub.Audio, Source: "subs"}
			j := &job{id: a.jobSeq.Add(1), url: sub.URL, opts: opts, cancel: cancel, discard: make(chan struct{})}
			r, err := core.New(&s, opts, &reporter{a: a, job: j.id})
			if err != nil {
				cancel()
				continue
			}
			r.ShareLimit(sem)
			r.ShareLimiter(lim)
			r.Discard = j.discard
			j.runner = r
			a.update(func() {
				if a.jobs == nil {
					a.jobs = map[int64]*job{}
				}
				a.jobs[j.id] = j
			})
			cr := r.CheckSubscription(ctx, sub)
			cancel()
			a.update(func() {
				delete(a.jobs, j.id)
			})
			total += cr.New
		}
		fresh, _ := store.Subscriptions()
		a.update(func() {
			a.checking = false
			a.lastCheck = time.Now()
			a.subs = fresh
			if total == 0 {
				a.toasts = append(a.toasts, "Subscriptions: nothing new")
			}
		})
	}()
}

func (a *App) checkSubsEvery(d time.Duration) {
	t := time.NewTicker(d)
	defer t.Stop()
	for range t.C {
		mygo.RunOnMain(func() {
			a.ensureSem()
			a.checkSubs()
		})
	}
}

// ---- settings and FFmpeg -------------------------------------------------------------------

func (a *App) saveSettings() {
	if err := a.settings.Save(); err != nil {
		log.Println("settings:", err)
	}
	if a.limiter != nil {
		if rateBytes, err := netx.ParseRate(a.settings.Rate); err == nil {
			a.limiter.SetRate(rateBytes)
		}
	}
	a.syncRuntimeState()
}

func (a *App) refreshFFmpeg() {
	a.ffPath = ff.Path()
	a.ffVersion = ""
	if a.ffPath != "" {
		a.ffVersion = ff.Version(a.ffPath)
	}
}

func (a *App) installFFmpeg() {
	a.ffBusy, a.ffErr, a.ffProgress = true, "", 0
	proxy := a.settings.Proxy
	go func() {
		c, _ := netx.NewClient(netx.Options{Proxy: proxy})
		last := time.Time{}
		_, err := ff.Install(context.Background(), c, func(done, total int64) {
			if total > 0 && time.Since(last) > 100*time.Millisecond {
				last = time.Now()
				f := float64(done) / float64(total)
				a.update(func() { a.ffProgress = f })
			}
		})
		a.update(func() {
			a.ffBusy = false
			if err != nil {
				a.ffErr = err.Error()
			}
			a.refreshFFmpeg()
		})
	}()
}

func (a *App) chooseFolder() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: a.win, Title: "Save downloads to", Directory: true})
		if err != nil || len(paths) == 0 {
			return
		}
		a.update(func() {
			a.settings.Folder = paths[0]
			a.saveSettings()
		})
	}()
}

func (a *App) chooseCookies() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: a.win, Title: "Choose a cookie file (Netscape format, cookies.txt)"})
		if err != nil || len(paths) == 0 {
			return
		}
		_, lerr := netx.LoadCookies(paths[0])
		a.update(func() {
			if lerr != nil {
				a.cookieErr = lerr.Error()
				return
			}
			a.cookieErr = ""
			a.settings.Cookies = paths[0]
			a.saveSettings()
		})
	}()
}

// ---- helpers ---------------------------------------------------------------------------------

func shortLink(u string) string {
	p, err := url.Parse(u)
	if err != nil || p.Host == "" {
		return u
	}
	s := strings.TrimPrefix(p.Host, "www.") + p.EscapedPath()
	if p.RawQuery != "" {
		s += "?" + p.RawQuery
	}
	return s
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }
