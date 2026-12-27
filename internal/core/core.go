// Package core runs downloads from link to finished file.
package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"downit/internal/config"
	"downit/internal/extract"
	"downit/internal/ff"
	"downit/internal/media"
	"downit/internal/netx"
	"downit/internal/sponsor"
	"downit/internal/store"
	"downit/internal/ui"
)

// Options are what `downit get` takes on the command line. Empty values
// fall back to settings.
type Options struct {
	Output         string
	Audio          bool
	Quality        string
	Formats        string
	To             string
	Items          string
	Section        string
	SubLangs       string
	SubsOnly       bool
	SubFiles       bool
	SubFormat      string
	SponsorsRemove string
	SponsorsMark   string
	SponsorsKeep   bool // keep sponsors, whatever the settings say
	Name           string
	CookieFile     string
	NoCookies      bool
	Rate           string
	Proxy          string
	Force          bool
	MediaServer    bool
	Headers        map[string]string
	Thumbnail      string // a cover the caller knows, when the link names none
	NoLive         bool   // MCP: live streams don't record
	Source         string // cli | subs | mcp | app
	MaxItems       int    // 0 = no limit
	PublicOnly     bool   // refuse links to this computer or network
	Playlist       string // the playlist a single link came from, for its file name and folder
	Index          int    // its place in Playlist
}

// UsageError is a mistake in how the command was called (exit code 2).
type UsageError struct{ Msg string }

func (e *UsageError) Error() string { return e.Msg }

func usagef(f string, a ...any) error { return &UsageError{fmt.Sprintf(f, a...)} }

// Runner downloads links with one set of options.
type Runner struct {
	S       *config.Settings
	O       Options
	Rep     ui.Reporter
	X       *extract.Context
	Client  *http.Client
	Discard <-chan struct{}

	ffmpeg      string
	limiter     *netx.Limiter
	rate        int64
	maxH        int
	audio       bool
	target      string
	section     *[2]float64
	items       map[int]bool
	sponsorMode string
	sponsorCats []string
	subLangs    []string
	subFormat   string
	sem         chan struct{}
	seq         atomic.Int64
	mu          sync.Mutex
	results     []Result
	taskCancels map[int]context.CancelFunc
}

// Result is how one item ended.
type Result struct {
	URL     string
	Title   string
	Path    string
	Size    int64
	Skipped bool
	Err     error
	Stopped bool
}

// New checks options and prepares a Runner.
func New(s *config.Settings, o Options, rep ui.Reporter) (*Runner, error) {
	r := &Runner{S: s, O: o, Rep: rep}
	if o.Source == "" {
		r.O.Source = "cli"
	}
	q := o.Quality
	if q == "" {
		q = s.Quality
	}
	h, err := config.QualityHeight(q)
	if err != nil {
		return nil, usagef("%v", err)
	}
	r.maxH = h
	r.audio = o.Audio || s.DownloadAs == "audio"
	r.target = strings.ToLower(strings.TrimPrefix(o.To, "."))
	switch r.target {
	case "", "mp4", "mkv", "mov", "webm":
	case "mp3", "opus", "flac", "wav", "m4a":
		r.audio = true
	default:
		return nil, usagef("--to %s: use mp4, mkv, mov, webm, m4a, mp3, opus, flac or wav", o.To)
	}
	if r.target == "" {
		if r.audio {
			r.target = s.AudioFormat
		} else {
			r.target = s.VideoFormat
		}
	}
	rateStr := o.Rate
	if rateStr == "" {
		rateStr = s.Rate
	}
	if r.rate, err = netx.ParseRate(rateStr); err != nil {
		return nil, usagef("%v", err)
	}
	r.limiter = netx.NewLimiter(r.rate)
	if o.Section != "" {
		sec, err := ParseSection(o.Section)
		if err != nil {
			return nil, usagef("%v", err)
		}
		r.section = &sec
	}
	if o.Items != "" {
		if r.items, err = ParseItems(o.Items); err != nil {
			return nil, usagef("%v", err)
		}
	}
	switch {
	case o.SponsorsKeep:
	case o.SponsorsRemove != "" && o.SponsorsMark != "":
		return nil, usagef("use --sponsors-remove or --sponsors-mark, not both")
	case o.SponsorsRemove != "":
		r.sponsorMode = "remove"
		r.sponsorCats, err = sponsor.Categories(o.SponsorsRemove)
	case o.SponsorsMark != "":
		r.sponsorMode = "mark"
		r.sponsorCats, err = sponsor.Categories(o.SponsorsMark)
	case s.Sponsors == "remove" || s.Sponsors == "mark":
		r.sponsorMode, r.sponsorCats = s.Sponsors, sponsor.Default
	}
	if err != nil {
		return nil, usagef("%v", err)
	}
	langs := o.SubLangs
	if langs == "" {
		langs = s.Subs
	}
	for _, l := range strings.Split(langs, ",") {
		if l = strings.TrimSpace(l); l != "" {
			r.subLangs = append(r.subLangs, l)
		}
	}
	if o.SubsOnly && len(r.subLangs) == 0 {
		r.subLangs = []string{"all"}
	}
	subFmt := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(o.SubFormat), "."))
	if subFmt == "" {
		subFmt = strings.ToLower(strings.TrimSpace(s.SubFormat))
	}
	if subFmt == "" {
		subFmt = "vtt"
	}
	switch subFmt {
	case "vtt", "srt":
		r.subFormat = subFmt
	default:
		return nil, usagef("--sub-format %s: use vtt or srt", o.SubFormat)
	}
	if o.CookieFile != "" {
		if _, err := os.Stat(o.CookieFile); err != nil {
			return nil, usagef("--cookies: %v", err)
		}
	}
	proxy := o.Proxy
	if proxy == "" {
		proxy = s.Proxy
	}
	cookieFile := o.CookieFile
	if cookieFile == "" {
		cookieFile = config.ExpandHome(s.Cookies)
		if cookieFile != "" {
			if _, err := os.Stat(cookieFile); err != nil {
				return nil, usagef("settings cookies: %v", err)
			}
		} else if s.BrowserCookies {
			bc := config.File("browser-cookies.txt")
			if _, err := os.Stat(bc); err == nil {
				cookieFile = bc
			}
		}
	}
	if o.NoCookies {
		cookieFile = ""
	}
	r.Client, err = netx.NewClient(netx.Options{Proxy: proxy, CookieFile: cookieFile, PublicOnly: o.PublicOnly})
	if err != nil {
		return nil, usagef("%v", err)
	}
	r.X = &extract.Context{Client: r.Client, CookieFile: cookieFile, NoCookies: o.NoCookies, Proxy: proxy, Headers: o.Headers, MaxItems: o.MaxItems}
	r.ffmpeg = ff.Path()
	if r.ffmpeg == "" {
		if o.To != "" {
			return nil, usagef("--to needs FFmpeg; run `downit ffmpeg install`")
		}
		if r.section != nil {
			return nil, usagef("--section needs FFmpeg; run `downit ffmpeg install`")
		}
		if o.SponsorsRemove != "" || o.SponsorsMark != "" {
			return nil, usagef("SponsorBlock cutting needs FFmpeg; run `downit ffmpeg install`")
		}
	}
	n := s.Downloads
	if n < 1 {
		n = 1
	}
	r.sem = make(chan struct{}, n)
	r.taskCancels = map[int]context.CancelFunc{}
	return r, nil
}

// CancelTask cancels a single task (e.g. one item inside a playlist) without
// stopping sibling tasks in the same Runner.
func (r *Runner) CancelTask(task int) bool {
	r.mu.Lock()
	cancel := r.taskCancels[task]
	r.mu.Unlock()
	if cancel != nil {
		cancel()
		return true
	}
	return false
}

// ShareLimit makes this runner count against a limit of downloads at once
// shared with other runners, as the app's queue does.
func (r *Runner) ShareLimit(sem chan struct{}) {
	if sem != nil {
		r.sem = sem
	}
}

// ShareLimiter makes this runner share a global bandwidth limiter across all
// concurrent runners, unless this runner has an explicit per-call --rate.
func (r *Runner) ShareLimiter(lim *netx.Limiter) {
	if lim != nil && r.O.Rate == "" {
		r.limiter = lim
	}
}

// FFmpeg returns the FFmpeg in use, "" if none.
func (r *Runner) FFmpeg() string { return r.ffmpeg }

// ParseSection reads "1:00-2:30" or "1:00-" into seconds (end -1 = to the end).
func ParseSection(s string) ([2]float64, error) {
	a, b, ok := strings.Cut(strings.TrimPrefix(s, "*"), "-")
	if !ok {
		return [2]float64{}, fmt.Errorf("--section %q: use start-end, like 1:00-2:30 or 1:00-", s)
	}
	start, err := ParseTime(a)
	if err != nil {
		return [2]float64{}, fmt.Errorf("--section %q: %v", s, err)
	}
	end := -1.0
	if strings.TrimSpace(b) != "" {
		if end, err = ParseTime(b); err != nil {
			return [2]float64{}, fmt.Errorf("--section %q: %v", s, err)
		}
		if end <= start {
			return [2]float64{}, fmt.Errorf("--section %q: the end comes before the start", s)
		}
	}
	return [2]float64{start, end}, nil
}

// ParseTime reads 90, 1:30, 1:02:03 or 1:30.5.
func ParseTime(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	var total float64
	for _, p := range strings.Split(s, ":") {
		f, err := strconv.ParseFloat(p, 64)
		if err != nil || f < 0 {
			return 0, fmt.Errorf("%q is not a time", s)
		}
		total = total*60 + f
	}
	return total, nil
}

// ParseItems reads "1,3,5-7" into 1-based item numbers.
func ParseItems(s string) (map[int]bool, error) {
	out := map[int]bool{}
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		a, b, isRange := strings.Cut(p, "-")
		lo, err := strconv.Atoi(strings.TrimSpace(a))
		if err != nil || lo < 1 {
			return nil, fmt.Errorf("--items %q: use numbers like 1,3,5-7", s)
		}
		hi := lo
		if isRange {
			if hi, err = strconv.Atoi(strings.TrimSpace(b)); err != nil || hi < lo {
				return nil, fmt.Errorf("--items %q: use numbers like 1,3,5-7", s)
			}
		}
		if hi-lo > 100000 {
			return nil, fmt.Errorf("--items %q: range too large", s)
		}
		for i := lo; i <= hi; i++ {
			out[i] = true
		}
	}
	return out, nil
}

// Target is one item to download, maybe already extracted.
type Target struct {
	URL      string
	Media    *media.Media
	Playlist string
	Index    int
}

func (r *Runner) record(res Result) {
	r.mu.Lock()
	r.results = append(r.results, res)
	r.mu.Unlock()
}

// Run downloads every link, expanding playlists, and returns the results.
func (r *Runner) Run(ctx context.Context, urls []string) []Result {
	var wg sync.WaitGroup
	for _, u := range urls {
		wg.Add(1)
		go func(u string) {
			defer wg.Done()
			r.runURL(ctx, u, &wg)
		}(u)
	}
	wg.Wait()
	return r.results
}

// RunTargets downloads items that are already known (subscriptions).
func (r *Runner) RunTargets(ctx context.Context, ts []Target) []Result {
	var wg sync.WaitGroup
	r.runBatch(ctx, ts, &wg)
	wg.Wait()
	return r.results
}

// runBatch starts items that take their turns in the order given.
func (r *Runner) runBatch(ctx context.Context, ts []Target, wg *sync.WaitGroup) {
	turn := make(chan struct{})
	close(turn)
	for _, t := range ts {
		task := int(r.seq.Add(1))
		// Known before it's announced, so whoever hears of it can cancel it.
		tctx, untrack := r.track(ctx, task)
		r.Rep.Emit(ui.Event{Kind: "start", Task: task, URL: t.URL, Playlist: t.Playlist, Index: t.Index})
		next := make(chan struct{})
		wg.Add(1)
		go func(t Target, turn <-chan struct{}, next chan<- struct{}) {
			defer wg.Done()
			defer untrack()
			r.record(r.item(tctx, task, t, turn, next))
		}(t, turn, next)
		turn = next
	}
}

// track gives a task a context that CancelTask cancels, until untrack.
func (r *Runner) track(ctx context.Context, task int) (tctx context.Context, untrack func()) {
	tctx, cancel := context.WithCancel(ctx)
	r.mu.Lock()
	r.taskCancels[task] = cancel
	r.mu.Unlock()
	return tctx, func() {
		cancel()
		r.mu.Lock()
		delete(r.taskCancels, task)
		r.mu.Unlock()
	}
}

// acquire waits for one of the slots of downloads at once, and says so
// ("waiting") when none is free.
func (r *Runner) acquire(ctx context.Context, task int, u string) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case r.sem <- struct{}{}:
		return true
	default:
	}
	r.Rep.Emit(ui.Event{Kind: "waiting", Task: task, URL: u})
	select {
	case r.sem <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// acquireInTurn is acquire after turn closes; it closes next once this item
// has its slot, or gave up on it.
func (r *Runner) acquireInTurn(ctx context.Context, task int, u string, turn <-chan struct{}, next chan<- struct{}) bool {
	select {
	case <-turn:
	default:
		r.Rep.Emit(ui.Event{Kind: "waiting", Task: task, URL: u})
		select {
		case <-turn:
		case <-ctx.Done():
			go func() { <-turn; close(next) }()
			return false
		}
	}
	defer close(next)
	return r.acquire(ctx, task, u)
}

func (r *Runner) release() { <-r.sem }

func (r *Runner) runURL(ctx context.Context, u string, wg *sync.WaitGroup) {
	task := int(r.seq.Add(1))
	r.Rep.Emit(ui.Event{Kind: "start", Task: task, URL: u})
	if !r.acquire(ctx, task, u) {
		r.Rep.Emit(ui.Event{Kind: "stopped", Task: task, URL: u})
		r.record(Result{URL: u, Stopped: true, Err: ctx.Err()})
		return
	}
	r.Rep.Emit(ui.Event{Kind: "looking", Task: task, URL: u})
	m, err := r.extract(ctx, u)
	r.release()
	if err != nil {
		r.fail(task, u, "", err)
		return
	}
	if !m.IsPlaylist {
		tctx, untrack := r.track(ctx, task)
		defer untrack()
		r.record(r.item(tctx, task, Target{URL: u, Media: m, Playlist: r.O.Playlist, Index: r.O.Index}, nil, nil))
		return
	}
	// A playlist: its own line ends here and each chosen item gets one.
	entries := m.Entries
	var chosen []Target
	for i, e := range entries {
		if r.items != nil && !r.items[i+1] {
			continue
		}
		chosen = append(chosen, Target{URL: e.URL, Playlist: m.Title, Index: i + 1})
	}
	if r.O.MaxItems > 0 && len(chosen) > r.O.MaxItems {
		chosen = chosen[:r.O.MaxItems]
	}
	if len(chosen) == 0 {
		r.fail(task, u, m.Title, fmt.Errorf("the playlist has no items to download (it has %d)", len(entries)))
		return
	}
	r.Rep.Emit(ui.Event{Kind: "playlist", Task: task, URL: u, Title: m.Title, Downloaded: int64(len(chosen)), Total: int64(len(entries))})
	r.runBatch(ctx, chosen, wg)
}

func (r *Runner) extract(ctx context.Context, u string) (*media.Media, error) {
	if r.O.PublicOnly {
		if err := netx.CheckPublic(ctx, u); err != nil {
			return nil, err
		}
	}
	return extract.Extract(ctx, r.X, u)
}

func (r *Runner) fail(task int, u, title string, err error) {
	r.record(r.failItem(task, u, title, err))
}

// item downloads one media item. Playlist results are recorded by the caller.
// An item of a batch waits for turn, and closes next when the one after it
// may take its place in line; both are nil for a link on its own.
func (r *Runner) item(ctx context.Context, task int, t Target, turn <-chan struct{}, next chan<- struct{}) Result {
	ok := false
	if turn != nil {
		ok = r.acquireInTurn(ctx, task, t.URL, turn, next)
	} else {
		ok = r.acquire(ctx, task, t.URL)
	}
	if !ok {
		r.Rep.Emit(ui.Event{Kind: "stopped", Task: task, URL: t.URL})
		return Result{URL: t.URL, Stopped: true, Err: ctx.Err()}
	}
	defer r.release()
	began := time.Now()
	m := t.Media
	if m == nil {
		r.Rep.Emit(ui.Event{Kind: "looking", Task: task, URL: t.URL})
		var err error
		if m, err = r.extract(ctx, t.URL); err != nil {
			return r.failItem(task, t.URL, "", err)
		}
		if m.IsPlaylist {
			return r.failItem(task, t.URL, m.Title, fmt.Errorf("this item is itself a playlist; download it on its own"))
		}
	}
	res, err := r.download(ctx, task, t, m, began)
	if err != nil {
		return r.failItem(task, t.URL, m.Title, err)
	}
	return res
}

func (r *Runner) failItem(task int, u, title string, err error) Result {
	if errors.Is(err, context.Canceled) {
		r.Rep.Emit(ui.Event{Kind: "stopped", Task: task, URL: u, Title: title})
		return Result{URL: u, Title: title, Err: err, Stopped: true}
	}
	r.Rep.Emit(ui.Event{Kind: "error", Task: task, URL: u, Title: title, Error: err.Error()})
	_ = store.AddDownload(store.Download{URL: u, Title: title, Status: "failed", Error: err.Error(), Source: r.O.Source})
	return Result{URL: u, Title: title, Err: err}
}

// Extract looks up a link with this runner's cookies, proxy and limits.
func (r *Runner) Extract(ctx context.Context, u string) (*media.Media, error) {
	return r.extract(ctx, u)
}
