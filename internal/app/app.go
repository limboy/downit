// Package app is downit's window: a queue of downloads, a built-in browser,
// subscriptions and settings, drawn with MyGo's native UI over the same
// engine as the CLI.
package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
	updaterui "github.com/egoist/mygo/plugins/updater/native"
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
	stWaiting status = iota // for a slot of downloads at once
	stLooking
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
	asked    bool   // thumbnail requested
	titled   bool   // title came from the page, not the file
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
	playlist string    // the playlist it is an item of
	index    int       // its place in it
	onDone   func(*item, core.Result)
}

// job is one press of Download (or one subscription check): a runner with
// its own way to stop.
type job struct {
	id          int64
	url         string
	opts        core.Options
	batch       bool // its tasks are rows of their own from the first on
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
	winNow   atomic.Pointer[mygo.Window] // win, for other goroutines
	settings *config.Settings

	page          string // "downloads", "browser", "subs", "settings"
	sidebarHidden bool
	sidebarShown  float32
	link          string
	audioIdx int // 0 video, 1 audio
	quality  string

	subsOnly   bool
	subLangs   string
	subFiles   bool
	peekURL    string
	peekBusy   bool
	peekSubs   []media.Subtitle
	peekCancel context.CancelFunc

	items      []*item // newest first
	visible    []*item // filtered view of items
	byTask     map[[2]int64]*item
	jobs       map[int64]*job
	list       ui.ListState
	nextKey    int64
	jobSeq     atomic.Int64
	sem        chan struct{}
	semSize    int
	limiter    *netx.Limiter
	thumbs     map[string]*ui.Bitmap
	thumbAsk   map[string]bool
	toasts     []string
	clipOffer  string
	lastClip   string
	quitAsked  bool // the question is up, or its answer is being carried out
	quitting   bool // nothing holds the app back any more
	queueDirty bool
	filterMode int // 0 all, 1 active, 2 done, 3 failed

	focusLink bool
	focusAddr bool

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
	// What the fields hold while it is not valid.
	rateDraft  *string
	proxyDraft *string
	unsubAsk   store.Subscription
	unsubDlg   bool
	client     *httpClient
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
	a.restoreQueue()
	a.refreshMissingFiles()
	a.subs, _ = store.Subscriptions()
	a.refreshFFmpeg()
	a.client = newHTTPClient(s.Proxy)
	rateBytes, _ := netx.ParseRate(s.Rate)
	a.limiter = netx.NewDynamicLimiter(rateBytes)

	if !mygo.App.RequestSingleInstanceLock() {
		return nil // the running app comes to the front
	}
	mygo.App.SetName("Downit")
	mygo.Use(updaterui.Plugin) // before the menu, which has its item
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
		a.reloadShared()
	})
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		if !a.beforeQuit(e) {
			return
		}
		live := 0
		for _, it := range a.items {
			if it.live && it.status.active() {
				live++
			}
		}
		go a.confirmQuit(a.win, a.activeCount(), live)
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
	// The menu gets these keys even while a web page has the focus.
	inBrowser := func(fn func(*mygo.Page)) func(*mygo.MenuItem, *mygo.Window) {
		return func(*mygo.MenuItem, *mygo.Window) {
			if a.page == "browser" && a.browser != nil && !a.browser.IsDestroyed() {
				fn(a.browser.Page())
			}
		}
	}
	return mygo.NewMenu([]*mygo.MenuItem{
		// RoleAppMenu's items, with the updater's after About.
		{Label: "Downit", Submenu: []*mygo.MenuItem{
			{Role: mygo.RoleAbout},
			updater.MenuItem(),
			mygo.Separator(),
			{Role: mygo.RoleServices},
			mygo.Separator(),
			{Role: mygo.RoleHide},
			{Role: mygo.RoleHideOthers},
			{Role: mygo.RoleUnhide},
			mygo.Separator(),
			{Role: mygo.RoleQuit},
		}},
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
						if len(links(text)) > 0 {
							a.clipOffer = ""
							a.toasts = append(a.toasts, startedText(a.download(text)))
						} else {
							a.toasts = append(a.toasts, "There's no link on the clipboard")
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
			{Label: "Back", Accelerator: "CmdOrCtrl+[", Click: inBrowser((*mygo.Page).GoBack)},
			{Label: "Forward", Accelerator: "CmdOrCtrl+]", Click: inBrowser((*mygo.Page).GoForward)},
			{Label: "Reload Page", Accelerator: "CmdOrCtrl+R", Click: inBrowser((*mygo.Page).Reload)},
			{Label: "Open Location…", Accelerator: "CmdOrCtrl+L", Click: func(*mygo.MenuItem, *mygo.Window) {
				a.openWindow()
				a.focusEntry()
				if a.win != nil {
					a.win.Invalidate()
				}
			}},
			mygo.Separator(),
			{Label: "Toggle Sidebar", Accelerator: toggleSidebarShortcut(), Click: func(*mygo.MenuItem, *mygo.Window) {
				a.openWindow()
				a.sidebarHidden = !a.sidebarHidden
				if a.win != nil {
					a.win.Invalidate()
				}
			}},
			{Role: mygo.RoleToggleFullScreen},
		}},
		{Role: mygo.RoleWindowMenu},
	})
}

// focusEntry puts the caret where the page takes a link.
func (a *App) focusEntry() {
	if a.page == "browser" {
		a.focusAddr = true
		return
	}
	a.page = "downloads"
	a.focusLink = true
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
		MinWidth:      700,
		MinHeight:     440,
		StateKey:      "main",
		Content:       ui.View(a.view),
	})
	a.winNow.Store(a.win)
	a.win.OnClose(func(*mygo.CloseEvent) {
		a.win = nil
		a.winNow.Store(nil)
		a.browser = nil
	})
	a.initBrowser()
	a.offerClipboard()
	a.syncRuntimeState()
}

// update runs fn on the main thread and redraws, when there's a window. It
// may return before fn has run.
func (a *App) update(fn func()) {
	if w := a.winNow.Load(); w != nil {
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
			thumbURL: d.Thumb, size: d.Size, when: d.Time, fromLib: d.Time, frac: -1}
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
// A link that is already running is left alone, and one that is paused
// picks up where it left off.
func (a *App) download(text string) (started, running int) {
	for _, l := range links(text) {
		if a.start(l) {
			started++
		} else {
			running++
		}
	}
	return started, running
}

// start downloads one link as download does, and reports whether it started.
func (a *App) start(link string) bool {
	_, started := a.startOnce(link, a.barOptions(), nil)
	return started
}

// startOnce downloads a link unless the same download is running already,
// and picks it up again if it's paused. It returns the download's row.
func (a *App) startOnce(link string, opts core.Options, onDone func(*item, core.Result)) (it *item, started bool) {
	it = a.sameDownload(link, opts)
	switch {
	case it == nil:
		return a.startWithOptions(link, opts, onDone), true
	case it.status.active():
		return it, false
	}
	if len(opts.Headers) > 0 { // what the page sends now
		it.job.opts.Headers = opts.Headers
	}
	if onDone != nil {
		it.onDone = onDone
	}
	a.retry(it)
	return it, true
}

// startedText says what download did.
func startedText(started, running int) string {
	switch {
	case started == 0 && running == 1:
		return "That link is already downloading"
	case started == 0:
		return "Those links are already downloading"
	case running > 0:
		return fmt.Sprintf("Started %s; %d already running", count(started, "download"), running)
	}
	return "Started " + count(started, "download")
}

// startWithOptions adds a row for a link and runs it.
func (a *App) startWithOptions(link string, opts core.Options, onDone func(*item, core.Result)) *item {
	it := &item{key: a.newKey(), url: link, title: shortLink(link), frac: -1, onDone: onDone, playlist: opts.Playlist, index: opts.Index}
	a.items = slices.Concat([]*item{it}, a.items)
	a.run(it, opts)
	return it
}

// run downloads a row's link, anew or after it stopped.
func (a *App) run(it *item, opts core.Options) {
	a.ensureSem()
	if opts.Source == "" {
		opts.Source = "app"
	}
	if a.jobs == nil {
		a.jobs = map[int64]*job{}
	}
	link := it.url
	ctx, cancel := context.WithCancel(context.Background())
	j := &job{id: a.jobSeq.Add(1), url: link, opts: opts, cancel: cancel, discard: make(chan struct{})}
	if it.status != stStopped { // what a paused one has is still there
		it.frac, it.done, it.total = -1, 0, 0
	}
	it.job, it.taskID, it.status, it.when = j, 1, stLooking, time.Now()
	it.stage, it.errMsg, it.note, it.path = "", "", "", ""
	it.speed, it.eta, it.liveSecs, it.size = 0, 0, 0, 0
	it.live, it.skipped, it.missing = false, false, false
	it.fromLib = time.Time{}
	a.byTask[[2]int64{j.id, 1}] = it
	a.jobs[j.id] = j
	a.syncRuntimeState()
	a.queueChanged()

	s := a.engineSettings() // a copy: the window may change settings meanwhile
	sem := a.sem
	lim := a.limiter
	onDone := it.onDone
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
				a.queueChanged()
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
				onDone(it, res)
			}
		}
	}()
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
		if it.taskID > 1 || it.job.batch {
			return // it just ended by itself, and the others go on
		}
	}
	it.job.stop()
}

// retryAll runs every row with a status again, those first in line first.
func (a *App) retryAll(st status) {
	for _, it := range slices.Clone(a.items) {
		if it.status == st {
			a.retry(it)
		}
	}
}

// retry runs a row again, in its place in the list.
func (a *App) retry(it *item) {
	if it.status.active() {
		return
	}
	opts := a.optionsFor(it)
	a.forget(it)
	a.run(it, opts)
}

// downloadAgain fetches a finished item anew, leaving its row and file.
func (a *App) downloadAgain(it *item) {
	opts := a.optionsFor(it)
	opts.Force = true
	n := a.startWithOptions(it.url, opts, nil)
	n.title, n.titled, n.thumbURL, n.thumbRef = it.title, it.titled, it.thumbURL, it.thumbRef
}

// remove takes a row off the list; the file stays.
func (a *App) remove(it *item) {
	if it.status.active() {
		a.stop(it)
	}
	a.dropRow(it)
	if !it.status.active() {
		a.forget(it)
	}
	a.syncRuntimeState()
	a.queueChanged()
}

// dropRow makes a new list without the row: the view may be drawing the old.
func (a *App) dropRow(it *item) {
	if i := slices.Index(a.items, it); i >= 0 {
		a.items = slices.Concat(a.items[:i], a.items[i+1:])
	}
}

// forget removes the library's entry of a finished or failed row.
func (a *App) forget(it *item) {
	if it.status != stDone && it.status != stFailed {
		return
	}
	go store.RemoveWhere(libraryEntry(it))
}

// libraryEntry tells the library's entry of a finished or failed row from
// all others, such as an earlier download to the same file, or the next try.
func libraryEntry(it *item) func(store.Download) bool {
	if from := it.fromLib; !from.IsZero() {
		return func(d store.Download) bool { return d.Time.Equal(from) }
	}
	// Written while the row ran, which is over by now.
	since, until := it.when, time.Now()
	done, path, u, errMsg := it.status == stDone, it.path, it.url, it.errMsg
	return func(d store.Download) bool {
		if d.Time.Before(since) || d.Time.After(until) {
			return false
		}
		if done {
			return path != "" && d.Path == path
		}
		return d.Status == "failed" && d.URL == u && d.Error == errMsg
	}
}

// deleteFile moves a row's file to the trash and takes the row off the list.
func (a *App) deleteFile(it *item) {
	path := it.path
	if path == "" {
		a.remove(it)
		return
	}
	go func() {
		_, err := os.Stat(path)
		gone := errors.Is(err, fs.ErrNotExist)
		if !gone {
			err = mygo.Shell.TrashItem(path)
		}
		a.update(func() { a.fileDeleted(it, path, gone, err) })
	}()
}

// fileDeleted says how deleteFile went; gone is whether the file wasn't
// there to begin with.
func (a *App) fileDeleted(it *item, path string, gone bool, err error) {
	name := "“" + filepath.Base(path) + "”"
	switch {
	case gone:
		a.remove(it)
		a.toasts = append(a.toasts, name+" was already gone")
	case err != nil:
		a.toasts = append(a.toasts, "Couldn't move the file to the "+trashName()+": "+err.Error())
	default:
		a.remove(it)
		a.toasts = append(a.toasts, "Moved "+name+" to the "+trashName())
	}
}

// clearFinished removes every row that's done or failed; files stay, and so
// do paused downloads.
func (a *App) clearFinished() {
	var keep []*item
	var cleared []func(store.Download) bool
	for _, it := range a.items {
		if it.status.active() || it.status == stStopped {
			keep = append(keep, it)
		} else {
			cleared = append(cleared, libraryEntry(it))
		}
	}
	a.items = keep
	if len(a.items) == 0 {
		go store.ClearDownloads(false)
		return
	}
	go store.RemoveWhere(func(d store.Download) bool {
		return slices.ContainsFunc(cleared, func(is func(store.Download) bool) bool { return is(d) })
	})
}

// stopAll stops everything that runs. Recordings of live streams are saved;
// calling it again while they are leaves them to it.
func (a *App) stopAll() {
	for _, it := range a.items {
		if !it.status.active() || it.job == nil {
			continue
		}
		if it.live && !it.job.stopped.Swap(true) {
			it.status, it.stage = stProcessing, "Saving recording"
		}
		it.job.stop()
	}
}

// beforeQuit lets the app quit, or holds it back and reports whether to ask
// first. Quitting again while the question is up, or while recordings are
// being saved, changes nothing.
func (a *App) beforeQuit(e *mygo.QuitEvent) (ask bool) {
	if a.quitting || e.SessionEnding || a.activeCount() == 0 {
		a.stopAll()
		a.saveQueue()
		a.releasePower()
		return false
	}
	e.PreventDefault()
	ask = !a.quitAsked
	a.quitAsked = true
	return ask
}

func (a *App) confirmQuit(win *mygo.Window, active, live int) {
	msg := count(active, "download") + " still running"
	detail := "They stay in the list, paused, and pick up where they left off."
	if live > 0 {
		detail = "Recordings of live streams are saved first. Other downloads stay in the list, paused."
	}
	res, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent:             win,
		Type:               mygo.MessageWarning,
		Message:            msg,
		Detail:             detail,
		Buttons:            []string{"Cancel", "Quit"},
		DestructiveButtons: []int{1},
	})
	if err != nil || res.Button != 1 {
		mygo.RunOnMain(func() { a.quitAsked = false })
		return
	}
	mygo.RunOnMain(func() {
		a.stopAll()
		if a.win != nil {
			a.win.Invalidate()
		}
	})
	// Let parts be written, and recordings be turned into files.
	wait := 3 * time.Second
	if live > 0 {
		wait = 30 * time.Second
	}
	for end := time.Now().Add(wait); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		left := 0
		mygo.RunOnMain(func() { left = a.activeCount() })
		if left == 0 {
			break
		}
	}
	mygo.RunOnMain(func() {
		a.quitAsked, a.quitting = false, true
		mygo.App.Quit()
	})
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
	var text strings.Builder
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() || fi.Size() > 2<<20 {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		text.Write(b)
		text.WriteByte('\n')
	}
	if len(links(text.String())) == 0 {
		a.toasts = append(a.toasts, "Drop a text file with web links in it to download them")
		return
	}
	a.toasts = append(a.toasts, startedText(a.download(text.String())))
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
		it = &item{key: a.newKey(), taskID: e.Task, url: e.URL, title: shortLink(e.URL), status: stLooking, when: time.Now(), frac: -1, job: j,
			playlist: e.Playlist, index: e.Index}
		// Below the items before it, so a playlist reads and runs top to bottom.
		at := 0
		for i, x := range a.items {
			if j != nil && x.job == j {
				at = i + 1
			}
		}
		a.items = slices.Insert(slices.Clone(a.items), at, it)
		a.byTask[k] = it
	}
	if it.taskID == 0 {
		it.taskID = e.Task
	}
	switch e.Kind {
	case "waiting":
		it.status = stWaiting
		return
	case "looking":
		it.status = stLooking
		return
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
		if !it.skipped {
			a.notify("Downloaded", it)
		}
	case "error":
		it.status, it.errMsg = stFailed, e.Error
		a.notify("Download failed", it)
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
		a.dropRow(it)
		delete(a.byTask, k)
	}
	a.syncRuntimeState()
	if e.Kind != "progress" && e.Kind != "process" {
		a.queueChanged()
	}
}

// notify tells how a download ended when the window isn't there to show it.
func (a *App) notify(title string, it *item) {
	if !mygo.App.IsReady() || (a.win != nil && a.win.IsFocused()) || !mygo.NotificationsSupported() {
		return
	}
	n := mygo.NewNotification(mygo.NotificationOptions{Title: title, Body: it.title})
	path := it.path
	n.OnClick(func() {
		if it.status == stDone && path != "" {
			mygo.Shell.ShowItemInFolder(path)
			return
		}
		a.openWindow()
		a.page = "downloads"
		if a.win != nil {
			a.win.Invalidate()
		}
	})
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
	client := a.client
	fetch := func(withRef bool) bool {
		var data []byte
		var err error
		if withRef {
			data, err = client.getWithReferer(u, ref)
		} else {
			data, err = client.get(u)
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
		if err == nil {
			sub, _, err = r.Subscribe(context.Background(), link, audio, false)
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
			a.toasts = append(a.toasts, fmt.Sprintf("Subscribed to %s. New items download as they come.", sub.Title))
		})
	}()
}

// unsubscribe goes by link: the list on disk may have changed since.
func (a *App) unsubscribe(sub store.Subscription) {
	_, err := core.Unsubscribe(sub.URL)
	a.subs, _ = store.Subscriptions()
	if err != nil {
		a.toasts = append(a.toasts, err.Error())
		return
	}
	a.toasts = append(a.toasts, "Unsubscribed from "+firstNonEmpty(sub.Title, shortLink(sub.URL)))
}

// checkSubs downloads what's new in every subscription; the downloads show
// in the list like any other. asked is whether the user wants to hear that
// there's nothing new.
func (a *App) checkSubs(asked bool) {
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
		var failed []string
		var lastErr error
		for _, sub := range subs {
			ctx, cancel := context.WithCancel(context.Background())
			// All of it said, as trying an item again goes by these alone.
			opts := core.Options{Audio: sub.Audio || s.DownloadAs == "audio", Quality: s.Quality, SubLangs: s.Subs, SubFormat: s.SubFormat, Source: "subs"}
			j := &job{id: a.jobSeq.Add(1), url: sub.URL, opts: opts, batch: true, cancel: cancel, discard: make(chan struct{})}
			r, err := core.New(&s, opts, &reporter{a: a, job: j.id})
			if err != nil {
				cancel()
				failed, lastErr = append(failed, firstNonEmpty(sub.Title, shortLink(sub.URL))), err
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
			if cr.Err != nil {
				failed, lastErr = append(failed, firstNonEmpty(sub.Title, shortLink(sub.URL))), cr.Err
			}
			total += cr.New
		}
		fresh, _ := store.Subscriptions()
		a.update(func() {
			a.checking = false
			a.lastCheck = time.Now()
			a.subs = fresh
			switch {
			case !asked:
			case len(failed) == 1:
				a.toasts = append(a.toasts, "Couldn't check "+failed[0]+": "+friendlyError(lastErr.Error()))
			case len(failed) > 1:
				a.toasts = append(a.toasts, fmt.Sprintf("Couldn't check %d of %s", len(failed), count(len(subs), "subscription")))
			case total == 0:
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
			a.checkSubs(false)
		})
	}
}

// ---- settings and FFmpeg -------------------------------------------------------------------

// reloadShared picks up what the downit command changed meanwhile.
func (a *App) reloadShared() {
	was := *a.settings
	go func() {
		s, err := config.Load()
		subs, serr := store.Subscriptions()
		mygo.RunOnMain(func() {
			// Settings changed here meanwhile are newer than what was read.
			if err != nil || *a.settings != was {
				s = nil
			}
			if serr != nil {
				subs = a.subs
			}
			if a.takeShared(s, subs) && a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// takeShared puts settings (nil for none) and subscriptions read from disk
// to use, and reports whether they changed anything.
func (a *App) takeShared(s *config.Settings, subs []store.Subscription) bool {
	changed := false
	if s != nil && *s != *a.settings {
		before := *a.settings
		*a.settings = *s
		a.settingsChanged(before)
		a.applySettings()
		changed = true
	}
	if !a.subBusy && !a.checking && (len(subs) > 0 || len(a.subs) > 0) && !reflect.DeepEqual(subs, a.subs) {
		a.subs = subs
		changed = true
	}
	return changed
}

// settingsChanged brings the window in line with settings that were before:
// the choices above the list start from them, and what is being typed into
// a field gives way to its new value.
func (a *App) settingsChanged(before config.Settings) {
	s := a.settings
	if s.DownloadAs != before.DownloadAs {
		a.audioIdx = 0
		if s.DownloadAs == "audio" {
			a.audioIdx = 1
		}
	}
	if s.Quality != before.Quality {
		a.quality = s.Quality
	}
	if s.Subs != before.Subs {
		a.subLangs = s.Subs
	}
	if s.Rate != before.Rate {
		a.rateDraft, a.rateErr = nil, ""
	}
	if s.Proxy != before.Proxy {
		a.proxyDraft, a.proxyErr = nil, ""
	}
}

func (a *App) saveSettings() {
	if err := a.settings.Save(); err != nil {
		log.Println("settings:", err)
		a.toasts = append(a.toasts, "Couldn't save the settings: "+err.Error())
	}
	a.applySettings()
}

// applySettings puts changed settings to use.
func (a *App) applySettings() {
	if a.limiter != nil {
		if rateBytes, err := netx.ParseRate(a.settings.Rate); err == nil {
			a.limiter.SetRate(rateBytes)
		}
	}
	if a.client != nil && a.client.proxy != a.settings.Proxy {
		a.client = newHTTPClient(a.settings.Proxy)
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
	win := a.win
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: win, Title: "Save downloads to", Directory: true})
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
	win := a.win
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: win, Title: "Choose a cookie file (Netscape format, cookies.txt)"})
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

// count says "1 download" or "2 downloads".
func count(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return fmt.Sprintf("%d %s", n, noun)
}
