package extract

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"downit/internal/media"
	"downit/internal/netx"
)

var (
	reRedditPost  = regexp.MustCompile(`^/r/[^/]+/comments/([0-9a-z]+)`)
	reRedditShort = regexp.MustCompile(`^/r/[^/]+/s/([0-9A-Za-z]+)`)
)

var redditSite = Site{
	Name:  "Reddit",
	Reads: "posts with video (including separate audio via DASH/HLS)",
	Match: func(u *url.URL) bool {
		h := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(u.Hostname()), "www."), "old."), "m.")
		h = strings.TrimPrefix(h, "np.")
		switch h {
		case "reddit.com":
			return reRedditPost.MatchString(u.Path) || reRedditShort.MatchString(u.Path) || strings.HasPrefix(u.Path, "/comments/")
		case "redd.it", "v.redd.it":
			return len(strings.Trim(u.Path, "/")) > 0
		}
		return false
	},
	Extract: extractReddit,
}

type redditVideo struct {
	FallbackURL string  `json:"fallback_url"`
	HLSURL      string  `json:"hls_url"`
	DashURL     string  `json:"dash_url"`
	Height      int     `json:"height"`
	Width       int     `json:"width"`
	Duration    float64 `json:"duration"`
	HasAudio    *bool   `json:"has_audio"`
}

type redditPost struct {
	ID          string  `json:"id"`
	Title       string  `json:"title"`
	Author      string  `json:"author"`
	Subreddit   string  `json:"subreddit_name_prefixed"`
	SelfText    string  `json:"selftext"`
	Permalink   string  `json:"permalink"`
	URLDest     string  `json:"url_overridden_by_dest"`
	Thumbnail   string  `json:"thumbnail"`
	CreatedUTC  float64 `json:"created_utc"`
	IsVideo     bool    `json:"is_video"`
	SecureMedia *struct {
		RedditVideo *redditVideo `json:"reddit_video"`
	} `json:"secure_media"`
	Media *struct {
		RedditVideo *redditVideo `json:"reddit_video"`
	} `json:"media"`
	Preview *struct {
		Images []struct {
			Source struct {
				URL string `json:"url"`
			} `json:"source"`
		} `json:"images"`
		RedditVideoPreview *redditVideo `json:"reddit_video_preview"`
	} `json:"preview"`
	CrosspostParentList []redditPost `json:"crosspost_parent_list"`
}

func extractReddit(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
	target := u
	h := strings.ToLower(u.Hostname())
	// Resolve short links (redd.it, v.redd.it, /r/.../s/...).
	if h == "redd.it" || h == "v.redd.it" || reRedditShort.MatchString(u.Path) {
		req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
		if err != nil {
			return nil, err
		}
		resp, err := x.Client.Do(req)
		if err != nil {
			return nil, err
		}
		resp.Body.Close()
		if resp.Request != nil && resp.Request.URL != nil {
			target = resp.Request.URL
		}
	}

	jsonURL := redditJSONURL(target)
	headers := map[string]string{
		"Accept": "application/json",
	}
	body, _, err := netx.Get(ctx, x.Client, jsonURL, headers, 8<<20)
	if err != nil {
		var se *netx.StatusError
		if asStatusErr(err, &se) && (se.Code == 403 || se.Code == 429) {
			return nil, fmt.Errorf("Reddit blocked the request (HTTP %d); pass --cookies with your reddit.com cookies", se.Code)
		}
		return nil, err
	}

	p, err := parseRedditPostJSON(body)
	if err != nil {
		return nil, err
	}
	return buildRedditMedia(ctx, x, p, target)
}

func redditJSONURL(u *url.URL) string {
	clean := *u
	clean.RawQuery = ""
	clean.Fragment = ""
	if !strings.HasSuffix(clean.Path, ".json") {
		clean.Path = strings.TrimRight(clean.Path, "/") + ".json"
	}
	q := url.Values{}
	q.Set("raw_json", "1")
	clean.RawQuery = q.Encode()
	return clean.String()
}

func parseRedditPostJSON(body []byte) (*redditPost, error) {
	var listings []struct {
		Data struct {
			Children []struct {
				Data redditPost `json:"data"`
			} `json:"children"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &listings); err != nil || len(listings) == 0 || len(listings[0].Data.Children) == 0 {
		return nil, fmt.Errorf("couldn't read this Reddit post")
	}
	p := listings[0].Data.Children[0].Data
	return &p, nil
}

func redditVideoOf(p *redditPost) *redditVideo {
	if p.SecureMedia != nil && p.SecureMedia.RedditVideo != nil {
		return p.SecureMedia.RedditVideo
	}
	if p.Media != nil && p.Media.RedditVideo != nil {
		return p.Media.RedditVideo
	}
	if p.Preview != nil && p.Preview.RedditVideoPreview != nil {
		return p.Preview.RedditVideoPreview
	}
	for i := range p.CrosspostParentList {
		if rv := redditVideoOf(&p.CrosspostParentList[i]); rv != nil {
			return rv
		}
	}
	return nil
}

func buildRedditMedia(ctx context.Context, x *Context, p *redditPost, pageURL *url.URL) (*media.Media, error) {
	rv := redditVideoOf(p)
	if rv == nil {
		// External video embed (e.g. YouTube, Streamable, Imgur) linked by the post.
		if p.URLDest != "" && !strings.Contains(strings.ToLower(p.URLDest), "reddit.com") && !strings.Contains(strings.ToLower(p.URLDest), "redd.it") {
			if m, err := Extract(ctx, x, p.URLDest); err == nil {
				if m.Title == "" {
					m.Title = p.Title
				}
				return m, nil
			}
		}
		return nil, fmt.Errorf("this Reddit post has no video")
	}

	thumb := ""
	if p.Preview != nil && len(p.Preview.Images) > 0 {
		thumb = html.UnescapeString(p.Preview.Images[0].Source.URL)
	}
	if thumb == "" && strings.HasPrefix(p.Thumbnail, "http") {
		thumb = p.Thumbnail
	}
	postURL := pageURL.String()
	if p.Permalink != "" {
		postURL = "https://www.reddit.com" + p.Permalink
	}

	m := &media.Media{
		ID:          p.ID,
		Title:       p.Title,
		Site:        "Reddit",
		Extractor:   "reddit",
		Author:      first(p.Author, p.Subreddit),
		Description: p.SelfText,
		Thumbnail:   thumb,
		Duration:    rv.Duration,
		URL:         postURL,
	}
	if p.CreatedUTC > 0 {
		m.Date = time.Unix(int64(p.CreatedUTC), 0)
	}

	if rv.DashURL != "" {
		if fs, dur, live, err := DASHExtract(ctx, x.Client, html.UnescapeString(rv.DashURL), nil); err == nil {
			m.Formats = append(m.Formats, fs...)
			if m.Duration == 0 && dur > 0 {
				m.Duration = dur
			}
			m.IsLive = m.IsLive || live
		}
	}
	if len(m.Formats) == 0 && rv.HLSURL != "" {
		if fs, subs, live, err := HLSExtract(ctx, x.Client, html.UnescapeString(rv.HLSURL), nil); err == nil {
			m.Formats = append(m.Formats, fs...)
			m.Subtitles = append(m.Subtitles, subs...)
			m.IsLive = m.IsLive || live
		}
	}
	if len(m.Formats) == 0 && rv.FallbackURL != "" {
		fu := html.UnescapeString(rv.FallbackURL)
		vf := media.Format{
			ID:       "fallback-video",
			Ext:      "mp4",
			Width:    rv.Width,
			Height:   rv.Height,
			VCodec:   "avc1",
			ACodec:   "none",
			URL:      fu,
			Protocol: "https",
		}
		m.Formats = append(m.Formats, vf)
		// Probe standard Reddit audio track beside fallback_url when audio is not disabled.
		if rv.HasAudio == nil || *rv.HasAudio {
			if pu, err := url.Parse(fu); err == nil {
				dir := path.Dir(pu.Path)
				for _, name := range []string{"DASH_AUDIO_128.mp4", "DASH_AUDIO_64.mp4", "DASH_audio.mp4", "audio"} {
					au := *pu
					au.Path = path.Join(dir, name)
					if size, ct, err := probe(ctx, x.Client, au.String(), nil); err == nil && !strings.HasPrefix(ct, "text/") && !strings.HasPrefix(ct, "application/xml") {
						m.Formats = append(m.Formats, media.Format{
							ID:       "fallback-audio",
							Ext:      "m4a",
							VCodec:   "none",
							ACodec:   "mp4a",
							Size:     size,
							URL:      au.String(),
							Protocol: "https",
						})
						break
					}
				}
			}
		}
	}
	if len(m.Formats) == 0 {
		return nil, ErrNoMedia
	}
	return m, nil
}
