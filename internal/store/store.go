// Package store keeps the download library and the subscriptions on disk.
package store

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"downit/internal/config"
)

// Download is one entry in the library.
type Download struct {
	ID      string    `json:"id,omitempty"`
	URL     string    `json:"url"`
	Title   string    `json:"title,omitempty"`
	Site    string    `json:"site,omitempty"`
	Author  string    `json:"author,omitempty"`
	Quality string    `json:"quality,omitempty"`
	Thumb   string    `json:"thumb,omitempty"`
	Path    string    `json:"path,omitempty"`
	Size    int64     `json:"size,omitempty"`
	Seconds float64   `json:"seconds,omitempty"`
	Status  string    `json:"status"` // done | failed
	Error   string    `json:"error,omitempty"`
	Source  string    `json:"source,omitempty"`  // cli | subs | mcp
	Partial bool      `json:"partial,omitempty"` // a section, or sponsors cut out
	Time    time.Time `json:"time"`
}

// Subscription is a channel or playlist whose new items get downloaded.
type Subscription struct {
	URL         string    `json:"url"`
	Title       string    `json:"title,omitempty"`
	Site        string    `json:"site,omitempty"`
	Audio       bool      `json:"audio,omitempty"`
	Added       time.Time `json:"added"`
	LastChecked time.Time `json:"lastChecked,omitempty"`
	Seen        []string  `json:"seen"`
}

var (
	mu       sync.Mutex
	libMu    sync.RWMutex
	libCache struct {
		path    string
		modTime time.Time
		size    int64
		items   []Download
		doneIdx map[string]int
	}
)

func doneKey(site, id, quality string) string {
	return strings.ToLower(site) + "\x00" + id + "\x00" + quality
}

func buildDoneIndex(all []Download) map[string]int {
	idx := make(map[string]int, len(all))
	for i, d := range all {
		if d.Status == "done" && !d.Partial && d.ID != "" {
			idx[doneKey(d.Site, d.ID, d.Quality)] = i
		}
	}
	return idx
}

func updateLibCache(path string, all []Download) {
	fi, err := os.Stat(path)
	if err != nil {
		return
	}
	cp := append([]Download(nil), all...)
	libMu.Lock()
	libCache.path = path
	libCache.modTime = fi.ModTime()
	libCache.size = fi.Size()
	libCache.items = cp
	libCache.doneIdx = buildDoneIndex(cp)
	libMu.Unlock()
}

func loadLibraryCached() ([]Download, map[string]int, error) {
	path := config.File("library.json")
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	libMu.RLock()
	if libCache.path == path && libCache.modTime.Equal(fi.ModTime()) && libCache.size == fi.Size() {
		items := libCache.items
		idx := libCache.doneIdx
		libMu.RUnlock()
		return items, idx, nil
	}
	libMu.RUnlock()

	var all []Download
	if err := read("library.json", &all); err != nil {
		return nil, nil, err
	}
	idx := buildDoneIndex(all)
	libMu.Lock()
	libCache.path = path
	libCache.modTime = fi.ModTime()
	libCache.size = fi.Size()
	libCache.items = all
	libCache.doneIdx = idx
	libMu.Unlock()
	return all, idx, nil
}

// lock serialises writers across processes with an OS file lock.
func lock(name string) (func(), error) {
	mu.Lock()
	release, err := flock(name)
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	return func() {
		release()
		mu.Unlock()
	}, nil
}

func read(name string, v any) error {
	b, err := os.ReadFile(config.File(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// Downloads returns the library, oldest first.
func Downloads() ([]Download, error) {
	all, _, err := loadLibraryCached()
	if err != nil || len(all) == 0 {
		return nil, err
	}
	return append([]Download(nil), all...), nil
}

// AddDownload appends to the library.
func AddDownload(d Download) error {
	unlock, err := lock("library")
	if err != nil {
		return err
	}
	defer unlock()
	var all []Download
	if err := read("library.json", &all); err != nil {
		return err
	}
	if d.Time.IsZero() {
		d.Time = time.Now()
	}
	all = append(all, d)
	path := config.File("library.json")
	if err := config.WriteJSON(path, all); err != nil {
		return err
	}
	updateLibCache(path, all)
	return nil
}

// TouchDownload updates the title, thumb and URL of a done record whose
// file is path, keeping its other fields; a download skipped because the
// file is already there can still teach the list what the file is.
func TouchDownload(path, title, thumb string) error {
	if path == "" {
		return nil
	}
	unlock, err := lock("library")
	if err != nil {
		return err
	}
	defer unlock()
	var all []Download
	if err := read("library.json", &all); err != nil {
		return err
	}
	for i := range all {
		d := &all[i]
		if d.Status == "done" && d.Path == path {
			if title != "" {
				d.Title = title
			}
			if thumb != "" {
				d.Thumb = thumb
			}
			libPath := config.File("library.json")
			if err := config.WriteJSON(libPath, all); err != nil {
				return err
			}
			updateLibCache(libPath, all)
			return nil
		}
	}
	return nil
}

// ClearDownloads removes entries from the list; files stay. With onlyFailed
// it removes just the failures.
func ClearDownloads(onlyFailed bool) (int, error) {
	unlock, err := lock("library")
	if err != nil {
		return 0, err
	}
	defer unlock()
	var all []Download
	if err := read("library.json", &all); err != nil {
		return 0, err
	}
	keep := all[:0]
	for _, d := range all {
		if onlyFailed && d.Status != "failed" {
			keep = append(keep, d)
		}
	}
	n := len(all) - len(keep)
	libPath := config.File("library.json")
	if err := config.WriteJSON(libPath, keep); err != nil {
		return n, err
	}
	updateLibCache(libPath, keep)
	return n, nil
}

// RemoveWhere removes the library entries fn picks; files stay.
func RemoveWhere(fn func(Download) bool) (int, error) {
	unlock, err := lock("library")
	if err != nil {
		return 0, err
	}
	defer unlock()
	var all []Download
	if err := read("library.json", &all); err != nil {
		return 0, err
	}
	keep := all[:0]
	for _, d := range all {
		if !fn(d) {
			keep = append(keep, d)
		}
	}
	n := len(all) - len(keep)
	if n == 0 {
		return 0, nil
	}
	libPath := config.File("library.json")
	if err := config.WriteJSON(libPath, keep); err != nil {
		return n, err
	}
	updateLibCache(libPath, keep)
	return n, nil
}

// FindDone returns a finished download of the same item whose file still exists.
func FindDone(site, id, quality string) *Download {
	if id == "" {
		return nil
	}
	all, idx, err := loadLibraryCached()
	if err != nil || len(all) == 0 {
		return nil
	}
	if i, ok := idx[doneKey(site, id, quality)]; ok && i < len(all) {
		d := all[i]
		if _, err := os.Stat(d.Path); err == nil {
			return &d
		}
	}
	for i := len(all) - 1; i >= 0; i-- {
		d := all[i]
		if d.Status == "done" && !d.Partial && d.ID == id && strings.EqualFold(d.Site, site) && d.Quality == quality {
			if _, err := os.Stat(d.Path); err == nil {
				return &d
			}
		}
	}
	return nil
}

// Subscriptions returns all subscriptions in the order they were added.
func Subscriptions() ([]Subscription, error) {
	var s []Subscription
	err := read("subscriptions.json", &s)
	return s, err
}

// UpdateSubscriptions loads, changes and saves subscriptions under the lock.
func UpdateSubscriptions(fn func([]Subscription) ([]Subscription, error)) error {
	unlock, err := lock("subscriptions")
	if err != nil {
		return err
	}
	defer unlock()
	var s []Subscription
	if err := read("subscriptions.json", &s); err != nil {
		return err
	}
	s, err = fn(s)
	if err != nil {
		return err
	}
	return config.WriteJSON(config.File("subscriptions.json"), s)
}
