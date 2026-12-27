package extract

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"downit/internal/media"
	"downit/internal/netx"
)

// YouTube: the watch page gives the visitor ID and metadata; the player API,
// asked as YouTube's visionOS app, gives direct stream URLs that need no
// JavaScript deciphering. Playlists and channels come from the page data and
// the browse API's continuations.

var (
	reYTVideoID  = regexp.MustCompile(`^[\w-]{11}$`)
	reYTPath     = regexp.MustCompile(`^/(?:shorts|live|embed|v|e)/([\w-]{11})`)
	reYTChannel  = regexp.MustCompile(`^/(@[^/]+|channel/[^/]+|c/[^/]+|user/[^/]+)(/(?:videos|shorts|streams|playlists|featured))?/?$`)
	reYTVisitor  = regexp.MustCompile(`"VISITOR_DATA":"([^"]+)"`)
	reYTClientV  = regexp.MustCompile(`"INNERTUBE_CLIENT_VERSION":"([^"]+)"`)
	reYTAPIKey   = regexp.MustCompile(`"INNERTUBE_API_KEY":"([^"]+)"`)
	reYTCodecs   = regexp.MustCompile(`codecs="([^"]+)"`)
	ytWebUA      = netx.UserAgent
	ytVisionUA   = "Mozilla/5.0 (Macintosh; Intel Mac OS X 15_7_3) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0 Safari/605.1.15"
)

var youtubeSite = Site{
	Name:  "YouTube",
	Reads: "videos, Shorts, live streams, playlists and channels",
	Match: func(u *url.URL) bool {
		h := strings.TrimPrefix(strings.TrimPrefix(u.Hostname(), "www."), "m.")
		switch h {
		case "youtu.be":
			return true
		case "youtube.com", "music.youtube.com", "youtube-nocookie.com":
			return u.Query().Get("v") != "" || u.Query().Get("list") != "" || reYTPath.MatchString(u.Path) || reYTChannel.MatchString(u.Path)
		}
		return false
	},
	Extract: extractYouTube,
}

// NormalizeURL makes channel links point at their uploads.
func NormalizeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	h := strings.TrimPrefix(strings.TrimPrefix(u.Hostname(), "www."), "m.")
	if h == "youtube.com" {
		if m := reYTChannel.FindStringSubmatch(u.Path); m != nil && m[2] == "" {
			u.Path = "/" + m[1] + "/videos"
			return u.String()
		}
	}
	return raw
}

func youtubeVideoID(u *url.URL) string {
	if strings.HasSuffix(u.Hostname(), "youtu.be") {
		id := strings.Trim(u.Path, "/")
		if reYTVideoID.MatchString(id) {
			return id
		}
	}
	if v := u.Query().Get("v"); reYTVideoID.MatchString(v) {
		return v
	}
	if m := reYTPath.FindStringSubmatch(u.Path); m != nil {
		return m[1]
	}
	return ""
}

func extractYouTube(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
	if id := youtubeVideoID(u); id != "" {
		return youtubeVideo(ctx, x, id)
	}
	if list := u.Query().Get("list"); list != "" {
		return youtubeList(ctx, x, "https://www.youtube.com/playlist?list="+url.QueryEscape(list))
	}
	return youtubeList(ctx, x, NormalizeURL(u.String()))
}

// ytPage fetches a YouTube page as a browser in the US would see it.
func ytPage(ctx context.Context, x *Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", ytWebUA)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	if x.Client.Jar == nil {
		req.Header.Set("Cookie", "SOCS=CAI; CONSENT=YES+") // skip the EU consent page
	}
	resp, err := x.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, &netx.StatusError{Code: resp.StatusCode, URL: u}
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16<<20))
}

// jsonAfter decodes the JSON object that follows marker in a page.
func jsonAfter(page []byte, v any, markers ...string) bool {
	for _, mk := range markers {
		i := bytes.Index(page, []byte(mk))
		if i < 0 {
			continue
		}
		j := bytes.IndexByte(page[i+len(mk):], '{')
		if j < 0 {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(page[i+len(mk)+j:]))
		if dec.Decode(v) == nil {
			return true
		}
	}
	return false
}

type ytText struct {
	SimpleText string `json:"simpleText"`
	Runs       []struct {
		Text string `json:"text"`
	} `json:"runs"`
	Content string `json:"content"`
}

func (t ytText) String() string {
	if t.SimpleText != "" {
		return t.SimpleText
	}
	if t.Content != "" {
		return t.Content
	}
	var b strings.Builder
	for _, r := range t.Runs {
		b.WriteString(r.Text)
	}
	return b.String()
}

type ytFormat struct {
	Itag          int     `json:"itag"`
	URL           string  `json:"url"`
	Cipher        string  `json:"signatureCipher"`
	MimeType      string  `json:"mimeType"`
	Bitrate       float64 `json:"bitrate"`
	AvgBitrate    float64 `json:"averageBitrate"`
	Width         int     `json:"width"`
	Height        int     `json:"height"`
	FPS           float64 `json:"fps"`
	ContentLength string  `json:"contentLength"`
	QualityLabel  string  `json:"qualityLabel"`
	IsDRC         bool    `json:"isDrc"`
	DRMFamilies   []any   `json:"drmFamilies"`
	AudioTrack    *struct {
		DisplayName    string `json:"displayName"`
		ID             string `json:"id"`
		AudioIsDefault bool   `json:"audioIsDefault"`
	} `json:"audioTrack"`
}

type ytPlayer struct {
	PlayabilityStatus struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	} `json:"playabilityStatus"`
	StreamingData struct {
		Formats         []ytFormat `json:"formats"`
		AdaptiveFormats []ytFormat `json:"adaptiveFormats"`
		HLSManifestURL  string     `json:"hlsManifestUrl"`
	} `json:"streamingData"`
	VideoDetails struct {
		VideoID          string `json:"videoId"`
		Title            string `json:"title"`
		LengthSeconds    string `json:"lengthSeconds"`
		Author           string `json:"author"`
		ShortDescription string `json:"shortDescription"`
		IsLive           bool   `json:"isLive"`
		IsUpcoming       bool   `json:"isUpcoming"`
		Thumbnail        struct {
			Thumbnails []struct {
				URL    string `json:"url"`
				Width  int    `json:"width"`
				Height int    `json:"height"`
			} `json:"thumbnails"`
		} `json:"thumbnail"`
	} `json:"videoDetails"`
	Microformat struct {
		Renderer struct {
			PublishDate string `json:"publishDate"`
			UploadDate  string `json:"uploadDate"`
			OwnerName   string `json:"ownerChannelName"`
		} `json:"playerMicroformatRenderer"`
	} `json:"microformat"`
	Captions struct {
		Renderer struct {
			Tracks []struct {
				BaseURL      string `json:"baseUrl"`
				Name         ytText `json:"name"`
				LanguageCode string `json:"languageCode"`
				Kind         string `json:"kind"`
			} `json:"captionTracks"`
		} `json:"playerCaptionsTracklistRenderer"`
	} `json:"captions"`
}

type ytClientProfile struct {
	name      string
	clientNum string
	ua        string
	ctx       map[string]any
}

var ytClients = []ytClientProfile{
	{
		name:      "VISIONOS",
		clientNum: "101",
		ua:        "Mozilla/5.0 (Macintosh; Intel Mac OS X 15_7_3) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0 Safari/605.1.15",
		ctx: map[string]any{
			"clientName":    "VISIONOS",
			"clientVersion": "1.02",
			"deviceMake":    "Apple",
			"deviceModel":   "RealityDevice17,1",
			"osName":        "visionOS",
			"osVersion":     "26.5.23O471",
			"hl":            "en",
			"gl":            "US",
			"userAgent":     "Mozilla/5.0 (Macintosh; Intel Mac OS X 15_7_3) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0 Safari/605.1.15",
		},
	},
	{
		name:      "ANDROID_VR",
		clientNum: "28",
		ua:        "com.google.android.apps.youtube.vr.oculus/1.60.19 (Linux; U; Android 12L; eureka-user Build/SQ3A.220605.009.A1) gzip",
		ctx: map[string]any{
			"clientName":        "ANDROID_VR",
			"clientVersion":     "1.60.19",
			"deviceMake":        "Oculus",
			"deviceModel":       "Quest 3",
			"androidSdkVersion": 32,
			"osName":            "Android",
			"osVersion":         "12L",
			"hl":                "en",
			"gl":                "US",
		},
	},
	{
		name:      "IOS",
		clientNum: "5",
		ua:        "com.google.ios.youtube/20.10.4 (iPhone16,2; U; CPU iOS 18_3_2 like Mac OS X;)",
		ctx: map[string]any{
			"clientName":    "IOS",
			"clientVersion": "20.10.4",
			"deviceMake":    "Apple",
			"deviceModel":   "iPhone16,2",
			"osName":        "iPhone",
			"osVersion":     "18.3.2.22D82",
			"hl":            "en",
			"gl":            "US",
		},
	},
	{
		name:      "TVHTML5_SIMPLY_EMBEDDED_PLAYER",
		clientNum: "85",
		ua:        netx.UserAgent,
		ctx: map[string]any{
			"clientName":    "TVHTML5_SIMPLY_EMBEDDED_PLAYER",
			"clientVersion": "2.0",
			"hl":            "en",
			"gl":            "US",
		},
	},
}

func ytPlayerAPI(ctx context.Context, x *Context, prof ytClientProfile, id, visitor string) (*ytPlayer, error) {
	client := map[string]any{}
	for k, v := range prof.ctx {
		client[k] = v
	}
	if visitor != "" {
		client["visitorData"] = visitor
	}
	payload := map[string]any{
		"context":        map[string]any{"client": client},
		"videoId":        id,
		"contentCheckOk": true,
		"racyCheckOk":    true,
	}
	if prof.name == "TVHTML5_SIMPLY_EMBEDDED_PLAYER" {
		payload["context"].(map[string]any)["thirdParty"] = map[string]any{"embedUrl": "https://www.youtube.com/"}
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, "POST", "https://www.youtube.com/youtubei/v1/player?prettyPrint=false", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", prof.ua)
	req.Header.Set("Origin", "https://www.youtube.com")
	req.Header.Set("X-YouTube-Client-Name", prof.clientNum)
	req.Header.Set("X-YouTube-Client-Version", prof.ctx["clientVersion"].(string))
	if visitor != "" {
		req.Header.Set("X-Goog-Visitor-Id", visitor)
	}
	resp, err := x.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, &netx.StatusError{Code: resp.StatusCode, URL: req.URL.String()}
	}
	var p ytPlayer
	if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
		return nil, err
	}
	return &p, nil
}

func ytHasDirectStreams(p *ytPlayer) bool {
	if p == nil {
		return false
	}
	if p.StreamingData.HLSManifestURL != "" {
		return true
	}
	for _, f := range append(p.StreamingData.Formats, p.StreamingData.AdaptiveFormats...) {
		if f.URL != "" && len(f.DRMFamilies) == 0 {
			return true
		}
	}
	return false
}

func youtubeVideo(ctx context.Context, x *Context, id string) (*media.Media, error) {
	page, err := ytPage(ctx, x, "https://www.youtube.com/watch?v="+id+"&hl=en&has_verified=1&bpctr=9999999999")
	if err != nil {
		return nil, err
	}
	var visitor string
	if m := reYTVisitor.FindSubmatch(page); m != nil {
		visitor = string(m[1])
	}
	var web ytPlayer
	jsonAfter(page, &web, "var ytInitialPlayerResponse = ", "ytInitialPlayerResponse = ")

	var (
		p       *ytPlayer
		usedUA  = ytVisionUA
		lastErr error
	)
	for i, prof := range ytClients {
		cand, cerr := ytPlayerAPI(ctx, x, prof, id, visitor)
		if cerr != nil {
			lastErr = cerr
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		// YouTube's bot check on the primary client can be a brief hiccup;
		// retry once after a short backoff before falling back to other clients.
		if i == 0 && cand.PlayabilityStatus.Status != "OK" && strings.Contains(cand.PlayabilityStatus.Reason, "bot") {
			t := time.NewTimer(time.Second)
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				return nil, ctx.Err()
			}
			if retryCand, rerr := ytPlayerAPI(ctx, x, prof, id, visitor); rerr == nil {
				cand = retryCand
			}
		}
		p = cand
		usedUA = prof.ua
		if cand.PlayabilityStatus.Status == "OK" && ytHasDirectStreams(cand) {
			break
		}
		if cand.PlayabilityStatus.Status == "LIVE_STREAM_OFFLINE" || cand.VideoDetails.IsUpcoming {
			break
		}
	}
	if (p == nil || p.PlayabilityStatus.Status != "OK" || !ytHasDirectStreams(p)) && web.PlayabilityStatus.Status == "OK" && ytHasDirectStreams(&web) {
		p = &web
		usedUA = ytWebUA
	}
	if p == nil {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("YouTube returned no player response")
	}
	ps := p.PlayabilityStatus
	if ps.Status != "OK" {
		reason := first(ps.Reason, web.PlayabilityStatus.Reason, ps.Status)
		switch {
		case p.VideoDetails.IsUpcoming || web.VideoDetails.IsUpcoming:
			return nil, fmt.Errorf("this live stream hasn't started yet")
		case strings.Contains(reason, "bot"):
			return nil, fmt.Errorf("YouTube asks this network to sign in to prove it's not a bot; pass --cookies with your youtube.com cookies")
		case strings.Contains(strings.ToLower(reason), "age"):
			return nil, fmt.Errorf("YouTube: %s; pass --cookies with the cookies of a signed-in account", reason)
		}
		return nil, fmt.Errorf("YouTube: %s", reason)
	}

	vd := p.VideoDetails
	if vd.Title == "" {
		vd = web.VideoDetails
	}
	m := &media.Media{
		ID: id, Site: "YouTube", Extractor: "youtube",
		Title:       vd.Title,
		Author:      first(vd.Author, web.Microformat.Renderer.OwnerName),
		Description: vd.ShortDescription,
		URL:         "https://www.youtube.com/watch?v=" + id,
		IsLive:      vd.IsLive,
	}
	m.Duration, _ = strconv.ParseFloat(vd.LengthSeconds, 64)
	if !m.IsLive && m.Description != "" {
		m.Chapters = parseDescriptionChapters(m.Description, m.Duration)
	}
	if mf := web.Microformat.Renderer; mf.PublishDate != "" || mf.UploadDate != "" {
		m.Date = parseDate(first(mf.PublishDate, mf.UploadDate))
	} else if mf := p.Microformat.Renderer; mf.PublishDate != "" {
		m.Date = parseDate(mf.PublishDate)
	}
	thumbs := vd.Thumbnail.Thumbnails
	if len(thumbs) == 0 {
		thumbs = web.VideoDetails.Thumbnail.Thumbnails
	}
	sort.Slice(thumbs, func(i, j int) bool { return thumbs[i].Width < thumbs[j].Width })
	if len(thumbs) > 0 {
		m.Thumbnail = strings.SplitN(thumbs[len(thumbs)-1].URL, "?", 2)[0]
	}

	headers := map[string]string{"User-Agent": usedUA, "Origin": "https://www.youtube.com", "Referer": "https://www.youtube.com/"}
	sd := p.StreamingData
	if m.IsLive && sd.HLSManifestURL != "" {
		fs, _, err := HLSFormats(ctx, x.Client, sd.HLSManifestURL, headers)
		if err != nil {
			return nil, err
		}
		m.Formats = fs
	} else {
		for _, f := range append(sd.Formats, sd.AdaptiveFormats...) {
			if f.URL == "" || len(f.DRMFamilies) > 0 {
				continue
			}
			m.Formats = append(m.Formats, ytToFormat(f, headers))
		}
		if len(m.Formats) == 0 && sd.HLSManifestURL != "" {
			if fs, _, err := HLSFormats(ctx, x.Client, sd.HLSManifestURL, headers); err == nil {
				m.Formats = fs
			}
		}
	}
	if len(m.Formats) == 0 {
		return nil, fmt.Errorf("YouTube offered no downloadable formats for this video")
	}

	caps := p.Captions.Renderer.Tracks
	if len(caps) == 0 {
		caps = web.Captions.Renderer.Tracks
	}
	for _, c := range caps {
		if c.BaseURL == "" {
			continue
		}
		cu := c.BaseURL
		if !strings.Contains(cu, "://") {
			cu = "https://www.youtube.com" + cu
		}
		cu = setQuery(cu, "fmt", "vtt")
		m.Subtitles = append(m.Subtitles, media.Subtitle{Lang: c.LanguageCode, Name: c.Name.String(), Ext: "vtt", URL: cu, Auto: c.Kind == "asr"})
	}
	return m, nil
}

func setQuery(raw, k, v string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	q.Set(k, v)
	u.RawQuery = q.Encode()
	return u.String()
}

func ytToFormat(f ytFormat, headers map[string]string) media.Format {
	mime, _, _ := strings.Cut(f.MimeType, ";")
	kind, container, _ := strings.Cut(mime, "/")
	codecs := ""
	if c := reYTCodecs.FindStringSubmatch(f.MimeType); c != nil {
		codecs = c[1]
	}
	mf := media.Format{
		ID: strconv.Itoa(f.Itag), Width: f.Width, Height: f.Height, FPS: f.FPS,
		URL: f.URL, Protocol: "https", Headers: headers,
		TBR: first64(f.AvgBitrate, f.Bitrate) / 1000,
	}
	mf.Size, _ = strconv.ParseInt(f.ContentLength, 10, 64)
	parts := strings.Split(codecs, ",")
	switch kind {
	case "audio":
		mf.VCodec, mf.ACodec = "none", strings.TrimSpace(parts[0])
		mf.ABR = mf.TBR
		mf.Ext = container
		if container == "mp4" {
			mf.Ext = "m4a"
		}
	default:
		mf.Ext = container
		mf.VCodec = strings.TrimSpace(parts[0])
		if len(parts) > 1 {
			mf.ACodec = strings.TrimSpace(parts[1])
		} else {
			mf.ACodec = "none"
		}
	}
	var notes []string
	if f.QualityLabel != "" && kind == "video" {
		notes = append(notes, f.QualityLabel)
	}
	if f.AudioTrack != nil {
		lang, _, _ := strings.Cut(f.AudioTrack.ID, ".")
		mf.Lang = lang
		n := f.AudioTrack.DisplayName
		if f.AudioTrack.AudioIsDefault {
			n += " original"
		}
		notes = append(notes, n)
	}
	if f.IsDRC {
		mf.ID += "-drc"
		notes = append(notes, "DRC")
	}
	mf.Note = strings.Join(notes, ", ")
	return mf
}

func first64(v ...float64) float64 {
	for _, f := range v {
		if f > 0 {
			return f
		}
	}
	return 0
}

// ---- playlists and channels -----------------------------------------------------

type ytListCtx struct {
	clientVersion, visitor, apiKey string
}

func youtubeList(ctx context.Context, x *Context, pageURL string) (*media.Media, error) {
	page, err := ytPage(ctx, x, pageURL)
	if err != nil {
		return nil, err
	}
	var data any
	if !jsonAfter(page, &data, "var ytInitialData = ", "ytInitialData = ", `window["ytInitialData"] = `) {
		return nil, fmt.Errorf("couldn't read this YouTube page")
	}
	lc := ytListCtx{clientVersion: "2.20260708.00.00"}
	if m := reYTClientV.FindSubmatch(page); m != nil {
		lc.clientVersion = string(m[1])
	}
	if m := reYTVisitor.FindSubmatch(page); m != nil {
		lc.visitor = string(m[1])
	}
	if m := reYTAPIKey.FindSubmatch(page); m != nil {
		lc.apiKey = string(m[1])
	}
	m := &media.Media{Site: "YouTube", Extractor: "youtube", IsPlaylist: true, URL: pageURL}
	m.Title, m.Author = ytListTitle(data)
	if m.Title == "" {
		m.Title = "YouTube playlist"
	}
	if strings.Contains(pageURL, "/videos") {
		m.Title = strings.TrimSuffix(m.Title, " - Videos") + " - Videos"
	} else if strings.Contains(pageURL, "/shorts") {
		m.Title += " - Shorts"
	} else if strings.Contains(pageURL, "/streams") {
		m.Title += " - Live"
	}
	if u, err := url.Parse(pageURL); err == nil {
		m.ID = first(u.Query().Get("list"), strings.Trim(u.Path, "/"))
	}
	seen := map[string]bool{}
	tokens := ytCollect(data, m, seen)
	for page := 0; len(tokens) > 0 && page < 200; page++ {
		if x.MaxItems > 0 && len(m.Entries) >= x.MaxItems {
			break
		}
		tok := tokens[0]
		cont, err := ytBrowse(ctx, x, lc, tok)
		if err != nil {
			break
		}
		tokens = ytCollect(cont, m, seen)
	}
	if len(m.Entries) == 0 {
		return nil, fmt.Errorf("this YouTube list has no videos")
	}
	return m, nil
}

func ytBrowse(ctx context.Context, x *Context, lc ytListCtx, token string) (any, error) {
	client := map[string]any{"clientName": "WEB", "clientVersion": lc.clientVersion, "hl": "en", "gl": "US"}
	if lc.visitor != "" {
		client["visitorData"] = lc.visitor
	}
	body, _ := json.Marshal(map[string]any{"context": map[string]any{"client": client}, "continuation": token})
	u := "https://www.youtube.com/youtubei/v1/browse?prettyPrint=false"
	req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", ytWebUA)
	req.Header.Set("Origin", "https://www.youtube.com")
	req.Header.Set("X-YouTube-Client-Name", "1")
	req.Header.Set("X-YouTube-Client-Version", lc.clientVersion)
	if lc.visitor != "" {
		req.Header.Set("X-Goog-Visitor-Id", lc.visitor)
	}
	resp, err := x.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, &netx.StatusError{Code: resp.StatusCode, URL: u}
	}
	var out any
	err = json.NewDecoder(resp.Body).Decode(&out)
	return out, err
}

func ytListTitle(data any) (title, author string) {
	walkMaps(data, func(k string, v map[string]any) bool {
		switch k {
		case "playlistMetadataRenderer", "channelMetadataRenderer":
			if t, _ := v["title"].(string); t != "" && title == "" {
				title = t
				if k == "channelMetadataRenderer" {
					author = t
				}
			}
		case "videoOwnerRenderer", "playlistHeaderRenderer":
			if author == "" {
				author = textOf(v["ownerText"])
			}
		}
		return true
	})
	return
}

// ytCollect adds every video in data to m and returns continuation tokens.
func ytCollect(data any, m *media.Media, seen map[string]bool) []string {
	var tokens []string
	add := func(id, title string, dur float64) {
		if id == "" || seen[id] || !reYTVideoID.MatchString(id) {
			return
		}
		seen[id] = true
		m.Entries = append(m.Entries, media.Entry{URL: "https://www.youtube.com/watch?v=" + id, ID: id, Title: title, Duration: dur})
	}
	walkMaps(data, func(k string, v map[string]any) bool {
		switch k {
		case "videoRenderer", "playlistVideoRenderer", "gridVideoRenderer", "compactVideoRenderer", "playlistPanelVideoRenderer", "reelItemRenderer":
			id, _ := v["videoId"].(string)
			dur := 0.0
			if s, ok := v["lengthSeconds"].(string); ok {
				dur, _ = strconv.ParseFloat(s, 64)
			} else if lt := textOf(v["lengthText"]); lt != "" {
				dur = clockSeconds(lt)
			}
			add(id, first(textOf(v["title"]), textOf(v["headline"])), dur)
			return false
		case "lockupViewModel":
			if t, _ := v["contentType"].(string); t == "LOCKUP_CONTENT_TYPE_VIDEO" {
				id, _ := v["contentId"].(string)
				add(id, lockupTitle(v), 0)
				return false
			}
		case "shortsLockupViewModel":
			id := ""
			walkMaps(v, func(k2 string, v2 map[string]any) bool {
				if k2 == "reelWatchEndpoint" {
					id, _ = v2["videoId"].(string)
					return false
				}
				return true
			})
			title := ""
			if om, ok := v["overlayMetadata"].(map[string]any); ok {
				title = textOf(om["primaryText"])
			}
			add(id, title, 0)
			return false
		case "continuationItemRenderer", "continuationItemViewModel":
			// The "load more" marker at the end of a list; filter chips also
			// carry continuation tokens but only reshuffle the same videos.
			walkMaps(map[string]any{"": v}, func(k2 string, v2 map[string]any) bool {
				if k2 == "continuationCommand" {
					if t, _ := v2["token"].(string); t != "" {
						tokens = append(tokens, t)
						return false
					}
				}
				return true
			})
			return false
		}
		return true
	})
	return tokens
}

func lockupTitle(v map[string]any) string {
	title := ""
	walkMaps(v, func(k string, w map[string]any) bool {
		if k == "lockupMetadataViewModel" {
			title = textOf(w["title"])
			return false
		}
		return true
	})
	return title
}

// walkMaps calls fn(key, object) for every object in v; fn returning false
// skips that object's children.
func walkMaps(v any, fn func(string, map[string]any) bool) {
	switch t := v.(type) {
	case map[string]any:
		for k, c := range t {
			if cm, ok := c.(map[string]any); ok {
				if !fn(k, cm) {
					continue
				}
			}
			walkMaps(c, fn)
		}
	case []any:
		for _, c := range t {
			walkMaps(c, fn)
		}
	}
}

func textOf(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case map[string]any:
		if s, ok := t["simpleText"].(string); ok {
			return s
		}
		if s, ok := t["content"].(string); ok {
			return s
		}
		if runs, ok := t["runs"].([]any); ok {
			var b strings.Builder
			for _, r := range runs {
				if rm, ok := r.(map[string]any); ok {
					s, _ := rm["text"].(string)
					b.WriteString(s)
				}
			}
			return b.String()
		}
	}
	return ""
}

func clockSeconds(s string) float64 {
	var total float64
	for _, p := range strings.Split(s, ":") {
		n, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil {
			return 0
		}
		total = total*60 + n
	}
	return total
}

var reYTChapter = regexp.MustCompile(`^\s*(?:[\(\[]?((?:\d{1,2}:)?\d{1,2}:\d{2})[\)\]]?)\s*[-–—:|]?\s*(.+?)\s*$`)

// parseDescriptionChapters extracts YouTube-style chapters ("0:00 Intro") from a description.
func parseDescriptionChapters(desc string, duration float64) []media.Chapter {
	type mark struct {
		t     float64
		title string
	}
	var marks []mark
	for _, line := range strings.Split(strings.ReplaceAll(desc, "\r\n", "\n"), "\n") {
		m := reYTChapter.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		t := clockSeconds(m[1])
		title := strings.TrimSpace(m[2])
		if title == "" {
			continue
		}
		if duration > 0 && t >= duration {
			continue
		}
		if len(marks) > 0 && t <= marks[len(marks)-1].t {
			continue
		}
		marks = append(marks, mark{t: t, title: title})
	}
	if len(marks) < 2 || marks[0].t > 5 {
		return nil
	}
	chapters := make([]media.Chapter, 0, len(marks))
	for i, mk := range marks {
		end := duration
		if i+1 < len(marks) {
			end = marks[i+1].t
		}
		if end <= mk.t {
			continue
		}
		chapters = append(chapters, media.Chapter{Start: mk.t, End: end, Title: mk.title})
	}
	if len(chapters) < 2 {
		return nil
	}
	return chapters
}
