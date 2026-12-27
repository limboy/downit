package app

import (
	"encoding/json"
	"log"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"

	"downit/internal/config"
	"downit/internal/core"
)

// queueFile keeps the downloads that haven't finished, so they are still in
// the list, paused, when Downit opens again.
const queueFile = "queue.json"

// queued is an unfinished download as queueFile stores it.
type queued struct {
	URL      string       `json:"url"`
	Title    string       `json:"title,omitempty"`
	Titled   bool         `json:"titled,omitempty"`
	Site     string       `json:"site,omitempty"`
	Quality  string       `json:"quality,omitempty"`
	Thumb    string       `json:"thumb,omitempty"`
	ThumbRef string       `json:"thumbRef,omitempty"`
	Fraction float64      `json:"fraction"`
	Done     int64        `json:"done,omitempty"`
	Total    int64        `json:"total,omitempty"`
	Added    time.Time    `json:"added"`
	Options  core.Options `json:"options"`
}

// unfinished lists what queueFile should hold, in the order of the list.
// Subscriptions find their own unfinished items again when they are checked,
// and a live stream has moved on by the next launch.
func (a *App) unfinished() []queued {
	out := []queued{}
	for _, it := range a.items {
		if it.job == nil || it.live || (!it.status.active() && it.status != stStopped) {
			continue
		}
		opts := a.optionsFor(it)
		if opts.Source == "subs" {
			continue
		}
		out = append(out, queued{URL: it.url, Title: it.title, Titled: it.titled, Site: it.site, Quality: it.quality,
			Thumb: it.thumbURL, ThumbRef: it.thumbRef, Fraction: it.frac, Done: it.done, Total: it.total, Added: it.when, Options: opts})
	}
	return out
}

// restoreQueue puts the downloads of an earlier run on top of the list.
func (a *App) restoreQueue() {
	b, err := os.ReadFile(config.File(queueFile))
	if err != nil {
		return
	}
	var qs []queued
	if err := json.Unmarshal(b, &qs); err != nil {
		log.Println("queue:", err)
		return
	}
	var items []*item
	for _, q := range qs {
		items = append(items, &item{key: a.newKey(), url: q.URL, title: firstNonEmpty(q.Title, shortLink(q.URL)), titled: q.Titled,
			site: q.Site, quality: q.Quality, thumbURL: q.Thumb, thumbRef: q.ThumbRef, frac: q.Fraction, done: q.Done, total: q.Total,
			when: q.Added, status: stStopped, playlist: q.Options.Playlist, index: q.Options.Index,
			job: &job{url: q.URL, opts: q.Options, cancel: func() {}, discard: make(chan struct{})}})
	}
	a.items = slices.Concat(items, a.items)
}

var queueMu sync.Mutex

// saveQueue writes queueFile now.
func (a *App) saveQueue() {
	qs := a.unfinished()
	queueMu.Lock()
	defer queueMu.Unlock()
	if err := config.WriteJSON(config.File(queueFile), qs); err != nil {
		log.Println("queue:", err)
	}
}

// queueChanged saves the queue shortly, once for a burst of changes.
func (a *App) queueChanged() {
	if a.queueDirty || !mygo.App.IsReady() {
		return
	}
	a.queueDirty = true
	time.AfterFunc(500*time.Millisecond, func() {
		mygo.RunOnMain(func() {
			a.queueDirty = false
			a.saveQueue()
		})
	})
}

// ---- options -----------------------------------------------------------------------

// engineSettings are the settings a download started here runs with. What
// the window shows is what the user chose, so an empty choice means best,
// video or no subtitles, and not "whatever the settings say".
func (a *App) engineSettings() config.Settings {
	s := *a.settings
	s.DownloadAs, s.Quality, s.Subs = "video", "best", ""
	return s
}

// barOptions are the choices made above the list.
func (a *App) barOptions() core.Options {
	return core.Options{
		Audio:     a.audioIdx == 1 && !a.subsOnly,
		SubsOnly:  a.subsOnly,
		Quality:   a.quality,
		SubLangs:  strings.TrimSpace(a.subLangs),
		SubFormat: a.subFormat(),
		SubFiles:  a.subFiles,
		Source:    "app",
	}
}

// optionsFor are the options that download a row's item again.
func (a *App) optionsFor(it *item) core.Options {
	if it.job == nil { // from the library, which doesn't keep them
		opts := a.barOptions()
		if it.status == stDone {
			opts.SubsOnly = false
			opts.Audio = it.quality == "audio" || isAudioPath(it.path)
		}
		return opts
	}
	opts := it.job.opts
	if it.playlist != "" {
		// Its link is the item's own now, not the playlist's.
		opts.Items, opts.Playlist, opts.Index = "", it.playlist, it.index
	}
	return opts
}

// sameDownload finds a row for link with the same choices that is running or
// paused: two at once would write to the same files. A playlist counts as
// running while any of its items does.
func (a *App) sameDownload(link string, opts core.Options) *item {
	opts = whatItGets(opts)
	for _, it := range a.items {
		if it.job == nil || !(it.status.active() || it.status == stStopped) {
			continue
		}
		if it.url == link && reflect.DeepEqual(whatItGets(a.optionsFor(it)), opts) {
			return it
		}
		if it.job.url == link && it.status.active() && reflect.DeepEqual(whatItGets(it.job.opts), opts) {
			return it
		}
	}
	return nil
}

// whatItGets drops the options that make no difference to which files a
// download writes: how to fetch it, and choices that others overrule.
func whatItGets(o core.Options) core.Options {
	o.Headers, o.Thumbnail, o.Force = nil, "", false
	if o.SubsOnly {
		o.Audio, o.Formats, o.To = false, "", ""
	}
	if o.Audio || o.SubsOnly || o.Quality == "best" {
		o.Quality = ""
	}
	if o.SubLangs == "" && !o.SubsOnly {
		o.SubFormat, o.SubFiles = "", false
	}
	return o
}
