package extract

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"downit/internal/media"
	"downit/internal/netx"
)

func getJSON(ctx context.Context, x *Context, u string, v any) error {
	b, _, err := netx.Get(ctx, x.Client, u, map[string]string{"Accept": "application/json"}, 32<<20)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// ---- Internet Archive -------------------------------------------------------

var archiveSite = Site{
	Name:  "Internet Archive",
	Reads: "videos, audio and collections of files",
	Match: func(u *url.URL) bool {
		h := strings.TrimPrefix(u.Hostname(), "www.")
		return h == "archive.org" && strings.HasPrefix(u.Path, "/details/")
	},
	Extract: extractArchive,
}

type iaFile struct {
	Name     string `json:"name"`
	Source   string `json:"source"`
	Original string `json:"original"`
	Format   string `json:"format"`
	Size     string `json:"size"`
	Length   string `json:"length"`
	Height   string `json:"height"`
	Width    string `json:"width"`
	Title    string `json:"title"`
}

func flexString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var arr []string
	if json.Unmarshal(raw, &arr) == nil {
		return strings.Join(arr, ", ")
	}
	return ""
}

func extractArchive(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
	rest := strings.TrimPrefix(u.EscapedPath(), "/details/")
	id, file, _ := strings.Cut(rest, "/")
	if id == "" {
		return nil, ErrNoMedia
	}
	if f, err := url.PathUnescape(file); err == nil {
		file = f
	}
	var meta struct {
		Metadata map[string]json.RawMessage `json:"metadata"`
		Files    []iaFile                   `json:"files"`
	}
	if err := getJSON(ctx, x, "https://archive.org/metadata/"+url.PathEscape(id), &meta); err != nil {
		return nil, err
	}
	if len(meta.Files) == 0 {
		return nil, fmt.Errorf("item %q not found", id)
	}
	groups := map[string][]iaFile{}
	var order []string
	for _, f := range meta.Files {
		ext := strings.ToLower(strings.TrimPrefix(path.Ext(f.Name), "."))
		if !media.MediaExts[ext] || ext == "m3u8" {
			continue
		}
		key := f.Name
		if f.Source != "original" && f.Original != "" {
			key = f.Original
		}
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], f)
	}
	if len(order) == 0 {
		return nil, ErrNoMedia
	}
	m := &media.Media{
		ID:          id,
		Site:        "Internet Archive",
		Extractor:   "archive",
		Title:       flexString(meta.Metadata["title"]),
		Author:      flexString(meta.Metadata["creator"]),
		Description: flexString(meta.Metadata["description"]),
		Thumbnail:   "https://archive.org/services/img/" + id,
		Date:        parseDate(flexString(meta.Metadata["date"])),
	}
	if file != "" {
		if _, ok := groups[file]; !ok {
			return nil, fmt.Errorf("file %q is not media in item %q", file, id)
		}
		order = []string{file}
	}
	if len(order) > 1 {
		m.IsPlaylist = true
		for _, k := range order {
			title := k
			for _, f := range groups[k] {
				if f.Title != "" {
					title = f.Title
				}
			}
			m.Entries = append(m.Entries, media.Entry{
				URL:   "https://archive.org/details/" + id + "/" + escapePath(k),
				ID:    id + "/" + k,
				Title: title,
			})
		}
		return m, nil
	}
	key := order[0]
	if file != "" {
		m.ID = id + "/" + key
		for _, f := range groups[key] {
			if f.Title != "" {
				m.Title = f.Title
			}
		}
		if m.Title == "" {
			m.Title = strings.TrimSuffix(key, path.Ext(key))
		}
	}
	for i, f := range groups[key] {
		ext := strings.ToLower(strings.TrimPrefix(path.Ext(f.Name), "."))
		mf := media.Format{
			ID:       fmt.Sprintf("ia-%d", i),
			Ext:      ext,
			URL:      "https://archive.org/download/" + id + "/" + escapePath(f.Name),
			Protocol: "https",
			Note:     f.Format,
		}
		mf.Size, _ = strconv.ParseInt(f.Size, 10, 64)
		mf.Height, _ = strconv.Atoi(f.Height)
		mf.Width, _ = strconv.Atoi(f.Width)
		if media.AudioExts[ext] {
			mf.VCodec = "none"
		}
		if strings.Contains(strings.ToLower(f.Format), "h.264") || ext == "mp4" {
			if mf.VCodec == "" {
				mf.VCodec = "avc1"
			}
		}
		if f.Source == "original" {
			mf.Note = strings.TrimSpace(mf.Note + " original")
		}
		if d := parseLength(f.Length); d > m.Duration {
			m.Duration = d
		}
		m.Formats = append(m.Formats, mf)
	}
	for _, f := range meta.Files {
		ext := strings.ToLower(strings.TrimPrefix(path.Ext(f.Name), "."))
		if ext != "vtt" && ext != "srt" {
			continue
		}
		// Match subtitle files belonging to this item/key, or any if single video.
		stemKey := strings.TrimSuffix(key, path.Ext(key))
		if file != "" && !strings.HasPrefix(f.Name, stemKey) {
			continue
		}
		baseName := strings.TrimSuffix(path.Base(f.Name), path.Ext(f.Name))
		lang := "und"
		if dot := strings.LastIndexByte(baseName, '.'); dot >= 0 && len(baseName)-dot-1 <= 10 {
			lang = baseName[dot+1:]
		}
		m.Subtitles = append(m.Subtitles, media.Subtitle{
			Lang: lang,
			Name: path.Base(f.Name),
			Ext:  ext,
			URL:  "https://archive.org/download/" + id + "/" + escapePath(f.Name),
		})
	}
	return m, nil
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

func parseLength(s string) float64 {
	if s == "" {
		return 0
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f
	}
	var total float64
	for _, p := range strings.Split(s, ":") {
		f, _ := strconv.ParseFloat(p, 64)
		total = total*60 + f
	}
	return total
}

// ---- Bluesky -------------------------------------------------------------------

var reBskyPost = regexp.MustCompile(`^/profile/([^/]+)/post/([a-z0-9]+)`)

var blueskySite = Site{
	Name:  "Bluesky",
	Reads: "posts with video",
	Match: func(u *url.URL) bool {
		h := strings.TrimPrefix(u.Hostname(), "www.")
		return (h == "bsky.app" || h == "main.bsky.dev") && reBskyPost.MatchString(u.Path)
	},
	Extract: extractBluesky,
}

func extractBluesky(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
	p := reBskyPost.FindStringSubmatch(u.Path)
	handle, rkey := p[1], p[2]
	const api = "https://public.api.bsky.app/xrpc/"
	did := handle
	if !strings.HasPrefix(handle, "did:") {
		var r struct {
			DID string `json:"did"`
		}
		if err := getJSON(ctx, x, api+"com.atproto.identity.resolveHandle?handle="+url.QueryEscape(handle), &r); err != nil {
			return nil, fmt.Errorf("resolving %s: %w", handle, err)
		}
		did = r.DID
	}
	uri := "at://" + did + "/app.bsky.feed.post/" + rkey
	var r struct {
		Posts []struct {
			Author struct {
				Handle      string `json:"handle"`
				DisplayName string `json:"displayName"`
			} `json:"author"`
			Record struct {
				Text      string `json:"text"`
				CreatedAt string `json:"createdAt"`
			} `json:"record"`
			Embed json.RawMessage `json:"embed"`
		} `json:"posts"`
	}
	if err := getJSON(ctx, x, api+"app.bsky.feed.getPosts?uris="+url.QueryEscape(uri), &r); err != nil {
		return nil, err
	}
	if len(r.Posts) == 0 {
		return nil, fmt.Errorf("post not found")
	}
	post := r.Posts[0]
	type video struct {
		Type      string `json:"$type"`
		CID       string `json:"cid"`
		Playlist  string `json:"playlist"`
		Thumbnail string `json:"thumbnail"`
	}
	var embed struct {
		video
		Media *video `json:"media"`
	}
	_ = json.Unmarshal(post.Embed, &embed)
	v := embed.video
	if embed.Media != nil && embed.Media.Playlist != "" {
		v = *embed.Media
	}
	if v.Playlist == "" {
		return nil, fmt.Errorf("this post has no video")
	}
	fs, subs, _, err := HLSExtract(ctx, x.Client, v.Playlist, nil)
	if err != nil {
		return nil, err
	}
	author := post.Author.DisplayName
	if author == "" {
		author = post.Author.Handle
	}
	title := strings.TrimSpace(strings.SplitN(post.Record.Text, "\n", 2)[0])
	if r := []rune(title); len(r) > 80 {
		title = string(r[:80]) + "…"
	}
	if title == "" {
		title = "Video by " + author
	}
	return &media.Media{
		ID:          rkey,
		Title:       title,
		Site:        "Bluesky",
		Author:      author,
		Description: post.Record.Text,
		Thumbnail:   v.Thumbnail,
		Date:        parseDate(post.Record.CreatedAt),
		Formats:     fs,
		Subtitles:   subs,
		Extractor:   "bluesky",
	}, nil
}

// ---- PeerTube -----------------------------------------------------------------

var rePeerTube = regexp.MustCompile(`^/(?:w|videos/watch|videos/embed)/([0-9A-Za-z-]+)/?$`)

var peertubeSite = Site{
	Name:  "PeerTube",
	Reads: "videos and live streams on any instance",
	Loose: true,
	Match: func(u *url.URL) bool { return rePeerTube.MatchString(u.Path) },
	Extract: func(ctx context.Context, x *Context, u *url.URL) (*media.Media, error) {
		id := rePeerTube.FindStringSubmatch(u.Path)[1]
		var v struct {
			UUID        string  `json:"uuid"`
			Name        string  `json:"name"`
			Description string  `json:"description"`
			Duration    float64 `json:"duration"`
			PublishedAt string  `json:"publishedAt"`
			Originally  string  `json:"originallyPublishedAt"`
			IsLive      bool    `json:"isLive"`
			Thumbnail   string  `json:"thumbnailPath"`
			Preview     string  `json:"previewPath"`
			Account     struct {
				DisplayName string `json:"displayName"`
			} `json:"account"`
			Channel struct {
				DisplayName string `json:"displayName"`
			} `json:"channel"`
			Files    []ptFile `json:"files"`
			Playlist []struct {
				PlaylistURL string   `json:"playlistUrl"`
				Files       []ptFile `json:"files"`
			} `json:"streamingPlaylists"`
		}
		origin := u.Scheme + "://" + u.Host
		if err := getJSON(ctx, x, origin+"/api/v1/videos/"+url.PathEscape(id), &v); err != nil {
			return nil, err
		}
		if v.UUID == "" {
			return nil, fmt.Errorf("not a PeerTube video")
		}
		m := &media.Media{
			ID: v.UUID, Title: v.Name, Site: "PeerTube", Description: v.Description,
			Duration: v.Duration, IsLive: v.IsLive, Extractor: "peertube",
			Author: first(v.Channel.DisplayName, v.Account.DisplayName),
			Date:   parseDate(first(v.Originally, v.PublishedAt)),
		}
		if p := first(v.Preview, v.Thumbnail); p != "" {
			m.Thumbnail = origin + p
		}
		files := v.Files
		for _, p := range v.Playlist {
			files = append(files, p.Files...)
		}
		if !v.IsLive {
			for i, f := range files {
				if f.FileURL == "" {
					continue
				}
				ext := strings.ToLower(strings.TrimPrefix(path.Ext(f.FileURL), "."))
				mf := media.Format{ID: fmt.Sprintf("pt-%s-%d", strings.ToLower(strings.ReplaceAll(f.Resolution.Label, " ", "")), i), Ext: ext,
					Height: f.Resolution.ID, FPS: f.FPS, Size: f.Size, URL: f.FileURL, Protocol: "https"}
				if f.Resolution.ID == 0 || (f.HasVideo != nil && !*f.HasVideo) {
					mf.VCodec, mf.Ext = "none", "m4a"
				}
				if f.HasAudio != nil && !*f.HasAudio {
					mf.ACodec = "none"
				}
				m.Formats = append(m.Formats, mf)
			}
			sort.SliceStable(m.Formats, func(i, j int) bool { return m.Formats[i].Height > m.Formats[j].Height })
		}
		if len(m.Formats) == 0 {
			for _, p := range v.Playlist {
				if p.PlaylistURL != "" {
					fs, subs, live, err := HLSExtract(ctx, x.Client, p.PlaylistURL, nil)
					if err == nil {
						m.Formats = append(m.Formats, fs...)
						m.Subtitles = append(m.Subtitles, subs...)
						m.IsLive = m.IsLive || live
					}
				}
			}
		}
		if len(m.Formats) == 0 {
			return nil, ErrNoMedia
		}
		var caps struct {
			Data []struct {
				Language struct {
					ID    string `json:"id"`
					Label string `json:"label"`
				} `json:"language"`
				CaptionPath string `json:"captionPath"`
			} `json:"data"`
		}
		if getJSON(ctx, x, origin+"/api/v1/videos/"+url.PathEscape(id)+"/captions", &caps) == nil {
			for _, cap := range caps.Data {
				if cap.CaptionPath == "" || cap.Language.ID == "" {
					continue
				}
				ext := strings.ToLower(strings.TrimPrefix(path.Ext(cap.CaptionPath), "."))
				if ext == "" {
					ext = "vtt"
				}
				cu := cap.CaptionPath
				if !strings.Contains(cu, "://") {
					cu = origin + cu
				}
				m.Subtitles = append(m.Subtitles, media.Subtitle{
					Lang: cap.Language.ID,
					Name: cap.Language.Label,
					Ext:  ext,
					URL:  cu,
				})
			}
		}
		return m, nil
	},
}

type ptFile struct {
	Resolution struct {
		ID    int    `json:"id"`
		Label string `json:"label"`
	} `json:"resolution"`
	Size     int64   `json:"size"`
	FPS      float64 `json:"fps"`
	FileURL  string  `json:"fileUrl"`
	HasAudio *bool   `json:"hasAudio"`
	HasVideo *bool   `json:"hasVideo"`
}
