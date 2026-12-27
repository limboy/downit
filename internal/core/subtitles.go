package core

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"downit/internal/ff"
	"downit/internal/hls"
	"downit/internal/media"
	"downit/internal/netx"
	"downit/internal/store"
	"downit/internal/ui"
)

// PickSubtitle finds the best track for a language: written ones before
// automatic, exact language before a regional variant.
// Special value "auto" picks the original or first automatic caption.
func PickSubtitle(m *media.Media, lang string) *media.Subtitle {
	lang = strings.ToLower(strings.TrimSpace(lang))
	if lang == "" {
		return nil
	}
	if lang == "auto" {
		var best *media.Subtitle
		for i := range m.Subtitles {
			s := &m.Subtitles[i]
			if !s.Auto {
				continue
			}
			l := strings.ToLower(s.Lang)
			if strings.HasSuffix(l, "-orig") {
				return s
			}
			if best == nil || strings.HasPrefix(l, "en") {
				best = s
			}
		}
		return best
	}
	var best *media.Subtitle
	score := 0
	for i := range m.Subtitles {
		s := &m.Subtitles[i]
		l := strings.ToLower(s.Lang)
		sc := 0
		switch {
		case l == lang:
			sc = 4
		case strings.HasPrefix(l, lang+"-") || strings.HasPrefix(l, lang+"_"):
			sc = 2
		default:
			continue
		}
		if !s.Auto {
			sc += 4
		}
		if strings.HasSuffix(l, "-orig") {
			sc++
		}
		if sc > score {
			best, score = s, sc
		}
	}
	return best
}

type pickedSub struct {
	lang string
	sub  *media.Subtitle
}

// PickSubtitles resolves a list of requested languages ("all", "auto", or codes).
func PickSubtitles(m *media.Media, reqLangs []string) []pickedSub {
	if len(m.Subtitles) == 0 || len(reqLangs) == 0 {
		return nil
	}
	var out []pickedSub
	seen := map[string]bool{}
	add := func(lang string, s *media.Subtitle) {
		if s == nil {
			return
		}
		key := strings.ToLower(lang)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, pickedSub{lang: lang, sub: s})
	}
	for _, raw := range reqLangs {
		l := strings.TrimSpace(raw)
		if l == "" {
			continue
		}
		if strings.EqualFold(l, "all") {
			addedWritten := false
			for i := range m.Subtitles {
				s := &m.Subtitles[i]
				if !s.Auto {
					add(s.Lang, s)
					addedWritten = true
				}
			}
			// If a video only offers automatic captions, fall back to its original/primary auto track.
			if !addedWritten {
				if s := PickSubtitle(m, "auto"); s != nil {
					add(s.Lang, s)
				}
			}
			continue
		}
		if strings.EqualFold(l, "auto") {
			if s := PickSubtitle(m, "auto"); s != nil {
				add(s.Lang, s)
			}
			continue
		}
		if s := PickSubtitle(m, l); s != nil {
			add(l, s)
		}
	}
	return out
}

// FetchSubtitleBody downloads a subtitle track, expanding HLS VTT playlists if needed.
func FetchSubtitleBody(ctx context.Context, client *http.Client, sub *media.Subtitle, headers map[string]string) ([]byte, error) {
	body, resp, err := netx.Get(ctx, client, sub.URL, headers, 16<<20)
	if err != nil {
		return nil, err
	}
	text := string(body)
	if !strings.HasPrefix(strings.TrimSpace(text), "#EXTM3U") {
		return body, nil
	}
	final := sub.URL
	if resp != nil && resp.Request != nil {
		final = resp.Request.URL.String()
	}
	if hls.IsMaster(text) {
		master, err := hls.ParseMaster(final, text)
		if err != nil || len(master.Variants) == 0 {
			return body, nil
		}
		body, resp, err = netx.Get(ctx, client, master.Variants[0].URL, headers, 16<<20)
		if err != nil {
			return nil, err
		}
		text = string(body)
		if resp != nil && resp.Request != nil {
			final = resp.Request.URL.String()
		}
	}
	pl, err := hls.ParseMedia(final, text)
	if err != nil || len(pl.Segments) == 0 {
		return body, nil
	}
	parts := make([]string, len(pl.Segments))
	workers := 6
	if workers > len(pl.Segments) {
		workers = len(pl.Segments)
	}
	ch := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range ch {
				if ctx.Err() != nil {
					continue
				}
				sb, _, err := netx.Get(ctx, client, pl.Segments[idx].URL, headers, 4<<20)
				if err != nil {
					continue
				}
				parts[idx] = stripVTTHeader(string(sb))
			}
		}()
	}
feed:
	for i := range pl.Segments {
		select {
		case ch <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(ch)
	wg.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var out strings.Builder
	out.WriteString("WEBVTT\n\n")
	for _, cues := range parts {
		if cues != "" {
			out.WriteString(cues)
			if !strings.HasSuffix(cues, "\n\n") {
				out.WriteString("\n\n")
			}
		}
	}
	return []byte(out.String()), nil
}

func stripVTTHeader(s string) string {
	s = strings.TrimPrefix(s, "\ufeff")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	i := 0
	if i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "WEBVTT") {
		i++
		for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
			i++
		}
		for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
			i++
		}
	}
	return strings.TrimSpace(strings.Join(lines[i:], "\n"))
}

// ConvertSubtitle converts between VTT, SRT, and Bilibili JSON ("bcc").
func ConvertSubtitle(data []byte, fromExt, toExt string) ([]byte, string) {
	from := strings.ToLower(strings.TrimPrefix(fromExt, "."))
	to := strings.ToLower(strings.TrimPrefix(toExt, "."))
	if from == "" {
		from = "vtt"
	}
	if to == "" {
		to = from
	}
	if from == "bcc" {
		cues := parseBCC(data)
		if to == "srt" {
			return []byte(formatSRT(cues)), "srt"
		}
		return []byte(formatVTT(cues)), "vtt"
	}
	if from == to {
		return data, from
	}
	switch {
	case from == "vtt" && to == "srt":
		cues := parseVTT(string(data))
		return []byte(formatSRT(cues)), "srt"
	case from == "srt" && to == "vtt":
		cues := parseSRT(string(data))
		return []byte(formatVTT(cues)), "vtt"
	}
	return data, from
}

type subCue struct {
	start string // normalized HH:MM:SS.mmm
	end   string // normalized HH:MM:SS.mmm
	text  string
}

var (
	reVTTInline = regexp.MustCompile(`<[^>]*>`)
	reArrow     = regexp.MustCompile(`^(\S+)\s+-->\s+(\S+)`)
)

func normTimestamp(t string) string {
	t = strings.TrimSpace(strings.ReplaceAll(t, ",", "."))
	// MM:SS.mmm -> 00:MM:SS.mmm
	if strings.Count(t, ":") == 1 {
		t = "00:" + t
	}
	if dot := strings.IndexByte(t, '.'); dot < 0 {
		t += ".000"
	} else {
		frac := t[dot+1:]
		for len(frac) < 3 {
			frac += "0"
		}
		t = t[:dot+1] + frac[:3]
	}
	return t
}

func parseVTT(s string) []subCue {
	s = strings.TrimPrefix(s, "\ufeff")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	blocks := strings.Split(s, "\n\n")
	var cues []subCue
	for _, b := range blocks {
		b = strings.TrimSpace(b)
		if b == "" || strings.HasPrefix(b, "WEBVTT") || strings.HasPrefix(b, "NOTE") || strings.HasPrefix(b, "STYLE") || strings.HasPrefix(b, "REGION") {
			continue
		}
		lines := strings.Split(b, "\n")
		ti := -1
		for i, l := range lines {
			if strings.Contains(l, "-->") {
				ti = i
				break
			}
		}
		if ti < 0 || ti+1 >= len(lines) {
			continue
		}
		m := reArrow.FindStringSubmatch(strings.TrimSpace(lines[ti]))
		if m == nil {
			continue
		}
		var textLines []string
		for _, l := range lines[ti+1:] {
			clean := strings.TrimSpace(html.UnescapeString(reVTTInline.ReplaceAllString(l, "")))
			if clean != "" {
				textLines = append(textLines, clean)
			}
		}
		text := strings.Join(textLines, "\n")
		if text == "" {
			continue
		}
		start, end := normTimestamp(m[1]), normTimestamp(m[2])
		// Collapse duplicate consecutive cues produced by rolling auto-captions.
		if n := len(cues); n > 0 && cues[n-1].text == text && cues[n-1].end == start {
			cues[n-1].end = end
			continue
		}
		cues = append(cues, subCue{start: start, end: end, text: text})
	}
	return cues
}

func parseSRT(s string) []subCue {
	s = strings.TrimPrefix(s, "\ufeff")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var cues []subCue
	for _, b := range strings.Split(s, "\n\n") {
		b = strings.TrimSpace(b)
		if b == "" {
			continue
		}
		lines := strings.Split(b, "\n")
		ti := -1
		for i, l := range lines {
			if strings.Contains(l, "-->") {
				ti = i
				break
			}
		}
		if ti < 0 || ti+1 >= len(lines) {
			continue
		}
		m := reArrow.FindStringSubmatch(strings.TrimSpace(lines[ti]))
		if m == nil {
			continue
		}
		text := strings.TrimSpace(strings.Join(lines[ti+1:], "\n"))
		if text == "" {
			continue
		}
		cues = append(cues, subCue{start: normTimestamp(m[1]), end: normTimestamp(m[2]), text: text})
	}
	return cues
}

func parseBCC(data []byte) []subCue {
	var bcc struct {
		Body []struct {
			From    float64 `json:"from"`
			To      float64 `json:"to"`
			Content string  `json:"content"`
		} `json:"body"`
	}
	if json.Unmarshal(data, &bcc) != nil {
		return nil
	}
	var cues []subCue
	for _, item := range bcc.Body {
		text := strings.TrimSpace(item.Content)
		if text == "" {
			continue
		}
		cues = append(cues, subCue{
			start: formatSecTimestamp(item.From),
			end:   formatSecTimestamp(item.To),
			text:  text,
		})
	}
	return cues
}

func formatSecTimestamp(sec float64) string {
	if sec < 0 {
		sec = 0
	}
	ms := int64(sec*1000 + 0.5)
	h := ms / 3600000
	ms %= 3600000
	m := ms / 60000
	ms %= 60000
	s := ms / 1000
	ms %= 1000
	return fmt.Sprintf("%02d:%02d:%02d.%03d", h, m, s, ms)
}

func formatSRT(cues []subCue) string {
	var b strings.Builder
	for i, c := range cues {
		b.WriteString(strconv.Itoa(i + 1))
		b.WriteByte('\n')
		b.WriteString(strings.ReplaceAll(c.start, ".", ","))
		b.WriteString(" --> ")
		b.WriteString(strings.ReplaceAll(c.end, ".", ","))
		b.WriteByte('\n')
		b.WriteString(c.text)
		b.WriteString("\n\n")
	}
	return b.String()
}

func formatVTT(cues []subCue) string {
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	for _, c := range cues {
		b.WriteString(c.start)
		b.WriteString(" --> ")
		b.WriteString(c.end)
		b.WriteByte('\n')
		b.WriteString(c.text)
		b.WriteString("\n\n")
	}
	return b.String()
}

// safeSubLang sanitizes a subtitle language tag before using it in a file name.
func safeSubLang(lang string) string {
	s := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, strings.TrimSpace(lang))
	s = strings.Trim(s, "_-")
	if s == "" {
		return "und"
	}
	if len(s) > 32 {
		s = s[:32]
	}
	return s
}

func (r *Runner) subtitles(ctx context.Context, task int, m *media.Media, stem, target string, audio bool) []ff.SubFile {
	if len(r.subLangs) == 0 || (audio && !r.O.SubsOnly) || len(m.Subtitles) == 0 {
		return nil
	}
	picked := PickSubtitles(m, r.subLangs)
	if len(picked) == 0 {
		return nil
	}
	r.Rep.Emit(ui.Event{Kind: "process", Task: task, Stage: "Downloading subtitles"})
	var out []ff.SubFile
	for _, ps := range picked {
		body, err := FetchSubtitleBody(ctx, r.Client, ps.sub, m.Headers)
		if err != nil {
			continue
		}
		data, ext := ConvertSubtitle(body, ps.sub.Ext, r.subFormat)
		lang := safeSubLang(ps.lang)
		p := stem + "." + lang + "." + ext
		if os.WriteFile(p, data, 0o644) == nil {
			out = append(out, ff.SubFile{Path: p, Lang: lang})
		}
	}
	return out
}

func (r *Runner) downloadSubsOnly(ctx context.Context, task int, t Target, m *media.Media, began time.Time) (Result, error) {
	if len(m.Subtitles) == 0 {
		return Result{}, fmt.Errorf("this video has no subtitles")
	}
	picked := PickSubtitles(m, r.subLangs)
	if len(picked) == 0 {
		var have []string
		seen := map[string]bool{}
		for _, s := range m.Subtitles {
			if !seen[s.Lang] {
				seen[s.Lang] = true
				have = append(have, s.Lang)
			}
		}
		return Result{}, fmt.Errorf("no matching subtitles (%s); available: %s", strings.Join(r.subLangs, ", "), strings.Join(have, ", "))
	}

	_, dir, stem := r.outputPaths(t, m, "subs")
	firstExt := r.subFormat
	if firstExt == "" {
		firstExt = "vtt"
	}
	firstPath := stem + "." + safeSubLang(picked[0].lang) + "." + firstExt

	if r.S.SkipExisting && !r.O.Force && exists(firstPath) {
		fi, _ := os.Stat(firstPath)
		var size int64
		if fi != nil {
			size = fi.Size()
		}
		r.Rep.Emit(ui.Event{Kind: "done", Task: task, URL: t.URL, Title: m.Title, Path: firstPath, Size: size, Skipped: true})
		return Result{URL: t.URL, Title: m.Title, Path: firstPath, Size: size, Skipped: true}, nil
	}

	r.Rep.Emit(ui.Event{Kind: "info", Task: task, URL: t.URL, Title: m.Title, Site: m.Site, Quality: "subs", Ext: firstExt, Path: firstPath, Thumbnail: m.Thumbnail})
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Result{}, err
	}

	r.Rep.Emit(ui.Event{Kind: "process", Task: task, Stage: "Downloading subtitles"})
	var saved []string
	var totalSize int64
	var lastErr error
	for _, ps := range picked {
		body, err := FetchSubtitleBody(ctx, r.Client, ps.sub, m.Headers)
		if err != nil {
			lastErr = err
			continue
		}
		data, ext := ConvertSubtitle(body, ps.sub.Ext, firstExt)
		p := stem + "." + safeSubLang(ps.lang) + "." + ext
		if err := os.WriteFile(p, data, 0o644); err != nil {
			lastErr = err
			continue
		}
		if r.S.DateFiles && !m.Date.IsZero() {
			_ = os.Chtimes(p, m.Date, m.Date)
		}
		saved = append(saved, p)
		totalSize += int64(len(data))
	}
	if len(saved) == 0 {
		if lastErr != nil {
			return Result{}, lastErr
		}
		return Result{}, fmt.Errorf("couldn't download any subtitles")
	}

	primary := saved[0]
	note := ""
	if len(saved) > 1 {
		note = fmt.Sprintf("%d subtitle files", len(saved))
	}
	secs := time.Since(began).Seconds()
	_ = store.AddDownload(store.Download{ID: m.ID, URL: t.URL, Title: m.Title, Site: m.Site, Author: m.Author, Quality: "subs", Thumb: m.Thumbnail,
		Path: primary, Size: totalSize, Seconds: secs, Status: "done", Source: r.O.Source})
	r.Rep.Emit(ui.Event{Kind: "done", Task: task, URL: t.URL, Title: m.Title, Quality: "subs", Path: primary, Size: totalSize, Seconds: secs, Note: note})
	return Result{URL: t.URL, Title: m.Title, Path: primary, Size: totalSize}, nil
}

// Unused import guard for filepath.
var _ = filepath.Base
