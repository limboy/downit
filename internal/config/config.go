// Package config holds Downit's settings and the folder where its state lives.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Dir is where settings, the library and subscriptions are kept:
// macOS ~/Library/Application Support/Downit, Windows %AppData%\Downit,
// Linux ~/.config/Downit. DOWNIT_HOME overrides it.
func Dir() string {
	if d := os.Getenv("DOWNIT_HOME"); d != "" {
		return d
	}
	base, err := os.UserConfigDir()
	if err != nil {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "Downit")
}

// File returns a path inside Dir, creating Dir if needed.
func File(name string) string {
	d := Dir()
	_ = os.MkdirAll(d, 0o755)
	return filepath.Join(d, name)
}

// Settings are shared by every command and by the MCP server.
type Settings struct {
	Folder          string `json:"folder" desc:"Save downloads to this folder"`
	Name            string `json:"name" desc:"File name template: {title} {site} {author} {quality} {date} {id} {playlist} {index}; / makes folders"`
	SiteFolders     bool   `json:"site-folders" desc:"A folder for each site"`
	PlaylistFolders bool   `json:"playlist-folders" desc:"A folder for each playlist"`
	MediaServer     bool   `json:"media-server" desc:"Lay out files for Plex, Jellyfin, Emby and Kodi"`
	SkipExisting    bool   `json:"skip-existing" desc:"Skip what's already downloaded"`
	DownloadAs      string `json:"download-as" desc:"Download as video or audio" values:"video,audio"`
	Quality         string `json:"quality" desc:"The highest quality a download picks" values:"best,2160,1440,1080,720,480,360"`
	PreferH264      bool   `json:"prefer-h264" desc:"Prefer H.264 and AAC, which play everywhere"`
	VideoFormat     string `json:"video-format" desc:"Container for video" values:"mp4,mkv,mov,webm"`
	AudioFormat     string `json:"audio-format" desc:"Format for audio" values:"m4a,mp3,opus,flac,wav"`
	Metadata        bool   `json:"metadata" desc:"Write title, artist and artwork into the file"`
	Thumbnail       bool   `json:"thumbnail" desc:"Save the thumbnail as a picture beside the file"`
	DateFiles       bool   `json:"date-files" desc:"Date files when they were published"`
	Sponsors        string `json:"sponsors" desc:"Sponsors in YouTube videos (SponsorBlock)" values:"keep,mark,remove"`
	Subs            string `json:"subs" desc:"Subtitle languages to download, e.g. en,de (empty: none)"`
	SubFormat       string `json:"sub-format" desc:"Subtitle file format" values:"vtt,srt"`
	EmbedSubs       bool   `json:"embed-subs" desc:"Put subtitles inside videos instead of beside them"`
	Downloads       int    `json:"downloads" desc:"Downloads at once" min:"1" max:"16"`
	Connections     int    `json:"connections" desc:"Connections per download" min:"1" max:"32"`
	Rate            string `json:"rate" desc:"Speed limit for all downloads, e.g. 2M or 500K (empty: none)"`
	Proxy           string `json:"proxy" desc:"Proxy URL, e.g. socks5://127.0.0.1:1080 (empty: system proxy)"`
	Cookies         string `json:"cookies" desc:"A Netscape cookie file with your sign-ins, used unless --cookies or --no-cookies (empty: none)"`
	BrowserCookies  bool   `json:"browser-cookies" desc:"Use sign-in cookies from Downit's built-in browser when no cookie file is set"`
	OfferClipboard  bool   `json:"offer-clipboard" desc:"Offer links copied to the clipboard when returning to the app"`
	KeepAwake       bool   `json:"keep-awake" desc:"Keep the computer awake while downloads are running"`
}

// Defaults returns the settings a fresh install starts with.
func Defaults() Settings {
	home, _ := os.UserHomeDir()
	return Settings{
		Folder:         filepath.Join(home, "Downloads"),
		Name:           "{title}",
		SkipExisting:   true,
		DownloadAs:     "video",
		Quality:        "best",
		VideoFormat:    "mp4",
		AudioFormat:    "m4a",
		Metadata:       true,
		DateFiles:      true,
		Sponsors:       "keep",
		SubFormat:      "srt",
		Downloads:      2,
		Connections:    8,
		BrowserCookies: true,
		OfferClipboard: true,
		KeepAwake:      true,
	}
}

var mu sync.Mutex

// Load reads settings.json over the defaults.
func Load() (*Settings, error) {
	mu.Lock()
	defer mu.Unlock()
	s := Defaults()
	b, err := os.ReadFile(File("settings.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &s, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("settings.json: %w", err)
	}
	s.Folder = ExpandHome(s.Folder)
	return &s, nil
}

// Save writes settings.json.
func (s *Settings) Save() error {
	mu.Lock()
	defer mu.Unlock()
	return WriteJSON(File("settings.json"), s)
}

// WriteJSON writes v atomically.
func WriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ExpandHome turns a leading ~ into the home folder.
func ExpandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, p[1:])
	}
	return p
}

// Key describes one setting for `downit settings`.
type Key struct {
	Name   string
	Desc   string
	Values []string
	Kind   reflect.Kind
	Value  string
}

// Keys lists every setting with its current value.
func (s *Settings) Keys() []Key {
	v := reflect.ValueOf(s).Elem()
	t := v.Type()
	var out []Key
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		k := Key{Name: f.Tag.Get("json"), Desc: f.Tag.Get("desc"), Kind: f.Type.Kind()}
		if vals := f.Tag.Get("values"); vals != "" {
			k.Values = strings.Split(vals, ",")
		} else if k.Kind == reflect.Bool {
			k.Values = []string{"on", "off"}
		}
		k.Value = format(v.Field(i))
		out = append(out, k)
	}
	return out
}

func format(v reflect.Value) string {
	switch v.Kind() {
	case reflect.Bool:
		if v.Bool() {
			return "on"
		}
		return "off"
	case reflect.Int:
		return strconv.FormatInt(v.Int(), 10)
	default:
		return v.String()
	}
}

// Get returns one setting's value as text.
func (s *Settings) Get(name string) (string, error) {
	for _, k := range s.Keys() {
		if k.Name == name {
			return k.Value, nil
		}
	}
	return "", unknownKey(name)
}

func unknownKey(name string) error {
	var names []string
	for _, k := range (&Settings{}).Keys() {
		names = append(names, k.Name)
	}
	sort.Strings(names)
	return fmt.Errorf("unknown setting %q; settings are: %s", name, strings.Join(names, ", "))
}

// Set changes one setting from text, validating it.
func (s *Settings) Set(name, value string) error {
	v := reflect.ValueOf(s).Elem()
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Tag.Get("json") != name {
			continue
		}
		fv := v.Field(i)
		switch fv.Kind() {
		case reflect.Bool:
			b, err := ParseBool(value)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			fv.SetBool(b)
		case reflect.Int:
			n, err := strconv.Atoi(value)
			if err != nil {
				return fmt.Errorf("%s: %q is not a number", name, value)
			}
			if lo, err := strconv.Atoi(f.Tag.Get("min")); err == nil && n < lo {
				return fmt.Errorf("%s: at least %d", name, lo)
			}
			if hi, err := strconv.Atoi(f.Tag.Get("max")); err == nil && n > hi {
				return fmt.Errorf("%s: at most %d", name, hi)
			}
			fv.SetInt(int64(n))
		default:
			if vals := f.Tag.Get("values"); vals != "" {
				ok := false
				for _, a := range strings.Split(vals, ",") {
					if strings.EqualFold(a, value) {
						value, ok = a, true
					}
				}
				if !ok {
					return fmt.Errorf("%s: %q is not one of %s", name, value, strings.ReplaceAll(vals, ",", ", "))
				}
			}
			if name == "folder" {
				value = ExpandHome(value)
				if abs, err := filepath.Abs(value); err == nil {
					value = abs
				}
			}
			fv.SetString(value)
		}
		return nil
	}
	return unknownKey(name)
}

// Reset puts one setting (or all, with name "") back to its default.
func (s *Settings) Reset(name string) error {
	d := Defaults()
	if name == "" {
		*s = d
		return nil
	}
	val, err := d.Get(name)
	if err != nil {
		return err
	}
	return s.Set(name, val)
}

// ParseBool accepts on/off, yes/no, true/false, 1/0.
func ParseBool(s string) (bool, error) {
	switch strings.ToLower(s) {
	case "on", "yes", "true", "1", "y":
		return true, nil
	case "off", "no", "false", "0", "n":
		return false, nil
	}
	return false, fmt.Errorf("%q is not on or off", s)
}

// QualityHeight turns "1080", "1080p" or "best" into a height cap (0 = best).
func QualityHeight(q string) (int, error) {
	q = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(q)), "p")
	switch q {
	case "", "best", "max":
		return 0, nil
	case "4k":
		return 2160, nil
	}
	n, err := strconv.Atoi(q)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("quality %q: use best, 2160, 1440, 1080, 720, 480 or 360", q)
	}
	return n, nil
}
