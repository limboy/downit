// Package sponsor reads SponsorBlock segments for YouTube videos.
package sponsor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"downit/internal/netx"
)

// All SponsorBlock categories that cover a span of time.
var All = []string{"sponsor", "selfpromo", "interaction", "intro", "outro", "preview", "music_offtopic", "filler"}

// Default leaves out filler, which is often the video itself.
var Default = []string{"sponsor", "selfpromo", "interaction", "intro", "outro", "preview", "music_offtopic"}

// Titles name categories for chapters.
var Titles = map[string]string{
	"sponsor": "Sponsor", "selfpromo": "Self-promotion", "interaction": "Subscribe reminder",
	"intro": "Intro", "outro": "Outro", "preview": "Preview", "music_offtopic": "Non-music", "filler": "Filler",
}

// Categories parses "default", "all" or a comma list.
func Categories(s string) ([]string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "default":
		return Default, nil
	case "all":
		return All, nil
	}
	var out []string
	for _, c := range strings.Split(s, ",") {
		c = strings.ToLower(strings.TrimSpace(c))
		if _, ok := Titles[c]; !ok {
			return nil, fmt.Errorf("SponsorBlock category %q: use default, all, or some of %s", c, strings.Join(All, ", "))
		}
		out = append(out, c)
	}
	return out, nil
}

// Segment is a span to cut or mark.
type Segment struct {
	Start, End float64
	Category   string
}

// Fetch asks SponsorBlock for a video's segments.
func Fetch(ctx context.Context, c *http.Client, videoID string, cats []string) ([]Segment, error) {
	cj, _ := json.Marshal(cats)
	u := "https://sponsor.ajay.app/api/skipSegments?videoID=" + url.QueryEscape(videoID) + "&categories=" + url.QueryEscape(string(cj))
	body, resp, err := netx.Get(ctx, c, u, nil, 1<<20)
	if err != nil {
		if resp != nil && resp.StatusCode == 404 {
			return nil, nil // no segments for this video
		}
		return nil, err
	}
	var raw []struct {
		Segment    [2]float64 `json:"segment"`
		Category   string     `json:"category"`
		ActionType string     `json:"actionType"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	var out []Segment
	for _, r := range raw {
		if r.ActionType != "" && r.ActionType != "skip" {
			continue
		}
		if r.Segment[1] > r.Segment[0] {
			out = append(out, Segment{r.Segment[0], r.Segment[1], r.Category})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out, nil
}

// Merge joins overlapping segments.
func Merge(segs []Segment) []Segment {
	var out []Segment
	for _, s := range segs {
		if n := len(out); n > 0 && s.Start <= out[n-1].End {
			if s.End > out[n-1].End {
				out[n-1].End = s.End
			}
			continue
		}
		out = append(out, s)
	}
	return out
}

// Keep returns the spans between segments; the last ends at -1 (the end).
func Keep(segs []Segment, duration float64) [][2]float64 {
	var keep [][2]float64
	pos := 0.0
	for _, s := range Merge(segs) {
		if s.Start-pos > 0.05 {
			keep = append(keep, [2]float64{pos, s.Start})
		}
		pos = s.End
	}
	if duration <= 0 || duration-pos > 0.05 {
		keep = append(keep, [2]float64{pos, -1})
	}
	return keep
}
