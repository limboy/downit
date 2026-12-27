package extract

import (
	"context"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"downit/internal/dash"
	"downit/internal/hls"
	"downit/internal/media"
	"downit/internal/netx"
)

// Direct handles a link to a media file or an HLS playlist.
func Direct(ctx context.Context, x *Context, u *url.URL, title string) (*media.Media, error) {
	name := path.Base(u.Path)
	if t, err := url.PathUnescape(name); err == nil {
		name = t
	}
	m := &media.Media{
		Title:     title,
		Extractor: "direct",
		URL:       u.String(),
		ID:        strings.TrimSuffix(name, path.Ext(name)),
		Headers:   x.Headers,
	}
	if m.Title == "" {
		m.Title = m.ID
	}
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(u.Path), "."))
	if ext == "m3u8" {
		fs, subs, live, err := HLSExtract(ctx, x.Client, u.String(), x.Headers)
		if err != nil {
			return nil, err
		}
		m.Formats, m.Subtitles, m.IsLive = fs, subs, live
		return m, nil
	}
	if ext == "mpd" {
		fs, dur, live, err := DASHExtract(ctx, x.Client, u.String(), x.Headers)
		if err != nil {
			return nil, err
		}
		m.Formats, m.Duration, m.IsLive = fs, dur, live
		return m, nil
	}
	size, ctype, err := probe(ctx, x.Client, u.String(), x.Headers)
	if err != nil {
		return nil, err
	}
	if strings.Contains(ctype, "mpegurl") {
		fs, subs, live, err := HLSExtract(ctx, x.Client, u.String(), x.Headers)
		if err != nil {
			return nil, err
		}
		m.Formats, m.Subtitles, m.IsLive = fs, subs, live
		return m, nil
	}
	if strings.Contains(ctype, "dash+xml") {
		fs, dur, live, err := DASHExtract(ctx, x.Client, u.String(), x.Headers)
		if err != nil {
			return nil, err
		}
		m.Formats, m.Duration, m.IsLive = fs, dur, live
		return m, nil
	}
	if ext == "" || !media.MediaExts[ext] {
		ext = extFromType(ctype)
	}
	f := media.Format{ID: "0", Ext: ext, URL: u.String(), Protocol: "https", Size: size}
	if media.AudioExts[ext] || strings.HasPrefix(ctype, "audio/") {
		f.VCodec = "none"
	}
	m.Formats = []media.Format{f}
	return m, nil
}

// probe asks for the first byte to learn the size and type.
func probe(ctx context.Context, c *http.Client, u string, headers map[string]string) (int64, string, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return 0, "", err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Range", "bytes=0-0")
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	resp.Body.Close()
	if resp.StatusCode >= 400 {
		return 0, "", &netx.StatusError{Code: resp.StatusCode, URL: u}
	}
	size := resp.ContentLength
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		if i := strings.LastIndexByte(cr, '/'); i >= 0 {
			size, _ = strconv.ParseInt(cr[i+1:], 10, 64)
		}
	} else if resp.StatusCode == 206 {
		size = 0
	}
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return size, ct, nil
}

func extFromType(ct string) string {
	switch ct {
	case "video/mp4":
		return "mp4"
	case "video/webm":
		return "webm"
	case "video/quicktime":
		return "mov"
	case "video/x-matroska":
		return "mkv"
	case "audio/mpeg":
		return "mp3"
	case "audio/mp4", "audio/x-m4a", "audio/aac":
		return "m4a"
	case "audio/ogg":
		return "ogg"
	case "audio/flac":
		return "flac"
	case "audio/wav", "audio/x-wav":
		return "wav"
	case "audio/webm":
		return "weba"
	case "video/mp2t":
		return "ts"
	}
	return "mp4"
}

// DASHExtract reads an MPEG-DASH manifest (.mpd) and lists its formats.
func DASHExtract(ctx context.Context, c *http.Client, u string, headers map[string]string) ([]media.Format, float64, bool, error) {
	body, resp, err := netx.Get(ctx, c, u, headers, 8<<20)
	if err != nil {
		return nil, 0, false, err
	}
	final := u
	if resp != nil && resp.Request != nil {
		final = resp.Request.URL.String()
	}
	return dash.Parse(final, body, headers)
}

// HLSFormats reads an HLS playlist and lists one format per stream.
func HLSFormats(ctx context.Context, c *http.Client, u string, headers map[string]string) ([]media.Format, bool, error) {
	fs, _, live, err := HLSExtract(ctx, c, u, headers)
	return fs, live, err
}

// HLSExtract reads an HLS playlist and lists its formats and subtitle renditions.
func HLSExtract(ctx context.Context, c *http.Client, u string, headers map[string]string) ([]media.Format, []media.Subtitle, bool, error) {
	body, resp, err := netx.Get(ctx, c, u, headers, 4<<20)
	if err != nil {
		return nil, nil, false, err
	}
	final := resp.Request.URL.String()
	text := string(body)
	if !hls.IsMaster(text) {
		p, err := hls.ParseMedia(final, text)
		if err != nil {
			return nil, nil, false, err
		}
		return []media.Format{{ID: "hls", Ext: "mp4", URL: final, Protocol: "m3u8", Headers: headers}}, nil, !p.Ended, nil
	}
	m, err := hls.ParseMaster(final, text)
	if err != nil {
		return nil, nil, false, err
	}
	var out []media.Format
	var subs []media.Subtitle
	seen := map[string]int{}
	uniq := func(id string) string {
		seen[id]++
		if n := seen[id]; n > 1 {
			return fmt.Sprintf("%s-%d", id, n)
		}
		return id
	}
	audioURL := map[string]bool{}
	for _, r := range m.Renditions {
		if r.URL == "" {
			continue
		}
		if r.Type == "SUBTITLES" {
			lang := first(r.Language, slug(r.Name), "und")
			ext := "vtt"
			if pu, perr := url.Parse(r.URL); perr == nil {
				if e := strings.ToLower(strings.TrimPrefix(path.Ext(pu.Path), ".")); e == "srt" || e == "vtt" {
					ext = e
				}
			}
			subs = append(subs, media.Subtitle{Lang: lang, Name: r.Name, Ext: ext, URL: r.URL})
			continue
		}
		if r.Type != "AUDIO" {
			continue
		}
		audioURL[r.GroupID] = true
		name := r.Name
		if name == "" {
			name = r.Language
		}
		id := "hls-audio"
		if name != "" {
			id += "-" + slug(name)
		}
		note := r.Name
		if r.Default {
			note = strings.TrimSpace(note + " default")
		}
		out = append(out, media.Format{ID: uniq(id), Ext: "m4a", VCodec: "none", ACodec: "mp4a", URL: r.URL, Protocol: "m3u8", Headers: headers, Note: note, Lang: r.Language})
	}
	// When a group offers the same audio at several bitrates, the variant's
	// codec list tells which one; mark the higher-bandwidth group's audio better.
	for _, v := range m.Variants {
		vc, ac := media.Codecs(v.Codecs)
		f := media.Format{Ext: "mp4", Width: v.Width, Height: v.Height, FPS: v.FPS, URL: v.URL, Protocol: "m3u8", Headers: headers, TBR: float64(v.Bandwidth) / 1000}
		f.VCodec, f.ACodec = vc, ac
		if v.Codecs != "" && vc == "" && v.Height == 0 {
			f.VCodec = "none"
			f.Ext = "m4a"
		}
		if v.Codecs != "" && vc != "" && ac == "" {
			f.ACodec = "none" // the codec list says there's no sound
		}
		if audioURL[v.AudioGroup] && f.VCodec != "none" {
			f.ACodec = "none"
		}
		id := fmt.Sprintf("hls-%d", v.Bandwidth/1000)
		if v.Height > 0 {
			id = fmt.Sprintf("hls-%dp", v.Height)
		}
		f.ID = uniq(id)
		out = append(out, f)
	}
	live := false
	if len(m.Variants) > 0 {
		if b, r, err := netx.Get(ctx, c, m.Variants[0].URL, headers, 4<<20); err == nil {
			if p, err := hls.ParseMedia(r.Request.URL.String(), string(b)); err == nil && !p.Ended {
				live = true
			}
		}
	}
	return out, subs, live, nil
}

func slug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '_':
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}
