// Package media describes what an extractor finds and picks formats from it.
package media

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Format is one way a link can be downloaded.
type Format struct {
	ID       string            `json:"id"`
	Ext      string            `json:"ext"`
	Width    int               `json:"width,omitempty"`
	Height   int               `json:"height,omitempty"`
	FPS      float64           `json:"fps,omitempty"`
	VCodec   string            `json:"vcodec,omitempty"` // "none" when there is no video
	ACodec   string            `json:"acodec,omitempty"` // "none" when there is no audio
	TBR      float64           `json:"tbr,omitempty"`    // kbit/s
	ABR      float64           `json:"abr,omitempty"`
	Size     int64             `json:"size,omitempty"`
	URL      string            `json:"-"`
	Protocol string            `json:"protocol"` // https | m3u8 | mpd
	Headers  map[string]string `json:"-"`
	Segments []string          `json:"-"` // pre-resolved segment URLs for DASH (mpd)
	InitURL  string            `json:"-"` // initialization segment URL for DASH (mpd)
	Note     string            `json:"note,omitempty"`
	Lang     string            `json:"lang,omitempty"`
}

// HasVideo is true unless the format is known to be audio only.
func (f Format) HasVideo() bool { return f.VCodec != "none" }

// HasAudio is true unless the format is known to be video only.
func (f Format) HasAudio() bool { return f.ACodec != "none" }

// Resolution is a short label like 1920x1080, "audio" or "?".
func (f Format) Resolution() string {
	switch {
	case !f.HasVideo():
		return "audio"
	case f.Width > 0 && f.Height > 0:
		return fmt.Sprintf("%dx%d", f.Width, f.Height)
	case f.Height > 0:
		return fmt.Sprintf("%dp", f.Height)
	}
	return "?"
}

// Subtitle is one subtitle track.
type Subtitle struct {
	Lang string `json:"lang"`
	Name string `json:"name,omitempty"`
	Ext  string `json:"ext"`
	URL  string `json:"-"`
	Auto bool   `json:"auto,omitempty"`
}

// Chapter is a titled timestamp range in a video.
type Chapter struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Title string  `json:"title"`
}

// Entry is one item of a playlist, to be extracted on its own.
type Entry struct {
	URL      string  `json:"url"`
	ID       string  `json:"id,omitempty"`
	Title    string  `json:"title,omitempty"`
	Duration float64 `json:"duration,omitempty"`
}

// Media is what an extractor returns: a single item or a playlist.
type Media struct {
	ID          string            `json:"id,omitempty"`
	Title       string            `json:"title"`
	Site        string            `json:"site"`
	Author      string            `json:"author,omitempty"`
	Description string            `json:"description,omitempty"`
	Thumbnail   string            `json:"thumbnail,omitempty"`
	URL         string            `json:"url"`
	Date        time.Time         `json:"date,omitempty"`
	Duration    float64           `json:"duration,omitempty"`
	IsLive      bool              `json:"live,omitempty"`
	Formats     []Format          `json:"formats,omitempty"`
	Subtitles   []Subtitle        `json:"subtitles,omitempty"`
	Chapters    []Chapter         `json:"chapters,omitempty"`
	Headers     map[string]string `json:"-"`
	Extractor   string            `json:"extractor"`

	IsPlaylist bool    `json:"playlist,omitempty"`
	Entries    []Entry `json:"items,omitempty"`
}

// Selection is what will be downloaded.
type Selection struct {
	Formats      []Format // one (combined or audio) or two (video + audio)
	Quality      string   // "1080p", "audio", …
	ExtractAudio bool     // audio is wanted but only a combined format exists
	Note         string   // why the choice differs from what was asked
}

// SelectOptions guide Select.
type SelectOptions struct {
	Audio      bool
	MaxHeight  int    // 0 = best
	IDs        string // "137+140"
	PreferH264 bool
	CanMerge   bool // ffmpeg is available
}

// Select picks formats for a download.
func Select(m *Media, o SelectOptions) (Selection, error) {
	if len(m.Formats) == 0 {
		return Selection{}, fmt.Errorf("no downloadable formats")
	}
	if o.IDs != "" {
		return selectIDs(m, o)
	}
	if o.Audio {
		return selectAudio(m, o)
	}
	return selectVideo(m, o)
}

func selectIDs(m *Media, o SelectOptions) (Selection, error) {
	var sel Selection
	for _, id := range strings.Split(o.IDs, "+") {
		id = strings.TrimSpace(id)
		found := false
		for _, f := range m.Formats {
			if f.ID == id {
				sel.Formats = append(sel.Formats, f)
				found = true
				break
			}
		}
		if !found {
			return sel, fmt.Errorf("format %q not offered; see `downit formats %s`", id, m.URL)
		}
	}
	if len(sel.Formats) > 1 && !o.CanMerge {
		return sel, fmt.Errorf("joining formats needs FFmpeg; run `downit ffmpeg install`")
	}
	sel.Quality = qualityLabel(sel.Formats)
	return sel, nil
}

func audioCodecRank(f Format, preferAAC bool) int {
	c := strings.ToLower(f.ACodec)
	if preferAAC && (strings.HasPrefix(c, "mp4a") || c == "aac" || f.Ext == "m4a") {
		return 1
	}
	return 0
}

func bitrate(f Format) float64 {
	if f.ABR > 0 && !f.HasVideo() {
		return f.ABR
	}
	return f.TBR
}

func bestAudio(m *Media, preferAAC bool) *Format {
	var cands []Format
	for _, f := range m.Formats {
		if f.HasAudio() && !f.HasVideo() {
			cands = append(cands, f)
		}
	}
	if len(cands) == 0 {
		return nil
	}
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		// Original-language tracks first when a site marks dubs.
		if ad, bd := strings.Contains(strings.ToLower(a.Note), "original"), strings.Contains(strings.ToLower(b.Note), "original"); ad != bd {
			return ad
		}
		// Dynamic-range-compressed copies sound flatter.
		if ad, bd := strings.Contains(a.Note, "DRC") || strings.HasSuffix(a.ID, "-drc"), strings.Contains(b.Note, "DRC") || strings.HasSuffix(b.ID, "-drc"); ad != bd {
			return bd
		}
		if ra, rb := audioCodecRank(a, preferAAC), audioCodecRank(b, preferAAC); ra != rb {
			return ra > rb
		}
		return bitrate(a) > bitrate(b)
	})
	return &cands[0]
}

func selectAudio(m *Media, o SelectOptions) (Selection, error) {
	// M4A is the default audio format, so AAC sources win over a slightly
	// higher bitrate that would need converting.
	if a := bestAudio(m, true); a != nil {
		return Selection{Formats: []Format{*a}, Quality: "audio"}, nil
	}
	// Only combined formats: download the smallest one that has audio and
	// take the sound out of it.
	var cands []Format
	for _, f := range m.Formats {
		if f.HasAudio() {
			cands = append(cands, f)
		}
	}
	if len(cands) == 0 {
		return Selection{}, fmt.Errorf("this link has no audio")
	}
	sort.SliceStable(cands, func(i, j int) bool { return bitrate(cands[i]) > bitrate(cands[j]) })
	return Selection{Formats: []Format{cands[0]}, Quality: "audio", ExtractAudio: true}, nil
}

func videoLess(a, b Format, preferH264 bool) bool {
	if a.Height != b.Height {
		return a.Height > b.Height
	}
	if int(a.FPS+0.5) != int(b.FPS+0.5) {
		return a.FPS > b.FPS
	}
	if preferH264 {
		ah, bh := strings.HasPrefix(a.VCodec, "avc"), strings.HasPrefix(b.VCodec, "avc")
		if ah != bh {
			return ah
		}
	}
	// Formats sites mark as dubbed/descriptive rank lower.
	if ad, bd := strings.Contains(a.Note, "descri"), strings.Contains(b.Note, "descri"); ad != bd {
		return bd
	}
	return a.TBR > b.TBR
}

func selectVideo(m *Media, o SelectOptions) (Selection, error) {
	var videos []Format
	for _, f := range m.Formats {
		if f.HasVideo() {
			videos = append(videos, f)
		}
	}
	if len(videos) == 0 {
		// Audio-only link (a podcast, a track): treat as an audio download.
		sel, err := selectAudio(m, o)
		sel.Note = "this link only has audio"
		return sel, err
	}
	capped := videos[:0:0]
	for _, f := range videos {
		if o.MaxHeight == 0 || f.Height == 0 || f.Height <= o.MaxHeight {
			capped = append(capped, f)
		}
	}
	note := ""
	if len(capped) == 0 {
		// Nothing small enough: take the smallest there is.
		sort.SliceStable(videos, func(i, j int) bool { return videos[i].Height < videos[j].Height })
		capped = []Format{videos[0]}
		note = fmt.Sprintf("nothing at %dp or below; took %dp", o.MaxHeight, videos[0].Height)
	}
	sort.SliceStable(capped, func(i, j int) bool { return videoLess(capped[i], capped[j], o.PreferH264) })

	var combined *Format
	for i := range capped {
		if capped[i].HasAudio() {
			combined = &capped[i]
			break
		}
	}
	best := capped[0]
	if combined != nil && combined.Height >= best.Height {
		return Selection{Formats: []Format{*combined}, Quality: qualityLabel([]Format{*combined}), Note: note}, nil
	}
	audio := bestAudio(m, o.PreferH264)
	if audio == nil {
		// Video without any sound track on offer (e.g. a GIF-style post).
		return Selection{Formats: []Format{best}, Quality: qualityLabel([]Format{best}), Note: note}, nil
	}
	if !o.CanMerge {
		if combined != nil {
			if note != "" {
				note += "; "
			}
			note += fmt.Sprintf("FFmpeg is needed to join %s video with its sound, so took %s (run `downit ffmpeg install`)", qualityLabel([]Format{best}), qualityLabel([]Format{*combined}))
			return Selection{Formats: []Format{*combined}, Quality: qualityLabel([]Format{*combined}), Note: note}, nil
		}
		return Selection{}, fmt.Errorf("this site sends video and sound separately and joining them needs FFmpeg; run `downit ffmpeg install`")
	}
	return Selection{Formats: []Format{best, *audio}, Quality: qualityLabel([]Format{best}), Note: note}, nil
}

func qualityLabel(fs []Format) string {
	for _, f := range fs {
		if f.HasVideo() {
			if f.Height > 0 {
				return fmt.Sprintf("%dp", f.Height)
			}
			return "video"
		}
	}
	return "audio"
}

// Codecs splits an RFC 6381 CODECS list into video and audio codecs.
func Codecs(list string) (v, a string) {
	for _, c := range strings.Split(list, ",") {
		c = strings.TrimSpace(c)
		lc := strings.ToLower(c)
		switch {
		case strings.HasPrefix(lc, "avc"), strings.HasPrefix(lc, "hvc"), strings.HasPrefix(lc, "hev"),
			strings.HasPrefix(lc, "av01"), strings.HasPrefix(lc, "vp09"), strings.HasPrefix(lc, "vp8"), strings.HasPrefix(lc, "vp9"):
			if v == "" {
				v = c
			}
		case strings.HasPrefix(lc, "mp4a"), strings.HasPrefix(lc, "ac-3"), strings.HasPrefix(lc, "ec-3"),
			strings.HasPrefix(lc, "opus"), strings.HasPrefix(lc, "vorbis"), strings.HasPrefix(lc, "flac"), strings.HasPrefix(lc, "mp3"):
			if a == "" {
				a = c
			}
		}
	}
	return
}

// AudioExts are file extensions that only carry sound.
var AudioExts = map[string]bool{"mp3": true, "m4a": true, "aac": true, "ogg": true, "oga": true, "opus": true, "flac": true, "wav": true, "weba": true}

// MediaExts are file extensions a link can point at directly.
var MediaExts = map[string]bool{"mp4": true, "m4v": true, "mov": true, "webm": true, "mkv": true, "ogv": true, "ts": true, "m3u8": true, "mpd": true, "flv": true, "avi": true,
	"mp3": true, "m4a": true, "aac": true, "ogg": true, "oga": true, "opus": true, "flac": true, "wav": true, "weba": true}
