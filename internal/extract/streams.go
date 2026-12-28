package extract

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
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

var (
	reBiliVideo   = regexp.MustCompile(`^/(?:video|s/video)/(BV[0-9A-Za-z]{10}|av\d+)`)
	reBiliBangumi = regexp.MustCompile(`^/bangumi/play/(ep|ss)(\d+)`)
	biliAPIBase   = "https://api.bilibili.com"
)

var bilibiliSite = Site{
	Name:  "Bilibili",
	Reads: "videos, multi-part videos and bangumi episodes",
	Match: func(u *url.URL) bool {
		h := strings.TrimPrefix(strings.TrimPrefix(u.Hostname(), "www."), "m.")
		return (h == "bilibili.com" && (reBiliVideo.MatchString(u.Path) || reBiliBangumi.MatchString(u.Path))) || h == "b23.tv"
	},
	Extract: extractBilibili,
}

func extractBilibili(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
	// Bilibili's API wants the cookies its homepage sets and a Referer.
	jar, _ := cookiejar.New(nil)
	client := *x.Client
	client.Jar = jar
	home, _ := url.Parse("https://www.bilibili.com/")
	hasUserCookies := biliCopyCookies(jar, x.Client.Jar, home)
	biliApplyCachedBuvid(jar, home)
	if !hasUserCookies && !biliHasBuvid(jar, home) {
		if _, _, err := netx.Get(ctx, &client, "https://www.bilibili.com/", nil, 2<<20); err != nil {
			var se *netx.StatusError
			if asStatusErr(err, &se) && se.Code == 412 {
				cleanJar, _ := cookiejar.New(nil)
				client.Jar = cleanJar
				_, _, err = netx.Get(ctx, &client, "https://www.bilibili.com/", nil, 2<<20)
			}
			if err != nil {
				return nil, err
			}
		}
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
	ref := map[string]string{
		"Referer": "https://www.bilibili.com/",
		"Origin":  "https://www.bilibili.com",
	}
	biliEnsureBuvid(ctx, &client, home, ref)
	if bm := reBiliBangumi.FindStringSubmatch(u.Path); bm != nil {
		return extractBilibiliBangumi(ctx, &client, ref, bm[1], bm[2])
	}
	m := reBiliVideo.FindStringSubmatch(u.Path)
	if m == nil {
		return nil, ErrNoMedia
	}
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
	body, _, err := netx.Get(ctx, &client, biliAPIBase+"/x/web-interface/view?"+q, ref, 4<<20)
	if err != nil {
		var se *netx.StatusError
		if asStatusErr(err, &se) && se.Code == 412 {
			cleanJar, _ := cookiejar.New(nil)
			client.Jar = cleanJar
			_, _, _ = netx.Get(ctx, &client, "https://www.bilibili.com/", nil, 2<<20)
			biliEnsureBuvid(ctx, &client, home, ref)
			body, _, err = netx.Get(ctx, &client, biliAPIBase+"/x/web-interface/view?"+q, ref, 4<<20)
		}
	}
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
	var play biliPlayResp
	mixinKey := biliWBIKey(ctx, &client, ref)
	playParams := map[string]string{
		"bvid":  d.BVID,
		"cid":   strconv.FormatInt(cid, 10),
		"fnval": "4048",
		"fnver": "0",
		"fourk": "1",
		"qn":    "127",
	}
	pu := biliAPIBase + "/x/player/playurl?" + biliEncodeParams(playParams)
	if mixinKey != "" {
		pu = biliAPIBase + "/x/player/wbi/playurl?" + biliSignWBI(playParams, mixinKey)
	}
	pb, _, err := netx.Get(ctx, &client, pu, ref, 8<<20)
	if err != nil {
		// If browser/WAF cookies caused HTTP 412, retry with a clean cookie jar.
		var se *netx.StatusError
		if asStatusErr(err, &se) && se.Code == 412 {
			cleanJar, _ := cookiejar.New(nil)
			cleanClient := *x.Client
			cleanClient.Jar = cleanJar
			biliInvalidateCache()
			_, _, _ = netx.Get(ctx, &cleanClient, "https://www.bilibili.com/", nil, 2<<20)
			biliEnsureBuvid(ctx, &cleanClient, home, ref)
			mk := biliWBIKey(ctx, &cleanClient, ref)
			if mk != "" {
				pu = biliAPIBase + "/x/player/wbi/playurl?" + biliSignWBI(playParams, mk)
			} else {
				pu = biliAPIBase + "/x/player/playurl?" + biliEncodeParams(playParams)
			}
			pb, _, err = netx.Get(ctx, &cleanClient, pu, ref, 8<<20)
			if err == nil {
				client = cleanClient
				mixinKey = mk
			}
		}
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(pb, &play); err != nil {
		return nil, fmt.Errorf("Bilibili refused the request")
	}
	if play.Code != 0 {
		return nil, fmt.Errorf("Bilibili: %s", play.Message)
	}
	// Unauthenticated /x/player/wbi/playurl caps streams at 480P (qn=32) even when
	// higher tiers exist. When accept_quality advertises a higher tier, retry via
	// /x/player/playurl with try_look=1, which unlocks up to 1080P (qn=80).
	if maxGot := biliMaxStreamQN(play.Data.Dash.Video); maxGot < 80 && biliMaxAcceptQN(play.Data.AcceptQuality) > maxGot {
		tryParams := make(map[string]string, len(playParams)+1)
		for k, v := range playParams {
			tryParams[k] = v
		}
		tryParams["try_look"] = "1"
		tryURL := biliAPIBase + "/x/player/playurl?" + biliEncodeParams(tryParams)
		if tb, _, terr := netx.Get(ctx, &client, tryURL, ref, 8<<20); terr == nil {
			var alt biliPlayResp
			if json.Unmarshal(tb, &alt) == nil && alt.Code == 0 && biliMaxStreamQN(alt.Data.Dash.Video) > maxGot {
				if len(alt.Data.Dash.Audio) == 0 {
					alt.Data.Dash.Audio = play.Data.Dash.Audio
				}
				if alt.Data.Dash.Flac == nil {
					alt.Data.Dash.Flac = play.Data.Dash.Flac
				}
				play = alt
			}
		}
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
	subParams := map[string]string{
		"bvid": d.BVID,
		"cid":  strconv.FormatInt(cid, 10),
	}
	subURL := biliAPIBase + "/x/player/wbi/v2?" + biliEncodeParams(subParams)
	if mixinKey != "" {
		subURL = biliAPIBase + "/x/player/wbi/v2?" + biliSignWBI(subParams, mixinKey)
	}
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

func extractBilibiliBangumi(ctx context.Context, client *http.Client, ref map[string]string, kind, idStr string) (*media.Media, error) {
	q := "ep_id=" + idStr
	if kind == "ss" {
		q = "season_id=" + idStr
	}
	body, _, err := netx.Get(ctx, client, "https://api.bilibili.com/pgc/view/web/season?"+q, ref, 8<<20)
	if err != nil {
		return nil, err
	}
	var season struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Result  struct {
			SeasonID    int64  `json:"season_id"`
			SeasonTitle string `json:"season_title"`
			Title       string `json:"title"`
			Evaluate    string `json:"evaluate"`
			Cover       string `json:"cover"`
			Episodes    []struct {
				ID        int64   `json:"id"`
				AID       int64   `json:"aid"`
				BVID      string  `json:"bvid"`
				CID       int64   `json:"cid"`
				Title     string  `json:"title"`
				LongTitle string  `json:"long_title"`
				Cover     string  `json:"cover"`
				Duration  float64 `json:"duration"`
				PubTime   int64   `json:"pub_time"`
				Link      string  `json:"link"`
			} `json:"episodes"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &season); err != nil {
		return nil, fmt.Errorf("Bilibili refused the bangumi request")
	}
	if season.Code != 0 {
		return nil, fmt.Errorf("Bilibili: %s", first(season.Message, "bangumi unavailable"))
	}
	res := season.Result
	showTitle := first(res.Title, res.SeasonTitle)
	if len(res.Episodes) == 0 {
		return nil, ErrNoMedia
	}
	if kind == "ss" && len(res.Episodes) > 1 {
		m := &media.Media{
			ID:          "ss" + strconv.FormatInt(res.SeasonID, 10),
			Site:        "Bilibili",
			Extractor:   "bilibili",
			Title:       showTitle,
			Description: res.Evaluate,
			Thumbnail:   strings.Replace(res.Cover, "http://", "https://", 1),
			URL:         "https://www.bilibili.com/bangumi/play/ss" + idStr,
			IsPlaylist:  true,
		}
		for _, ep := range res.Episodes {
			epTitle := strings.TrimSpace(ep.Title + " " + ep.LongTitle)
			link := ep.Link
			if link == "" {
				link = fmt.Sprintf("https://www.bilibili.com/bangumi/play/ep%d", ep.ID)
			}
			m.Entries = append(m.Entries, media.Entry{
				URL:      link,
				ID:       fmt.Sprintf("ep%d", ep.ID),
				Title:    epTitle,
				Duration: ep.Duration / 1000,
			})
		}
		return m, nil
	}

	epID, _ := strconv.ParseInt(idStr, 10, 64)
	ep := res.Episodes[0]
	if kind == "ep" {
		for _, e := range res.Episodes {
			if e.ID == epID {
				ep = e
				break
			}
		}
	}
	epTitle := showTitle
	if part := strings.TrimSpace(ep.Title + " " + ep.LongTitle); part != "" {
		epTitle = showTitle + " - " + part
	}
	m := &media.Media{
		ID:          fmt.Sprintf("ep%d", ep.ID),
		Site:        "Bilibili",
		Extractor:   "bilibili",
		Title:       epTitle,
		Description: res.Evaluate,
		Thumbnail:   strings.Replace(first(ep.Cover, res.Cover), "http://", "https://", 1),
		Duration:    ep.Duration / 1000,
		URL:         fmt.Sprintf("https://www.bilibili.com/bangumi/play/ep%d", ep.ID),
	}
	if ep.PubTime > 0 {
		m.Date = time.Unix(ep.PubTime, 0)
	}

	playParams := map[string]string{
		"ep_id": strconv.FormatInt(ep.ID, 10),
		"cid":   strconv.FormatInt(ep.CID, 10),
		"fnval": "4048",
		"fnver": "0",
		"fourk": "1",
		"qn":    "127",
	}
	pu := "https://api.bilibili.com/pgc/player/web/playurl?" + biliEncodeParams(playParams)
	pb, _, err := netx.Get(ctx, client, pu, ref, 8<<20)
	if err != nil {
		return nil, err
	}
	var play struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Result  struct {
			Dash struct {
				Video []biliStream `json:"video"`
				Audio []biliStream `json:"audio"`
				Flac  *struct {
					Audio *biliStream `json:"audio"`
				} `json:"flac"`
			} `json:"dash"`
		} `json:"result"`
	}
	if err := json.Unmarshal(pb, &play); err != nil {
		return nil, fmt.Errorf("Bilibili refused the bangumi playback request")
	}
	if play.Code != 0 {
		return nil, fmt.Errorf("Bilibili: %s", first(play.Message, "this episode may require a signed-in account or VIP"))
	}
	headers := map[string]string{"Referer": "https://www.bilibili.com/"}
	streams := append(play.Result.Dash.Video, play.Result.Dash.Audio...)
	if play.Result.Dash.Flac != nil && play.Result.Dash.Flac.Audio != nil {
		streams = append(streams, *play.Result.Dash.Flac.Audio)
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
		m.Formats = append(m.Formats, f)
	}
	if len(m.Formats) == 0 {
		return nil, ErrNoMedia
	}
	return m, nil
}

type biliPlayResp struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    struct {
		AcceptQuality []int `json:"accept_quality"`
		Dash          struct {
			Video []biliStream `json:"video"`
			Audio []biliStream `json:"audio"`
			Flac  *struct {
				Audio *biliStream `json:"audio"`
			} `json:"flac"`
		} `json:"dash"`
	} `json:"data"`
}

func biliCopyCookies(dst, src http.CookieJar, home *url.URL) bool {
	if dst == nil || src == nil {
		return false
	}
	apiURL, _ := url.Parse("https://api.bilibili.com/")
	seen := map[string]*http.Cookie{}
	// Prefer cookies already scoped for api.bilibili.com, then fill from www.bilibili.com.
	// cookiejar.Jar.Cookies strips Domain/Path, so re-scope them to .bilibili.com
	// instead of letting dst.SetCookies(home, ...) make them host-only on www.bilibili.com.
	for _, u := range []*url.URL{apiURL, home} {
		for _, c := range src.Cookies(u) {
			if c.Name == "" {
				continue
			}
			if _, ok := seen[c.Name]; !ok {
				seen[c.Name] = &http.Cookie{
					Name:   c.Name,
					Value:  c.Value,
					Path:   "/",
					Domain: ".bilibili.com",
				}
			}
		}
	}
	if len(seen) == 0 {
		return false
	}
	cs := make([]*http.Cookie, 0, len(seen))
	for _, c := range seen {
		cs = append(cs, c)
	}
	dst.SetCookies(home, cs)
	return true
}

func biliMaxStreamQN(streams []biliStream) int {
	best := 0
	for _, s := range streams {
		if first(s.BaseURL, s.BaseURL2) == "" {
			continue
		}
		if s.ID > best {
			best = s.ID
		}
	}
	return best
}

func biliMaxAcceptQN(accept []int) int {
	best := 0
	for _, q := range accept {
		if q > best {
			best = q
		}
	}
	return best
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

var biliMixinTable = [64]int{
	46, 47, 18, 2, 53, 8, 23, 32, 15, 50, 10, 31, 58, 3, 45, 35, 27, 43, 5, 49,
	33, 9, 42, 19, 29, 28, 14, 39, 12, 38, 41, 13, 37, 48, 7, 16, 24, 55, 40,
	61, 26, 17, 0, 1, 60, 51, 30, 4, 22, 25, 54, 21, 56, 59, 6, 63, 57, 62, 11,
	36, 20, 34, 44, 52,
}

var biliCache struct {
	sync.Mutex
	buvid3, buvid4 string
	buvidUntil     time.Time
	wbiKey         string
	wbiUntil       time.Time
}

func biliInvalidateCache() {
	biliCache.Lock()
	biliCache.buvid3, biliCache.buvid4 = "", ""
	biliCache.buvidUntil = time.Time{}
	biliCache.wbiKey = ""
	biliCache.wbiUntil = time.Time{}
	biliCache.Unlock()
}

func biliApplyCachedBuvid(jar http.CookieJar, home *url.URL) {
	if jar == nil {
		return
	}
	biliCache.Lock()
	b3, b4, valid := biliCache.buvid3, biliCache.buvid4, time.Now().Before(biliCache.buvidUntil)
	biliCache.Unlock()
	if !valid || (b3 == "" && b4 == "") {
		return
	}
	has3, has4 := false, false
	for _, c := range jar.Cookies(home) {
		if c.Name == "buvid3" && c.Value != "" {
			has3 = true
		}
		if c.Name == "buvid4" && c.Value != "" {
			has4 = true
		}
	}
	var cs []*http.Cookie
	if !has3 && b3 != "" {
		cs = append(cs, &http.Cookie{Name: "buvid3", Value: b3, Path: "/", Domain: ".bilibili.com"})
	}
	if !has4 && b4 != "" {
		cs = append(cs, &http.Cookie{Name: "buvid4", Value: b4, Path: "/", Domain: ".bilibili.com"})
	}
	if len(cs) > 0 {
		jar.SetCookies(home, cs)
	}
}

func biliHasBuvid(jar http.CookieJar, home *url.URL) bool {
	if jar == nil {
		return false
	}
	has3, has4 := false, false
	for _, c := range jar.Cookies(home) {
		if c.Name == "buvid3" && c.Value != "" {
			has3 = true
		}
		if c.Name == "buvid4" && c.Value != "" {
			has4 = true
		}
	}
	return has3 && has4
}

func biliEnsureBuvid(ctx context.Context, client *http.Client, home *url.URL, ref map[string]string) {
	if client.Jar == nil {
		return
	}
	biliApplyCachedBuvid(client.Jar, home)
	if biliHasBuvid(client.Jar, home) {
		return
	}
	sb, _, err := netx.Get(ctx, client, biliAPIBase+"/x/frontend/finger/spi", ref, 1<<20)
	if err != nil {
		return
	}
	var spi struct {
		Code int `json:"code"`
		Data struct {
			B3 string `json:"b_3"`
			B4 string `json:"b_4"`
		} `json:"data"`
	}
	if json.Unmarshal(sb, &spi) == nil && spi.Code == 0 {
		biliCache.Lock()
		if spi.Data.B3 != "" {
			biliCache.buvid3 = spi.Data.B3
		}
		if spi.Data.B4 != "" {
			biliCache.buvid4 = spi.Data.B4
		}
		biliCache.buvidUntil = time.Now().Add(6 * time.Hour)
		biliCache.Unlock()
		biliApplyCachedBuvid(client.Jar, home)
	}
}

func biliWBIKey(ctx context.Context, client *http.Client, ref map[string]string) string {
	biliCache.Lock()
	if biliCache.wbiKey != "" && time.Now().Before(biliCache.wbiUntil) {
		k := biliCache.wbiKey
		biliCache.Unlock()
		return k
	}
	biliCache.Unlock()
	nb, _, err := netx.Get(ctx, client, biliAPIBase+"/x/web-interface/nav", ref, 2<<20)
	if err != nil {
		return ""
	}
	var nav struct {
		Data struct {
			WbiImg struct {
				ImgURL string `json:"img_url"`
				SubURL string `json:"sub_url"`
			} `json:"wbi_img"`
		} `json:"data"`
	}
	if json.Unmarshal(nb, &nav) != nil {
		return ""
	}
	stem := func(u string) string {
		if u == "" {
			return ""
		}
		b := path.Base(u)
		return strings.TrimSuffix(b, path.Ext(b))
	}
	raw := stem(nav.Data.WbiImg.ImgURL) + stem(nav.Data.WbiImg.SubURL)
	if len(raw) < 64 {
		return ""
	}
	var key [32]byte
	for i := 0; i < 32; i++ {
		key[i] = raw[biliMixinTable[i]]
	}
	k := string(key[:])
	biliCache.Lock()
	biliCache.wbiKey = k
	biliCache.wbiUntil = time.Now().Add(6 * time.Hour)
	biliCache.Unlock()
	return k
}

func biliEncodeParams(params map[string]string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	v := url.Values{}
	for _, k := range keys {
		v.Set(k, params[k])
	}
	return v.Encode()
}

func biliSignWBI(params map[string]string, mixinKey string) string {
	cp := make(map[string]string, len(params)+1)
	for k, v := range params {
		cp[k] = v
	}
	cp["wts"] = strconv.FormatInt(time.Now().Unix(), 10)
	// Bilibili expects sorted query string encoded in RFC3986 style (%20 for space).
	keys := make([]string, 0, len(cp))
	for k := range cp {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('&')
		}
		val := strings.Map(func(r rune) rune {
			if strings.ContainsRune("!'()*", r) {
				return -1
			}
			return r
		}, cp[k])
		b.WriteString(url.QueryEscape(k))
		b.WriteByte('=')
		b.WriteString(strings.ReplaceAll(url.QueryEscape(val), "+", "%20"))
	}
	q := b.String()
	sum := md5.Sum([]byte(q + mixinKey))
	return q + "&w_rid=" + hex.EncodeToString(sum[:])
}
