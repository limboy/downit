package extract

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"downit/internal/media"
	"downit/internal/netx"
)

// ---- SoundCloud -----------------------------------------------------------------------

var soundcloudSite = Site{
	Name:  "SoundCloud",
	Reads: "tracks, sets and artists",
	Match: func(u *url.URL) bool {
		h := strings.TrimPrefix(strings.TrimPrefix(u.Hostname(), "www."), "m.")
		if h == "on.soundcloud.com" {
			return true
		}
		if h != "soundcloud.com" {
			return false
		}
		p := strings.Trim(u.Path, "/")
		return p != "" && !strings.HasPrefix(p, "discover") && !strings.HasPrefix(p, "search") && !strings.HasPrefix(p, "you/")
	},
	Extract: extractSoundCloud,
}

var (
	scClientID struct {
		sync.Mutex
		id    string
		until time.Time
	}
	reSCAsset    = regexp.MustCompile(`https://a-v2\.sndcdn\.com/assets/[^"]+\.js`)
	reSCClientID = regexp.MustCompile(`client_id\s*[:=]\s*"([0-9A-Za-z]{32})"`)
)

// soundcloudClientID reads the public client ID the website uses from its scripts.
func soundcloudClientID(ctx context.Context, x *Context) (string, error) {
	scClientID.Lock()
	defer scClientID.Unlock()
	if scClientID.id != "" && time.Now().Before(scClientID.until) {
		return scClientID.id, nil
	}
	page, _, err := netx.Get(ctx, x.Client, "https://soundcloud.com/", nil, 4<<20)
	if err != nil {
		return "", err
	}
	assets := reSCAsset.FindAllString(string(page), -1)
	for i := len(assets) - 1; i >= 0; i-- {
		js, _, err := netx.Get(ctx, x.Client, assets[i], nil, 8<<20)
		if err != nil {
			continue
		}
		if m := reSCClientID.FindSubmatch(js); m != nil {
			scClientID.id = string(m[1])
			scClientID.until = time.Now().Add(2 * time.Hour)
			return scClientID.id, nil
		}
	}
	return "", fmt.Errorf("couldn't find SoundCloud's client ID")
}

func invalidateSoundCloudClientID(stale string) {
	scClientID.Lock()
	if scClientID.id == stale {
		scClientID.id = ""
		scClientID.until = time.Time{}
	}
	scClientID.Unlock()
}

type scTrack struct {
	ID           int64  `json:"id"`
	Kind         string `json:"kind"`
	Title        string `json:"title"`
	Description  string `json:"description"`
	PermalinkURL string `json:"permalink_url"`
	ArtworkURL   string `json:"artwork_url"`
	Duration     int64  `json:"duration"`
	DisplayDate  string `json:"display_date"`
	CreatedAt    string `json:"created_at"`
	Policy       string `json:"policy"`
	TrackAuth    string `json:"track_authorization"`
	Streamable   *bool  `json:"streamable"`
	User         struct {
		Username   string `json:"username"`
		AvatarURL  string `json:"avatar_url"`
		ID         int64  `json:"id"`
		Permalink  string `json:"permalink_url"`
		TrackCount int    `json:"track_count"`
	} `json:"user"`
	Media struct {
		Transcodings []struct {
			URL     string `json:"url"`
			Preset  string `json:"preset"`
			Snipped bool   `json:"snipped"`
			Quality string `json:"quality"`
			Format  struct {
				Protocol string `json:"protocol"`
				MimeType string `json:"mime_type"`
			} `json:"format"`
		} `json:"transcodings"`
	} `json:"media"`
	Tracks   []scTrack `json:"tracks"`
	Username string    `json:"username"`
}

func scAPI(ctx context.Context, x *Context, path string, q url.Values, v any) error {
	for attempt := 0; attempt < 2; attempt++ {
		id, err := soundcloudClientID(ctx, x)
		if err != nil {
			return err
		}
		qp := url.Values{}
		for k, vals := range q {
			qp[k] = append([]string(nil), vals...)
		}
		qp.Set("client_id", id)
		u := path
		if !strings.HasPrefix(u, "https://") {
			u = "https://api-v2.soundcloud.com" + path
		}
		if strings.Contains(u, "?") {
			u += "&" + qp.Encode()
		} else {
			u += "?" + qp.Encode()
		}
		err = getJSON(ctx, x, u, v)
		var se *netx.StatusError
		if attempt == 0 && asStatusErr(err, &se) && (se.Code == 401 || se.Code == 403) {
			invalidateSoundCloudClientID(id)
			continue
		}
		return err
	}
	return nil
}

func extractSoundCloud(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
	clean := *u
	clean.RawQuery = ""
	var t scTrack
	if err := scAPI(ctx, x, "/resolve", url.Values{"url": {clean.String()}}, &t); err != nil {
		var se *netx.StatusError
		if asStatusErr(err, &se) && se.Code == 404 {
			return nil, fmt.Errorf("SoundCloud can't find that, or it's private")
		}
		return nil, err
	}
	switch t.Kind {
	case "track":
		return scTrackMedia(ctx, x, &t)
	case "playlist", "system-playlist":
		m := &media.Media{ID: strconv.FormatInt(t.ID, 10), Title: t.Title, Author: t.User.Username, Site: "SoundCloud", Extractor: "soundcloud", IsPlaylist: true, URL: t.PermalinkURL}
		var missing []string
		for _, tr := range t.Tracks {
			if tr.PermalinkURL == "" {
				missing = append(missing, strconv.FormatInt(tr.ID, 10))
			}
		}
		full := map[int64]scTrack{}
		for i := 0; i < len(missing); i += 50 {
			j := min(i+50, len(missing))
			var got []scTrack
			if err := scAPI(ctx, x, "/tracks", url.Values{"ids": {strings.Join(missing[i:j], ",")}}, &got); err == nil {
				for _, g := range got {
					full[g.ID] = g
				}
			}
		}
		for _, tr := range t.Tracks {
			if tr.PermalinkURL == "" {
				tr = full[tr.ID]
			}
			if tr.PermalinkURL != "" {
				m.Entries = append(m.Entries, media.Entry{URL: tr.PermalinkURL, ID: strconv.FormatInt(tr.ID, 10), Title: tr.Title, Duration: float64(tr.Duration) / 1000})
			}
		}
		return m, nil
	case "user":
		m := &media.Media{ID: strconv.FormatInt(t.ID, 10), Title: t.Username + " - Tracks", Author: t.Username, Site: "SoundCloud", Extractor: "soundcloud", IsPlaylist: true, URL: clean.String()}
		next := fmt.Sprintf("/users/%d/tracks?limit=200&linked_partitioning=1", t.ID)
		for page := 0; next != "" && page < 50; page++ {
			var r struct {
				Collection []scTrack `json:"collection"`
				NextHref   string    `json:"next_href"`
			}
			if err := scAPI(ctx, x, next, nil, &r); err != nil {
				return nil, err
			}
			for _, tr := range r.Collection {
				m.Entries = append(m.Entries, media.Entry{URL: tr.PermalinkURL, ID: strconv.FormatInt(tr.ID, 10), Title: tr.Title, Duration: float64(tr.Duration) / 1000})
			}
			next = r.NextHref
			if next != "" {
				if pu, err := url.Parse(next); err == nil {
					q := pu.Query()
					q.Del("client_id")
					pu.RawQuery = q.Encode()
					next = pu.String()
				}
			}
		}
		return m, nil
	}
	return nil, fmt.Errorf("SoundCloud: %q links aren't supported", t.Kind)
}

func scTrackMedia(ctx context.Context, x *Context, t *scTrack) (*media.Media, error) {
	m := &media.Media{
		ID: strconv.FormatInt(t.ID, 10), Site: "SoundCloud", Extractor: "soundcloud",
		Title: t.Title, Author: t.User.Username, Description: t.Description,
		Duration: float64(t.Duration) / 1000, URL: t.PermalinkURL,
		Date: parseDate(first(t.DisplayDate, t.CreatedAt)),
	}
	art := first(t.ArtworkURL, t.User.AvatarURL)
	m.Thumbnail = strings.Replace(art, "-large.", "-t500x500.", 1)
	preview := false
	for _, tc := range t.Media.Transcodings {
		if tc.Snipped {
			preview = true
			continue
		}
		var s struct {
			URL string `json:"url"`
		}
		q := url.Values{}
		if t.TrackAuth != "" {
			q.Set("track_authorization", t.TrackAuth)
		}
		if err := scAPI(ctx, x, tc.URL, q, &s); err != nil || s.URL == "" {
			continue
		}
		mime, _, _ := strings.Cut(tc.Format.MimeType, ";")
		ext, codec := "mp3", "mp3"
		switch {
		case strings.Contains(tc.Format.MimeType, "opus"):
			ext, codec = "opus", "opus"
		case strings.Contains(mime, "mp4") || strings.Contains(tc.Format.MimeType, "aac"):
			ext, codec = "m4a", "mp4a"
		}
		f := media.Format{ID: strings.ReplaceAll(tc.Preset, "_", "-") + "-" + tc.Format.Protocol, Ext: ext, VCodec: "none", ACodec: codec, URL: s.URL}
		switch tc.Format.Protocol {
		case "progressive":
			f.Protocol = "https"
		case "hls":
			f.Protocol = "m3u8"
		default:
			continue // encrypted HLS for subscribers
		}
		if strings.Contains(tc.Preset, "mp3") {
			f.ABR = 128
		} else if strings.Contains(tc.Preset, "aac") {
			f.ABR = 160
			if tc.Quality == "hq" {
				f.ABR = 256
			}
		} else if strings.Contains(tc.Preset, "opus") {
			f.ABR = 64
		}
		m.Formats = append(m.Formats, f)
	}
	if len(m.Formats) == 0 {
		if preview {
			return nil, fmt.Errorf("SoundCloud only plays a preview of this track to signed-out listeners (it's for Go+ subscribers)")
		}
		return nil, fmt.Errorf("SoundCloud offers no stream for this track")
	}
	return m, nil
}

// ---- Dailymotion -----------------------------------------------------------------------

var reDailymotion = regexp.MustCompile(`^/(?:video|embed/video|player/[^/]+/video)/([a-z0-9]+)`)

var dailymotionSite = Site{
	Name:  "Dailymotion",
	Reads: "videos and live streams",
	Match: func(u *url.URL) bool {
		h := strings.TrimPrefix(u.Hostname(), "www.")
		return (h == "dailymotion.com" && (reDailymotion.MatchString(u.Path) || u.Query().Get("video") != "")) || h == "dai.ly"
	},
	Extract: func(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
		id := strings.Trim(u.Path, "/")
		if m := reDailymotion.FindStringSubmatch(u.Path); m != nil {
			id = m[1]
		} else if v := u.Query().Get("video"); v != "" {
			id = v
		}
		var d struct {
			Title       string            `json:"title"`
			Description string            `json:"description"`
			Duration    float64           `json:"duration"`
			Created     int64             `json:"created_time"`
			IsLive      bool              `json:"is_live"`
			Posters     map[string]string `json:"posters"`
			Owner       struct {
				Screenname string `json:"screenname"`
			} `json:"owner"`
			Qualities map[string][]struct {
				Type string `json:"type"`
				URL  string `json:"url"`
			} `json:"qualities"`
			Subtitles struct {
				Data map[string]struct {
					Label string   `json:"label"`
					URLs  []string `json:"urls"`
				} `json:"data"`
			} `json:"subtitles"`
			Error *struct {
				Title   string `json:"title"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := getJSON(ctx, x, "https://www.dailymotion.com/player/metadata/video/"+id+"?app=com.dailymotion.neon", &d); err != nil {
			return nil, err
		}
		if d.Error != nil {
			return nil, fmt.Errorf("Dailymotion: %s", first(d.Error.Title, d.Error.Message))
		}
		m := &media.Media{ID: id, Site: "Dailymotion", Extractor: "dailymotion", Title: d.Title, Author: d.Owner.Screenname, Description: d.Description,
			Duration: d.Duration, IsLive: d.IsLive, URL: "https://www.dailymotion.com/video/" + id}
		if d.Created > 0 {
			m.Date = time.Unix(d.Created, 0)
		}
		best := 0
		for k, v := range d.Posters {
			if n, _ := strconv.Atoi(k); n > best {
				best, m.Thumbnail = n, v
			}
		}
		for _, q := range d.Qualities {
			for _, s := range q {
				if strings.Contains(s.Type, "mpegURL") {
					// Its CDN turns away requests by header fingerprint; vary it.
					for try := 0; try < 4; try++ {
						fs, subs, live, err := HLSExtract(ctx, x.Client, strings.Split(s.URL, "#")[0], bustHeaders(nil))
						if err == nil {
							m.Formats = append(m.Formats, fs...)
							m.Subtitles = append(m.Subtitles, subs...)
							m.IsLive = m.IsLive || live
							break
						}
						if !netx.Permanent(err) {
							break
						}
					}
				}
			}
		}
		for lang, s := range d.Subtitles.Data {
			if len(s.URLs) > 0 {
				m.Subtitles = append(m.Subtitles, media.Subtitle{Lang: lang, Name: s.Label, Ext: "vtt", URL: s.URLs[0]})
			}
		}
		if len(m.Formats) == 0 {
			return nil, ErrNoMedia
		}
		return m, nil
	},
}

// ---- Streamable ------------------------------------------------------------------------

var streamableSite = Site{
	Name:  "Streamable",
	Reads: "videos",
	Match: func(u *url.URL) bool {
		return strings.TrimPrefix(u.Hostname(), "www.") == "streamable.com" && len(strings.Trim(u.Path, "/")) > 2
	},
	Extract: func(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		id := parts[len(parts)-1]
		var d struct {
			Status    int     `json:"status"`
			Title     string  `json:"title"`
			Thumbnail string  `json:"thumbnail_url"`
			Duration  float64 `json:"duration"`
			Files     map[string]struct {
				URL      string  `json:"url"`
				Width    int     `json:"width"`
				Height   int     `json:"height"`
				Size     int64   `json:"size"`
				Bitrate  float64 `json:"bitrate"`
				Duration float64 `json:"duration"`
			} `json:"files"`
		}
		if err := getJSON(ctx, x, "https://api.streamable.com/videos/"+id, &d); err != nil {
			return nil, err
		}
		m := &media.Media{ID: id, Site: "Streamable", Extractor: "streamable", Title: first(d.Title, "Streamable "+id), URL: "https://streamable.com/" + id}
		m.Thumbnail = schemeless(d.Thumbnail)
		for name, f := range d.Files {
			if f.URL == "" {
				continue
			}
			fu := schemeless(f.URL)
			m.Duration = f.Duration
			m.Formats = append(m.Formats, media.Format{ID: name, Ext: "mp4", Width: f.Width, Height: f.Height, Size: f.Size, TBR: f.Bitrate / 1000, VCodec: "avc1", ACodec: "mp4a", URL: fu, Protocol: "https"})
		}
		if len(m.Formats) == 0 {
			if d.Status != 2 {
				return nil, fmt.Errorf("this Streamable video is still processing or was removed")
			}
			return nil, ErrNoMedia
		}
		return m, nil
	},
}

// ---- Odysee ----------------------------------------------------------------------------

var odyseeSite = Site{
	Name:  "Odysee",
	Reads: "videos",
	Match: func(u *url.URL) bool {
		if strings.TrimPrefix(u.Hostname(), "www.") != "odysee.com" {
			return false
		}
		return (strings.Count(strings.Trim(u.Path, "/"), "/") <= 1 && strings.Contains(u.Path, ":")) || strings.HasPrefix(u.Path, "/$/embed/")
	},
	Extract: func(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
		p, _ := url.PathUnescape(strings.TrimPrefix(strings.Trim(u.Path, "/"), "$/embed/"))
		lbry := "lbry://" + strings.ReplaceAll(p, ":", "#")
		const api = "https://api.na-backend.odysee.com/api/v1/proxy"
		var res struct {
			Result map[string]struct {
				ClaimID string `json:"claim_id"`
				Name    string `json:"name"`
				Value   struct {
					Title       string `json:"title"`
					Description string `json:"description"`
					ReleaseTime string `json:"release_time"`
					Thumbnail   struct {
						URL string `json:"url"`
					} `json:"thumbnail"`
					Video struct {
						Duration float64 `json:"duration"`
					} `json:"video"`
					Audio struct {
						Duration float64 `json:"duration"`
					} `json:"audio"`
					Source struct {
						MediaType string `json:"media_type"`
						Size      string `json:"size"`
						SDHash    string `json:"sd_hash"`
						Name      string `json:"name"`
					} `json:"source"`
					Fee *struct {
						Amount string `json:"amount"`
					} `json:"fee"`
				} `json:"value"`
				Channel *struct {
					Name  string `json:"name"`
					Value struct {
						Title string `json:"title"`
					} `json:"value"`
				} `json:"signing_channel"`
				Error *struct {
					Text string `json:"text"`
				} `json:"error"`
			} `json:"result"`
		}
		if err := postJSON(ctx, x, api+"?m=resolve", nil, map[string]any{"method": "resolve", "params": map[string]any{"urls": []string{lbry}}}, &res); err != nil {
			return nil, err
		}
		c, ok := res.Result[lbry]
		if !ok || c.Error != nil || c.ClaimID == "" {
			return nil, fmt.Errorf("Odysee can't find this video")
		}
		v := c.Value
		if v.Fee != nil {
			return nil, fmt.Errorf("this Odysee video is paid content")
		}
		var get struct {
			Result struct {
				StreamingURL string `json:"streaming_url"`
			} `json:"result"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = postJSON(ctx, x, api+"?m=get", nil, map[string]any{"method": "get", "params": map[string]any{"uri": "lbry://" + c.Name + "#" + c.ClaimID}}, &get)
		streamURL := get.Result.StreamingURL
		if streamURL == "" {
			if len(v.Source.SDHash) < 6 {
				msg := "this Odysee post has no video"
				if get.Error != nil {
					msg = "Odysee: " + get.Error.Message
				}
				return nil, fmt.Errorf("%s", msg)
			}
			streamURL = "https://player.odycdn.com/v6/streams/" + c.ClaimID + "/" + v.Source.SDHash[:6] + ".mp4"
		}
		ext := "mp4"
		if e := strings.TrimPrefix(path.Ext(v.Source.Name), "."); e != "" {
			ext = strings.ToLower(e)
		}
		headers := map[string]string{"Referer": "https://odysee.com/"}
		m := &media.Media{ID: c.ClaimID, Site: "Odysee", Extractor: "odysee", Title: v.Title, Description: v.Description,
			Thumbnail: v.Thumbnail.URL, Duration: first64(v.Video.Duration, v.Audio.Duration), URL: u.String()}
		if c.Channel != nil {
			m.Author = first(c.Channel.Value.Title, c.Channel.Name)
		}
		if ts, err := strconv.ParseInt(v.ReleaseTime, 10, 64); err == nil {
			m.Date = time.Unix(ts, 0)
		}
		// The stream link redirects either to the file or to an HLS playlist.
		size, ctype, err := probe(ctx, x.Client, streamURL, headers)
		if err != nil {
			return nil, fmt.Errorf("Odysee's CDN refused the stream (%v)", err)
		}
		if strings.Contains(ctype, "mpegurl") {
			fs, subs, _, err := HLSExtract(ctx, x.Client, streamURL, headers)
			if err != nil {
				return nil, err
			}
			m.Formats, m.Subtitles = fs, subs
			return m, nil
		}
		f := media.Format{ID: "original", Ext: ext, URL: streamURL, Protocol: "https", Headers: headers, Size: size}
		if strings.HasPrefix(v.Source.MediaType, "audio/") || strings.HasPrefix(ctype, "audio/") {
			f.VCodec = "none"
		}
		m.Formats = []media.Format{f}
		return m, nil
	},
}

// ---- Bandcamp ----------------------------------------------------------------------------

var reTralbum = regexp.MustCompile(`data-tralbum="([^"]+)"`)

var bandcampSite = Site{
	Name:  "Bandcamp",
	Reads: "tracks and albums",
	Match: func(u *url.URL) bool {
		h := u.Hostname()
		return (strings.HasSuffix(h, ".bandcamp.com") || h == "bandcamp.com") && (strings.HasPrefix(u.Path, "/track/") || strings.HasPrefix(u.Path, "/album/"))
	},
	Extract: func(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
		page, _, err := netx.Get(ctx, x.Client, u.String(), nil, 8<<20)
		if err != nil {
			return nil, err
		}
		mm := reTralbum.FindSubmatch(page)
		if mm == nil {
			return nil, fmt.Errorf("couldn't read this Bandcamp page")
		}
		var d struct {
			Artist  string `json:"artist"`
			ArtID   int64  `json:"art_id"`
			Current struct {
				Title       string `json:"title"`
				ReleaseDate string `json:"release_date"`
				PublishDate string `json:"publish_date"`
				About       string `json:"about"`
				ID          int64  `json:"id"`
			} `json:"current"`
			ItemType  string `json:"item_type"`
			TrackInfo []struct {
				Title     string            `json:"title"`
				File      map[string]string `json:"file"`
				Duration  float64           `json:"duration"`
				TrackNum  int               `json:"track_num"`
				TitleLink string            `json:"title_link"`
				ID        int64             `json:"id"`
				Artist    string            `json:"artist"`
			} `json:"trackinfo"`
		}
		if err := json.Unmarshal([]byte(html.UnescapeString(string(mm[1]))), &d); err != nil {
			return nil, err
		}
		art := ""
		if d.ArtID > 0 {
			art = fmt.Sprintf("https://f4.bcbits.com/img/a%010d_10.jpg", d.ArtID)
		}
		date := parseBandcampDate(first(d.Current.ReleaseDate, d.Current.PublishDate))
		if d.ItemType == "album" && len(d.TrackInfo) > 1 {
			m := &media.Media{ID: strconv.FormatInt(d.Current.ID, 10), Title: d.Current.Title, Author: d.Artist, Site: "Bandcamp", Extractor: "bandcamp",
				IsPlaylist: true, Thumbnail: art, Date: date, URL: u.String()}
			base := u.Scheme + "://" + u.Host
			for _, t := range d.TrackInfo {
				if t.TitleLink == "" {
					continue
				}
				m.Entries = append(m.Entries, media.Entry{URL: base + t.TitleLink, ID: strconv.FormatInt(t.ID, 10), Title: t.Title, Duration: t.Duration})
			}
			return m, nil
		}
		if len(d.TrackInfo) == 0 {
			return nil, ErrNoMedia
		}
		t := d.TrackInfo[0]
		m := &media.Media{ID: strconv.FormatInt(t.ID, 10), Title: first(t.Title, d.Current.Title), Author: first(t.Artist, d.Artist), Site: "Bandcamp",
			Extractor: "bandcamp", Thumbnail: art, Date: date, Duration: t.Duration, Description: d.Current.About, URL: u.String()}
		for name, fu := range t.File {
			if fu == "" {
				continue
			}
			if strings.HasPrefix(fu, "//") {
				fu = "https:" + fu
			}
			abr := 128.0
			if n, err := strconv.Atoi(strings.TrimPrefix(name, "mp3-")); err == nil {
				abr = float64(n)
			}
			m.Formats = append(m.Formats, media.Format{ID: name, Ext: "mp3", VCodec: "none", ACodec: "mp3", ABR: abr, URL: fu, Protocol: "https"})
		}
		if len(m.Formats) == 0 {
			return nil, fmt.Errorf("Bandcamp doesn't stream this track for free")
		}
		return m, nil
	},
}

// schemeless completes protocol-relative links (//host/path).
func schemeless(u string) string {
	for strings.HasPrefix(u, "https:https:") || strings.HasPrefix(u, "https:http:") { // Streamable's API doubles it
		u = strings.TrimPrefix(u, "https:")
	}
	if strings.HasPrefix(u, "//") {
		return "https:" + u
	}
	return u
}

func parseBandcampDate(s string) time.Time {
	t, err := time.Parse("02 Jan 2006 15:04:05 MST", s)
	if err != nil {
		return parseDate(s)
	}
	return t
}
