// Package naming builds file names from templates and media-server layouts.
package naming

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Vars fill a file name template.
type Vars struct {
	Title, Site, Author, Quality, ID, Playlist string
	Date                                       time.Time
	Index                                      int
}

var reVar = regexp.MustCompile(`\{([a-z]+)\}`)

// Render fills tpl; "/" in the template makes folders, but "/" inside a
// value does not.
func Render(tpl string, v Vars) string {
	if strings.TrimSpace(tpl) == "" {
		tpl = "{title}"
	}
	parts := strings.Split(filepath.ToSlash(tpl), "/")
	var out []string
	for _, p := range parts {
		s := reVar.ReplaceAllStringFunc(p, func(m string) string {
			switch m[1 : len(m)-1] {
			case "title":
				return v.Title
			case "site":
				return v.Site
			case "author", "channel", "uploader":
				return v.Author
			case "quality":
				return v.Quality
			case "id":
				return v.ID
			case "date":
				if v.Date.IsZero() {
					return time.Now().Format("2006-01-02")
				}
				return v.Date.Format("2006-01-02")
			case "year":
				if v.Date.IsZero() {
					return time.Now().Format("2006")
				}
				return v.Date.Format("2006")
			case "playlist":
				return v.Playlist
			case "index":
				if v.Index > 0 {
					return fmt.Sprintf("%02d", v.Index)
				}
				return ""
			}
			return m
		})
		s = Clean(s)
		if s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		out = []string{"download"}
	}
	return filepath.Join(out...)
}

var reSpace = regexp.MustCompile(`\s+`)

// Clean makes s safe as one file or folder name on every system.
func Clean(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r < 32 || r == 127:
			return ' '
		case strings.ContainsRune(`/\:*?"<>|`, r):
			switch r {
			case ':':
				return '：'
			case '/', '\\':
				return '-'
			case '?':
				return '？'
			case '"':
				return '\''
			case '|':
				return '-'
			}
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(reSpace.ReplaceAllString(s, " "))
	s = strings.Trim(s, ". ")
	// Leave room for ".f137.webm.part.json" and similar on 255-byte limits.
	const max = 180
	if len(s) > max {
		cut := max
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = strings.TrimSpace(s[:cut])
	}
	return s
}

// MediaServer lays out a file the way Plex, Jellyfin, Emby and Kodi expect:
// the channel is the show, the year is the season.
//
//	<root>/<Channel>/Season 2024/<Channel> - S2024E0315 - <Title> [<id>].<ext>
func MediaServer(root string, v Vars) (showDir, seasonDir, base string) {
	show := Clean(v.Author)
	if show == "" {
		show = Clean(v.Site)
	}
	if show == "" {
		show = "Downit"
	}
	d := v.Date
	if d.IsZero() {
		d = time.Now()
	}
	showDir = filepath.Join(root, show)
	seasonDir = filepath.Join(showDir, fmt.Sprintf("Season %d", d.Year()))
	ep := fmt.Sprintf("S%dE%s", d.Year(), episode(v))
	title := Clean(v.Title)
	if v.ID != "" && len(v.ID) <= 24 {
		title += " [" + Clean(v.ID) + "]"
	}
	base = Clean(fmt.Sprintf("%s - %s - %s", show, ep, title))
	return
}

// episode numbers by date, MMDD, plus the playlist position when items share a day.
func episode(v Vars) string {
	d := v.Date
	if d.IsZero() {
		d = time.Now()
	}
	if v.Index > 0 {
		return fmt.Sprintf("%02d%02d%02d", int(d.Month()), d.Day(), v.Index%100)
	}
	return fmt.Sprintf("%02d%02d", int(d.Month()), d.Day())
}

// TVShowNFO describes the show for media servers.
func TVShowNFO(show, site string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<tvshow>
  <title>%s</title>
  <studio>%s</studio>
</tvshow>
`, xmlEscape(show), xmlEscape(site))
}

// EpisodeNFO describes one episode for media servers.
func EpisodeNFO(v Vars, plot string) string {
	d := v.Date
	if d.IsZero() {
		d = time.Now()
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<episodedetails>
  <title>%s</title>
  <showtitle>%s</showtitle>
  <season>%d</season>
  <episode>%s</episode>
  <aired>%s</aired>
  <plot>%s</plot>
  <uniqueid type="%s" default="true">%s</uniqueid>
</episodedetails>
`, xmlEscape(v.Title), xmlEscape(v.Author), d.Year(), strings.TrimLeft(episode(v), "0"), d.Format("2006-01-02"),
		xmlEscape(plot), xmlEscape(strings.ToLower(v.Site)), xmlEscape(v.ID))
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}
