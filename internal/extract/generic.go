package extract

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"mime"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"downit/internal/media"
	"downit/internal/netx"
)

var (
	reMeta     = regexp.MustCompile(`(?is)<meta\b[^>]*>`)
	reAttr     = regexp.MustCompile(`(?is)([a-z][a-z0-9:_-]*)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`)
	reTitle    = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reVideoTag = regexp.MustCompile(`(?is)<(?:video|audio|source)\b[^>]*>`)
	reTrackTag = regexp.MustCompile(`(?is)<track\b[^>]*>`)
	reLDJSON   = regexp.MustCompile(`(?is)<script[^>]+application/ld\+json[^>]*>(.*?)</script>`)
	reMediaURL = regexp.MustCompile(`(?i)(?:https?:)?//[^\s"'<>\\()]+?\.(?:m3u8|mpd|mp4|webm|m4a|mp3|mov)(?:\?[^\s"'<>\\()]*)?`)
	reHeight   = regexp.MustCompile(`(?i)(?:^|[^0-9])(2160|1440|1080|720|540|480|360|240|144)p?(?:[^0-9]|$)`)
)

func attrs(tag string) map[string]string {
	out := map[string]string{}
	for _, m := range reAttr.FindAllStringSubmatch(tag, -1) {
		v := m[2] + m[3] + m[4]
		out[strings.ToLower(m[1])] = html.UnescapeString(v)
	}
	return out
}

// Generic reads an ordinary web page for a video it shows plainly.
func Generic(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
	body, resp, err := netx.Get(ctx, x.Client, u.String(), x.Headers, 6<<20)
	if err != nil {
		return nil, err
	}
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "video/") || strings.HasPrefix(ct, "audio/") || strings.Contains(ct, "mpegurl") || strings.Contains(ct, "dash+xml") {
		return Direct(ctx, x, resp.Request.URL, "")
	}
	page := resp.Request.URL
	text := string(body)

	meta := map[string]string{}
	for _, tag := range reMeta.FindAllString(text, -1) {
		a := attrs(tag)
		key := a["property"]
		if key == "" {
			key = a["name"]
		}
		if key == "" || a["content"] == "" {
			continue
		}
		key = strings.ToLower(key)
		if _, ok := meta[key]; !ok {
			meta[key] = a["content"]
		}
	}
	m := &media.Media{Extractor: "generic", URL: u.String()}
	m.Title = first(meta["og:title"], meta["twitter:title"])
	if m.Title == "" {
		if t := reTitle.FindStringSubmatch(text); t != nil {
			m.Title = strings.TrimSpace(html.UnescapeString(t[1]))
		}
	}
	m.Description = first(meta["og:description"], meta["description"])
	m.Thumbnail = abs(page, first(meta["og:image:secure_url"], meta["og:image"], meta["twitter:image"]))
	m.Author = first(meta["article:author"], meta["author"], meta["og:site_name"])
	if s := meta["og:site_name"]; s != "" {
		m.Site = s
	}
	if d := first(meta["article:published_time"], meta["og:video:release_date"], meta["date"]); d != "" {
		m.Date = parseDate(d)
	}

	var cands []string
	add := func(s string) {
		s = strings.NewReplacer(
			`\/`, "/",
			`\u002F`, "/",
			`\u002f`, "/",
			`\u0026`, "&",
			`\u003d`, "=",
			`\u003D`, "=",
			"&amp;", "&",
		).Replace(strings.TrimSpace(s))
		if s == "" || strings.HasPrefix(s, "blob:") || strings.HasPrefix(s, "data:") {
			return
		}
		s = abs(page, s)
		for _, c := range cands {
			if c == s {
				return
			}
		}
		cands = append(cands, s)
	}
	videoType := meta["og:video:type"]
	for _, k := range []string{"og:video:secure_url", "og:video:url", "og:video", "twitter:player:stream", "og:audio:secure_url", "og:audio"} {
		if v := meta[k]; v != "" && !strings.Contains(videoType, "html") && looksMedia(v) {
			add(v)
		}
	}
	for _, tag := range reVideoTag.FindAllString(text, -1) {
		a := attrs(tag)
		if src := first(a["src"], a["data-src"]); src != "" {
			add(src)
		}
	}
	for _, tag := range reTrackTag.FindAllString(text, -1) {
		a := attrs(tag)
		kind := strings.ToLower(a["kind"])
		if kind != "" && kind != "subtitles" && kind != "captions" {
			continue
		}
		src := first(a["src"], a["data-src"])
		if src == "" {
			continue
		}
		su := abs(page, src)
		ext := "vtt"
		if pu, err := url.Parse(su); err == nil {
			if e := strings.ToLower(strings.TrimPrefix(path.Ext(pu.Path), ".")); e == "srt" || e == "vtt" || e == "ttml" {
				ext = e
			}
		}
		m.Subtitles = append(m.Subtitles, media.Subtitle{
			Lang: first(a["srclang"], "und"),
			Name: a["label"],
			Ext:  ext,
			URL:  su,
		})
	}
	for _, block := range reLDJSON.FindAllStringSubmatch(text, -1) {
		var v any
		if json.Unmarshal([]byte(block[1]), &v) == nil {
			walkLD(v, func(obj map[string]any) {
				if s, _ := obj["contentUrl"].(string); s != "" && looksMedia(s) {
					add(s)
					if m.Title == "" {
						m.Title, _ = obj["name"].(string)
					}
					if d, _ := obj["uploadDate"].(string); d != "" && m.Date.IsZero() {
						m.Date = parseDate(d)
					}
				}
			})
		}
	}
	if len(cands) == 0 {
		unescaped := strings.NewReplacer(
			`\/`, "/",
			`\u002F`, "/",
			`\u002f`, "/",
			`\u0026`, "&",
			`\u003d`, "=",
			`\u003D`, "=",
			"&amp;", "&",
		).Replace(text)
		for _, s := range reMediaURL.FindAllString(unescaped, 40) {
			add(s)
		}
	}
	if len(cands) > 12 {
		cands = cands[:12]
	}
	headers := map[string]string{"Referer": page.String()}
	for i, c := range cands {
		cu, err := url.Parse(c)
		if err != nil {
			continue
		}
		if strings.HasSuffix(strings.ToLower(cu.Path), ".m3u8") {
			fs, subs, live, err := HLSExtract(ctx, x.Client, c, headers)
			if err != nil {
				continue
			}
			m.Formats = append(m.Formats, fs...)
			m.Subtitles = append(m.Subtitles, subs...)
			m.IsLive = m.IsLive || live
			continue
		}
		if strings.HasSuffix(strings.ToLower(cu.Path), ".mpd") {
			fs, dur, live, err := DASHExtract(ctx, x.Client, c, headers)
			if err != nil {
				continue
			}
			m.Formats = append(m.Formats, fs...)
			if m.Duration == 0 && dur > 0 {
				m.Duration = dur
			}
			m.IsLive = m.IsLive || live
			continue
		}
		size, ct, err := probe(ctx, x.Client, c, headers)
		if err != nil || strings.HasPrefix(ct, "text/") || strings.HasPrefix(ct, "image/") {
			continue
		}
		if strings.Contains(ct, "mpegurl") {
			if fs, subs, live, err := HLSExtract(ctx, x.Client, c, headers); err == nil {
				m.Formats = append(m.Formats, fs...)
				m.Subtitles = append(m.Subtitles, subs...)
				m.IsLive = m.IsLive || live
			}
			continue
		}
		if strings.Contains(ct, "dash+xml") {
			if fs, dur, live, err := DASHExtract(ctx, x.Client, c, headers); err == nil {
				m.Formats = append(m.Formats, fs...)
				if m.Duration == 0 && dur > 0 {
					m.Duration = dur
				}
				m.IsLive = m.IsLive || live
			}
			continue
		}
		ext := strings.ToLower(strings.TrimPrefix(path.Ext(cu.Path), "."))
		if !media.MediaExts[ext] {
			ext = extFromType(ct)
		}
		f := media.Format{ID: fmt.Sprintf("generic-%d", i), Ext: ext, URL: c, Protocol: "https", Headers: headers, Size: size}
		if media.AudioExts[ext] || strings.HasPrefix(ct, "audio/") {
			f.VCodec = "none"
		}
		if h := reHeight.FindStringSubmatch(cu.Path); h != nil {
			f.Height, _ = strconv.Atoi(h[1])
		}
		m.Formats = append(m.Formats, f)
	}
	if len(m.Formats) == 0 {
		return nil, ErrNoMedia
	}
	return m, nil
}

func looksMedia(s string) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(u.Path), "."))
	return media.MediaExts[ext] || ext == ""
}

func walkLD(v any, fn func(map[string]any)) {
	switch t := v.(type) {
	case map[string]any:
		fn(t)
		for _, c := range t {
			walkLD(c, fn)
		}
	case []any:
		for _, c := range t {
			walkLD(c, fn)
		}
	}
}

func first(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func abs(base *url.URL, ref string) string {
	if ref == "" {
		return ""
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return base.ResolveReference(r).String()
}

func parseDate(s string) time.Time {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05Z0700", "2006-01-02T15:04:05", "2006-01-02", "20060102"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
