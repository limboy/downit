package extract

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"downit/internal/media"
	"downit/internal/netx"
)

// postJSON sends a JSON body and decodes the JSON reply.
func postJSON(ctx context.Context, x *Context, u string, headers map[string]string, body, v any) error {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, val := range headers {
		req.Header.Set(k, val)
	}
	resp, err := x.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return &netx.StatusError{Code: resp.StatusCode, URL: u}
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(v)
}

var reTrailingLinks = regexp.MustCompile(`(\s*https?://\S+)+\s*$`)

func titleFromText(text, fallback string) string {
	t := strings.TrimSpace(strings.SplitN(text, "\n", 2)[0])
	t = strings.TrimSpace(reTrailingLinks.ReplaceAllString(t, ""))
	if r := []rune(t); len(r) > 90 {
		t = strings.TrimSpace(string(r[:90])) + "…"
	}
	if t == "" {
		return fallback
	}
	return t
}

// ---- X (Twitter) ------------------------------------------------------------------

var (
	reTweet    = regexp.MustCompile(`^/(?:[^/]+|i/web|i)/status(?:es)?/(\d+)`)
	reXVideoN  = regexp.MustCompile(`/video/(\d+)`)
	reXResPath = regexp.MustCompile(`/(\d+)x(\d+)/`)
)

const xEmbedOrigin = "https://platform.twitter.com"

var xSyndicationBase = "https://cdn.syndication.twimg.com/tweet-result"

var xSite = Site{
	Name:  "X",
	Reads: "posts with video or GIFs",
	Match: func(u *url.URL) bool {
		h := strings.TrimPrefix(strings.TrimPrefix(u.Hostname(), "www."), "mobile.")
		return (h == "x.com" || h == "twitter.com") && reTweet.MatchString(u.Path)
	},
	Extract: func(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
		id := reTweet.FindStringSubmatch(u.Path)[1]
		var t xTweet
		// X's embed syndication endpoint requires an ID-derived token, signature
		// query parameters, and the embed Origin header.
		headers := map[string]string{
			"Accept":  "application/json",
			"Origin":  xEmbedOrigin,
			"Referer": xEmbedOrigin + "/",
		}
		body, _, err := netx.Get(ctx, x.Client, xSyndicationURL(id), headers, 32<<20)
		if err != nil {
			var se *netx.StatusError
			if asStatusErr(err, &se) && se.Code == 404 {
				return nil, fmt.Errorf("this post doesn't exist, is private, or needs a signed-in account")
			}
			return nil, err
		}
		if err := json.Unmarshal(body, &t); err != nil {
			return nil, err
		}
		if t.Typename == "TweetTombstone" {
			return nil, fmt.Errorf("X hides this post from signed-out viewers")
		}
		src := &t
		if len(src.Media) == 0 && t.Quoted != nil && len(t.Quoted.Media) > 0 {
			src = t.Quoted
		}
		var videos []xMedia
		for _, md := range src.Media {
			if md.Type == "video" || md.Type == "animated_gif" {
				videos = append(videos, md)
			}
		}
		if len(videos) == 0 {
			return nil, fmt.Errorf("this post has no video")
		}
		which := 1
		if m := reXVideoN.FindStringSubmatch(u.Path); m != nil {
			which, _ = strconv.Atoi(m[1])
		}
		if which < 1 || which > len(videos) {
			which = 1
		}
		v := videos[which-1]
		m := &media.Media{
			ID: id, Site: "X", Extractor: "x",
			Title:       titleFromText(t.Text, "Video by @"+t.User.ScreenName),
			Author:      first(t.User.Name, t.User.ScreenName),
			Description: t.Text,
			Thumbnail:   v.MediaURL,
			Date:        parseDate(t.CreatedAt),
			Duration:    float64(v.VideoInfo.DurationMillis) / 1000,
			URL:         "https://x.com/" + first(t.User.ScreenName, "i") + "/status/" + id,
		}
		if len(videos) > 1 {
			m.Title += fmt.Sprintf(" (video %d of %d)", which, len(videos))
		}
		for i, va := range v.VideoInfo.Variants {
			switch {
			case strings.Contains(va.ContentType, "mpegurl"):
				if fs, subs, _, err := HLSExtract(ctx, x.Client, va.URL, nil); err == nil {
					m.Formats = append(m.Formats, fs...)
					m.Subtitles = append(m.Subtitles, subs...)
				}
			case strings.HasPrefix(va.ContentType, "video/"):
				f := media.Format{ID: fmt.Sprintf("http-%d", va.Bitrate/1000), Ext: "mp4", URL: va.URL, Protocol: "https", TBR: float64(va.Bitrate) / 1000, VCodec: "avc1", ACodec: "mp4a"}
				if r := reXResPath.FindStringSubmatch(va.URL); r != nil {
					f.Width, _ = strconv.Atoi(r[1])
					f.Height, _ = strconv.Atoi(r[2])
				}
				if v.Type == "animated_gif" {
					f.ACodec = "none"
				}
				if f.ID == "http-0" {
					f.ID = fmt.Sprintf("http-%d", i)
				}
				m.Formats = append(m.Formats, f)
			}
		}
		if len(m.Formats) == 0 {
			return nil, ErrNoMedia
		}
		return m, nil
	},
}

type xMedia struct {
	Type      string `json:"type"`
	MediaURL  string `json:"media_url_https"`
	VideoInfo struct {
		DurationMillis int `json:"duration_millis"`
		Variants       []struct {
			Bitrate     int    `json:"bitrate"`
			ContentType string `json:"content_type"`
			URL         string `json:"url"`
		} `json:"variants"`
	} `json:"video_info"`
}

type xTweet struct {
	Typename  string   `json:"__typename"`
	Text      string   `json:"text"`
	CreatedAt string   `json:"created_at"`
	Media     []xMedia `json:"mediaDetails"`
	User      struct {
		Name       string `json:"name"`
		ScreenName string `json:"screen_name"`
	} `json:"user"`
	Quoted *xTweet `json:"quoted_tweet"`
}

func xSyndicationURL(id string) string {
	var b strings.Builder
	b.WriteString(xSyndicationBase)
	b.WriteString("?id=")
	b.WriteString(url.QueryEscape(id))
	b.WriteString("&lang=en&token=")
	b.WriteString(url.QueryEscape(xSyndicationToken(id)))
	for _, kv := range xSyndicationSignature(id) {
		b.WriteByte('&')
		b.WriteString(url.QueryEscape(kv[0]))
		b.WriteByte('=')
		b.WriteString(url.QueryEscape(kv[1]))
	}
	return b.String()
}

func xSyndicationToken(id string) string {
	n, err := strconv.ParseFloat(id, 64)
	if err != nil {
		return ""
	}
	s := jsFloatToBase36((n / 1e15) * math.Pi)
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '0' && s[i] != '.' {
			out.WriteByte(s[i])
		}
	}
	return out.String()
}

// xSyndicationSignature computes the extra query parameters required by
// cdn.syndication.twimg.com/tweet-result, matching platform.twitter.com's embed JS.
func xSyndicationSignature(id string) [][2]string {
	var seed uint32 = 9
	const mult uint32 = 387420489 // 9^9
	for i := 0; i < len(id); i++ {
		seed = (seed ^ uint32(id[i])) * mult
	}
	seed ^= seed >> 9

	randF := func() float64 {
		seed += 0x6d2b79f5
		h := seed
		h = (h ^ (h >> 15)) * (h | 1)
		h ^= h + (h^(h>>7))*(h|61)
		return float64(h^(h>>14)) / 4294967296.0
	}
	randByte := func() int {
		return int(math.Floor(randF() * 256))
	}
	randRange := func(lo, hi int) float64 {
		v := float64(randByte()*(hi-lo))/255.0 + float64(lo)
		r, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'f', 2, 64), 64)
		return r
	}

	idNum, err := strconv.ParseFloat(id, 64)
	if err != nil {
		idNum = math.NaN()
	}

	var params [][2]string
	idx := map[string]int{}
	for i := 0; float64(i) < randRange(4, 10); i++ {
		rs := jsFloatToBase36(randF())
		name := ""
		if len(rs) > 2 {
			end := 8
			if len(rs) < end {
				end = len(rs)
			}
			name = rs[2:end]
		}
		prod := jsNumberString(idNum * float64(randByte()))
		take := int(math.Trunc(randRange(7, 15)))
		digits := prod
		if take < len(digits) {
			digits = digits[len(digits)-take:]
		}
		digits, _, _ = strings.Cut(digits, "e")
		if digits == "" {
			digits = "-1"
		}
		var rev strings.Builder
		rev.Grow(len(digits))
		for j := len(digits) - 1; j >= 0; j-- {
			if digits[j] != '0' {
				rev.WriteByte(digits[j])
			}
		}
		var val float64
		if rev.Len() > 0 {
			if parsed, perr := strconv.ParseFloat(rev.String(), 64); perr == nil {
				val = parsed
			} else {
				val = math.NaN()
			}
		}
		encoded := strings.Replace(jsFloatToBase36(val*math.Pi), ".", "8", 1)
		if pos, ok := idx[name]; ok {
			params[pos][1] = encoded
		} else {
			idx[name] = len(params)
			params = append(params, [2]string{name, encoded})
		}
	}
	return params
}

// jsNumberString formats a float64 identically to ECMAScript Number::toString(x, 10).
func jsNumberString(v float64) string {
	if math.IsNaN(v) {
		return "NaN"
	}
	if math.IsInf(v, 1) {
		return "Infinity"
	}
	if math.IsInf(v, -1) {
		return "-Infinity"
	}
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	raw := strconv.FormatFloat(v, 'e', -1, 64)
	mant, expStr, _ := strings.Cut(raw, "e")
	exp, _ := strconv.Atoi(expStr)
	digits := strings.Replace(mant, ".", "", 1)
	k := len(digits)
	n := exp + 1

	var out strings.Builder
	if neg {
		out.WriteByte('-')
	}
	switch {
	case k <= n && n <= 21:
		out.WriteString(digits)
		for i := k; i < n; i++ {
			out.WriteByte('0')
		}
	case 0 < n && n <= 21:
		out.WriteString(digits[:n])
		out.WriteByte('.')
		out.WriteString(digits[n:])
	case -6 < n && n <= 0:
		out.WriteString("0.")
		for i := 0; i < -n; i++ {
			out.WriteByte('0')
		}
		out.WriteString(digits)
	default:
		out.WriteByte(digits[0])
		if k > 1 {
			out.WriteByte('.')
			out.WriteString(digits[1:])
		}
		out.WriteByte('e')
		if n-1 >= 0 {
			out.WriteByte('+')
			out.WriteString(strconv.Itoa(n - 1))
		} else {
			out.WriteString(strconv.Itoa(n - 1))
		}
	}
	return out.String()
}

// jsFloatToBase36 formats a float64 identically to V8's DoubleToRadixCString(..., 36).
func jsFloatToBase36(v float64) string {
	const digits = "0123456789abcdefghijklmnopqrstuvwxyz"
	if math.IsNaN(v) {
		return "NaN"
	}
	if math.IsInf(v, 1) {
		return "Infinity"
	}
	if math.IsInf(v, -1) {
		return "-Infinity"
	}
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	integer := math.Floor(v)
	fraction := v - integer
	delta := 0.5 * (math.Nextafter(v, math.Inf(1)) - v)
	if delta < math.SmallestNonzeroFloat64 {
		delta = math.SmallestNonzeroFloat64
	}

	var frac []byte
	if fraction >= delta {
		for {
			fraction *= 36
			delta *= 36
			d := int(fraction)
			frac = append(frac, digits[d])
			fraction -= float64(d)
			if fraction > 0.5 || (fraction == 0.5 && (d&1) == 1) {
				if fraction+delta > 1 {
					carry := true
					for i := len(frac) - 1; i >= 0; i-- {
						c := frac[i]
						var dv int
						if c <= '9' {
							dv = int(c - '0')
						} else {
							dv = int(c-'a') + 10
						}
						if dv+1 < 36 {
							frac[i] = digits[dv+1]
							frac = frac[:i+1]
							carry = false
							break
						}
					}
					if carry {
						frac = nil
						integer += 1
					}
					break
				}
			}
			if fraction < delta {
				break
			}
		}
	}

	var intStr string
	if integer < (1 << 53) {
		intStr = strconv.FormatUint(uint64(integer), 36)
	} else {
		var rev []byte
		for integer >= 1 {
			rem := int(math.Mod(integer, 36))
			rev = append(rev, digits[rem])
			integer = math.Floor(integer / 36)
		}
		for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
			rev[i], rev[j] = rev[j], rev[i]
		}
		intStr = string(rev)
	}

	var out strings.Builder
	if neg {
		out.WriteByte('-')
	}
	out.WriteString(intStr)
	if len(frac) > 0 {
		out.WriteByte('.')
		out.Write(frac)
	}
	return out.String()
}

func asStatusErr(err error, target **netx.StatusError) bool {
	for err != nil {
		if se, ok := err.(*netx.StatusError); ok {
			*target = se
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// ---- TikTok ---------------------------------------------------------------------------

var reTikTok = regexp.MustCompile(`^/@[^/]+/(?:video|photo)/(\d+)|^/v/(\d+)|^/embed(?:/v2)?/(\d+)`)

var tiktokSite = Site{
	Name:  "TikTok",
	Reads: "videos",
	Match: func(u *url.URL) bool {
		h := strings.TrimPrefix(strings.TrimPrefix(u.Hostname(), "www."), "m.")
		return h == "tiktok.com" || h == "vm.tiktok.com" || h == "vt.tiktok.com"
	},
	Extract: extractTikTok,
}

func extractTikTok(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
	page := u.String()
	if m := reTikTok.FindStringSubmatch(u.Path); m != nil {
		if id := first(m[2], m[3]); id != "" {
			page = "https://www.tiktok.com/@_/video/" + id
		}
	}
	// A client of our own with a cookie jar: TikTok sets cookies on the page
	// and checks them on the video's CDN, and may first ask for a proof of work.
	jar, _ := cookiejar.New(nil)
	client := *x.Client
	client.Jar = jar
	home, _ := url.Parse("https://www.tiktok.com/")
	if x.Client.Jar != nil {
		jar.SetCookies(home, x.Client.Jar.Cookies(home))
	}
	fetch := func() ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, "GET", page, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept-Language", "en-US,en;q=0.9")
		for k, v := range bustHeaders(nil) {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req) // short links redirect to the video page
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return nil, &netx.StatusError{Code: resp.StatusCode, URL: page}
		}
		if resp.Request.URL.Path == "/login" {
			return nil, fmt.Errorf("TikTok asks to sign in for this video; pass --cookies with your tiktok.com cookies")
		}
		page = resp.Request.URL.String()
		return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	}
	var data struct {
		Scope map[string]json.RawMessage `json:"__DEFAULT_SCOPE__"`
	}
	const marker = `id="__UNIVERSAL_DATA_FOR_REHYDRATION__" type="application/json">`
	body, err := fetch()
	if err != nil {
		return nil, err
	}
	if !jsonAfter(body, &data, marker) {
		cookies, err := solveWAF(body)
		if err != nil {
			return nil, fmt.Errorf("TikTok's firewall stopped the request: %v", err)
		}
		var cs []*http.Cookie
		for k, v := range cookies {
			cs = append(cs, &http.Cookie{Name: k, Value: v, Path: "/", Domain: ".tiktok.com"})
		}
		jar.SetCookies(home, cs)
		if body, err = fetch(); err != nil {
			return nil, err
		}
		if !jsonAfter(body, &data, marker) {
			return nil, fmt.Errorf("couldn't read this TikTok page")
		}
		for k := range cookies { // the challenge cookies are single-use
			jar.SetCookies(home, []*http.Cookie{{Name: k, Value: "", Path: "/", Domain: ".tiktok.com", MaxAge: -1}})
		}
	}
	var cookies []string
	for _, c := range jar.Cookies(home) {
		cookies = append(cookies, c.Name+"="+c.Value)
	}
	var detail struct {
		StatusCode int    `json:"statusCode"`
		StatusMsg  string `json:"statusMsg"`
		ItemInfo   struct {
			Item struct {
				ID         string `json:"id"`
				Desc       string `json:"desc"`
				CreateTime any    `json:"createTime"`
				Author     struct {
					Nickname string `json:"nickname"`
					UniqueID string `json:"uniqueId"`
				} `json:"author"`
				Video struct {
					PlayAddr     string  `json:"playAddr"`
					DownloadAddr string  `json:"downloadAddr"`
					Duration     float64 `json:"duration"`
					Cover        string  `json:"cover"`
					Width        int     `json:"width"`
					Height       int     `json:"height"`
					BitrateInfo  []struct {
						GearName  string `json:"GearName"`
						Bitrate   int    `json:"Bitrate"`
						CodecType string `json:"CodecType"`
						PlayAddr  struct {
							URLList  []string `json:"UrlList"`
							Width    int      `json:"Width"`
							Height   int      `json:"Height"`
							DataSize any      `json:"DataSize"`
						} `json:"PlayAddr"`
					} `json:"bitrateInfo"`
					SubtitleInfos []struct {
						LanguageCodeName string `json:"LanguageCodeName"`
						URL              string `json:"Url"`
						Format           string `json:"Format"`
						Source           string `json:"Source"`
					} `json:"subtitleInfos"`
				} `json:"video"`
				ImagePost any `json:"imagePost"`
			} `json:"itemStruct"`
		} `json:"itemInfo"`
	}
	raw := data.Scope["webapp.video-detail"]
	if len(raw) == 0 || json.Unmarshal(raw, &detail) != nil {
		return nil, fmt.Errorf("couldn't read this TikTok page")
	}
	it := detail.ItemInfo.Item
	if it.ID == "" {
		return nil, fmt.Errorf("TikTok: %s", first(detail.StatusMsg, "this video is unavailable"))
	}
	if it.ImagePost != nil && it.Video.PlayAddr == "" {
		return nil, fmt.Errorf("this TikTok post is a photo slideshow, not a video")
	}
	headers := map[string]string{"Referer": "https://www.tiktok.com/", "Cookie": strings.Join(cookies, "; ")}
	m := &media.Media{
		ID: it.ID, Site: "TikTok", Extractor: "tiktok",
		Title:       titleFromText(it.Desc, "TikTok by @"+it.Author.UniqueID),
		Author:      first(it.Author.Nickname, it.Author.UniqueID),
		Description: it.Desc,
		Thumbnail:   it.Video.Cover,
		Duration:    it.Video.Duration,
		URL:         "https://www.tiktok.com/@" + it.Author.UniqueID + "/video/" + it.ID,
	}
	if ts, err := strconv.ParseInt(fmt.Sprint(it.CreateTime), 10, 64); err == nil && ts > 0 {
		m.Date = time.Unix(ts, 0)
	}
	seen := map[string]bool{}
	for _, b := range it.Video.BitrateInfo {
		if len(b.PlayAddr.URLList) == 0 {
			continue
		}
		vc := "avc1"
		if strings.Contains(b.CodecType, "265") || strings.Contains(b.CodecType, "bytevc1") {
			vc = "hvc1"
		}
		id := strings.ToLower(first(b.GearName, strconv.Itoa(b.Bitrate)))
		if seen[id] {
			continue
		}
		seen[id] = true
		size, _ := strconv.ParseInt(fmt.Sprint(b.PlayAddr.DataSize), 10, 64)
		m.Formats = append(m.Formats, media.Format{ID: id, Ext: "mp4", Width: b.PlayAddr.Width, Height: b.PlayAddr.Height,
			TBR: float64(b.Bitrate) / 1000, Size: size, VCodec: vc, ACodec: "mp4a", URL: b.PlayAddr.URLList[0], Protocol: "https", Headers: headers})
	}
	if len(m.Formats) == 0 && it.Video.PlayAddr != "" {
		m.Formats = append(m.Formats, media.Format{ID: "play", Ext: "mp4", Width: it.Video.Width, Height: it.Video.Height,
			VCodec: "avc1", ACodec: "mp4a", URL: it.Video.PlayAddr, Protocol: "https", Headers: headers})
	}
	if len(m.Formats) == 0 {
		return nil, ErrNoMedia
	}
	subSeen := map[string]bool{}
	for _, si := range it.Video.SubtitleInfos {
		if si.URL == "" || si.LanguageCodeName == "" || subSeen[si.LanguageCodeName] {
			continue
		}
		subSeen[si.LanguageCodeName] = true
		ext := "vtt"
		if strings.Contains(strings.ToLower(si.Format), "srt") {
			ext = "srt"
		}
		m.Subtitles = append(m.Subtitles, media.Subtitle{
			Lang: si.LanguageCodeName,
			Ext:  ext,
			URL:  si.URL,
			Auto: strings.EqualFold(si.Source, "ASR") || strings.EqualFold(si.Source, "MT"),
		})
	}
	return m, nil
}

// ---- Twitch ---------------------------------------------------------------------------

var (
	reTwitchClip = regexp.MustCompile(`^/(?:[^/]+/clip/)?([A-Za-z0-9_-]{8,})/?$`)
	reTwitchVOD  = regexp.MustCompile(`^/(?:[^/]+/)?(?:videos?|v)/(\d+)`)
	reTwitchUser = regexp.MustCompile(`^/([A-Za-z0-9_]{3,25})/?$`)
)

var twitchSite = Site{
	Name:  "Twitch",
	Reads: "live channels, clips and VODs",
	Match: func(u *url.URL) bool {
		h := strings.TrimPrefix(strings.TrimPrefix(u.Hostname(), "www."), "m.")
		switch h {
		case "clips.twitch.tv":
			return reTwitchClip.MatchString(u.Path)
		case "twitch.tv":
			return strings.Contains(u.Path, "/clip/") || reTwitchVOD.MatchString(u.Path) || reTwitchUser.MatchString(u.Path)
		}
		return false
	},
	Extract: extractTwitch,
}

const twitchClientID = "kimne78kx3ncx6brgo4mv6wki5h1ko" // the web player's public ID

func twitchGQL(ctx context.Context, x *Context, query string, v any) error {
	var r struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := postJSON(ctx, x, "https://gql.twitch.tv/gql", map[string]string{"Client-ID": twitchClientID}, map[string]string{"query": query}, &r); err != nil {
		return err
	}
	if len(r.Errors) > 0 {
		return fmt.Errorf("Twitch: %s", r.Errors[0].Message)
	}
	return json.Unmarshal(r.Data, v)
}

const twitchTokenParams = `params: {platform: "web", playerBackend: "mediaplayer", playerType: "site"}`

func extractTwitch(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
	h := strings.TrimPrefix(u.Hostname(), "www.")
	switch {
	case h == "clips.twitch.tv" || strings.Contains(u.Path, "/clip/"):
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		slug := parts[len(parts)-1]
		if slug == "" || slug == "clip" {
			return nil, ErrNoMedia
		}
		return twitchClip(ctx, x, slug)
	case reTwitchVOD.MatchString(u.Path):
		return twitchVOD(ctx, x, reTwitchVOD.FindStringSubmatch(u.Path)[1])
	default:
		return twitchLive(ctx, x, strings.ToLower(reTwitchUser.FindStringSubmatch(u.Path)[1]))
	}
}

func twitchClip(ctx context.Context, x *Context, slug string) (*media.Media, error) {
	var d struct {
		Clip *struct {
			Title           string  `json:"title"`
			DurationSeconds float64 `json:"durationSeconds"`
			CreatedAt       string  `json:"createdAt"`
			ThumbnailURL    string  `json:"thumbnailURL"`
			Broadcaster     struct {
				DisplayName string `json:"displayName"`
			} `json:"broadcaster"`
			VideoQualities []struct {
				Quality   string  `json:"quality"`
				FrameRate float64 `json:"frameRate"`
				SourceURL string  `json:"sourceURL"`
			} `json:"videoQualities"`
			Token struct {
				Signature string `json:"signature"`
				Value     string `json:"value"`
			} `json:"playbackAccessToken"`
		} `json:"clip"`
	}
	q := fmt.Sprintf(`{ clip(slug: %q) { title durationSeconds createdAt thumbnailURL broadcaster { displayName } videoQualities { quality frameRate sourceURL } playbackAccessToken(%s) { signature value } } }`, slug, twitchTokenParams)
	if err := twitchGQL(ctx, x, q, &d); err != nil {
		return nil, err
	}
	if d.Clip == nil {
		return nil, fmt.Errorf("this clip doesn't exist")
	}
	c := d.Clip
	m := &media.Media{ID: slug, Site: "Twitch", Extractor: "twitch", Title: c.Title, Author: c.Broadcaster.DisplayName,
		Duration: c.DurationSeconds, Date: parseDate(c.CreatedAt), Thumbnail: c.ThumbnailURL, URL: "https://clips.twitch.tv/" + slug}
	for _, vq := range c.VideoQualities {
		height, _ := strconv.Atoi(vq.Quality)
		su := vq.SourceURL + "?sig=" + url.QueryEscape(c.Token.Signature) + "&token=" + url.QueryEscape(c.Token.Value)
		m.Formats = append(m.Formats, media.Format{ID: vq.Quality + "p", Ext: "mp4", Height: height, FPS: vq.FrameRate, VCodec: "avc1", ACodec: "mp4a", URL: su, Protocol: "https"})
	}
	if len(m.Formats) == 0 {
		return nil, ErrNoMedia
	}
	return m, nil
}

func twitchVOD(ctx context.Context, x *Context, id string) (*media.Media, error) {
	var d struct {
		Video *struct {
			Title         string  `json:"title"`
			LengthSeconds float64 `json:"lengthSeconds"`
			CreatedAt     string  `json:"createdAt"`
			Thumb         string  `json:"previewThumbnailURL"`
			Description   string  `json:"description"`
			Owner         struct {
				DisplayName string `json:"displayName"`
			} `json:"owner"`
		} `json:"video"`
		Token struct {
			Signature string `json:"signature"`
			Value     string `json:"value"`
		} `json:"videoPlaybackAccessToken"`
	}
	q := fmt.Sprintf(`{ video(id: %q) { title lengthSeconds createdAt description previewThumbnailURL(width: 1280, height: 720) owner { displayName } } videoPlaybackAccessToken(id: %q, %s) { signature value } }`, id, id, twitchTokenParams)
	if err := twitchGQL(ctx, x, q, &d); err != nil {
		return nil, err
	}
	if d.Video == nil {
		return nil, fmt.Errorf("this video doesn't exist or is for subscribers only")
	}
	hlsURL := "https://usher.ttvnw.net/vod/" + id + ".m3u8?allow_source=true&allow_audio_only=true&playlist_include_framerate=true&player=twitchweb&sig=" +
		url.QueryEscape(d.Token.Signature) + "&token=" + url.QueryEscape(d.Token.Value)
	fs, subs, live, err := HLSExtract(ctx, x.Client, hlsURL, nil)
	if err != nil {
		var se *netx.StatusError
		if asStatusErr(err, &se) && se.Code == 403 {
			return nil, fmt.Errorf("this Twitch video is for subscribers only")
		}
		return nil, err
	}
	v := d.Video
	return &media.Media{ID: "v" + id, Site: "Twitch", Extractor: "twitch", Title: v.Title, Author: v.Owner.DisplayName, Description: v.Description,
		Duration: v.LengthSeconds, Date: parseDate(v.CreatedAt), Thumbnail: v.Thumb, URL: "https://www.twitch.tv/videos/" + id,
		Formats: twitchFormats(fs), Subtitles: subs, IsLive: live}, nil
}

func twitchLive(ctx context.Context, x *Context, login string) (*media.Media, error) {
	var d struct {
		User *struct {
			DisplayName string `json:"displayName"`
			Stream      *struct {
				ID        string `json:"id"`
				CreatedAt string `json:"createdAt"`
				Preview   string `json:"previewImageURL"`
			} `json:"stream"`
			Broadcast struct {
				Title string `json:"title"`
			} `json:"broadcastSettings"`
		} `json:"user"`
		Token struct {
			Signature string `json:"signature"`
			Value     string `json:"value"`
		} `json:"streamPlaybackAccessToken"`
	}
	q := fmt.Sprintf(`{ user(login: %q) { displayName stream { id createdAt previewImageURL(width: 1280, height: 720) } broadcastSettings { title } } streamPlaybackAccessToken(channelName: %q, %s) { signature value } }`, login, login, twitchTokenParams)
	if err := twitchGQL(ctx, x, q, &d); err != nil {
		return nil, err
	}
	if d.User == nil {
		return nil, fmt.Errorf("there's no Twitch channel %q", login)
	}
	if d.User.Stream == nil {
		return nil, fmt.Errorf("%s isn't live right now", d.User.DisplayName)
	}
	hlsURL := "https://usher.ttvnw.net/api/channel/hls/" + login + ".m3u8?allow_source=true&allow_audio_only=true&fast_bread=true&playlist_include_framerate=true&player=twitchweb&sig=" +
		url.QueryEscape(d.Token.Signature) + "&token=" + url.QueryEscape(d.Token.Value)
	fs, _, err := HLSFormats(ctx, x.Client, hlsURL, nil)
	if err != nil {
		return nil, err
	}
	s := d.User.Stream
	return &media.Media{ID: s.ID, Site: "Twitch", Extractor: "twitch", Title: first(d.User.Broadcast.Title, d.User.DisplayName+" live"),
		Author: d.User.DisplayName, Date: parseDate(s.CreatedAt), Thumbnail: s.Preview, URL: "https://www.twitch.tv/" + login,
		Formats: twitchFormats(fs), IsLive: true}, nil
}

// twitchFormats marks Twitch's audio-only rendition, which it lists as a stream.
func twitchFormats(fs []media.Format) []media.Format {
	for i := range fs {
		if strings.Contains(fs[i].URL, "audio_only") || (fs[i].Height == 0 && strings.HasPrefix(fs[i].ACodec, "mp4a") && fs[i].VCodec == "") {
			fs[i].VCodec, fs[i].Ext = "none", "m4a"
		}
	}
	sort.SliceStable(fs, func(i, j int) bool { return fs[i].Height > fs[j].Height })
	return fs
}
