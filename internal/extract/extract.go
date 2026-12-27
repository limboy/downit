// Package extract turns a link into media: title, formats, subtitles, items.
package extract

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"

	"downit/internal/media"
)

// Context carries what extractors need.
type Context struct {
	Client     *http.Client
	CookieFile string // Netscape cookie file
	NoCookies  bool
	Proxy      string
	Headers    map[string]string
	MaxItems   int // optional cap on playlist/channel entries to fetch (0 = all)
}

// Site is a built-in extractor.
type Site struct {
	Name    string
	Reads   string
	Loose   bool // Match may pick up other sites' links; fall back to the generic reader
	Match   func(u *url.URL) bool
	Extract func(ctx context.Context, x *Context, u *url.URL) (*media.Media, error)
}

// Sites are the extractors written into Downit itself.
var Sites []Site

func init() {
	Sites = []Site{youtubeSite, vimeoSite, xSite, tiktokSite, threadsSite, redditSite, twitchSite, kickSite, soundcloudSite, dailymotionSite, streamableSite, odyseeSite, bandcampSite, bilibiliSite, archiveSite, blueskySite, peertubeSite}
}

// ErrNoMedia means nothing downloadable was found.
var ErrNoMedia = errors.New("no video or audio found at this link")

// Extract finds media at a link.
func Extract(ctx context.Context, x *Context, raw string) (*media.Media, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("%q is not a web link", raw)
	}
	var firstErr error
	for _, s := range Sites {
		if !s.Match(u) {
			continue
		}
		m, err := s.Extract(ctx, x, u)
		if err == nil {
			return finish(m, u), nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !strings.HasPrefix(err.Error(), s.Name) {
			err = fmt.Errorf("%s: %w", s.Name, err)
		}
		if !s.Loose {
			return nil, err // the site's own extractor knows best
		}
		firstErr = err
	}
	if ext := strings.ToLower(strings.TrimPrefix(path.Ext(u.Path), ".")); media.MediaExts[ext] {
		m, err := Direct(ctx, x, u, "")
		if err == nil {
			return finish(m, u), nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	m, err := Generic(ctx, x, u)
	if err != nil {
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, err
	}
	return finish(m, u), nil
}

func finish(m *media.Media, u *url.URL) *media.Media {
	if m.URL == "" {
		m.URL = u.String()
	}
	if m.Site == "" {
		m.Site = SiteName(u.Hostname())
	}
	if m.Title == "" {
		m.Title = m.Site + " " + m.ID
		if m.ID == "" {
			m.Title = strings.TrimSuffix(path.Base(u.Path), path.Ext(u.Path))
		}
	}
	for i := range m.Formats {
		f := &m.Formats[i]
		if f.Headers == nil && m.Headers != nil {
			f.Headers = m.Headers
		}
		if f.ID == "" {
			f.ID = fmt.Sprint(i)
		}
	}
	return m
}

// SiteName makes a readable name from a host: www.example.co.uk → Example.
func SiteName(host string) string {
	if net.ParseIP(host) != nil || !strings.Contains(host, ".") {
		return host
	}
	host = strings.TrimPrefix(strings.ToLower(host), "www.")
	host = strings.TrimPrefix(host, "m.")
	parts := strings.Split(host, ".")
	name := parts[0]
	if len(parts) >= 2 {
		name = parts[len(parts)-2]
		if len(parts) >= 3 && (name == "co" || name == "com" || name == "org" || name == "net") {
			name = parts[len(parts)-3]
		}
	}
	if name == "" {
		return host
	}
	if pretty, ok := knownNames[name]; ok {
		return pretty
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

var knownNames = map[string]string{"ted": "TED", "vk": "VK", "vkvideo": "VK", "youtube": "YouTube", "tiktok": "TikTok", "soundcloud": "SoundCloud",
	"twitter": "X", "x": "X", "bilibili": "Bilibili", "peertube": "PeerTube", "archive": "Internet Archive", "dailymotion": "Dailymotion",
	"facebook": "Facebook", "instagram": "Instagram", "threads": "Threads", "redd": "Reddit", "reddit": "Reddit", "imgur": "Imgur", "loom": "Loom", "tumblr": "Tumblr"}
