package extract

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"downit/internal/media"
	"downit/internal/netx"
)

var (
	reVimeoID   = regexp.MustCompile(`(?:^|/)(\d{5,})(?:/([0-9a-f]{6,}))?/?$`)
	reVimeoShow = regexp.MustCompile(`^/(?:showcase|album)/(\d+)/?$`)
)

var vimeoSite = Site{
	Name:  "Vimeo",
	Reads: "videos (unlisted links too) and showcases",
	Match: func(u *url.URL) bool {
		h := strings.TrimPrefix(u.Hostname(), "www.")
		if h != "vimeo.com" && h != "player.vimeo.com" {
			return false
		}
		return reVimeoID.MatchString(u.Path) || reVimeoShow.MatchString(u.Path)
	},
	Extract: extractVimeo,
}

// Vimeo hands every visitor a short-lived token for its API; the API then
// gives a signed player config that works for unlisted videos too.
var vimeoJWT struct {
	sync.Mutex
	token string
	until time.Time
}

func vimeoToken(ctx context.Context, x *Context) (string, error) {
	vimeoJWT.Lock()
	defer vimeoJWT.Unlock()
	if vimeoJWT.token != "" && time.Now().Before(vimeoJWT.until) {
		return vimeoJWT.token, nil
	}
	body, _, err := netx.Get(ctx, x.Client, "https://vimeo.com/_next/jwt", map[string]string{"X-Requested-With": "XMLHttpRequest"}, 1<<20)
	if err != nil {
		return "", err
	}
	var r struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &r); err != nil || r.Token == "" {
		return "", fmt.Errorf("Vimeo gave no access token")
	}
	vimeoJWT.token, vimeoJWT.until = r.Token, time.Now().Add(4*time.Minute)
	return r.Token, nil
}

func invalidateVimeoToken(stale string) {
	vimeoJWT.Lock()
	if vimeoJWT.token == stale {
		vimeoJWT.token = ""
		vimeoJWT.until = time.Time{}
	}
	vimeoJWT.Unlock()
}

func vimeoAPI(ctx context.Context, x *Context, path string, v any) error {
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := vimeoToken(ctx, x)
		if err != nil {
			return err
		}
		body, _, err := netx.Get(ctx, x.Client, "https://api.vimeo.com"+path, map[string]string{
			"Authorization": "jwt " + tok,
			"Accept":        "application/vnd.vimeo.*+json;version=3.4.10",
		}, 16<<20)
		if err != nil {
			var se *netx.StatusError
			if attempt == 0 && errors.As(err, &se) && se.Code == 401 {
				invalidateVimeoToken(tok)
				continue
			}
			return err
		}
		return json.Unmarshal(body, v)
	}
	return nil
}

type vimeoVideo struct {
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Duration    float64 `json:"duration"`
	ReleaseTime string  `json:"release_time"`
	ConfigURL   string  `json:"config_url"`
	// The API signs this player URL, so it keeps working even for
	// domain-restricted videos that the bare config endpoint refuses.
	PlayerEmbedURL string `json:"player_embed_url"`
	Link           string `json:"link"`
	URI            string `json:"uri"`
	User        struct {
		Name string `json:"name"`
	} `json:"user"`
	Pictures struct {
		BaseLink string `json:"base_link"`
	} `json:"pictures"`
}

const vimeoFields = "name,description,duration,release_time,config_url,player_embed_url,link,uri,user.name,pictures.base_link"

func extractVimeo(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
	if m := reVimeoShow.FindStringSubmatch(u.Path); m != nil {
		return vimeoShowcase(ctx, x, m[1])
	}
	m := reVimeoID.FindStringSubmatch(u.Path)
	id, hash := m[1], m[2]
	if hash == "" {
		hash = u.Query().Get("h")
	}
	ref := id
	if hash != "" {
		ref += ":" + hash
	}
	var v vimeoVideo
	apiErr := vimeoAPI(ctx, x, "/videos/"+ref+"?fields="+vimeoFields, &v)
	cfgURL := v.ConfigURL
	if apiErr != nil || cfgURL == "" {
		cfgURL = v.PlayerEmbedURL
	}
	if apiErr != nil || cfgURL == "" {
		// The embed player's config works for public videos even when the API won't.
		cfgURL = "https://player.vimeo.com/video/" + id + "/config"
		if hash != "" {
			cfgURL += "?h=" + hash
		}
	}
	var cfg struct {
		Video struct {
			Title    string  `json:"title"`
			Duration float64 `json:"duration"`
			Owner    struct {
				Name string `json:"name"`
			} `json:"owner"`
			Thumbs        map[string]string `json:"thumbs"`
			ThumbnailURL  string            `json:"thumbnail_url"`
			LiveEvent     *struct {
				Status string `json:"status"`
			} `json:"live_event"`
		} `json:"video"`
		Request struct {
			Files struct {
				Progressive []struct {
					URL     string  `json:"url"`
					Quality string  `json:"quality"`
					Width   int     `json:"width"`
					Height  int     `json:"height"`
					FPS     float64 `json:"fps"`
				} `json:"progressive"`
				HLS  vimeoCDNs       `json:"hls"`
				DRM  json.RawMessage `json:"drm"`
				Dash vimeoCDNs       `json:"dash"`
			} `json:"files"`
			TextTracks []struct {
				Lang  string `json:"lang"`
				URL   string `json:"url"`
				Label string `json:"label"`
				Kind  string `json:"kind"`
			} `json:"text_tracks"`
		} `json:"request"`
	}
	body, _, err := netx.Get(ctx, x.Client, cfgURL, map[string]string{"Referer": "https://vimeo.com/"}, 8<<20)
	if err == nil {
		// Player pages embed the config as `window.playerConfig = {...};`
		// instead of serving it as plain JSON; the payload is the same.
		if b := vimeoPlayerConfig(body); b != nil {
			body = b
		}
		if json.Unmarshal(body, &cfg) != nil {
			err = fmt.Errorf("Vimeo refused this video (it may be private or password-protected)")
		}
	}
	if err != nil {
		if apiErr != nil {
			var se *netx.StatusError
			if errors.As(apiErr, &se) && (se.Code == 404 || se.Code == 403) {
				return nil, fmt.Errorf("Vimeo says this video doesn't exist or is private; for unlisted videos use the full link with its code (vimeo.com/123/abc123)")
			}
			return nil, apiErr
		}
		return nil, err
	}
	f := cfg.Request.Files
	if len(f.DRM) > 0 && string(f.DRM) != "null" && len(f.Progressive) == 0 && f.HLS.url() == "" {
		return nil, fmt.Errorf("this Vimeo video is DRM-protected, and DRM-protected media can't be downloaded")
	}
	md := &media.Media{
		ID: id, Site: "Vimeo", Extractor: "vimeo",
		Title:       first(v.Name, cfg.Video.Title),
		Author:      first(v.User.Name, cfg.Video.Owner.Name),
		Description: v.Description,
		Duration:    v.Duration,
		Date:        parseDate(v.ReleaseTime),
		URL:         first(v.Link, u.String()),
		IsLive:      cfg.Video.LiveEvent != nil && cfg.Video.LiveEvent.Status == "started",
	}
	if md.Duration == 0 {
		md.Duration = cfg.Video.Duration
	}
	if v.Pictures.BaseLink != "" {
		md.Thumbnail = v.Pictures.BaseLink
	} else {
		md.Thumbnail = first(cfg.Video.ThumbnailURL, cfg.Video.Thumbs["1280"], cfg.Video.Thumbs["base"], cfg.Video.Thumbs["640"])
	}
	for _, p := range f.Progressive {
		if p.URL == "" {
			continue
		}
		md.Formats = append(md.Formats, media.Format{ID: "http-" + p.Quality, Ext: "mp4", Width: p.Width, Height: p.Height, FPS: p.FPS,
			VCodec: "avc1", ACodec: "mp4a", URL: p.URL, Protocol: "https"})
	}
	if hu := f.HLS.url(); hu != "" {
		fs, live, err := HLSFormats(ctx, x.Client, hu, nil)
		if err == nil && len(md.Formats) == 0 && hlsEncrypted(ctx, x, fs) {
			return nil, fmt.Errorf("Vimeo encrypts this video with DRM for signed-out viewers; sign in by exporting your vimeo.com cookies and passing --cookies FILE (or `downit settings cookies FILE`)")
		}
		if err == nil {
			md.Formats = append(md.Formats, fs...)
			md.IsLive = md.IsLive || live
		} else if len(md.Formats) == 0 {
			return nil, err
		}
	}
	if len(md.Formats) == 0 {
		return nil, ErrNoMedia
	}
	base, _ := url.Parse("https://vimeo.com/")
	for _, t := range cfg.Request.TextTracks {
		if t.URL == "" {
			continue
		}
		md.Subtitles = append(md.Subtitles, media.Subtitle{Lang: t.Lang, Name: t.Label, Ext: "vtt", URL: abs(base, t.URL),
			Auto: strings.Contains(t.Kind, "auto") || strings.Contains(strings.ToLower(t.Label), "auto")})
	}
	return md, nil
}

// vimeoPlayerConfig pulls the JSON config blob out of a player page's
// `window.playerConfig = {...};` assignment. It returns nil when the body is
// not a player page (e.g. a plain /config JSON response).
func vimeoPlayerConfig(body []byte) []byte {
	i := bytes.Index(body, []byte("window.playerConfig"))
	if i < 0 {
		return nil
	}
	j := bytes.IndexByte(body[i:], '{')
	if j < 0 {
		return nil
	}
	var raw json.RawMessage
	if err := json.NewDecoder(bytes.NewReader(body[i+j:])).Decode(&raw); err != nil {
		return nil
	}
	return raw
}

type vimeoCDNs struct {
	DefaultCDN string `json:"default_cdn"`
	CDNs       map[string]struct {
		URL string `json:"url"`
	} `json:"cdns"`
}

func (c vimeoCDNs) url() string {
	if v, ok := c.CDNs[c.DefaultCDN]; ok && v.URL != "" {
		return v.URL
	}
	for _, v := range c.CDNs {
		if v.URL != "" {
			return v.URL
		}
	}
	return ""
}

func vimeoShowcase(ctx context.Context, x *Context, id string) (*media.Media, error) {
	var album struct {
		Name string `json:"name"`
		User struct {
			Name string `json:"name"`
		} `json:"user"`
	}
	if err := vimeoAPI(ctx, x, "/albums/"+id+"?fields=name,user.name", &album); err != nil {
		return nil, err
	}
	m := &media.Media{ID: id, Title: album.Name, Author: album.User.Name, Site: "Vimeo", Extractor: "vimeo", IsPlaylist: true}
	next := "/albums/" + id + "/videos?fields=name,link,duration,uri&per_page=100"
	for page := 0; next != "" && page < 50; page++ {
		var r struct {
			Data   []vimeoVideo `json:"data"`
			Paging struct {
				Next string `json:"next"`
			} `json:"paging"`
		}
		if err := vimeoAPI(ctx, x, next, &r); err != nil {
			return nil, err
		}
		for _, v := range r.Data {
			vid := strings.TrimPrefix(v.URI, "/videos/")
			link := v.Link
			if link == "" {
				link = "https://vimeo.com/" + vid
			}
			m.Entries = append(m.Entries, media.Entry{URL: link, ID: vid, Title: v.Name, Duration: v.Duration})
		}
		next = r.Paging.Next
	}
	return m, nil
}
