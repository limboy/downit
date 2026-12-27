package core

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"downit/internal/extract"
	"downit/internal/media"
	"downit/internal/netx"
	"downit/internal/store"
)

// Subscribe follows a channel or playlist. What it has now counts as seen,
// unless all is set, in which case the next check downloads everything.
func (r *Runner) Subscribe(ctx context.Context, u string, audio, all bool) (store.Subscription, int, error) {
	u = extract.NormalizeURL(u)
	m, err := r.extract(ctx, u)
	if err != nil {
		return store.Subscription{}, 0, err
	}
	if !m.IsPlaylist {
		return store.Subscription{}, 0, fmt.Errorf("that's a single video; subscribe to a channel or playlist")
	}
	sub := store.Subscription{URL: u, Title: m.Title, Site: m.Site, Audio: audio, Added: time.Now(), Seen: []string{}}
	if !all {
		for _, e := range m.Entries {
			sub.Seen = append(sub.Seen, entryKey(e))
		}
	}
	err = store.UpdateSubscriptions(func(s []store.Subscription) ([]store.Subscription, error) {
		for _, x := range s {
			if x.URL == u {
				return nil, fmt.Errorf("already subscribed to %s", firstNonEmpty(x.Title, u))
			}
		}
		return append(s, sub), nil
	})
	return sub, len(m.Entries), err
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func entryKey(e media.Entry) string {
	if e.ID != "" {
		return e.ID
	}
	return e.URL
}

// Unsubscribe removes a subscription by its number (1-based) or link.
func Unsubscribe(key string) (store.Subscription, error) {
	var removed store.Subscription
	err := store.UpdateSubscriptions(func(s []store.Subscription) ([]store.Subscription, error) {
		idx := -1
		if n, err := strconv.Atoi(key); err == nil {
			if n < 1 || n > len(s) {
				return nil, &UsageError{fmt.Sprintf("there is no subscription %d (there are %d)", n, len(s))}
			}
			idx = n - 1
		} else {
			norm := extract.NormalizeURL(key)
			for i, x := range s {
				if x.URL == key || x.URL == norm {
					idx = i
				}
			}
			if idx < 0 {
				return nil, &UsageError{fmt.Sprintf("not subscribed to %s", key)}
			}
		}
		removed = s[idx]
		return append(s[:idx], s[idx+1:]...), nil
	})
	return removed, err
}

// CheckResult is what one subscription check found.
type CheckResult struct {
	Sub     store.Subscription
	New     int
	Results []Result
	Err     error
}

// maxNewPerCheck stops a channel that reshuffles its list from flooding the disk.
const maxNewPerCheck = 30

var reYTID = regexp.MustCompile(`[?&]v=([\w-]{11})`)

// CheckSubscription downloads what's new in one subscription and marks it seen.
func (r *Runner) CheckSubscription(ctx context.Context, sub store.Subscription) CheckResult {
	cr := CheckResult{Sub: sub}
	if r.O.PublicOnly {
		if err := netx.CheckPublic(ctx, sub.URL); err != nil {
			cr.Err = err
			return cr
		}
	}
	ex := *r.X
	if len(sub.Seen) > 0 && (ex.MaxItems == 0 || ex.MaxItems > 200) {
		// Subscriptions with existing history don't need to paginate thousands of old videos.
		ex.MaxItems = 200
	}
	m, err := extract.Extract(ctx, &ex, sub.URL)
	if err != nil {
		cr.Err = err
		return cr
	}
	seen := map[string]bool{}
	for _, k := range sub.Seen {
		seen[k] = true
	}
	var targets []Target
	keys := map[string]string{} // url → key
	for i, e := range m.Entries {
		k := entryKey(e)
		if seen[k] || (e.ID == "" && seen[e.URL]) {
			continue
		}
		if id := reYTID.FindStringSubmatch(e.URL); id != nil && seen[id[1]] {
			continue
		}
		targets = append(targets, Target{URL: e.URL, Playlist: firstNonEmpty(sub.Title, m.Title), Index: i + 1})
		keys[e.URL] = k
	}
	if len(targets) > maxNewPerCheck {
		targets = targets[:maxNewPerCheck]
	}
	cr.New = len(targets)
	if len(targets) > 0 {
		cr.Results = r.RunTargets(ctx, targets)
	}
	done := map[string]bool{}
	for _, res := range cr.Results {
		if res.Err == nil && !res.Stopped {
			done[keys[res.URL]] = true
		}
	}
	err = store.UpdateSubscriptions(func(s []store.Subscription) ([]store.Subscription, error) {
		for i := range s {
			if s[i].URL != sub.URL {
				continue
			}
			for k := range done {
				if k != "" {
					s[i].Seen = append(s[i].Seen, k)
				}
			}
			if ctx.Err() == nil {
				s[i].LastChecked = time.Now()
			}
			if s[i].Title == "" {
				s[i].Title = m.Title
			}
		}
		return s, nil
	})
	if err != nil && cr.Err == nil {
		cr.Err = err
	}
	return cr
}

// SubLabel is a short description of a subscription.
func SubLabel(s store.Subscription) string {
	parts := []string{firstNonEmpty(s.Title, s.URL)}
	if s.Site != "" {
		parts = append(parts, s.Site)
	}
	if s.Audio {
		parts = append(parts, "audio")
	}
	return strings.Join(parts, " · ")
}
