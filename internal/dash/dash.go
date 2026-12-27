// Package dash parses MPEG-DASH (.mpd) manifests into downloadable media formats.
package dash

import (
	"encoding/xml"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"downit/internal/media"
)

// ErrDRM is returned when every representation in an MPD requires DRM.
var ErrDRM = errors.New("this DASH stream is DRM-protected, and DRM-protected media can't be downloaded")

type mpdXML struct {
	Type     string      `xml:"type,attr"`
	Duration string      `xml:"mediaPresentationDuration,attr"`
	BaseURLs []string    `xml:"BaseURL"`
	Periods  []periodXML `xml:"Period"`
}

type periodXML struct {
	Duration       string             `xml:"duration,attr"`
	BaseURLs       []string           `xml:"BaseURL"`
	AdaptationSets []adaptationSetXML `xml:"AdaptationSet"`
}

type adaptationSetXML struct {
	MimeType           string                `xml:"mimeType,attr"`
	ContentType        string                `xml:"contentType,attr"`
	Lang               string                `xml:"lang,attr"`
	Codecs             string                `xml:"codecs,attr"`
	FrameRate          string                `xml:"frameRate,attr"`
	BaseURLs           []string              `xml:"BaseURL"`
	ContentProtections []contentProtection   `xml:"ContentProtection"`
	SegmentTemplate    *segmentTemplateXML   `xml:"SegmentTemplate"`
	SegmentList        *segmentListXML       `xml:"SegmentList"`
	Representations    []representationXML   `xml:"Representation"`
}

type representationXML struct {
	ID                 string              `xml:"id,attr"`
	Bandwidth          int64               `xml:"bandwidth,attr"`
	Width              int                 `xml:"width,attr"`
	Height             int                 `xml:"height,attr"`
	FrameRate          string              `xml:"frameRate,attr"`
	MimeType           string              `xml:"mimeType,attr"`
	Codecs             string              `xml:"codecs,attr"`
	FBContentLength    int64               `xml:"FBContentLength,attr"`
	BaseURLs           []string            `xml:"BaseURL"`
	ContentProtections []contentProtection `xml:"ContentProtection"`
	SegmentTemplate    *segmentTemplateXML `xml:"SegmentTemplate"`
	SegmentList        *segmentListXML     `xml:"SegmentList"`
}

type contentProtection struct {
	SchemeIDURI string `xml:"schemeIdUri,attr"`
	Value       string `xml:"value,attr"`
}

type segmentTemplateXML struct {
	Timescale       int64               `xml:"timescale,attr"`
	Duration        int64               `xml:"duration,attr"`
	StartNumber     int64               `xml:"startNumber,attr"`
	Media           string              `xml:"media,attr"`
	Initialization  string              `xml:"initialization,attr"`
	SegmentTimeline *segmentTimelineXML `xml:"SegmentTimeline"`
}

type segmentTimelineXML struct {
	S []timelineS `xml:"S"`
}

type timelineS struct {
	T *int64 `xml:"t,attr"`
	D int64  `xml:"d,attr"`
	R int64  `xml:"r,attr"`
}

type segmentListXML struct {
	Initialization *struct {
		SourceURL string `xml:"sourceURL,attr"`
	} `xml:"Initialization"`
	SegmentURLs []struct {
		Media string `xml:"media,attr"`
	} `xml:"SegmentURL"`
}

// Parse reads an MPD document and returns formats, total duration, and whether it is live.
func Parse(baseURL string, data []byte, headers map[string]string) ([]media.Format, float64, bool, error) {
	var m mpdXML
	if err := xml.Unmarshal(data, &m); err != nil {
		return nil, 0, false, fmt.Errorf("not a valid DASH manifest: %w", err)
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		return nil, 0, false, err
	}
	live := strings.EqualFold(m.Type, "dynamic")
	totalDur := parseISO8601Duration(m.Duration)
	mpdBase := resolveChain(base, m.BaseURLs)

	var formats []media.Format
	sawDRM := false
	seenID := map[string]int{}
	uniq := func(id string) string {
		if id == "" {
			id = "dash"
		}
		seenID[id]++
		if seenID[id] > 1 {
			return fmt.Sprintf("%s-%d", id, seenID[id])
		}
		return id
	}

	for _, period := range m.Periods {
		pBase := resolveChain(mpdBase, period.BaseURLs)
		pDur := parseISO8601Duration(period.Duration)
		if pDur <= 0 {
			pDur = totalDur
		}
		for _, as := range period.AdaptationSets {
			if hasDRM(as.ContentProtections) {
				sawDRM = true
				continue
			}
			asBase := resolveChain(pBase, as.BaseURLs)
			for _, rep := range as.Representations {
				if hasDRM(rep.ContentProtections) {
					sawDRM = true
					continue
				}
				repBase := resolveChain(asBase, rep.BaseURLs)
				mime := firstNonEmpty(rep.MimeType, as.MimeType)
				ctype := strings.ToLower(as.ContentType)
				isAudio := strings.HasPrefix(strings.ToLower(mime), "audio/") || ctype == "audio"
				isVideo := strings.HasPrefix(strings.ToLower(mime), "video/") || ctype == "video" || rep.Height > 0 || rep.Width > 0
				if !isAudio && !isVideo {
					continue
				}

				codecs := firstNonEmpty(rep.Codecs, as.Codecs)
				vc, ac := media.Codecs(codecs)
				ext := "mp4"
				if strings.Contains(strings.ToLower(mime), "webm") {
					ext = "webm"
				}
				if isAudio {
					vc = "none"
					if ac == "" {
						ac = codecs
					}
					if ext == "mp4" {
						ext = "m4a"
					} else {
						ext = "weba"
					}
				} else {
					ac = "none"
					if vc == "" {
						vc = codecs
					}
				}

				f := media.Format{
					ID:      uniq("dash-" + rep.ID),
					Ext:     ext,
					Width:   rep.Width,
					Height:  rep.Height,
					FPS:     parseFrameRate(firstNonEmpty(rep.FrameRate, as.FrameRate)),
					VCodec:  vc,
					ACodec:  ac,
					TBR:     float64(rep.Bandwidth) / 1000,
					Size:    rep.FBContentLength,
					Headers: headers,
					Lang:    as.Lang,
				}
				if isAudio {
					f.ABR = f.TBR
				}

				st := mergeTemplate(as.SegmentTemplate, rep.SegmentTemplate)
				sl := rep.SegmentList
				if sl == nil {
					sl = as.SegmentList
				}

				switch {
				case st != nil && st.Media != "":
					initURL, segs := expandTemplate(repBase, st, rep.ID, rep.Bandwidth, pDur)
					if len(segs) == 0 {
						continue
					}
					f.Protocol = "mpd"
					f.URL = baseURL
					f.InitURL = initURL
					f.Segments = segs
				case sl != nil && len(sl.SegmentURLs) > 0:
					if sl.Initialization != nil && sl.Initialization.SourceURL != "" {
						f.InitURL = resolveRef(repBase, sl.Initialization.SourceURL)
					}
					for _, su := range sl.SegmentURLs {
						if su.Media != "" {
							f.Segments = append(f.Segments, resolveRef(repBase, su.Media))
						}
					}
					if len(f.Segments) == 0 {
						continue
					}
					f.Protocol = "mpd"
					f.URL = baseURL
				case len(rep.BaseURLs) > 0 || len(as.BaseURLs) > 0 || len(period.BaseURLs) > 0:
					// Single-file representation (SegmentBase / direct BaseURL).
					f.Protocol = "https"
					f.URL = repBase.String()
				default:
					continue
				}
				formats = append(formats, f)
			}
		}
	}
	if len(formats) == 0 {
		if sawDRM {
			return nil, totalDur, live, ErrDRM
		}
		return nil, totalDur, live, errors.New("DASH manifest has no downloadable streams")
	}
	return formats, totalDur, live, nil
}

func hasDRM(cps []contentProtection) bool {
	for _, cp := range cps {
		s := strings.ToLower(cp.SchemeIDURI + " " + cp.Value)
		if strings.Contains(s, "edef8ba9-79d6-4ace-a3c8-27dcd51d21ed") || // Widevine
			strings.Contains(s, "9a04f079-9840-4286-ab92-e65be0885f95") || // PlayReady
			strings.Contains(s, "94ce86fb-07ff-4f43-adb8-93d2fa968ca2") || // FairPlay
			strings.Contains(s, "cenc") || strings.Contains(s, "cbcs") || strings.Contains(s, "drm") {
			return true
		}
	}
	return false
}

func mergeTemplate(parent, child *segmentTemplateXML) *segmentTemplateXML {
	if parent == nil && child == nil {
		return nil
	}
	out := &segmentTemplateXML{StartNumber: 1, Timescale: 1}
	apply := func(t *segmentTemplateXML) {
		if t == nil {
			return
		}
		if t.Timescale > 0 {
			out.Timescale = t.Timescale
		}
		if t.Duration > 0 {
			out.Duration = t.Duration
		}
		if t.StartNumber > 0 {
			out.StartNumber = t.StartNumber
		}
		if t.Media != "" {
			out.Media = t.Media
		}
		if t.Initialization != "" {
			out.Initialization = t.Initialization
		}
		if t.SegmentTimeline != nil {
			out.SegmentTimeline = t.SegmentTimeline
		}
	}
	apply(parent)
	apply(child)
	return out
}

func expandTemplate(base *url.URL, st *segmentTemplateXML, repID string, bw int64, durSec float64) (string, []string) {
	var initURL string
	if st.Initialization != "" {
		initURL = resolveRef(base, substitute(st.Initialization, repID, bw, st.StartNumber, 0))
	}
	var segs []string
	if st.SegmentTimeline != nil && len(st.SegmentTimeline.S) > 0 {
		var curTime int64
		num := st.StartNumber
		for _, s := range st.SegmentTimeline.S {
			if s.T != nil {
				curTime = *s.T
			}
			repeat := s.R
			if repeat < 0 {
				repeat = 0
			}
			for r := int64(0); r <= repeat; r++ {
				segs = append(segs, resolveRef(base, substitute(st.Media, repID, bw, num, curTime)))
				curTime += s.D
				num++
				if len(segs) > 50000 {
					return initURL, segs
				}
			}
		}
		return initURL, segs
	}
	if st.Duration > 0 && st.Timescale > 0 && durSec > 0 {
		segDur := float64(st.Duration) / float64(st.Timescale)
		count := int(math.Ceil(durSec / segDur))
		if count > 50000 {
			count = 50000
		}
		for i := 0; i < count; i++ {
			num := st.StartNumber + int64(i)
			t := int64(i) * st.Duration
			segs = append(segs, resolveRef(base, substitute(st.Media, repID, bw, num, t)))
		}
	}
	return initURL, segs
}

var reDashVar = regexp.MustCompile(`\$(RepresentationID|Bandwidth|Number|Time)(%0(\d+)d)?\$`)

func substitute(tpl, repID string, bw, num, tm int64) string {
	s := strings.ReplaceAll(tpl, "$$", "\x00")
	s = reDashVar.ReplaceAllStringFunc(s, func(m string) string {
		sub := reDashVar.FindStringSubmatch(m)
		name, widthStr := sub[1], sub[3]
		width, _ := strconv.Atoi(widthStr)
		fmtInt := func(v int64) string {
			if width > 0 {
				return fmt.Sprintf("%0*d", width, v)
			}
			return strconv.FormatInt(v, 10)
		}
		switch name {
		case "RepresentationID":
			return repID
		case "Bandwidth":
			return fmtInt(bw)
		case "Number":
			return fmtInt(num)
		case "Time":
			return fmtInt(tm)
		}
		return m
	})
	return strings.ReplaceAll(s, "\x00", "$")
}

func resolveChain(base *url.URL, refs []string) *url.URL {
	if len(refs) == 0 || strings.TrimSpace(refs[0]) == "" {
		return base
	}
	r, err := url.Parse(strings.TrimSpace(refs[0]))
	if err != nil {
		return base
	}
	return base.ResolveReference(r)
}

func resolveRef(base *url.URL, ref string) string {
	r, err := url.Parse(strings.TrimSpace(ref))
	if err != nil || base == nil {
		return ref
	}
	u := base.ResolveReference(r)
	if u.RawQuery == "" && base.RawQuery != "" && u.Host == base.Host && !strings.Contains(ref, "?") {
		u.RawQuery = base.RawQuery
	}
	return u.String()
}

var reISODur = regexp.MustCompile(`^P(?:(\d+)D)?(?:T(?:(\d+)H)?(?:(\d+)M)?(?:(\d+(?:\.\d+)?)S)?)?$`)

func parseISO8601Duration(s string) float64 {
	m := reISODur.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0
	}
	var total float64
	if m[1] != "" {
		d, _ := strconv.ParseFloat(m[1], 64)
		total += d * 86400
	}
	if m[2] != "" {
		h, _ := strconv.ParseFloat(m[2], 64)
		total += h * 3600
	}
	if m[3] != "" {
		mn, _ := strconv.ParseFloat(m[3], 64)
		total += mn * 60
	}
	if m[4] != "" {
		sec, _ := strconv.ParseFloat(m[4], 64)
		total += sec
	}
	return total
}

func parseFrameRate(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if num, den, ok := strings.Cut(s, "/"); ok {
		n, err1 := strconv.ParseFloat(num, 64)
		d, err2 := strconv.ParseFloat(den, 64)
		if err1 == nil && err2 == nil && d > 0 {
			return n / d
		}
		return 0
	}
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
