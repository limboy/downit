package core

import (
	"context"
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

// outputPaths resolves the showDir (if media-server), dir, and stem for one item.
func (r *Runner) outputPaths(t Target, m *media.Media, quality string) (showDir, dir, stem string) {
	vars := naming.Vars{Title: m.Title, Site: m.Site, Author: m.Author, Quality: quality, ID: m.ID, Playlist: t.Playlist, Index: t.Index, Date: m.Date}
	root := r.O.Output
	if root == "" {
		root = r.S.Folder
	}
	root = config.ExpandHome(root)
	if a, err := filepath.Abs(root); err == nil {
		root = a
	}
	mediaServer := r.O.MediaServer || r.S.MediaServer
	var base string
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
	return showDir, dir, filepath.Join(dir, base)
}

// download fetches and finishes one item.
func (r *Runner) download(ctx context.Context, task int, t Target, m *media.Media, began time.Time) (Result, error) {
	if r.O.SubsOnly {
		return r.downloadSubsOnly(ctx, task, t, m, began)
	}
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
	mediaServer := r.O.MediaServer || r.S.MediaServer
	showDir, dir, stem := r.outputPaths(t, m, sel.Quality)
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
			// What the caller knows — the page's title and cover — belongs to
			// the file that is already there, not just to this attempt.
			title := m.Title
			if r.O.Thumbnail != "" || title != "" {
				_ = store.TouchDownload(skipped, title, r.O.Thumbnail)
			}
			r.Rep.Emit(ui.Event{Kind: "done", Task: task, URL: t.URL, Title: title, Path: skipped, Size: size, Skipped: true, Thumbnail: r.O.Thumbnail})
			return Result{URL: t.URL, Title: title, Path: skipped, Size: size, Skipped: true}, nil
		}
	}

	thumb := m.Thumbnail
	if thumb == "" {
		thumb = r.O.Thumbnail
	}
	r.Rep.Emit(ui.Event{Kind: "info", Task: task, URL: t.URL, Title: m.Title, Site: m.Site, Quality: sel.Quality, Ext: target, Path: final, Live: m.IsLive, Note: note, Thumbnail: thumb})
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
	_ = store.AddDownload(store.Download{ID: m.ID, URL: t.URL, Title: m.Title, Site: m.Site, Author: m.Author, Quality: sel.Quality, Thumb: thumb,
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
	return r.fetchNative(ctx, task, sel, stem)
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
			// An earlier run may have already finished and renamed this HLS track to .ts or .mp4.
			if p.format.Protocol == "m3u8" && strings.HasSuffix(p.path, ".hls") {
				base := strings.TrimSuffix(p.path, ".hls")
				for _, altExt := range []string{".mp4", ".ts"} {
					if fi, err := os.Stat(base + altExt); err == nil && fi.Size() > 0 {
						p.path = base + altExt
						progs[i].Total.Store(fi.Size())
						progs[i].Downloaded.Store(fi.Size())
						return
					}
				}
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
			} else if p.format.Protocol == "mpd" {
				errs[i] = download.Segments(ctx, job, p.format.InitURL, p.format.Segments)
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

// finish merges, cuts, converts, embeds subtitles, tags and moves the file
// into place — collapsing merge/convert/subs/chapters/metadata into a single
// FFmpeg pass whenever no timeline edit (cut / sponsor removal) is needed.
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

	// Collect inputs in [video, audio] order when split.
	inputs := []string{parts[0].path}
	if len(parts) == 2 {
		video, aud := parts[0].path, parts[1].path
		if !parts[0].format.HasVideo() {
			video, aud = aud, video
		}
		inputs = []string{video, aud}
	}

	// Prepare optional chapters (SponsorBlock mark or video chapters) and SponsorBlock remove intervals.
	var chapters []ff.Chapter
	var removeKeep [][2]float64
	if r.sponsorMode != "" && m.Site == "YouTube" && m.ID != "" {
		chapters, removeKeep = r.resolveSponsors(ctx, m)
	}
	if len(chapters) == 0 && len(m.Chapters) > 0 && r.S.Metadata && r.section == nil && len(removeKeep) == 0 {
		for _, ch := range m.Chapters {
			chapters = append(chapters, ff.Chapter{Start: ch.Start, End: ch.End, Title: ch.Title})
		}
	}

	// Timeline edits (Cut / SponsorBlock remove) require a single input first.
	needTimelineEdit := r.section != nil || len(removeKeep) > 0
	if needTimelineEdit {
		if len(inputs) == 2 {
			ext := target
			if ff.AudioOnly(ext) {
				ext = "mkv"
			}
			if err := step("Merging", ext, func(in, out string) error { return ff.Merge(ctx, r.ffmpeg, inputs[0], inputs[1], out) }); err != nil {
				return "", err
			}
			os.Remove(inputs[0])
			os.Remove(inputs[1])
		}
		if r.section != nil {
			s := *r.section
			if err := step("Cutting", extOf(cur), func(in, out string) error { return ff.Cut(ctx, r.ffmpeg, in, out, s[0], s[1]) }); err != nil {
				return "", err
			}
		}
		if len(removeKeep) > 0 {
			_ = step("Removing sponsors", extOf(cur), func(in, out string) error { return ff.Keep(ctx, r.ffmpeg, in, out, removeKeep) })
		}
		inputs = []string{cur}
	}

	subs := r.subtitles(ctx, task, m, stem, target, audio)
	var embedSubs []ff.SubFile
	if len(subs) > 0 && r.S.EmbedSubs && !r.O.SubFiles && !audio {
		embedSubs = subs
	}

	cover := ""
	if r.S.Metadata || r.S.Thumbnail || r.O.MediaServer || r.S.MediaServer {
		cover = r.thumbnail(ctx, m, stem, r.ffmpeg)
	}

	var meta map[string]string
	if r.S.Metadata {
		meta = map[string]string{"title": m.Title, "artist": m.Author, "comment": m.URL}
		if !m.Date.IsZero() {
			meta["date"] = m.Date.Format("2006-01-02")
		}
		if d := m.Description; d != "" {
			if rs := []rune(d); len(rs) > 1000 {
				d = string(rs[:1000])
			}
			meta["description"] = d
		}
	}

	needFinalize := len(inputs) > 1 || extOf(inputs[0]) != target || len(embedSubs) > 0 || len(chapters) > 0 || len(meta) > 0
	if needFinalize {
		stage := "Finalizing"
		switch {
		case len(inputs) > 1:
			stage = "Merging"
		case ff.AudioOnly(target) && !ff.AudioOnly(extOf(inputs[0])):
			stage = "Extracting audio"
		case extOf(inputs[0]) != target:
			stage = "Converting"
		case len(embedSubs) > 0:
			stage = "Adding subtitles"
		case len(chapters) > 0:
			stage = "Marking sponsors"
		case len(meta) > 0:
			stage = "Writing metadata"
		}
		useCover := ""
		if r.S.Metadata && cover != "" {
			useCover = cover
		}
		r.Rep.Emit(ui.Event{Kind: "process", Task: task, Stage: stage})
		n++
		out := fmt.Sprintf("%s.step%d.%s", stem, n, target)
		err := ff.Finalize(ctx, r.ffmpeg, out, ff.FinalizeOptions{
			Inputs:    inputs,
			AudioOnly: ff.AudioOnly(target),
			Subs:      embedSubs,
			Chapters:  chapters,
			Meta:      meta,
			Cover:     useCover,
		})
		if err != nil {
			os.Remove(out)
			// If metadata/chapters were the only extra operation on a valid container, keep the file.
			if len(inputs) == 1 && extOf(inputs[0]) == target && len(embedSubs) == 0 {
				cur = inputs[0]
			} else {
				return "", err
			}
		} else {
			for _, in := range inputs {
				os.Remove(in)
			}
			for _, s := range embedSubs {
				os.Remove(s.Path)
			}
			cur = out
		}
	} else {
		cur = inputs[0]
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

func (r *Runner) resolveSponsors(ctx context.Context, m *media.Media) ([]ff.Chapter, [][2]float64) {
	segs, err := sponsor.Fetch(ctx, r.Client, m.ID, r.sponsorCats)
	if err != nil || len(segs) == 0 {
		return nil, nil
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
		return nil, nil
	}
	dur := m.Duration
	if end > 0 {
		dur = end - offset
	}
	if r.sponsorMode == "remove" {
		return nil, sponsor.Keep(shifted, dur)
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
	return ch, nil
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
