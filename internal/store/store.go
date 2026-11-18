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

var mu sync.Mutex

// lock serialises writers across processes with a lock file.
func lock(name string) func() {
	mu.Lock()
	path := config.File(name + ".lock")
	deadline := time.Now().Add(10 * time.Second)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			f.Close()
			break
		}
		if fi, err := os.Stat(path); err == nil && time.Since(fi.ModTime()) > 30*time.Second {
			os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	return func() { os.Remove(path); mu.Unlock() }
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
	var d []Download
	err := read("library.json", &d)
	return d, err
}

// AddDownload appends to the library.
func AddDownload(d Download) error {
	unlock := lock("library")
	defer unlock()
	var all []Download
	if err := read("library.json", &all); err != nil {
		return err
	}
	if d.Time.IsZero() {
		d.Time = time.Now()
	}
	all = append(all, d)
	return config.WriteJSON(config.File("library.json"), all)
}

// TouchDownload updates the title, thumb and URL of a done record whose
// file is path, keeping its other fields; a download skipped because the
// file is already there can still teach the list what the file is.
func TouchDownload(path, title, thumb string) error {
	if path == "" {
		return nil
	}
	unlock := lock("library")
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
			return config.WriteJSON(config.File("library.json"), all)
		}
	}
	return nil
}

// ClearDownloads removes entries from the list; files stay. With onlyFailed
// it removes just the failures.
func ClearDownloads(onlyFailed bool) (int, error) {
	unlock := lock("library")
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
	return n, config.WriteJSON(config.File("library.json"), keep)
}

// RemoveWhere removes the library entries fn picks; files stay.
func RemoveWhere(fn func(Download) bool) (int, error) {
	unlock := lock("library")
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
	return n, config.WriteJSON(config.File("library.json"), keep)
}

// FindDone returns a finished download of the same item whose file still exists.
func FindDone(site, id, quality string) *Download {
	if id == "" {
		return nil
	}
	all, _ := Downloads()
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
	unlock := lock("subscriptions")
	defer unlock()
	var s []Subscription
	if err := read("subscriptions.json", &s); err != nil {
		return err
	}
	s, err := fn(s)
	if err != nil {
		return err
	}
	return config.WriteJSON(config.File("subscriptions.json"), s)
}
