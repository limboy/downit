// Package hls parses HTTP Live Streaming playlists.
package hls

import (
	"bufio"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Variant is one #EXT-X-STREAM-INF entry of a master playlist.
type Variant struct {
	URL        string
	Bandwidth  int
	Width      int
	Height     int
	FPS        float64
	Codecs     string
	AudioGroup string
}

// Rendition is an #EXT-X-MEDIA entry (alternate audio or subtitles).
type Rendition struct {
	Type     string
	GroupID  string
	Name     string
	Language string
	URL      string
	Default  bool
}

// Master is a parsed master playlist.
type Master struct {
	Variants   []Variant
	Renditions []Rendition
}

// Key is an #EXT-X-KEY.
type Key struct {
	Method string
	URL    string
	IV     []byte
}

// Map is an #EXT-X-MAP init segment.
type Map struct {
	URL       string
	ByteRange *ByteRange
}

// ByteRange is a sub-range of a resource.
type ByteRange struct{ Offset, Length int64 }

// Segment is one media segment.
type Segment struct {
	URL       string
	Duration  float64
	Seq       int64
	Key       *Key
	Map       *Map
	ByteRange *ByteRange
}

// Media is a parsed media playlist.
type Media struct {
	TargetDuration float64
	MediaSequence  int64
	Ended          bool
	VOD            bool
	Segments       []Segment
}

// IsMaster reports whether text is a master playlist.
func IsMaster(text string) bool { return strings.Contains(text, "#EXT-X-STREAM-INF") }

// Attrs parses an attribute list: KEY=value,KEY2="quoted, value".
func Attrs(s string) map[string]string {
	out := map[string]string{}
	for len(s) > 0 {
		eq := strings.IndexByte(s, '=')
		if eq < 0 {
			break
		}
		key := strings.TrimSpace(s[:eq])
		s = s[eq+1:]
		var val string
		if strings.HasPrefix(s, `"`) {
			end := strings.IndexByte(s[1:], '"')
			if end < 0 {
				val, s = s[1:], ""
			} else {
				val, s = s[1:1+end], s[2+end:]
			}
			s = strings.TrimPrefix(s, ",")
		} else {
			comma := strings.IndexByte(s, ',')
			if comma < 0 {
				val, s = s, ""
			} else {
				val, s = s[:comma], s[comma+1:]
			}
		}
		out[strings.ToUpper(key)] = val
	}
	return out
}

func resolve(base *url.URL, ref string) string {
	r, err := url.Parse(strings.TrimSpace(ref))
	if err != nil || base == nil {
		return ref
	}
	u := base.ResolveReference(r)
	// Many CDNs sign the playlist URL and expect the same query on children.
	if u.RawQuery == "" && base.RawQuery != "" && u.Host == base.Host && !strings.Contains(ref, "?") {
		u.RawQuery = base.RawQuery
	}
	return u.String()
}

// ParseMaster reads a master playlist; URLs are resolved against base.
func ParseMaster(baseURL, text string) (*Master, error) {
	base, _ := url.Parse(baseURL)
	m := &Master{}
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var pending *Variant
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "#EXT-X-STREAM-INF:"):
			a := Attrs(line[len("#EXT-X-STREAM-INF:"):])
			v := Variant{Codecs: a["CODECS"], AudioGroup: a["AUDIO"]}
			v.Bandwidth, _ = strconv.Atoi(a["BANDWIDTH"])
			if ab, err := strconv.Atoi(a["AVERAGE-BANDWIDTH"]); err == nil && ab > 0 {
				v.Bandwidth = ab
			}
			if r := strings.SplitN(a["RESOLUTION"], "x", 2); len(r) == 2 {
				v.Width, _ = strconv.Atoi(r[0])
				v.Height, _ = strconv.Atoi(r[1])
			}
			v.FPS, _ = strconv.ParseFloat(a["FRAME-RATE"], 64)
			pending = &v
		case strings.HasPrefix(line, "#EXT-X-MEDIA:"):
			a := Attrs(line[len("#EXT-X-MEDIA:"):])
			r := Rendition{Type: a["TYPE"], GroupID: a["GROUP-ID"], Name: a["NAME"], Language: a["LANGUAGE"], Default: a["DEFAULT"] == "YES"}
			if a["URI"] != "" {
				r.URL = resolve(base, a["URI"])
			}
			m.Renditions = append(m.Renditions, r)
		case line == "" || strings.HasPrefix(line, "#"):
		default:
			if pending != nil {
				pending.URL = resolve(base, line)
				m.Variants = append(m.Variants, *pending)
				pending = nil
			}
		}
	}
	if len(m.Variants) == 0 {
		return nil, fmt.Errorf("master playlist has no streams")
	}
	return m, sc.Err()
}

// ParseMedia reads a media playlist; URLs are resolved against base.
func ParseMedia(baseURL, text string) (*Media, error) {
	if !strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(text, "\ufeff")), "#EXTM3U") {
		return nil, fmt.Errorf("not an HLS playlist")
	}
	base, _ := url.Parse(baseURL)
	p := &Media{}
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var (
		key      *Key
		mp       *Map
		dur      float64
		br       *ByteRange
		nextOff  int64
		seq      int64
		haveInf  bool
		lastURL  string
		seqStart = true
	)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "#EXT-X-TARGETDURATION:"):
			p.TargetDuration, _ = strconv.ParseFloat(line[len("#EXT-X-TARGETDURATION:"):], 64)
		case strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"):
			p.MediaSequence, _ = strconv.ParseInt(line[len("#EXT-X-MEDIA-SEQUENCE:"):], 10, 64)
			if seqStart {
				seq = p.MediaSequence
			}
		case strings.HasPrefix(line, "#EXT-X-PLAYLIST-TYPE:"):
			p.VOD = strings.Contains(line, "VOD")
		case line == "#EXT-X-ENDLIST":
			p.Ended = true
		case strings.HasPrefix(line, "#EXT-X-KEY:"):
			a := Attrs(line[len("#EXT-X-KEY:"):])
			if a["METHOD"] == "NONE" {
				key = nil
				continue
			}
			k := &Key{Method: a["METHOD"], URL: resolve(base, a["URI"])}
			if iv := strings.TrimPrefix(strings.TrimPrefix(a["IV"], "0x"), "0X"); iv != "" {
				k.IV = hexBytes(iv)
			}
			key = k
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			a := Attrs(line[len("#EXT-X-MAP:"):])
			mp = &Map{URL: resolve(base, a["URI"])}
			if a["BYTERANGE"] != "" {
				mp.ByteRange, _ = parseRange(a["BYTERANGE"], 0)
			}
		case strings.HasPrefix(line, "#EXTINF:"):
			v := line[len("#EXTINF:"):]
			if i := strings.IndexByte(v, ','); i >= 0 {
				v = v[:i]
			}
			dur, _ = strconv.ParseFloat(v, 64)
			haveInf = true
		case strings.HasPrefix(line, "#EXT-X-BYTERANGE:"):
			br, _ = parseRange(line[len("#EXT-X-BYTERANGE:"):], nextOff)
		case line == "" || strings.HasPrefix(line, "#"):
		default:
			if !haveInf {
				continue
			}
			seqStart = false
			u := resolve(base, line)
			s := Segment{URL: u, Duration: dur, Seq: seq, Key: key, Map: mp}
			if br != nil {
				if u != lastURL && br.Offset == nextOff && nextOff != 0 {
					// Implicit offset only continues within the same resource.
					br.Offset = 0
				}
				s.ByteRange = br
				nextOff = br.Offset + br.Length
			}
			lastURL = u
			p.Segments = append(p.Segments, s)
			seq++
			dur, br, haveInf = 0, nil, false
		}
	}
	if p.VOD {
		p.Ended = true
	}
	return p, sc.Err()
}

func parseRange(s string, prevEnd int64) (*ByteRange, error) {
	parts := strings.SplitN(s, "@", 2)
	n, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return nil, err
	}
	r := &ByteRange{Length: n, Offset: prevEnd}
	if len(parts) == 2 {
		r.Offset, err = strconv.ParseInt(parts[1], 10, 64)
	}
	return r, err
}

func hexBytes(s string) []byte {
	if len(s)%2 == 1 {
		s = "0" + s
	}
	b := make([]byte, len(s)/2)
	for i := range b {
		v, err := strconv.ParseUint(s[2*i:2*i+2], 16, 8)
		if err != nil {
			return nil
		}
		b[i] = byte(v)
	}
	// Pad on the left to 16 bytes.
	if len(b) < 16 {
		b = append(make([]byte, 16-len(b)), b...)
	}
	return b
}

// TotalDuration sums segment durations.
func (m *Media) TotalDuration() float64 {
	var d float64
	for _, s := range m.Segments {
		d += s.Duration
	}
	return d
}
