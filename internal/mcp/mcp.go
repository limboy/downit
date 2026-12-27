// Package mcp serves Downit to AI agents over the Model Context Protocol
// (JSON-RPC 2.0, one message per line on stdio).
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"downit/internal/config"
	"downit/internal/core"
	"downit/internal/media"
	"downit/internal/netx"
	"downit/internal/store"
	"downit/internal/ui"
)

// MaxItems is how many playlist items one download call takes.
const MaxItems = 50

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// Server is one MCP session.
type Server struct {
	Version string
	out     io.Writer
	wmu     sync.Mutex
	cmu     sync.Mutex
	cancels map[string]context.CancelFunc
}

// Serve reads requests from in and writes responses to out until in ends.
func Serve(ctx context.Context, in io.Reader, out io.Writer, version string) error {
	s := &Server{Version: version, out: out, cancels: map[string]context.CancelFunc{}}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	var wg sync.WaitGroup
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			s.send(response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}})
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.handle(ctx, req)
		}()
	}
	wg.Wait()
	return sc.Err()
}

func (s *Server) send(r response) {
	b, _ := json.Marshal(r)
	s.wmu.Lock()
	s.out.Write(append(b, '\n'))
	s.wmu.Unlock()
}

func (s *Server) sendNotification(method string, params any) {
	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
	s.wmu.Lock()
	s.out.Write(append(b, '\n'))
	s.wmu.Unlock()
}

func (s *Server) handle(ctx context.Context, req request) {
	isCall := len(req.ID) > 0 && string(req.ID) != "null"
	reply := func(result any, err *rpcError) {
		if isCall {
			s.send(response{JSONRPC: "2.0", ID: req.ID, Result: result, Error: err})
		}
	}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		version := "2025-06-18"
		switch p.ProtocolVersion {
		case "2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25":
			version = p.ProtocolVersion
		}
		reply(map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "downit", "title": "Downit", "version": s.Version},
			"instructions": "Downit downloads video and audio from web links into the user's download folder. " +
				"Use get_media_info to look before downloading, download to save files, get_subtitles to read what a video says.",
		}, nil)
	case "notifications/initialized", "initialized":
	case "notifications/cancelled":
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		_ = json.Unmarshal(req.Params, &p)
		s.cmu.Lock()
		if c := s.cancels[string(p.RequestID)]; c != nil {
			c()
		}
		s.cmu.Unlock()
	case "ping":
		reply(map[string]any{}, nil)
	case "tools/list":
		reply(map[string]any{"tools": tools}, nil)
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			Meta      struct {
				ProgressToken any `json:"progressToken"`
			} `json:"_meta"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			reply(nil, &rpcError{-32602, "invalid params"})
			return
		}
		cctx, cancel := context.WithCancel(ctx)
		s.cmu.Lock()
		s.cancels[string(req.ID)] = cancel
		s.cmu.Unlock()
		defer func() {
			cancel()
			s.cmu.Lock()
			delete(s.cancels, string(req.ID))
			s.cmu.Unlock()
		}()
		var onProgress func(done, total float64, msg string)
		if p.Meta.ProgressToken != nil {
			tok := p.Meta.ProgressToken
			onProgress = func(done, total float64, msg string) {
				params := map[string]any{
					"progressToken": tok,
					"progress":      done,
				}
				if total > 0 {
					params["total"] = total
				}
				if msg != "" {
					params["message"] = msg
				}
				s.sendNotification("notifications/progress", params)
			}
		}
		text, err := call(cctx, p.Name, p.Arguments, onProgress)
		if err != nil {
			if _, unknown := err.(unknownTool); unknown {
				reply(nil, &rpcError{-32602, err.Error()})
				return
			}
			reply(map[string]any{"content": []map[string]any{{"type": "text", "text": err.Error()}}, "isError": true}, nil)
			return
		}
		reply(map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}, nil)
	default:
		reply(nil, &rpcError{-32601, "method not found: " + req.Method})
	}
}

type unknownTool string

func (u unknownTool) Error() string { return "unknown tool: " + string(u) }

func obj(props map[string]any, required ...string) map[string]any {
	o := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		o["required"] = required
	}
	return o
}

var urlProp = map[string]any{"type": "string", "description": "A web link to a video, audio, post, playlist or channel"}

var tools = []map[string]any{
	{"name": "get_media_info", "title": "Look at a link",
		"description": "Title, site, author, duration, qualities, subtitles, and playlist items of a link. Downloads nothing.",
		"inputSchema": obj(map[string]any{"url": urlProp}, "url"),
		"annotations": map[string]any{"readOnlyHint": true, "openWorldHint": true}},
	{"name": "download", "title": "Download",
		"description": fmt.Sprintf("Download a link into the user's download folder (from Downit's settings). Playlists download up to %d items per call; pick some with items. Live streams are not recorded.", MaxItems),
		"inputSchema": obj(map[string]any{
			"url":       urlProp,
			"audio":     map[string]any{"type": "boolean", "description": "Audio only"},
			"quality":   map[string]any{"type": "string", "enum": []string{"best", "2160", "1440", "1080", "720", "480", "360"}, "description": "Highest video quality"},
			"items":     map[string]any{"type": "string", "description": "Playlist items, like 1,3,5-7"},
			"subtitles": map[string]any{"type": "string", "description": "Subtitle languages, like en,de, all, or auto"},
			"subsOnly":  map[string]any{"type": "boolean", "description": "Download only subtitles without video or audio"},
		}, "url"),
		"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "openWorldHint": true}},
	{"name": "get_subtitles", "title": "Read subtitles",
		"description": "The subtitles or automatic captions of a video as plain text.",
		"inputSchema": obj(map[string]any{"url": urlProp, "lang": map[string]any{"type": "string", "description": "Language code, like en or de (default en)"}}, "url"),
		"annotations": map[string]any{"readOnlyHint": true, "openWorldHint": true}},
	{"name": "list_downloads", "title": "List downloads",
		"description": "Recent downloads with their files.",
		"inputSchema": obj(map[string]any{"limit": map[string]any{"type": "integer", "description": "How many (default 20)"}}),
		"annotations": map[string]any{"readOnlyHint": true}},
	{"name": "list_subscriptions", "title": "List subscriptions",
		"description": "Channels and playlists whose new items Downit downloads.",
		"inputSchema": obj(map[string]any{}),
		"annotations": map[string]any{"readOnlyHint": true}},
	{"name": "subscribe", "title": "Subscribe",
		"description": "Follow a channel or playlist; its new items download when subscriptions are checked.",
		"inputSchema": obj(map[string]any{"url": urlProp, "audio": map[string]any{"type": "boolean", "description": "Download as audio"}}, "url"),
		"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "openWorldHint": true}},
	{"name": "unsubscribe", "title": "Unsubscribe",
		"description": "Stop following a subscription, by its number from list_subscriptions or its link. Files stay.",
		"inputSchema": obj(map[string]any{"subscription": map[string]any{"type": "string", "description": "Number or link"}}, "subscription"),
		"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true}},
}

type args struct {
	URL          string `json:"url"`
	Audio        bool   `json:"audio"`
	Quality      string `json:"quality"`
	Items        string `json:"items"`
	Subtitles    string `json:"subtitles"`
	SubsOnly     bool   `json:"subsOnly"`
	Lang         string `json:"lang"`
	Limit        int    `json:"limit"`
	Subscription any    `json:"subscription"`
}

type progressCollector struct {
	ui.Collector
	mu    sync.Mutex
	last  time.Time
	onPrg func(done, total float64, msg string)
}

func (pc *progressCollector) Emit(e ui.Event) {
	pc.Collector.Emit(e)
	if pc.onPrg == nil {
		return
	}
	pc.mu.Lock()
	defer pc.mu.Unlock()
	switch e.Kind {
	case "progress":
		if time.Since(pc.last) < time.Second {
			return
		}
		pc.last = time.Now()
		if e.Fraction >= 0 {
			pc.onPrg(e.Fraction*100, 100, fmt.Sprintf("Downloading %s", ui.Bytes(e.Downloaded)))
		} else {
			pc.onPrg(float64(e.Downloaded), 0, fmt.Sprintf("Downloading %s", ui.Bytes(e.Downloaded)))
		}
	case "process":
		pc.last = time.Now()
		pc.onPrg(99, 100, e.Stage)
	case "done":
		pc.last = time.Now()
		pc.onPrg(100, 100, "Saved "+e.Title)
	}
}

func runner(o core.Options, onProgress func(done, total float64, msg string)) (*core.Runner, *ui.Collector, error) {
	s, err := config.Load()
	if err != nil {
		return nil, nil, err
	}
	o.Source, o.NoLive, o.PublicOnly, o.MaxItems = "mcp", true, true, MaxItems
	o.Output = "" // always the settings folder, whatever an agent asks
	pc := &progressCollector{onPrg: onProgress}
	r, err := core.New(s, o, pc)
	return r, &pc.Collector, err
}

func pretty(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

func call(ctx context.Context, name string, raw json.RawMessage, onProgress func(done, total float64, msg string)) (string, error) {
	var a args
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", fmt.Errorf("bad arguments: %v", err)
		}
	}
	needURL := func() error {
		if a.URL == "" {
			return fmt.Errorf("url is required")
		}
		return netx.CheckPublic(ctx, a.URL)
	}
	switch name {
	case "get_media_info":
		if err := needURL(); err != nil {
			return "", err
		}
		m, err := info(ctx, a.URL)
		if err != nil {
			return "", err
		}
		return pretty(summary(m)), nil

	case "download":
		if err := needURL(); err != nil {
			return "", err
		}
		r, col, err := runner(core.Options{Audio: a.Audio, Quality: a.Quality, Items: a.Items, SubLangs: a.Subtitles, SubsOnly: a.SubsOnly}, onProgress)
		if err != nil {
			return "", err
		}
		r.Run(ctx, []string{a.URL})
		type file struct {
			Title   string `json:"title,omitempty"`
			Path    string `json:"path"`
			Size    int64  `json:"size"`
			Skipped bool   `json:"alreadyDownloaded,omitempty"`
		}
		var files []file
		var errs []string
		for _, e := range col.Events {
			switch e.Kind {
			case "done":
				files = append(files, file{e.Title, e.Path, e.Size, e.Skipped})
			case "error":
				errs = append(errs, firstNonEmpty(e.Title, e.URL)+": "+e.Error)
			}
		}
		if len(files) == 0 && len(errs) > 0 {
			return "", fmt.Errorf("%s", strings.Join(errs, "\n"))
		}
		return pretty(map[string]any{"files": files, "errors": errs}), nil

	case "get_subtitles":
		if err := needURL(); err != nil {
			return "", err
		}
		lang := a.Lang
		if lang == "" {
			lang = "en"
		}
		r, _, err := runner(core.Options{}, nil)
		if err != nil {
			return "", err
		}
		m, err := r.Extract(ctx, a.URL)
		if err != nil {
			return "", err
		}
		sub := core.PickSubtitle(m, lang)
		if sub == nil {
			var have []string
			for _, s := range m.Subtitles {
				have = append(have, s.Lang)
			}
			if len(have) == 0 {
				return "", fmt.Errorf("this video has no subtitles")
			}
			return "", fmt.Errorf("no %s subtitles; there are: %s", lang, strings.Join(have, ", "))
		}
		body, err := core.FetchSubtitleBody(ctx, r.Client, sub, m.Headers)
		if err != nil {
			return "", err
		}
		vttBody, _ := core.ConvertSubtitle(body, sub.Ext, "vtt")
		kind := "subtitles"
		if sub.Auto {
			kind = "automatic captions"
		}
		return fmt.Sprintf("%s (%s, %s)\n\n%s", m.Title, sub.Lang, kind, SubtitleText(string(vttBody))), nil

	case "list_downloads":
		ds, err := store.Downloads()
		if err != nil {
			return "", err
		}
		limit := a.Limit
		if limit <= 0 {
			limit = 20
		}
		if len(ds) > limit {
			ds = ds[len(ds)-limit:]
		}
		if ds == nil {
			ds = []store.Download{}
		}
		return pretty(ds), nil

	case "list_subscriptions":
		subs, err := store.Subscriptions()
		if err != nil {
			return "", err
		}
		type row struct {
			Number      int    `json:"number"`
			Title       string `json:"title"`
			Site        string `json:"site,omitempty"`
			URL         string `json:"url"`
			Audio       bool   `json:"audio,omitempty"`
			LastChecked string `json:"lastChecked,omitempty"`
		}
		rows := []row{}
		for i, x := range subs {
			r := row{Number: i + 1, Title: x.Title, Site: x.Site, URL: x.URL, Audio: x.Audio}
			if !x.LastChecked.IsZero() {
				r.LastChecked = x.LastChecked.Format("2006-01-02 15:04")
			}
			rows = append(rows, r)
		}
		return pretty(rows), nil

	case "subscribe":
		if err := needURL(); err != nil {
			return "", err
		}
		r, _, err := runner(core.Options{}, nil)
		if err != nil {
			return "", err
		}
		x, n, err := r.Subscribe(ctx, a.URL, a.Audio, false)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Subscribed to %s (%d items now). New items download when subscriptions are checked.", core.SubLabel(x), n), nil

	case "unsubscribe":
		key := ""
		switch v := a.Subscription.(type) {
		case string:
			key = v
		case float64:
			key = strconv.Itoa(int(v))
		}
		if key == "" {
			return "", fmt.Errorf("subscription is required")
		}
		x, err := core.Unsubscribe(key)
		if err != nil {
			return "", err
		}
		return "Unsubscribed from " + core.SubLabel(x) + ". Files stay.", nil
	}
	return "", unknownTool(name)
}

func info(ctx context.Context, u string) (*media.Media, error) {
	r, _, err := runner(core.Options{}, nil)
	if err != nil {
		return nil, err
	}
	return r.Extract(ctx, u)
}

func summary(m *media.Media) map[string]any {
	out := map[string]any{"title": m.Title, "site": m.Site, "url": m.URL}
	if m.Author != "" {
		out["author"] = m.Author
	}
	if !m.Date.IsZero() {
		out["published"] = m.Date.Format("2006-01-02")
	}
	if m.Duration > 0 {
		out["duration"] = ui.Clock(m.Duration)
	}
	if m.IsLive {
		out["live"] = true
	}
	if m.Description != "" {
		d := []rune(m.Description)
		if len(d) > 1500 {
			d = append(d[:1500], '…')
		}
		out["description"] = string(d)
	}
	if m.IsPlaylist {
		var items []map[string]any
		for i, e := range m.Entries {
			it := map[string]any{"number": i + 1, "title": e.Title, "url": e.URL}
			if e.Duration > 0 {
				it["duration"] = ui.Clock(e.Duration)
			}
			items = append(items, it)
		}
		out["items"] = items
		return out
	}
	seen := map[string]bool{}
	var q []string
	for _, f := range m.Formats {
		l := "audio"
		if f.HasVideo() {
			l = f.Resolution()
			if f.Height > 0 {
				l = fmt.Sprintf("%dp", f.Height)
			}
		}
		if !seen[l] {
			seen[l] = true
			q = append(q, l)
		}
	}
	out["qualities"] = q
	var subs, auto []string
	for _, s := range m.Subtitles {
		if s.Auto {
			auto = append(auto, s.Lang)
		} else {
			subs = append(subs, s.Lang)
		}
	}
	if len(subs) > 0 {
		out["subtitles"] = subs
	}
	if len(auto) > 0 {
		out["automaticCaptions"] = len(auto)
	}
	return out
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

var (
	reTag    = regexp.MustCompile(`<[^>]*>`)
	reTiming = regexp.MustCompile(`-->`)
	reNum    = regexp.MustCompile(`^\d+$`)
)

// SubtitleText turns WebVTT or SRT into plain lines, dropping timings and
// the repeated lines automatic captions roll through.
func SubtitleText(s string) string {
	var out []string
	last := ""
	inHeader := true
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if inHeader {
			if line == "" {
				inHeader = false
			}
			if strings.HasPrefix(line, "WEBVTT") || strings.HasPrefix(line, "Kind:") || strings.HasPrefix(line, "Language:") || line == "" {
				continue
			}
			inHeader = false
		}
		if line == "" || reTiming.MatchString(line) || reNum.MatchString(line) || strings.HasPrefix(line, "NOTE") || strings.HasPrefix(line, "STYLE") {
			continue
		}
		line = strings.TrimSpace(html.UnescapeString(reTag.ReplaceAllString(line, "")))
		if line == "" || line == last {
			continue
		}
		out = append(out, line)
		last = line
	}
	return strings.Join(out, "\n")
}
