package extract

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"downit/internal/dash"
	"downit/internal/media"
	"downit/internal/netx"
)

var (
	reThreadsPost = regexp.MustCompile(`^/(?:@[^/]+/post|t)/([A-Za-z0-9_-]+)`)
	reJSONScript  = regexp.MustCompile(`(?is)<script[^>]+type=["']application/json["'][^>]*>(.*?)</script>`)
)

var threadsSite = Site{
	Name:  "Threads",
	Reads: "posts with video (including multi-video carousels and DASH streams)",
	Match: func(u *url.URL) bool {
		h := strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(u.Hostname()), "www."), "m.")
		return (h == "threads.com" || h == "threads.net") && reThreadsPost.MatchString(u.Path)
	},
	Extract: extractThreads,
}

type threadsVideoVer struct {
	Type   int    `json:"type"`
	URL    string `json:"url"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type threadsMediaItem struct {
	ID                string            `json:"id"`
	PK                string            `json:"pk"`
	Code              string            `json:"code"`
	TakenAt           int64             `json:"taken_at"`
	OriginalWidth     int               `json:"original_width"`
	OriginalHeight    int               `json:"original_height"`
	HasAudio          *bool             `json:"has_audio"`
	VideoDashManifest string            `json:"video_dash_manifest"`
	VideoVersions     []threadsVideoVer `json:"video_versions"`
	ImageVersions2    struct {
		Candidates []struct {
			URL    string `json:"url"`
			Width  int    `json:"width"`
			Height int    `json:"height"`
		} `json:"candidates"`
	} `json:"image_versions2"`
}

type threadsPost struct {
	threadsMediaItem
	Caption *struct {
		Text string `json:"text"`
	} `json:"caption"`
	User *struct {
		Username string `json:"username"`
		FullName string `json:"full_name"`
	} `json:"user"`
	CarouselMedia   []threadsMediaItem `json:"carousel_media"`
	TextPostAppInfo *struct {
		ShareInfo *struct {
			QuotedPost   *threadsPost `json:"quoted_post"`
			RepostedPost *threadsPost `json:"reposted_post"`
		} `json:"share_info"`
	} `json:"text_post_app_info"`
}

func extractThreads(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
	m := reThreadsPost.FindStringSubmatch(u.Path)
	if m == nil {
		return nil, ErrNoMedia
	}
	code := m[1]

	// Threads SSR returns the full post JSON in <script type="application/json">
	// when requested with standard browser navigation headers.
	headers := map[string]string{
		"Accept":                    "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
		"Accept-Language":           "en-US,en;q=0.9",
		"Sec-Fetch-Dest":            "document",
		"Sec-Fetch-Mode":            "navigate",
		"Sec-Fetch-Site":            "none",
		"Sec-Fetch-User":            "?1",
		"Upgrade-Insecure-Requests": "1",
	}
	for k, v := range x.Headers {
		headers[k] = v
	}

	pageURL := "https://www.threads.com" + u.EscapedPath()
	body, _, err := netx.Get(ctx, x.Client, pageURL, headers, 16<<20)
	if err != nil {
		return nil, err
	}
	post, err := parseThreadsHTML(body, code)
	if err != nil {
		return nil, err
	}
	return buildThreadsMedia(post, pageURL, u.Query().Get("video"))
}

func parseThreadsHTML(body []byte, code string) (*threadsPost, error) {
	htmlStr := string(body)
	for _, sm := range reJSONScript.FindAllStringSubmatch(htmlStr, -1) {
		raw := sm[1]
		if !strings.Contains(raw, code) {
			continue
		}
		var doc any
		if json.Unmarshal([]byte(raw), &doc) != nil {
			continue
		}
		if obj := findThreadsPostMap(doc, code); obj != nil {
			b, err := json.Marshal(obj)
			if err != nil {
				continue
			}
			var p threadsPost
			if json.Unmarshal(b, &p) == nil && p.Code == code {
				return &p, nil
			}
		}
	}
	return nil, fmt.Errorf("couldn't find post %s on Threads (it may be private or require cookies)", code)
}

func findThreadsPostMap(v any, code string) map[string]any {
	switch t := v.(type) {
	case map[string]any:
		if c, ok := t["code"].(string); ok && c == code {
			// Verify it's a full post payload (has video_versions, carousel_media, caption, or user).
			if _, hasU := t["user"]; hasU {
				return t
			}
			if _, hasV := t["video_versions"]; hasV {
				return t
			}
			if _, hasC := t["carousel_media"]; hasC {
				return t
			}
		}
		for _, child := range t {
			if found := findThreadsPostMap(child, code); found != nil {
				return found
			}
		}
	case []any:
		for _, child := range t {
			if found := findThreadsPostMap(child, code); found != nil {
				return found
			}
		}
	}
	return nil
}

func buildThreadsMedia(p *threadsPost, pageURL, pickIdx string) (*media.Media, error) {
	src := p
	if !threadsHasVideo(src) && p.TextPostAppInfo != nil && p.TextPostAppInfo.ShareInfo != nil {
		if qp := p.TextPostAppInfo.ShareInfo.QuotedPost; qp != nil && threadsHasVideo(qp) {
			src = qp
		} else if rp := p.TextPostAppInfo.ShareInfo.RepostedPost; rp != nil && threadsHasVideo(rp) {
			src = rp
		}
	}

	var items []threadsMediaItem
	if len(src.VideoVersions) > 0 || src.VideoDashManifest != "" {
		items = append(items, src.threadsMediaItem)
	}
	for _, cm := range src.CarouselMedia {
		if len(cm.VideoVersions) > 0 || cm.VideoDashManifest != "" {
			items = append(items, cm)
		}
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("this Threads post has no video")
	}

	caption := ""
	if p.Caption != nil {
		caption = p.Caption.Text
	}
	if caption == "" && src.Caption != nil {
		caption = src.Caption.Text
	}
	user, fullName := "", ""
	if p.User != nil {
		user, fullName = p.User.Username, p.User.FullName
	}
	author := first(fullName, user)
	fallbackTitle := "Threads video"
	if user != "" {
		fallbackTitle = "Video by @" + user
	}
	title := titleFromText(caption, fallbackTitle)

	// Multi-video carousel: expose as playlist unless a specific ?video=N was chosen.
	if len(items) > 1 && pickIdx == "" {
		pl := &media.Media{
			ID:          p.Code,
			Site:        "Threads",
			Extractor:   "threads",
			Title:       title,
			Author:      author,
			Description: caption,
			Thumbnail:   threadsThumb(items[0]),
			URL:         pageURL,
			IsPlaylist:  true,
		}
		if p.TakenAt > 0 {
			pl.Date = time.Unix(p.TakenAt, 0)
		}
		for i := range items {
			pl.Entries = append(pl.Entries, media.Entry{
				URL:   fmt.Sprintf("%s?video=%d", pageURL, i+1),
				ID:    fmt.Sprintf("%s_%d", p.Code, i+1),
				Title: fmt.Sprintf("%s (%d/%d)", title, i+1, len(items)),
			})
		}
		return pl, nil
	}

	idx := 0
	if pickIdx != "" {
		if n, err := strconv.Atoi(pickIdx); err == nil && n >= 1 && n <= len(items) {
			idx = n - 1
		}
	}
	item := items[idx]
	id := p.Code
	if len(items) > 1 {
		id = fmt.Sprintf("%s_%d", p.Code, idx+1)
		title = fmt.Sprintf("%s (%d/%d)", title, idx+1, len(items))
	}

	m := &media.Media{
		ID:          id,
		Site:        "Threads",
		Extractor:   "threads",
		Title:       title,
		Author:      author,
		Description: caption,
		Thumbnail:   threadsThumb(item),
		URL:         pageURL,
	}
	if p.TakenAt > 0 {
		m.Date = time.Unix(p.TakenAt, 0)
	}

	seenURL := map[string]bool{}
	if item.VideoDashManifest != "" {
		if fs, dur, live, err := dash.Parse(pageURL, []byte(item.VideoDashManifest), nil); err == nil {
			for _, f := range fs {
				if f.URL != "" && seenURL[f.URL] {
					continue
				}
				seenURL[f.URL] = true
				m.Formats = append(m.Formats, f)
			}
			if dur > 0 {
				m.Duration = dur
			}
			m.IsLive = live
		}
	}

	for i, vv := range item.VideoVersions {
		if vv.URL == "" || seenURL[vv.URL] {
			continue
		}
		seenURL[vv.URL] = true
		w, h := vv.Width, vv.Height
		if w == 0 {
			w = item.OriginalWidth
		}
		if h == 0 {
			h = item.OriginalHeight
		}
		ac := "mp4a"
		if item.HasAudio != nil && !*item.HasAudio {
			ac = "none"
		}
		fid := fmt.Sprintf("http-%d", vv.Type)
		if vv.Type == 0 {
			fid = fmt.Sprintf("http-%d", i)
		}
		m.Formats = append(m.Formats, media.Format{
			ID:       fid,
			Ext:      "mp4",
			Width:    w,
			Height:   h,
			VCodec:   "avc1",
			ACodec:   ac,
			URL:      vv.URL,
			Protocol: "https",
		})
	}
	if len(m.Formats) == 0 {
		return nil, ErrNoMedia
	}
	return m, nil
}

func threadsHasVideo(p *threadsPost) bool {
	if len(p.VideoVersions) > 0 || p.VideoDashManifest != "" {
		return true
	}
	for _, cm := range p.CarouselMedia {
		if len(cm.VideoVersions) > 0 || cm.VideoDashManifest != "" {
			return true
		}
	}
	return false
}

func threadsThumb(it threadsMediaItem) string {
	cands := append([]struct {
		URL    string `json:"url"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
	}(nil), it.ImageVersions2.Candidates...)
	if len(cands) == 0 {
		return ""
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].Width*cands[i].Height < cands[j].Width*cands[j].Height })
	return cands[len(cands)-1].URL
}
