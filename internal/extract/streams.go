package extract

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"downit/internal/media"
	"downit/internal/netx"
)

// ---- Kick ---------------------------------------------------------------------------------

var (
	reKickVideo = regexp.MustCompile(`^/(?:[^/]+/videos|video)/([0-9a-f-]{36})`)
	reKickClip  = regexp.MustCompile(`^/[^/]+/clips/(clip_[A-Za-z0-9]+)`)
	reKickChan  = regexp.MustCompile(`^/([A-Za-z0-9_-]{2,40})/?$`)
)

var kickSite = Site{
	Name:  "Kick",
	Reads: "live channels, broadcasts and clips",
	Match: func(u *url.URL) bool {
		if strings.TrimPrefix(u.Hostname(), "www.") != "kick.com" {
			return false
		}
		return reKickVideo.MatchString(u.Path) || reKickClip.MatchString(u.Path) || u.Query().Get("clip") != "" || reKickChan.MatchString(u.Path)
	},
	Extract: func(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
		switch {
		case reKickVideo.MatchString(u.Path):
			id := reKickVideo.FindStringSubmatch(u.Path)[1]
			var v struct {
				Source    string `json:"source"`
				Thumb     string `json:"thumb"`
				CreatedAt string `json:"created_at"`
				Live      struct {
					Title     string  `json:"session_title"`
					StartTime string  `json:"start_time"`
					Duration  float64 `json:"duration"`
					Thumbnail string  `json:"thumbnail"`
					Channel   struct {
						User struct {
							Username string `json:"username"`
						} `json:"user"`
					} `json:"channel"`
				} `json:"livestream"`
			}
			if err := getJSON(ctx, x, "https://kick.com/api/v1/video/"+id, &v); err != nil {
				return nil, err
			}
			if v.Source == "" {
				return nil, fmt.Errorf("this Kick broadcast has no recording")
			}
			fs, subs, _, err := HLSExtract(ctx, x.Client, v.Source, nil)
			if err != nil {
				return nil, err
			}
			return &media.Media{ID: id, Site: "Kick", Extractor: "kick", Title: first(v.Live.Title, "Kick broadcast"), Author: v.Live.Channel.User.Username,
				Date: parseDate(first(v.Live.StartTime, v.CreatedAt)), Duration: v.Live.Duration / 1000, Thumbnail: first(v.Thumb, v.Live.Thumbnail),
				URL: u.String(), Formats: fs, Subtitles: subs}, nil

		case reKickClip.MatchString(u.Path) || u.Query().Get("clip") != "":
			id := u.Query().Get("clip")
			if m := reKickClip.FindStringSubmatch(u.Path); m != nil {
				id = m[1]
			}
			var r struct {
				Clip struct {
					ID        string  `json:"id"`
					Title     string  `json:"title"`
					ClipURL   string  `json:"clip_url"`
					VideoURL  string  `json:"video_url"`
					Thumbnail string  `json:"thumbnail_url"`
					CreatedAt string  `json:"created_at"`
					Duration  float64 `json:"duration"`
					Channel   struct {
						Username string `json:"username"`
					} `json:"channel"`
				} `json:"clip"`
			}
			if err := getJSON(ctx, x, "https://kick.com/api/v2/clips/"+id, &r); err != nil {
				return nil, err
			}
			c := r.Clip
			m := &media.Media{ID: id, Site: "Kick", Extractor: "kick", Title: c.Title, Author: c.Channel.Username, Date: parseDate(c.CreatedAt),
				Duration: c.Duration, Thumbnail: c.Thumbnail, URL: u.String()}
			src := first(c.ClipURL, c.VideoURL)
			if strings.Contains(src, ".m3u8") {
				fs, subs, _, err := HLSExtract(ctx, x.Client, src, nil)
				if err != nil {
					return nil, err
				}
				m.Formats, m.Subtitles = fs, subs
			} else if src != "" {
				m.Formats = []media.Format{{ID: "clip", Ext: "mp4", URL: src, Protocol: "https"}}
			}
			if len(m.Formats) == 0 {
				return nil, ErrNoMedia
			}
			return m, nil
		}
		slug := strings.ToLower(reKickChan.FindStringSubmatch(u.Path)[1])
		var c struct {
			PlaybackURL string `json:"playback_url"`
			User        struct {
				Username string `json:"username"`
			} `json:"user"`
			Live *struct {
				ID        int64  `json:"id"`
				Title     string `json:"session_title"`
				CreatedAt string `json:"created_at"`
				Thumbnail struct {
					URL string `json:"url"`
				} `json:"thumbnail"`
			} `json:"livestream"`
		}
		if err := getJSON(ctx, x, "https://kick.com/api/v2/channels/"+slug, &c); err != nil {
			var se *netx.StatusError
			if asStatusErr(err, &se) && se.Code == 404 {
				return nil, fmt.Errorf("there's no Kick channel %q", slug)
			}
			return nil, err
		}
		if c.Live == nil || c.PlaybackURL == "" {
			return nil, fmt.Errorf("%s isn't live right now", first(c.User.Username, slug))
		}
		fs, _, err := HLSFormats(ctx, x.Client, c.PlaybackURL, nil)
		if err != nil {
			return nil, err
		}
		return &media.Media{ID: strconv.FormatInt(c.Live.ID, 10), Site: "Kick", Extractor: "kick", Title: first(c.Live.Title, slug+" live"),
			Author: c.User.Username, Date: parseDate(c.Live.CreatedAt), Thumbnail: c.Live.Thumbnail.URL, URL: "https://kick.com/" + slug,
			Formats: fs, IsLive: true}, nil
	},
}

// ---- Bilibili ------------------------------------------------------------------------------

var reBiliVideo = regexp.MustCompile(`^/(?:video|s/video)/(BV[0-9A-Za-z]{10}|av\d+)`)

var bilibiliSite = Site{
	Name:  "Bilibili",
	Reads: "videos and multi-part videos (up to 480p signed out)",
	Match: func(u *url.URL) bool {
		h := strings.TrimPrefix(strings.TrimPrefix(u.Hostname(), "www."), "m.")
		return (h == "bilibili.com" && reBiliVideo.MatchString(u.Path)) || h == "b23.tv"
	},
	Extract: extractBilibili,
}

func extractBilibili(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
	// Bilibili's API wants the cookies its homepage sets and a Referer.
	jar, _ := cookiejar.New(nil)
	client := *x.Client
	client.Jar = jar
	home, _ := url.Parse("https://www.bilibili.com/")
	if x.Client.Jar != nil {
		jar.SetCookies(home, x.Client.Jar.Cookies(home))
	}
	if _, _, err := netx.Get(ctx, &client, "https://www.bilibili.com/", nil, 2<<20); err != nil {
		return nil, err
	}
	if u.Hostname() == "b23.tv" { // short link
		req, _ := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		resp.Body.Close()
		u = resp.Request.URL
	}
	m := reBiliVideo.FindStringSubmatch(u.Path)
	if m == nil {
		return nil, ErrNoMedia
	}
	ref := map[string]string{"Referer": "https://www.bilibili.com/"}
	q := "bvid=" + m[1]
	if strings.HasPrefix(m[1], "av") {
		q = "aid=" + strings.TrimPrefix(m[1], "av")
	}
	var view struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			BVID     string  `json:"bvid"`
			Title    string  `json:"title"`
			Desc     string  `json:"desc"`
			Pic      string  `json:"pic"`
			PubDate  int64   `json:"pubdate"`
			Duration float64 `json:"duration"`
			CID      int64   `json:"cid"`
			Owner    struct {
				Name string `json:"name"`
			} `json:"owner"`
			Pages []struct {
				CID      int64   `json:"cid"`
				Page     int     `json:"page"`
				Part     string  `json:"part"`
				Duration float64 `json:"duration"`
			} `json:"pages"`
		} `json:"data"`
	}
	body, _, err := netx.Get(ctx, &client, "https://api.bilibili.com/x/web-interface/view?"+q, ref, 4<<20)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(body, &view); err != nil {
		return nil, fmt.Errorf("Bilibili refused the request")
	}
	if view.Code != 0 {
		return nil, fmt.Errorf("Bilibili: %s", view.Message)
	}
	d := view.Data
	page, _ := strconv.Atoi(u.Query().Get("p"))
	base := &media.Media{ID: d.BVID, Site: "Bilibili", Extractor: "bilibili", Title: d.Title, Author: d.Owner.Name, Description: d.Desc,
		Thumbnail: strings.Replace(d.Pic, "http://", "https://", 1), Duration: d.Duration, URL: "https://www.bilibili.com/video/" + d.BVID}
	if d.PubDate > 0 {
		base.Date = time.Unix(d.PubDate, 0)
	}
	if len(d.Pages) > 1 && page == 0 {
		base.IsPlaylist = true
		for _, p := range d.Pages {
			base.Entries = append(base.Entries, media.Entry{URL: fmt.Sprintf("https://www.bilibili.com/video/%s?p=%d", d.BVID, p.Page), ID: fmt.Sprintf("%s_p%d", d.BVID, p.Page),
				Title: p.Part, Duration: p.Duration})
		}
		return base, nil
	}
	cid := d.CID
	for _, p := range d.Pages {
		if p.Page == page {
			cid = p.CID
			base.ID = fmt.Sprintf("%s_p%d", d.BVID, p.Page)
			base.Title = d.Title + " - " + p.Part
			base.Duration = p.Duration
			base.URL += "?p=" + strconv.Itoa(p.Page)
		}
	}
	var play struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Dash struct {
				Video []biliStream `json:"video"`
				Audio []biliStream `json:"audio"`
				Flac  *struct {
					Audio *biliStream `json:"audio"`
				} `json:"flac"`
			} `json:"dash"`
		} `json:"data"`
	}
	pu := fmt.Sprintf("https://api.bilibili.com/x/player/playurl?bvid=%s&cid=%d&fnval=4048&fnver=0&fourk=1&qn=127", d.BVID, cid)
	pb, _, err := netx.Get(ctx, &client, pu, ref, 8<<20)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(pb, &play); err != nil {
		return nil, fmt.Errorf("Bilibili refused the request")
	}
	if play.Code != 0 {
		return nil, fmt.Errorf("Bilibili: %s", play.Message)
	}
	headers := map[string]string{"Referer": "https://www.bilibili.com/"}
	streams := append(play.Data.Dash.Video, play.Data.Dash.Audio...)
	if play.Data.Dash.Flac != nil && play.Data.Dash.Flac.Audio != nil {
		streams = append(streams, *play.Data.Dash.Flac.Audio)
	}
	for _, s := range streams {
		su := first(s.BaseURL, s.BaseURL2)
		if su == "" {
			continue
		}
		f := media.Format{ID: strconv.Itoa(s.ID), URL: su, Protocol: "https", Headers: headers, TBR: float64(s.Bandwidth) / 1000, Width: s.Width, Height: s.Height}
		if strings.HasPrefix(s.MimeType, "audio") {
			f.VCodec, f.ACodec, f.Ext, f.ABR = "none", s.Codecs, "m4a", f.TBR
		} else {
			f.VCodec, f.ACodec, f.Ext = s.Codecs, "none", "mp4"
			f.FPS, _ = strconv.ParseFloat(s.FrameRate, 64)
			f.ID += "-" + strings.SplitN(s.Codecs, ".", 2)[0]
		}
		base.Formats = append(base.Formats, f)
	}
	if len(base.Formats) == 0 {
		return nil, ErrNoMedia
	}
	// Best-effort subtitle lookup (works signed-in, or on videos with public CC).
	subURL := fmt.Sprintf("https://api.bilibili.com/x/player/wbi/v2?bvid=%s&cid=%d", d.BVID, cid)
	if sb, _, serr := netx.Get(ctx, &client, subURL, ref, 2<<20); serr == nil {
		var pv2 struct {
			Code int `json:"code"`
			Data struct {
				Subtitle struct {
					Subtitles []struct {
						Lan         string `json:"lan"`
						LanDoc      string `json:"lan_doc"`
						SubtitleURL string `json:"subtitle_url"`
					} `json:"subtitles"`
				} `json:"subtitle"`
			} `json:"data"`
		}
		if json.Unmarshal(sb, &pv2) == nil && pv2.Code == 0 {
			for _, sub := range pv2.Data.Subtitle.Subtitles {
				su := sub.SubtitleURL
				if su == "" {
					continue
				}
				if strings.HasPrefix(su, "//") {
					su = "https:" + su
				}
				base.Subtitles = append(base.Subtitles, media.Subtitle{
					Lang: sub.Lan,
					Name: sub.LanDoc,
					Ext:  "bcc",
					URL:  su,
					Auto: strings.HasPrefix(strings.ToLower(sub.Lan), "ai-"),
				})
			}
		}
	}
	return base, nil
}

type biliStream struct {
	ID        int    `json:"id"`
	BaseURL   string `json:"baseUrl"`
	BaseURL2  string `json:"base_url"`
	Bandwidth int64  `json:"bandwidth"`
	MimeType  string `json:"mimeType"`
	Codecs    string `json:"codecs"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	FrameRate string `json:"frameRate"`
}
