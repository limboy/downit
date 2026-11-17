package extract

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"downit/internal/config"
	"downit/internal/media"
)

// UnsupportedError is yt-dlp saying it has no extractor for a link.
type UnsupportedError struct{ Msg string }

func (e *UnsupportedError) Error() string { return e.Msg }

// YtDlpPath finds yt-dlp: Downit's bin folder first, then PATH.
func YtDlpPath() string {
	name := "yt-dlp"
	if os.PathSeparator == '\\' {
		name += ".exe"
	}
	if p := filepath.Join(config.Dir(), "bin", name); fileExists(p) {
		return p
	}
	p, _ := exec.LookPath("yt-dlp")
	return p
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// YtDlpArgs are the flags every yt-dlp call gets: cookies and proxy.
func YtDlpArgs(x *Context) []string {
	args := []string{"--no-warnings", "--ignore-config", "--no-playlist"}
	switch {
	case x.NoCookies:
	case x.CookieFile != "":
		args = append(args, "--cookies", x.CookieFile)
	case x.Browser != "":
		args = append(args, "--cookies-from-browser", x.Browser)
	}
	if x.Proxy != "" {
		args = append(args, "--proxy", x.Proxy)
	}
	return args
}

type ytFormat struct {
	FormatID   string            `json:"format_id"`
	Ext        string            `json:"ext"`
	Width      *int              `json:"width"`
	Height     *int              `json:"height"`
	FPS        *float64          `json:"fps"`
	VCodec     string            `json:"vcodec"`
	ACodec     string            `json:"acodec"`
	TBR        *float64          `json:"tbr"`
	ABR        *float64          `json:"abr"`
	Filesize   *float64          `json:"filesize"`
	FilesizeA  *float64          `json:"filesize_approx"`
	URL        string            `json:"url"`
	Protocol   string            `json:"protocol"`
	Headers    map[string]string `json:"http_headers"`
	Note       string            `json:"format_note"`
	Language   string            `json:"language"`
	Cookies    string            `json:"cookies"`
	HasDRM     any               `json:"has_drm"`
	FragBase   string            `json:"fragment_base_url"`
	Fragments  []any             `json:"fragments"`
	DynamicRng *bool             `json:"is_dash_periods"`
}

type ytSub struct {
	Ext  string `json:"ext"`
	URL  string `json:"url"`
	Name string `json:"name"`
}

type ytInfo struct {
	Type         string              `json:"_type"`
	ID           string              `json:"id"`
	Title        string              `json:"title"`
	Description  string              `json:"description"`
	Uploader     string              `json:"uploader"`
	Channel      string              `json:"channel"`
	Creator      string              `json:"creator"`
	Artist       string              `json:"artist"`
	UploadDate   string              `json:"upload_date"`
	Timestamp    *float64            `json:"timestamp"`
	Duration     *float64            `json:"duration"`
	Thumbnail    string              `json:"thumbnail"`
	WebpageURL   string              `json:"webpage_url"`
	OriginalURL  string              `json:"original_url"`
	URL          string              `json:"url"`
	ExtractorKey string              `json:"extractor_key"`
	IEKey        string              `json:"ie_key"`
	IsLive       *bool               `json:"is_live"`
	LiveStatus   string              `json:"live_status"`
	Formats      []ytFormat          `json:"formats"`
	Subtitles    map[string][]ytSub  `json:"subtitles"`
	AutoCaptions map[string][]ytSub  `json:"automatic_captions"`
	Entries      []ytInfo            `json:"entries"`
	Headers      map[string]string   `json:"http_headers"`
	Extra        map[string]any      `json:"-"`
	Chapters     []map[string]any    `json:"chapters"`
	Requested    []ytFormat          `json:"requested_formats"`
	Thumbnails   []map[string]any    `json:"thumbnails"`
	Uploaders    map[string][]string `json:"-"`
}

var reYTChannel = regexp.MustCompile(`^/(@[^/]+|channel/[^/]+|c/[^/]+|user/[^/]+)/?$`)

// NormalizeURL makes channel links point at their uploads.
func NormalizeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	h := strings.TrimPrefix(u.Hostname(), "www.")
	if (h == "youtube.com" || h == "m.youtube.com") && reYTChannel.MatchString(u.Path) {
		u.Path = strings.TrimSuffix(u.Path, "/") + "/videos"
		return u.String()
	}
	return raw
}

// YtDlp asks yt-dlp what a link offers; playlists come back flat.
func YtDlp(ctx context.Context, x *Context, raw string) (*media.Media, error) {
	raw = NormalizeURL(raw)
	args := append([]string{"-J", "--flat-playlist"}, YtDlpArgs(x)...)
	args = append(args, "--", raw)
	cmd := exec.CommandContext(ctx, YtDlpPath(), args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		msg := lastErrorLine(stderr.String())
		if strings.Contains(msg, "Unsupported URL") {
			return nil, &UnsupportedError{Msg: msg}
		}
		if msg == "" {
			msg = err.Error()
		}
		if i := strings.Index(msg, " Use --cookies"); i > 0 {
			msg = msg[:i] + " Sign in with `downit settings browser chrome` (or firefox, safari…), or pass --cookies FILE."
		}
		return nil, fmt.Errorf("%s", msg)
	}
	var info ytInfo
	if err := json.Unmarshal(stdout.Bytes(), &info); err != nil {
		return nil, fmt.Errorf("reading yt-dlp output: %w", err)
	}
	return convertYt(&info, raw), nil
}

func lastErrorLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if strings.HasPrefix(l, "ERROR:") {
			l = strings.TrimSpace(strings.TrimPrefix(l, "ERROR:"))
			// "[youtube] abc: Sign in to confirm…" → keep the message.
			if i := strings.Index(l, "] "); strings.HasPrefix(l, "[") && i > 0 {
				l = l[i+2:]
			}
			return l
		}
	}
	if len(lines) > 0 {
		return lines[len(lines)-1]
	}
	return ""
}

var prettySites = map[string]string{
	"youtube": "YouTube", "vimeo": "Vimeo", "twitter": "X", "instagram": "Instagram", "facebook": "Facebook",
	"threads": "Threads", "bluesky": "Bluesky", "tiktok": "TikTok", "reddit": "Reddit", "tumblr": "Tumblr",
	"pinterest": "Pinterest", "imgur": "Imgur", "dailymotion": "Dailymotion", "twitch": "Twitch", "kick": "Kick",
	"rumble": "Rumble", "lbry": "Odysee", "peertube": "PeerTube", "vk": "VK", "bilibili": "Bilibili",
	"douyin": "Douyin", "xiaohongshu": "Xiaohongshu", "weibo": "Weibo", "kuaishou": "Kuaishou", "loom": "Loom",
	"ted": "TED", "archiveorg": "Internet Archive", "soundcloud": "SoundCloud", "mixcloud": "Mixcloud",
	"bandcamp": "Bandcamp", "streamable": "Streamable", "generic": "",
}

var siteSuffixes = []string{"tab", "playlist", "user", "channel", "set", "album", "series", "clips", "vod", "live", "shorts", "post", "video", "vods", "collection", "space", "favorites", "fav", "showcase", "embed"}

func prettySite(key string) string {
	k := strings.ToLower(key)
	if s, ok := prettySites[k]; ok {
		return s
	}
	for changed := true; changed; {
		changed = false
		for _, suf := range siteSuffixes {
			if strings.HasSuffix(k, suf) && len(k) > len(suf) {
				k = strings.TrimSuffix(k, suf)
				changed = true
			}
		}
		if s, ok := prettySites[k]; ok {
			return s
		}
	}
	return key
}

func convertYt(in *ytInfo, raw string) *media.Media {
	m := &media.Media{
		ID:          in.ID,
		Title:       in.Title,
		Description: in.Description,
		Thumbnail:   in.Thumbnail,
		URL:         first(in.WebpageURL, in.OriginalURL, raw),
		Site:        prettySite(first(in.ExtractorKey, in.IEKey)),
		Author:      first(in.Channel, in.Uploader, in.Artist, in.Creator),
		Extractor:   "yt-dlp",
		Headers:     in.Headers,
	}
	if m.Site == "" {
		u, _ := url.Parse(m.URL)
		if u != nil {
			m.Site = SiteName(u.Hostname())
		}
	}
	if in.Duration != nil {
		m.Duration = *in.Duration
	}
	if in.UploadDate != "" {
		m.Date, _ = time.Parse("20060102", in.UploadDate)
	} else if in.Timestamp != nil {
		m.Date = time.Unix(int64(*in.Timestamp), 0)
	}
	m.IsLive = (in.IsLive != nil && *in.IsLive) || in.LiveStatus == "is_live"
	if in.Type == "playlist" || in.Type == "multi_video" {
		m.IsPlaylist = true
		for _, e := range in.Entries {
			eu := first(e.URL, e.WebpageURL, e.OriginalURL)
			if eu == "" {
				continue
			}
			if !strings.Contains(eu, "://") && strings.EqualFold(first(e.IEKey, e.ExtractorKey), "Youtube") {
				eu = "https://www.youtube.com/watch?v=" + eu
			}
			en := media.Entry{URL: eu, ID: e.ID, Title: e.Title}
			if e.Duration != nil {
				en.Duration = *e.Duration
			}
			m.Entries = append(m.Entries, en)
		}
		return m
	}
	for _, f := range in.Formats {
		if f.Ext == "mhtml" || (f.VCodec == "none" && f.ACodec == "none") || f.HasDRM == true {
			continue
		}
		mf := media.Format{ID: f.FormatID, Ext: f.Ext, VCodec: f.VCodec, ACodec: f.ACodec, URL: f.URL, Headers: f.Headers, Note: f.Note, Lang: f.Language}
		if mf.VCodec == "" && f.Width == nil && f.Height == nil && media.AudioExts[f.Ext] {
			mf.VCodec = "none"
		}
		if f.Width != nil {
			mf.Width = *f.Width
		}
		if f.Height != nil {
			mf.Height = *f.Height
		}
		if f.FPS != nil {
			mf.FPS = *f.FPS
		}
		if f.TBR != nil {
			mf.TBR = *f.TBR
		}
		if f.ABR != nil {
			mf.ABR = *f.ABR
		}
		if f.Filesize != nil {
			mf.Size = int64(*f.Filesize)
		} else if f.FilesizeA != nil {
			mf.Size = int64(*f.FilesizeA)
		}
		switch f.Protocol {
		case "https", "http":
			mf.Protocol = "https"
		case "m3u8_native", "m3u8":
			mf.Protocol = "m3u8"
		default:
			mf.Protocol = "yt-dlp:" + f.Protocol
		}
		if f.Cookies != "" {
			if mf.Headers == nil {
				mf.Headers = map[string]string{}
			} else {
				h := make(map[string]string, len(mf.Headers)+1)
				for k, v := range mf.Headers {
					h[k] = v
				}
				mf.Headers = h
			}
			mf.Headers["Cookie"] = cookieHeader(f.Cookies)
		}
		m.Formats = append(m.Formats, mf)
	}
	if m.IsLive {
		// Live DASH cannot be recorded natively; keep HLS when there is any.
		var hlsOnly []media.Format
		for _, f := range m.Formats {
			if f.Protocol == "m3u8" {
				hlsOnly = append(hlsOnly, f)
			}
		}
		if len(hlsOnly) > 0 {
			m.Formats = hlsOnly
		}
	}
	addSubs := func(src map[string][]ytSub, auto bool) {
		langs := make([]string, 0, len(src))
		for l := range src {
			langs = append(langs, l)
		}
		sort.Strings(langs)
		for _, lang := range langs {
			if lang == "live_chat" {
				continue
			}
			var pick *ytSub
			for _, pref := range []string{"vtt", "srt", "ttml", "srv3"} {
				for i := range src[lang] {
					if src[lang][i].Ext == pref {
						pick = &src[lang][i]
						break
					}
				}
				if pick != nil {
					break
				}
			}
			if pick == nil || pick.URL == "" {
				continue
			}
			// Auto captions on YouTube include machine translations into every
			// language; keep only the ones whose name says they're original.
			if auto && strings.Contains(pick.URL, "tlang=") {
				continue
			}
			m.Subtitles = append(m.Subtitles, media.Subtitle{Lang: lang, Name: pick.Name, Ext: pick.Ext, URL: pick.URL, Auto: auto})
		}
	}
	addSubs(in.Subtitles, false)
	addSubs(in.AutoCaptions, true)
	return m
}

func cookieHeader(s string) string {
	attrs := map[string]bool{"domain": true, "path": true, "expires": true, "max-age": true, "secure": true, "httponly": true, "samesite": true, "version": true, "comment": true}
	var out []string
	for _, p := range strings.Split(s, ";") {
		p = strings.TrimSpace(p)
		name, _, _ := strings.Cut(p, "=")
		if p == "" || attrs[strings.ToLower(name)] {
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, "; ")
}
