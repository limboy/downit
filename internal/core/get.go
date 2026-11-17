package core

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"downit/internal/config"
	"downit/internal/download"
	"downit/internal/extract"
	"downit/internal/ff"
	"downit/internal/media"
	"downit/internal/naming"
	"downit/internal/netx"
	"downit/internal/sponsor"
	"downit/internal/store"
	"downit/internal/ui"
)

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func extOf(p string) string { return strings.TrimPrefix(strings.ToLower(filepath.Ext(p)), ".") }

type part struct {
	path   string
	format media.Format
}

// download fetches and finishes one item.
func (r *Runner) download(ctx context.Context, task int, t Target, m *media.Media, began time.Time) (Result, error) {
	if m.IsLive && r.O.NoLive {
		return Result{}, fmt.Errorf("live streams can't be recorded here")
	}
	sel, err := media.Select(m, media.SelectOptions{Audio: r.audio, MaxHeight: r.maxH, IDs: r.O.Formats, PreferH264: r.S.PreferH264, CanMerge: r.ffmpeg != ""})
	if err != nil {
		return Result{}, err
	}
	audio := r.audio || sel.Quality == "audio"
	target := r.target
	if audio && !ff.AudioOnly(target) && r.O.To == "" {
		target = r.S.AudioFormat
	}
	note := sel.Note
	if r.ffmpeg == "" && len(sel.Formats) == 1 {
		nat := sel.Formats[0].Ext
		if sel.Formats[0].Protocol == "m3u8" {
			nat = "ts"
		}
		if nat != target {
			note = joinNote(note, fmt.Sprintf("saved as .%s; FFmpeg would make it .%s (run `downit ffmpeg install`)", nat, target))
			target = nat
		}
	}

	vars := naming.Vars{Title: m.Title, Site: m.Site, Author: m.Author, Quality: sel.Quality, ID: m.ID, Playlist: t.Playlist, Index: t.Index, Date: m.Date}
	root := r.O.Output
	if root == "" {
		root = r.S.Folder
	}
	root = config.ExpandHome(root)
	if a, err := filepath.Abs(root); err == nil {
		root = a
	}
	mediaServer := r.O.MediaServer || r.S.MediaServer
	var dir, base, showDir string
	if mediaServer {
		showDir, dir, base = naming.MediaServer(root, vars)
	} else {
		tpl := r.O.Name
		if tpl == "" {
			tpl = r.S.Name
		}
		if t.Playlist != "" && r.S.PlaylistFolders {
			tpl = "{playlist}/" + tpl
		}
		if r.S.SiteFolders {
			tpl = "{site}/" + tpl
		}
		rel := naming.Render(tpl, vars)
		dir, base = filepath.Join(root, filepath.Dir(rel)), filepath.Base(rel)
	}
	stem := filepath.Join(dir, base)
	final := stem + "." + target

	if r.S.SkipExisting && !r.O.Force && !m.IsLive {
		skipped := ""
		if exists(final) {
			skipped = final
		} else if d := store.FindDone(m.Site, m.ID, sel.Quality); d != nil && extOf(d.Path) == target && !r.partial() {
			skipped = d.Path
		}
		if skipped != "" {
			fi, _ := os.Stat(skipped)
			var size int64
			if fi != nil {
				size = fi.Size()
			}
			r.Rep.Emit(ui.Event{Kind: "done", Task: task, URL: t.URL, Title: m.Title, Path: skipped, Size: size, Skipped: true})
			return Result{URL: t.URL, Title: m.Title, Path: skipped, Size: size, Skipped: true}, nil
		}
	}

	r.Rep.Emit(ui.Event{Kind: "info", Task: task, URL: t.URL, Title: m.Title, Site: m.Site, Quality: sel.Quality, Ext: target, Path: final, Live: m.IsLive, Note: note})
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Result{}, err
	}

	parts, err := r.fetch(ctx, task, m, sel, stem)
	stoppedLive := false
	if err != nil {
		return Result{}, err
	}
	post := ctx
	if ctx.Err() != nil && m.IsLive {
		// The recording was stopped with Ctrl-C and saved; finish the file
		// unless a second Ctrl-C asks to throw it away.
		stoppedLive = true
		var cancel context.CancelFunc
		post, cancel = context.WithCancel(context.Background())
		defer cancel()
		go func() {
			if r.Discard != nil {
				select {
				case <-r.Discard:
					cancel()
				case <-post.Done():
				}
			}
		}()
	}

	path, err := r.finish(post, task, m, sel, parts, stem, target, audio, &final)
	if err != nil {
		if stoppedLive { // a second Ctrl-C threw the recording away
			removeTemps(stem)
		}
		return Result{}, err
	}

	// Pictures, subtitles beside the file, media-server notes, dates.
	if mediaServer {
		nfo := filepath.Join(showDir, "tvshow.nfo")
		if !exists(nfo) {
			_ = os.WriteFile(nfo, []byte(naming.TVShowNFO(filepath.Base(showDir), m.Site)), 0o644)
		}
		_ = os.WriteFile(stem+".nfo", []byte(naming.EpisodeNFO(vars, m.Description)), 0o644)
	}
	if r.S.DateFiles && !m.Date.IsZero() {
		_ = os.Chtimes(path, m.Date, m.Date)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return Result{}, err
	}
	secs := time.Since(began).Seconds()
	_ = store.AddDownload(store.Download{ID: m.ID, URL: t.URL, Title: m.Title, Site: m.Site, Author: m.Author, Quality: sel.Quality,
		Path: path, Size: fi.Size(), Seconds: secs, Status: "done", Source: r.O.Source, Partial: r.partial()})
	if stoppedLive {
		r.Rep.Emit(ui.Event{Kind: "stopped", Task: task, URL: t.URL, Title: m.Title, Path: path, Size: fi.Size()})
		return Result{URL: t.URL, Title: m.Title, Path: path, Size: fi.Size(), Stopped: true}, nil
	}
	r.Rep.Emit(ui.Event{Kind: "done", Task: task, URL: t.URL, Title: m.Title, Quality: sel.Quality, Path: path, Size: fi.Size(), Seconds: secs})
	return Result{URL: t.URL, Title: m.Title, Path: path, Size: fi.Size()}, nil
}

// partial reports whether downloads keep only part of the media.
func (r *Runner) partial() bool { return r.section != nil || r.sponsorMode == "remove" }

func joinNote(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

// watch reports progress until stop is called.
func (r *Runner) watch(task int, progs []*download.Progress) func() {
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		type sample struct {
			t time.Time
			n int64
		}
		var window []sample
		tk := time.NewTicker(200 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stop:
				return
			case now := <-tk.C:
				var done, total int64
				unknown, live := false, false
				var liveSecs float64
				for _, p := range progs {
					d, t := p.Estimate()
					done += d
					if t == 0 {
						unknown = true
					}
					total += t
					if p.Live.Load() {
						live = true
						if s := float64(p.LiveMillis.Load()) / 1000; s > liveSecs {
							liveSecs = s
						}
					}
				}
				window = append(window, sample{now, done})
				for len(window) > 1 && now.Sub(window[0].t) > 3*time.Second {
					window = window[1:]
				}
				var speed int64
				if dt := now.Sub(window[0].t).Seconds(); dt > 0.3 {
					speed = int64(float64(done-window[0].n) / dt)
				}
				e := ui.Event{Kind: "progress", Task: task, Downloaded: done, Speed: speed, Fraction: -1, Live: live, LiveSeconds: liveSecs}
				if !unknown && total > 0 && !live {
					e.Total = total
					e.Fraction = float64(done) / float64(total)
					if speed > 0 {
						e.ETA = int(float64(total-done)/float64(speed) + 0.5)
					}
				}
				r.Rep.Emit(e)
			}
		}
	}()
	return func() { close(stop); wg.Wait() }
}

func (r *Runner) conns() int {
	if r.S.Connections < 1 {
		return 1
	}
	return r.S.Connections
}

// fetch downloads the selected formats into temporary files beside stem.
func (r *Runner) fetch(ctx context.Context, task int, m *media.Media, sel media.Selection, stem string) ([]part, error) {
	delegate := false
	for _, f := range sel.Formats {
		if strings.HasPrefix(f.Protocol, "yt-dlp:") {
			delegate = true
		}
	}
	if !delegate {
		parts, err := r.fetchNative(ctx, task, sel, stem)
		if err == nil || ctx.Err() != nil || errors.Is(err, download.ErrDRM) {
			return parts, err
		}
		if m.Extractor != "yt-dlp" || extract.YtDlpPath() == "" {
			return nil, err
		}
		// The site refused Downit's own requests; let yt-dlp try with its
		// site-specific handling.
		for _, p := range parts {
			cleanPart(p.path)
		}
	}
	ids := make([]string, len(sel.Formats))
	for i, f := range sel.Formats {
		ids[i] = f.ID
	}
	p := &download.Progress{}
	stop := r.watch(task, []*download.Progress{p})
	path, err := download.YtDlp(ctx, r.X, m.URL, strings.Join(ids, "+"), stem+".ytdlp", r.ffmpeg, r.rate, r.conns(), p)
	stop()
	if err != nil {
		return nil, err
	}
	return []part{{path: path, format: media.Format{Ext: extOf(path)}}}, nil
}

// removeTemps deletes the working files of one download (stem.f…, stem.step…).
func removeTemps(stem string) {
	dir, base := filepath.Dir(stem), filepath.Base(stem)
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		n := e.Name()
		if strings.HasPrefix(n, base+".f") || strings.HasPrefix(n, base+".step") || strings.HasPrefix(n, base+".thumb.") {
			os.RemoveAll(filepath.Join(dir, n))
		}
	}
}

func cleanPart(p string) {
	os.Remove(p + ".part")
	os.Remove(p + ".part.json")
	os.RemoveAll(p + ".part.d")
}

func safeID(id string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, id)
}

func (r *Runner) fetchNative(ctx context.Context, task int, sel media.Selection, stem string) ([]part, error) {
	parts := make([]part, len(sel.Formats))
	progs := make([]*download.Progress, len(sel.Formats))
	for i, f := range sel.Formats {
		ext := f.Ext
		if f.Protocol == "m3u8" {
			ext = "hls"
		}
		if ext == "" {
			ext = "bin"
		}
		parts[i] = part{path: stem + ".f" + safeID(f.ID) + "." + ext, format: f}
		progs[i] = &download.Progress{}
	}
	stop := r.watch(task, progs)
	defer stop()
	errs := make([]error, len(parts))
	var wg sync.WaitGroup
	for i := range parts {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := &parts[i]
			if fi, err := os.Stat(p.path); err == nil { // finished in an earlier run
				progs[i].Total.Store(fi.Size())
				progs[i].Downloaded.Store(fi.Size())
				return
			}
			job := &download.Job{URL: p.format.URL, Headers: p.format.Headers, Dest: p.path, Client: r.Client, Limiter: r.limiter,
				Conns: r.conns(), Progress: progs[i], Discard: r.Discard}
			if p.format.Protocol == "m3u8" {
				var fmp4 bool
				fmp4, errs[i] = download.HLS(ctx, job)
				if errs[i] == nil {
					// Name the file after what it holds.
					ext := "ts"
					if fmp4 {
						ext = "mp4"
					}
					np := strings.TrimSuffix(p.path, ".hls") + "." + ext
					if err := os.Rename(p.path, np); err == nil {
						p.path = np
					}
				}
			} else {
				errs[i] = download.HTTP(ctx, job)
			}
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return parts, err
		}
	}
	return parts, nil
}

// finish merges, cuts, converts, tags and moves the file into place.
func (r *Runner) finish(ctx context.Context, task int, m *media.Media, sel media.Selection, parts []part, stem, target string, audio bool, final *string) (string, error) {
	cur := parts[0].path
	n := 0
	step := func(stage, ext string, fn func(in, out string) error) error {
		r.Rep.Emit(ui.Event{Kind: "process", Task: task, Stage: stage})
		n++
		out := fmt.Sprintf("%s.step%d.%s", stem, n, ext)
		if err := fn(cur, out); err != nil {
			os.Remove(out)
			return err
		}
		os.Remove(cur)
		cur = out
		return nil
	}

	if r.ffmpeg == "" {
		if len(parts) > 1 {
			return "", fmt.Errorf("joining video and sound needs FFmpeg; run `downit ffmpeg install`")
		}
		*final = strings.TrimSuffix(*final, filepath.Ext(*final)) + "." + extOf(cur)
		r.subtitles(ctx, task, m, stem, "", audio)
		r.placeCover(r.thumbnail(ctx, m, stem, ""), stem)
		return *final, replace(cur, *final)
	}

	if len(parts) == 2 {
		ext := target
		if ff.AudioOnly(ext) {
			ext = "mkv"
		}
		video, aud := parts[0].path, parts[1].path
		if !parts[0].format.HasVideo() {
			video, aud = aud, video
		}
		if err := step("Merging", ext, func(in, out string) error { return ff.Merge(ctx, r.ffmpeg, video, aud, out) }); err != nil {
			return "", err
		}
		os.Remove(parts[1].path)
		os.Remove(parts[0].path)
	}
	if r.section != nil {
		s := *r.section
		if err := step("Cutting", extOf(cur), func(in, out string) error { return ff.Cut(ctx, r.ffmpeg, in, out, s[0], s[1]) }); err != nil {
			return "", err
		}
	}
	if r.sponsorMode != "" && m.Site == "YouTube" && m.ID != "" {
		r.sponsors(ctx, task, m, &cur, step)
	}
	if extOf(cur) != target {
		stage := "Converting"
		if ff.AudioOnly(target) && !ff.AudioOnly(extOf(cur)) {
			stage = "Extracting audio"
		}
		if err := step(stage, target, func(in, out string) error { return ff.Convert(ctx, r.ffmpeg, in, out) }); err != nil {
			return "", err
		}
	}
	subs := r.subtitles(ctx, task, m, stem, target, audio)
	if len(subs) > 0 && r.S.EmbedSubs && !audio {
		if err := step("Adding subtitles", target, func(in, out string) error { return ff.EmbedSubs(ctx, r.ffmpeg, in, out, subs) }); err == nil {
			for _, s := range subs {
				os.Remove(s.Path)
			}
		}
	}
	cover := ""
	if r.S.Metadata || r.S.Thumbnail || r.O.MediaServer || r.S.MediaServer {
		cover = r.thumbnail(ctx, m, stem, r.ffmpeg)
	}
	if r.S.Metadata {
		meta := map[string]string{"title": m.Title, "artist": m.Author, "comment": m.URL}
		if !m.Date.IsZero() {
			meta["date"] = m.Date.Format("2006-01-02")
		}
		if d := m.Description; d != "" {
			if rs := []rune(d); len(rs) > 1000 {
				d = string(rs[:1000])
			}
			meta["description"] = d
		}
		useCover := ""
		if audio || target == "mkv" {
			useCover = cover
		}
		// Tagging is a nicety: if FFmpeg can't, keep the file as it is.
		_ = step("Writing metadata", target, func(in, out string) error { return ff.Tag(ctx, r.ffmpeg, in, out, meta, useCover) })
	}
	r.placeCover(cover, stem)
	return *final, replace(cur, *final)
}

// placeCover keeps the picture where the settings want it, or deletes it.
func (r *Runner) placeCover(cover, stem string) {
	if cover == "" {
		return
	}
	switch {
	case r.O.MediaServer || r.S.MediaServer:
		_ = replace(cover, stem+"-thumb"+filepath.Ext(cover))
	case r.S.Thumbnail:
		_ = replace(cover, stem+filepath.Ext(cover))
	default:
		os.Remove(cover)
	}
}

func replace(from, to string) error {
	if from == to {
		return nil
	}
	if err := os.Rename(from, to); err != nil {
		os.Remove(to)
		return os.Rename(from, to)
	}
	return nil
}

func (r *Runner) sponsors(ctx context.Context, task int, m *media.Media, cur *string, step func(string, string, func(string, string) error) error) {
	segs, err := sponsor.Fetch(ctx, r.Client, m.ID, r.sponsorCats)
	if err != nil || len(segs) == 0 {
		return
	}
	offset, end := 0.0, m.Duration
	if r.section != nil { // times shift when only a section was kept
		offset = r.section[0]
		if r.section[1] >= 0 {
			end = r.section[1]
		}
	}
	var shifted []sponsor.Segment
	for _, s := range segs {
		s.Start -= offset
		s.End -= offset
		if s.End <= 0 || (end > 0 && s.Start >= end-offset) {
			continue
		}
		if s.Start < 0 {
			s.Start = 0
		}
		shifted = append(shifted, s)
	}
	if len(shifted) == 0 {
		return
	}
	dur := m.Duration
	if end > 0 {
		dur = end - offset
	}
	ext := extOf(*cur)
	if r.sponsorMode == "remove" {
		keep := sponsor.Keep(shifted, dur)
		_ = step("Removing sponsors", ext, func(in, out string) error { return ff.Keep(ctx, r.ffmpeg, in, out, keep) })
		return
	}
	var ch []ff.Chapter
	pos := 0.0
	for _, s := range sponsor.Merge(shifted) {
		if s.Start > pos {
			ch = append(ch, ff.Chapter{Start: pos, End: s.Start, Title: "Video"})
		}
		ch = append(ch, ff.Chapter{Start: s.Start, End: s.End, Title: sponsor.Titles[s.Category]})
		pos = s.End
	}
	if dur > pos {
		ch = append(ch, ff.Chapter{Start: pos, End: dur, Title: "Video"})
	}
	_ = step("Marking sponsors", ext, func(in, out string) error { return ff.Chapters(ctx, r.ffmpeg, in, out, ch) })
}

// PickSubtitle finds the best track for a language: written ones before
// automatic, exact language before a regional variant.
func PickSubtitle(m *media.Media, lang string) *media.Subtitle {
	lang = strings.ToLower(lang)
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

func (r *Runner) subtitles(ctx context.Context, task int, m *media.Media, stem, target string, audio bool) []ff.SubFile {
	if len(r.subLangs) == 0 || audio || len(m.Subtitles) == 0 {
		return nil
	}
	var langs []string
	if len(r.subLangs) == 1 && r.subLangs[0] == "all" {
		for _, s := range m.Subtitles {
			if !s.Auto {
				langs = append(langs, s.Lang)
			}
		}
	} else {
		langs = r.subLangs
	}
	r.Rep.Emit(ui.Event{Kind: "process", Task: task, Stage: "Downloading subtitles"})
	var out []ff.SubFile
	for _, l := range langs {
		s := PickSubtitle(m, l)
		if s == nil {
			continue
		}
		body, _, err := netx.Get(ctx, r.Client, s.URL, m.Headers, 16<<20)
		if err != nil {
			continue
		}
		p := stem + "." + l + "." + s.Ext
		if os.WriteFile(p, body, 0o644) == nil {
			out = append(out, ff.SubFile{Path: p, Lang: l})
		}
	}
	return out
}

// thumbnail saves the picture as stem.thumb.jpg (converting WebP when FFmpeg
// is there) and returns its path, or "".
func (r *Runner) thumbnail(ctx context.Context, m *media.Media, stem, ffmpeg string) string {
	if m.Thumbnail == "" {
		return ""
	}
	if ffmpeg == "" && !r.S.Thumbnail && !r.S.MediaServer && !r.O.MediaServer {
		return ""
	}
	body, resp, err := netx.Get(ctx, r.Client, m.Thumbnail, nil, 20<<20)
	if err != nil {
		return ""
	}
	ext := ""
	if ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); ct != "" {
		switch ct {
		case "image/jpeg":
			ext = "jpg"
		case "image/png":
			ext = "png"
		case "image/webp":
			ext = "webp"
		}
	}
	if ext == "" {
		if u, err := url.Parse(m.Thumbnail); err == nil {
			ext = strings.TrimPrefix(strings.ToLower(path.Ext(u.Path)), ".")
		}
	}
	if ext == "" || ext == "jpeg" {
		ext = "jpg"
	}
	p := stem + ".thumb." + ext
	if err := os.WriteFile(p, body, 0o644); err != nil {
		return ""
	}
	if ext != "jpg" && ext != "png" {
		if ffmpeg == "" {
			return p
		}
		jp := stem + ".thumb.jpg"
		if err := ff.ToJPEG(ctx, ffmpeg, p, jp); err == nil {
			os.Remove(p)
			return jp
		}
		os.Remove(p)
		return ""
	}
	return p
}
