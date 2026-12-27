// Package ff runs FFmpeg for merging, converting, cutting and tagging, and
// installs a copy of it into Downit's own folder.
package ff

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"downit/internal/config"
)

func exe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// Installed is where `downit ffmpeg install` puts FFmpeg.
func Installed() string { return filepath.Join(config.Dir(), "bin", exe("ffmpeg")) }

// systemDirs are where package managers put FFmpeg. An app opened from Finder
// or the Dock doesn't get the shell's PATH, so these are checked as well.
var systemDirs = []string{
	"/opt/homebrew/bin", // Homebrew on Apple silicon
	"/usr/local/bin",    // Homebrew on Intel, manual installs
	"/opt/local/bin",    // MacPorts
}

// Path finds FFmpeg: Downit's own copy first, then PATH, then the usual
// install folders. "" if none.
func Path() string {
	if fi, err := os.Stat(Installed()); err == nil && !fi.IsDir() {
		return Installed()
	}
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p
	}
	for _, dir := range systemDirs {
		// With a full path, LookPath only checks that it can be run.
		if p, err := exec.LookPath(filepath.Join(dir, exe("ffmpeg"))); err == nil {
			return p
		}
	}
	return ""
}

// Version returns FFmpeg's first version line.
func Version(ff string) string {
	out, err := exec.Command(ff, "-version").Output()
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(out), "\n")
	line = strings.TrimPrefix(line, "ffmpeg version ")
	if i := strings.Index(line, " Copyright"); i > 0 {
		line = line[:i]
	}
	return line
}

// Run runs FFmpeg quietly, overwriting outputs.
func Run(ctx context.Context, ff string, args ...string) error {
	full := append([]string{"-hide_banner", "-nostdin", "-loglevel", "error", "-y"}, args...)
	cmd := exec.CommandContext(ctx, ff, full...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if lines := strings.Split(msg, "\n"); len(lines) > 3 {
			msg = strings.Join(lines[len(lines)-3:], "\n")
		}
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("ffmpeg: %s", msg)
	}
	return nil
}

func try(ctx context.Context, ff string, out string, attempts ...[]string) error {
	var err error
	for _, a := range attempts {
		if err = Run(ctx, ff, append(a, out)...); err == nil || ctx.Err() != nil {
			return err
		}
		os.Remove(out)
	}
	return err
}

// AudioOnly reports whether a target extension carries only sound.
func AudioOnly(ext string) bool {
	switch ext {
	case "m4a", "mp3", "opus", "flac", "wav", "ogg", "aac":
		return true
	}
	return false
}

func containerArgs(ext string) []string {
	switch ext {
	case "mp4", "m4a", "mov":
		return []string{"-movflags", "+faststart"}
	case "opus":
		return []string{"-f", "opus"}
	}
	return nil
}

// Convert writes in to out in the format out's extension names, copying
// streams when they fit and re-encoding when they don't.
func Convert(ctx context.Context, ff, in, out string) error {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(out)), ".")
	pre := []string{"-i", in}
	c := containerArgs(ext)
	var attempts [][]string
	join := func(parts ...[]string) []string {
		var a []string
		for _, p := range parts {
			a = append(a, p...)
		}
		return a
	}
	switch ext {
	case "m4a":
		attempts = [][]string{join(pre, []string{"-vn", "-map", "0:a:0", "-c:a", "copy"}, c), join(pre, []string{"-vn", "-map", "0:a:0", "-c:a", "aac", "-b:a", "192k"}, c)}
	case "mp3":
		attempts = [][]string{join(pre, []string{"-vn", "-map", "0:a:0", "-c:a", "libmp3lame", "-q:a", "2"})}
	case "opus":
		attempts = [][]string{join(pre, []string{"-vn", "-map", "0:a:0", "-c:a", "copy"}, c), join(pre, []string{"-vn", "-map", "0:a:0", "-c:a", "libopus", "-b:a", "160k"}, c)}
	case "flac":
		attempts = [][]string{join(pre, []string{"-vn", "-map", "0:a:0", "-c:a", "flac"})}
	case "wav":
		attempts = [][]string{join(pre, []string{"-vn", "-map", "0:a:0", "-c:a", "pcm_s16le"})}
	case "webm":
		attempts = [][]string{
			join(pre, []string{"-map", "0:v?", "-map", "0:a?", "-c", "copy"}),
			join(pre, []string{"-map", "0:v?", "-map", "0:a?", "-c:v", "libvpx-vp9", "-crf", "32", "-b:v", "0", "-row-mt", "1", "-c:a", "libopus", "-b:a", "160k"}),
		}
	case "mkv":
		attempts = [][]string{join(pre, []string{"-map", "0", "-c", "copy"}), join(pre, []string{"-map", "0:v?", "-map", "0:a?", "-c", "copy"})}
	default: // mp4, mov
		attempts = [][]string{
			join(pre, []string{"-map", "0:v?", "-map", "0:a?", "-c", "copy"}, c),
			join(pre, []string{"-map", "0:v?", "-map", "0:a?", "-c:v", "copy", "-c:a", "aac", "-b:a", "192k"}, c),
			join(pre, []string{"-map", "0:v?", "-map", "0:a?", "-c:v", "libx264", "-preset", "veryfast", "-crf", "20", "-pix_fmt", "yuv420p", "-c:a", "aac", "-b:a", "192k"}, c),
		}
	}
	return try(ctx, ff, out, attempts...)
}

// Merge joins a video-only and an audio-only file.
func Merge(ctx context.Context, ff, video, audio, out string) error {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(out)), ".")
	c := containerArgs(ext)
	base := []string{"-i", video, "-i", audio, "-map", "0:v:0", "-map", "1:a:0"}
	attempts := [][]string{
		append(append(append([]string{}, base...), "-c", "copy"), c...),
		append(append(append([]string{}, base...), "-c:v", "copy", "-c:a", "aac", "-b:a", "192k"), c...),
	}
	if ext == "mp4" || ext == "mov" {
		attempts = append(attempts, append(append(append([]string{}, base...), "-c:v", "libx264", "-preset", "veryfast", "-crf", "20", "-pix_fmt", "yuv420p", "-c:a", "aac", "-b:a", "192k"), c...))
	}
	return try(ctx, ff, out, attempts...)
}

// Cut keeps start..end seconds (end < 0: to the end).
func Cut(ctx context.Context, ff, in, out string, start, end float64) error {
	args := []string{}
	if start > 0 {
		args = append(args, "-ss", secs(start))
	}
	args = append(args, "-i", in)
	if end >= 0 {
		args = append(args, "-t", secs(end-start))
	}
	args = append(args, "-map", "0:v?", "-map", "0:a?", "-avoid_negative_ts", "make_zero")
	// Re-encode so the cut lands on the exact frame; copying could only cut
	// at keyframes, seconds away. Copy is the fallback.
	accurate := append(append([]string{}, args...), encodeArgs(strings.TrimPrefix(strings.ToLower(filepath.Ext(out)), "."))...)
	copyArgs := append(append([]string{}, args...), "-c", "copy")
	return try(ctx, ff, out, accurate, copyArgs)
}

// encodeArgs re-encodes to codecs that suit a container.
func encodeArgs(ext string) []string {
	switch ext {
	case "webm":
		return []string{"-c:v", "libvpx-vp9", "-crf", "30", "-b:v", "0", "-row-mt", "1", "-c:a", "libopus", "-b:a", "160k"}
	case "mp3":
		return []string{"-c:a", "libmp3lame", "-q:a", "2"}
	case "opus", "ogg":
		return []string{"-c:a", "libopus", "-b:a", "160k"}
	case "flac":
		return []string{"-c:a", "flac"}
	case "wav":
		return []string{"-c:a", "pcm_s16le"}
	case "m4a", "aac":
		return []string{"-c:a", "aac", "-b:a", "192k"}
	}
	return []string{"-c:v", "libx264", "-preset", "veryfast", "-crf", "18", "-pix_fmt", "yuv420p", "-c:a", "aac", "-b:a", "192k"}
}

func secs(f float64) string { return strconv.FormatFloat(f, 'f', 3, 64) }

// Keep writes only the given [start,end) intervals of in (end < 0: to the end).
func Keep(ctx context.Context, ff, in, out string, keep [][2]float64) error {
	abs, err := filepath.Abs(in)
	if err != nil {
		return err
	}
	var b strings.Builder
	esc := strings.ReplaceAll(abs, `'`, `'\''`)
	for _, k := range keep {
		fmt.Fprintf(&b, "file '%s'\ninpoint %s\n", esc, secs(k[0]))
		if k[1] >= 0 {
			fmt.Fprintf(&b, "outpoint %s\n", secs(k[1]))
		}
	}
	list := out + ".concat.txt"
	if err := os.WriteFile(list, []byte(b.String()), 0o644); err != nil {
		return err
	}
	defer os.Remove(list)
	return try(ctx, ff, out, []string{"-f", "concat", "-safe", "0", "-i", list, "-map", "0", "-c", "copy", "-avoid_negative_ts", "make_zero"})
}

// Chapter is a titled span in seconds.
type Chapter struct {
	Start, End float64
	Title      string
}

// Chapters writes in to out with the given chapters.
func Chapters(ctx context.Context, ff, in, out string, ch []Chapter) error {
	var b strings.Builder
	b.WriteString(";FFMETADATA1\n")
	for _, c := range ch {
		fmt.Fprintf(&b, "[CHAPTER]\nTIMEBASE=1/1000\nSTART=%d\nEND=%d\ntitle=%s\n", int64(c.Start*1000), int64(c.End*1000), metaEscape(c.Title))
	}
	meta := out + ".chapters.txt"
	if err := os.WriteFile(meta, []byte(b.String()), 0o644); err != nil {
		return err
	}
	defer os.Remove(meta)
	return try(ctx, ff, out, []string{"-i", in, "-i", meta, "-map", "0", "-map_metadata", "0", "-map_chapters", "1", "-c", "copy"})
}

func metaEscape(s string) string {
	r := strings.NewReplacer(`\`, `\\`, "=", `\=`, ";", `\;`, "#", `\#`, "\n", `\`+"\n")
	return r.Replace(s)
}

// Tag writes metadata, and a cover picture when given and the format holds one.
func Tag(ctx context.Context, ff, in, out string, meta map[string]string, cover string) error {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(out)), ".")
	var md []string
	for k, v := range meta {
		if v != "" {
			md = append(md, "-metadata", k+"="+v)
		}
	}
	c := containerArgs(ext)
	plain := append(append([]string{"-i", in, "-map", "0", "-c", "copy"}, md...), c...)
	var attempts [][]string
	if cover != "" {
		switch ext {
		case "m4a", "mp3":
			a := []string{"-i", in, "-i", cover, "-map", "0:a", "-map", "1:0", "-c", "copy", "-disposition:v:0", "attached_pic"}
			if ext == "mp3" {
				a = append(a, "-id3v2_version", "3")
			}
			attempts = append(attempts, append(append(a, md...), c...))
		case "mp4", "mov":
			a := []string{"-i", in, "-i", cover, "-map", "0", "-map", "1:0", "-c", "copy", "-disposition:v:1", "attached_pic"}
			attempts = append(attempts, append(append(a, md...), c...))
		case "mkv":
			mime := "image/jpeg"
			if strings.HasSuffix(strings.ToLower(cover), ".png") {
				mime = "image/png"
			}
			a := []string{"-i", in, "-map", "0", "-c", "copy", "-attach", cover, "-metadata:s:t", "mimetype=" + mime, "-metadata:s:t", "filename=cover" + filepath.Ext(cover)}
			attempts = append(attempts, append(a, md...))
		}
	}
	attempts = append(attempts, plain)
	return try(ctx, ff, out, attempts...)
}

// SubFile is a subtitle file to put inside a video.
type SubFile struct{ Path, Lang string }

// EmbedSubs puts subtitle tracks inside in.
func EmbedSubs(ctx context.Context, ff, in, out string, subs []SubFile) error {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(out)), ".")
	args := []string{"-i", in}
	for _, s := range subs {
		args = append(args, "-i", s.Path)
	}
	args = append(args, "-map", "0")
	for i := range subs {
		args = append(args, "-map", strconv.Itoa(i+1)+":0")
	}
	args = append(args, "-c", "copy")
	switch ext {
	case "mp4", "mov":
		args = append(args, "-c:s", "mov_text")
	case "mkv":
		args = append(args, "-c:s", "srt")
	case "webm":
		args = append(args, "-c:s", "webvtt")
	default:
		return fmt.Errorf("%s files can't hold subtitles", ext)
	}
	for i, s := range subs {
		args = append(args, fmt.Sprintf("-metadata:s:s:%d", i), "language="+lang3(s.Lang))
	}
	args = append(args, containerArgs(ext)...)
	return try(ctx, ff, out, args)
}

var iso639 = map[string]string{"en": "eng", "de": "deu", "fr": "fra", "es": "spa", "it": "ita", "pt": "por", "ru": "rus", "ja": "jpn", "ko": "kor", "zh": "zho", "ar": "ara", "hi": "hin", "nl": "nld", "sv": "swe", "pl": "pol", "tr": "tur", "uk": "ukr", "vi": "vie", "id": "ind", "th": "tha", "cs": "ces", "da": "dan", "fi": "fin", "no": "nor", "nb": "nob", "el": "ell", "he": "heb", "hu": "hun", "ro": "ron"}

func lang3(l string) string {
	base, _, _ := strings.Cut(strings.ToLower(l), "-")
	if v, ok := iso639[base]; ok {
		return v
	}
	return base
}

// ToJPEG converts a picture (often WebP) to JPEG for embedding.
func ToJPEG(ctx context.Context, ff, in, out string) error {
	return try(ctx, ff, out, []string{"-i", in, "-frames:v", "1", "-q:v", "2"})
}

// FinalizeOptions configures a single-pass FFmpeg finalize operation that
// merges/converts inputs, embeds subtitles, writes chapters, metadata, and cover art.
type FinalizeOptions struct {
	Inputs    []string          // 1 combined/audio file, or [video, audio]
	AudioOnly bool              // extract/keep audio only
	Subs      []SubFile         // optional subtitle tracks to embed
	Chapters  []Chapter         // optional chapters to write
	Meta      map[string]string // optional container metadata
	Cover     string            // optional JPEG/PNG artwork to attach
}

// Finalize performs merge/convert/embed-subs/chapters/metadata/artwork in a
// single FFmpeg pass when possible, avoiding multiple full-file intermediate copies.
func Finalize(ctx context.Context, ffBin, out string, o FinalizeOptions) error {
	if len(o.Inputs) == 0 {
		return fmt.Errorf("ffmpeg: no input files")
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(out)), ".")
	cArgs := containerArgs(ext)

	var chapFile string
	if len(o.Chapters) > 0 {
		var b strings.Builder
		b.WriteString(";FFMETADATA1\n")
		for _, ch := range o.Chapters {
			fmt.Fprintf(&b, "[CHAPTER]\nTIMEBASE=1/1000\nSTART=%d\nEND=%d\ntitle=%s\n",
				int64(ch.Start*1000), int64(ch.End*1000), metaEscape(ch.Title))
		}
		chapFile = out + ".chapters.txt"
		if err := os.WriteFile(chapFile, []byte(b.String()), 0o644); err != nil {
			return err
		}
		defer os.Remove(chapFile)
	}

	subCodec := ""
	if len(o.Subs) > 0 && !o.AudioOnly {
		switch ext {
		case "mp4", "mov":
			subCodec = "mov_text"
		case "mkv":
			subCodec = "srt"
		case "webm":
			subCodec = "webvtt"
		}
	}

	build := func(includeCover, includeSubs bool, codecArgs []string) []string {
		var args []string
		for _, in := range o.Inputs {
			args = append(args, "-i", in)
		}
		nextIdx := len(o.Inputs)

		subStart := nextIdx
		if includeSubs && subCodec != "" {
			for _, s := range o.Subs {
				args = append(args, "-i", s.Path)
				nextIdx++
			}
		}

		chapIdx := -1
		if chapFile != "" {
			chapIdx = nextIdx
			args = append(args, "-i", chapFile)
			nextIdx++
		}

		coverIdx := -1
		mkvAttach := false
		if includeCover && o.Cover != "" {
			switch ext {
			case "m4a", "mp3", "mp4", "mov":
				coverIdx = nextIdx
				args = append(args, "-i", o.Cover)
				nextIdx++
			case "mkv":
				mkvAttach = true
			}
		}

		// Stream maps
		if o.AudioOnly {
			if len(o.Inputs) == 2 {
				args = append(args, "-vn", "-map", "1:a:0")
			} else {
				args = append(args, "-vn", "-map", "0:a:0")
			}
		} else if len(o.Inputs) == 2 {
			args = append(args, "-map", "0:v:0", "-map", "1:a:0")
		} else {
			args = append(args, "-map", "0:v?", "-map", "0:a?")
		}

		if includeSubs && subCodec != "" {
			for i := range o.Subs {
				args = append(args, "-map", strconv.Itoa(subStart+i)+":0")
			}
		}
		if coverIdx >= 0 {
			args = append(args, "-map", strconv.Itoa(coverIdx)+":0")
		}
		if chapIdx >= 0 {
			args = append(args, "-map_metadata", "0", "-map_chapters", strconv.Itoa(chapIdx))
		}

		args = append(args, codecArgs...)
		if includeSubs && subCodec != "" {
			args = append(args, "-c:s", subCodec)
			for i, s := range o.Subs {
				args = append(args, fmt.Sprintf("-metadata:s:s:%d", i), "language="+lang3(s.Lang))
			}
		}
		if coverIdx >= 0 {
			if o.AudioOnly {
				args = append(args, "-c:v", "copy", "-disposition:v:0", "attached_pic")
				if ext == "mp3" {
					args = append(args, "-id3v2_version", "3")
				}
			} else {
				args = append(args, "-c:v:1", "copy", "-disposition:v:1", "attached_pic")
			}
		}
		if mkvAttach {
			mime := "image/jpeg"
			if strings.HasSuffix(strings.ToLower(o.Cover), ".png") {
				mime = "image/png"
			}
			args = append(args, "-attach", o.Cover, "-metadata:s:t", "mimetype="+mime, "-metadata:s:t", "filename=cover"+filepath.Ext(o.Cover))
		}
		for k, v := range o.Meta {
			if v != "" {
				args = append(args, "-metadata", k+"="+v)
			}
		}
		args = append(args, cArgs...)
		return args
	}

	var codecPlans [][]string
	switch ext {
	case "m4a":
		codecPlans = [][]string{{"-c:a", "copy"}, {"-c:a", "aac", "-b:a", "192k"}}
	case "mp3":
		codecPlans = [][]string{{"-c:a", "libmp3lame", "-q:a", "2"}}
	case "opus":
		codecPlans = [][]string{{"-c:a", "copy"}, {"-c:a", "libopus", "-b:a", "160k"}}
	case "flac":
		codecPlans = [][]string{{"-c:a", "flac"}}
	case "wav":
		codecPlans = [][]string{{"-c:a", "pcm_s16le"}}
	case "webm":
		codecPlans = [][]string{
			{"-c:v", "copy", "-c:a", "copy"},
			{"-c:v", "libvpx-vp9", "-crf", "32", "-b:v", "0", "-row-mt", "1", "-c:a", "libopus", "-b:a", "160k"},
		}
	case "mkv":
		codecPlans = [][]string{{"-c:v", "copy", "-c:a", "copy"}}
	default: // mp4, mov
		codecPlans = [][]string{
			{"-c:v:0", "copy", "-c:a", "copy"},
			{"-c:v:0", "copy", "-c:a", "aac", "-b:a", "192k"},
			{"-c:v:0", "libx264", "-preset", "veryfast", "-crf", "20", "-pix_fmt", "yuv420p", "-c:a", "aac", "-b:a", "192k"},
		}
	}

	var attempts [][]string
	wantCover := o.Cover != "" && (ext == "m4a" || ext == "mp3" || ext == "mp4" || ext == "mov" || ext == "mkv")
	wantSubs := len(o.Subs) > 0 && subCodec != ""
	for _, plan := range codecPlans {
		if wantCover {
			attempts = append(attempts, build(true, wantSubs, plan))
		}
		attempts = append(attempts, build(false, wantSubs, plan))
	}
	if wantSubs {
		// Fallback without subtitles if embedding subtitles fails on an exotic stream.
		for _, plan := range codecPlans {
			attempts = append(attempts, build(false, false, plan))
		}
	}
	return try(ctx, ffBin, out, attempts...)
}

// ---- install ------------------------------------------------------------------

func downloadURL() (string, error) {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "darwin/arm64":
		return "https://ffmpeg.martin-riedl.de/redirect/latest/macos/arm64/release/ffmpeg.zip", nil
	case "darwin/amd64":
		return "https://ffmpeg.martin-riedl.de/redirect/latest/macos/amd64/release/ffmpeg.zip", nil
	case "linux/amd64":
		return "https://ffmpeg.martin-riedl.de/redirect/latest/linux/amd64/release/ffmpeg.zip", nil
	case "linux/arm64":
		return "https://ffmpeg.martin-riedl.de/redirect/latest/linux/arm64/release/ffmpeg.zip", nil
	case "windows/amd64", "windows/arm64":
		return "https://www.gyan.dev/ffmpeg/builds/ffmpeg-release-essentials.zip", nil
	}
	return "", fmt.Errorf("no FFmpeg build for %s/%s; install it with your package manager", runtime.GOOS, runtime.GOARCH)
}

// Install downloads FFmpeg into Downit's bin folder.
func Install(ctx context.Context, client *http.Client, progress func(done, total int64)) (string, error) {
	u, err := downloadURL()
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("downloading FFmpeg: HTTP %d", resp.StatusCode)
	}
	dir := filepath.Dir(Installed())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, "ffmpeg-*.zip")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	hasher := sha256.New()
	pr := &progressReader{r: resp.Body, total: resp.ContentLength, fn: progress}
	if _, err := io.Copy(io.MultiWriter(tmp, hasher), pr); err != nil {
		return "", err
	}
	gotSHA := hex.EncodeToString(hasher.Sum(nil))
	if resp.Request != nil && resp.Request.URL != nil {
		if err := verifyUpstreamSHA256(ctx, client, resp.Request.URL.String()+".sha256", gotSHA); err != nil {
			return "", err
		}
	}
	zr, err := zip.OpenReader(tmp.Name())
	if err != nil {
		return "", err
	}
	defer zr.Close()
	want := exe("ffmpeg")
	for _, f := range zr.File {
		if filepath.Base(f.Name) != want || f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		part := Installed() + ".part"
		out, err := os.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
		if err != nil {
			rc.Close()
			return "", err
		}
		_, err = io.Copy(out, rc)
		rc.Close()
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(part)
			return "", err
		}
		if err := os.Rename(part, Installed()); err != nil {
			return "", err
		}
		return Installed(), nil
	}
	return "", fmt.Errorf("the FFmpeg download had no %s inside", want)
}

// Remove deletes Downit's own FFmpeg. It reports whether there was one.
func Remove() (bool, error) {
	err := os.Remove(Installed())
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

// verifyUpstreamSHA256 checks the downloaded archive against an upstream
// .sha256 sidecar when the host provides one.
func verifyUpstreamSHA256(ctx context.Context, client *http.Client, shaURL, gotHex string) error {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, "GET", shaURL, nil)
	if err != nil {
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return nil
	}
	return checkSHA256Text(gotHex, string(b))
}

func checkSHA256Text(gotHex, sidecar string) error {
	fields := strings.Fields(strings.TrimSpace(sidecar))
	if len(fields) == 0 {
		return nil
	}
	want := strings.ToLower(fields[0])
	if len(want) != 64 {
		return nil
	}
	if _, err := hex.DecodeString(want); err != nil {
		return nil
	}
	if !strings.EqualFold(gotHex, want) {
		return fmt.Errorf("FFmpeg download failed SHA-256 verification (got %s, want %s)", gotHex[:12], want[:12])
	}
	return nil
}

type progressReader struct {
	r     io.Reader
	total int64
	done  int64
	fn    func(done, total int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.done += int64(n)
	if p.fn != nil {
		p.fn(p.done, p.total)
	}
	return n, err
}
