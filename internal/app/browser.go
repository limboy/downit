package app

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"downit/internal/config"
	"downit/internal/core"
	"downit/internal/hls"
	"downit/internal/netx"
)

type detectedStream struct {
	URL         string  `json:"url"`
	Kind        string  `json:"kind"` // hls, dash, video, audio
	ContentType string  `json:"ct,omitempty"`
	Source      string  `json:"src,omitempty"`
	Duration    float64 `json:"dur,omitempty"`
	Poster      string  `json:"poster,omitempty"`
	Preview     bool    `json:"preview,omitempty"`
}

// pageInfo is what the page says about itself: its title, cover and site.
type pageInfo struct {
	Title  string `json:"title"`
	Poster string `json:"poster"`
	Site   string `json:"site"`
	URL    string `json:"url"`
}

type streamInfo struct {
	duration float64
	live     bool
	probing  bool
	isMaster bool
	children []string // variant and rendition URLs declared by an HLS master playlist
	finalURL string   // final URL after redirects
	height   int      // highest video height if known (e.g. 720, 1080)
	size     int64    // total bytes if known (direct video/audio)
}

const browserHomeURL = "https://www.youtube.com"

var quickSites = []struct {
	Name string
	URL  string
}{
	{"YouTube", "https://www.youtube.com"},
	{"Vimeo", "https://vimeo.com"},
	{"Bilibili", "https://www.bilibili.com"},
	{"Twitch", "https://www.twitch.tv"},
	{"X", "https://x.com"},
	{"TikTok", "https://www.tiktok.com"},
	{"SoundCloud", "https://soundcloud.com"},
	{"Internet Archive", "https://archive.org/details/movies"},
	{"Instagram", "https://www.instagram.com"},
	{"Reddit", "https://www.reddit.com"},
}

// streamSnifferScript runs in every frame of the untrusted browser WebView.
// It intercepts fetch, XHR, and <video>/<audio> elements, reporting media
// playlists and direct media URLs to the top window for Go to poll.
const streamSnifferScript = `(() => {
	if (window.__downitInstalled) return;
	window.__downitInstalled = true;

	const isSegment = (u) => /\.(?:ts|m4s|cmfv|cmfa)(?:$|\?)/i.test(u) || /(?:^|[\/_-])(?:seg|chunk|frag|part)[_-]?\d+/i.test(u);
	const classify = (u, ct) => {
		if (!u || typeof u !== "string") return "";
		if (!/^https?:\/\//i.test(u)) return "";
		const low = u.toLowerCase();
		const c = (ct || "").toLowerCase();
		if (c.includes("mpegurl") || /\.m3u8(?:$|\?|#)/i.test(low)) return "hls";
		if (c.includes("dash+xml") || /\.mpd(?:$|\?|#)/i.test(low)) return "dash";
		if (isSegment(low)) return "";
		if (c.startsWith("audio/") || /\.(?:m4a|mp3|aac|opus|flac|ogg|wav)(?:$|\?|#)/i.test(low)) return "audio";
		if (c.startsWith("video/") || /\.(?:mp4|m4v|webm|mov)(?:$|\?|#)/i.test(low)) return "video";
		return "";
	};

	const seen = new Map();
	const addSeen = (entry) => {
		const prev = seen.get(entry.url);
		if (prev) {
			if (entry.dur > 0 && !prev.dur) prev.dur = entry.dur;
			if (entry.poster && !prev.poster) prev.poster = entry.poster;
			if (prev.preview && !entry.preview) prev.preview = false;
			return;
		}
		if (seen.size >= 60) {
			const oldest = seen.keys().next().value;
			if (oldest !== undefined) seen.delete(oldest);
		}
		seen.set(entry.url, entry);
	};
	const report = (u, ct, src, dur, poster, preview) => {
		try {
			const abs = new URL(u, location.href).href;
			const kind = classify(abs, ct);
			if (!kind) return;
			const d = (typeof dur === "number" && Number.isFinite(dur) && dur > 0) ? dur : 0;
			const p = (typeof poster === "string" && /^https?:/i.test(poster)) ? poster : "";
			const entry = { url: abs, kind, ct: ct || "", src: src || "", dur: d, poster: p };
			if (preview) entry.preview = true;
			if (window === window.top) {
				addSeen(entry);
			} else {
				window.top.postMessage({ __downitStream: entry }, "*");
			}
		} catch (_) {}
	};

	const meta = (names) => {
		for (const n of names) {
			const el = document.querySelector('meta[property="' + n + '"], meta[name="' + n + '"]');
			const v = el && (el.getAttribute("content") || "");
			if (v) return v;
		}
		return "";
	};
	const pageInfo = () => {
		let poster = meta(["og:image", "og:image:secure_url", "twitter:image", "twitter:image:src"]);
		if (!poster) {
			const v = document.querySelector("video[poster]");
			if (v) poster = v.poster || "";
		}
		if (!poster && document.body) {
			for (const img of document.images) {
				if (img.naturalWidth >= 200 && /^https?:/i.test(img.src)) { poster = img.src; break; }
			}
		}
		const title = meta(["og:title", "twitter:title"]) || document.title || "";
		const site = meta(["og:site_name"]) || location.hostname;
		return { title, poster, site, url: location.href };
	};

	if (window === window.top) {
		window.addEventListener("message", (ev) => {
			const d = ev && ev.data && ev.data.__downitStream;
			if (!d || !d.url) return;
			addSeen(d);
		});
		window.__downitStreams = () => Array.from(seen.values());
		window.__downitClearStreams = () => seen.clear();
		window.__downitPageInfo = pageInfo;

		// Clear stale streams when SPAs navigate to another route/video.
		let lastLoc = location.pathname + location.search;
		const onRouteChange = () => {
			const cur = location.pathname + location.search;
			if (cur !== lastLoc) {
				lastLoc = cur;
				seen.clear();
			}
		};
		for (const fn of ["pushState", "replaceState"]) {
			const orig = history[fn];
			if (typeof orig === "function") {
				history[fn] = function() {
					const r = orig.apply(this, arguments);
					onRouteChange();
					return r;
				};
			}
		}
		window.addEventListener("popstate", onRouteChange);
	}

	const origFetch = window.fetch;
	if (typeof origFetch === "function") {
		window.fetch = function(input, init) {
			const reqUrl = typeof input === "string" ? input : (input && input.url) || "";
			report(reqUrl, "", "fetch");
			return origFetch.apply(this, arguments).then((resp) => {
				try {
					const ct = resp && resp.headers ? resp.headers.get("content-type") : "";
					report(resp.url || reqUrl, ct, "fetch");
				} catch (_) {}
				return resp;
			});
		};
	}

	const origOpen = XMLHttpRequest.prototype.open;
	XMLHttpRequest.prototype.open = function(method, url) {
		this.__downitURL = url;
		report(url, "", "xhr");
		this.addEventListener("load", () => {
			try {
				const ct = this.getResponseHeader("content-type") || "";
				report(this.responseURL || this.__downitURL, ct, "xhr");
			} catch (_) {}
		}, { once: true });
		return origOpen.apply(this, arguments);
	};

	const isPreviewEl = (media) => {
		if (!media || media.tagName !== "VIDEO") return false;
		const a = media.closest && media.closest("a[href]");
		if (a && a.href) {
			try {
				const u = new URL(a.href, location.href);
				if (u.origin + u.pathname !== location.origin + location.pathname) return true;
			} catch (_) {}
		}
		const r = media.getBoundingClientRect ? media.getBoundingClientRect() : null;
		if (r) {
			if (r.width === 0 && r.height === 0 && media.readyState === 0 && media.paused) return true;
			if (media.muted && media.loop && !media.controls && r.width > 0 && r.width < 320 && r.height > 0 && r.height < 220) return true;
		}
		return false;
	};
	const scanDOM = () => {
		try {
			document.querySelectorAll("video, audio, source").forEach((el) => {
				const s = el.currentSrc || el.src || el.getAttribute("src");
				const media = (el.tagName === "SOURCE" ? el.parentElement : el);
				const dur = media && Number.isFinite(media.duration) && media.duration > 0 ? media.duration : 0;
				const poster = media && media.tagName === "VIDEO" ? (media.poster || "") : "";
				if (s) report(s, el.getAttribute("type") || "", "element", dur, poster, isPreviewEl(media));
			});
		} catch (_) {}
	};
	document.addEventListener("DOMContentLoaded", scanDOM);
	document.addEventListener("loadedmetadata", scanDOM, true);
	const origSetAttr = Element.prototype.setAttribute;
	Element.prototype.setAttribute = function(k, v) {
		if (k === "src" && (this.tagName === "VIDEO" || this.tagName === "AUDIO" || this.tagName === "SOURCE")) {
			const media = (this.tagName === "SOURCE" ? this.parentElement : this);
			report(v, "", "element", 0, "", isPreviewEl(media));
		}
		return origSetAttr.apply(this, arguments);
	};
	setInterval(scanDOM, 1500);
})();`

func (a *App) initBrowser() {
	if a.win == nil || a.browser != nil {
		return
	}
	startURL := a.browserURL
	if startURL == "" {
		startURL = browserHomeURL
		a.browserURL = startURL
		a.browserInput = startURL
	}
	wv, err := a.win.NewWebView(mygo.WebViewOptions{
		URL: startURL,
		Page: mygo.PageOptions{
			Untrusted:        true,
			PreloadScript:    streamSnifferScript,
			PreloadAllFrames: true,
			PictureInPicture: true,
			SwipeNavigation:  true,
		},
	})
	if err != nil {
		return
	}
	a.browser = wv
	p := wv.Page()
	p.OnDidNavigate(func(u string) {
		a.browserURL = u
		a.browserInput = u
		a.browserCanBack = p.CanGoBack()
		a.browserCanForward = p.CanGoForward()
		a.browserLoading = p.IsLoading()
		a.detectedStreams = nil
		a.browserPoster = ""
		a.browserSite = ""
		if a.win != nil {
			a.win.Invalidate()
		}
	})
	p.OnPageTitleUpdated(func(e *mygo.TitleEvent) {
		a.browserTitle = e.Title
		if a.win != nil {
			a.win.Invalidate()
		}
	})
	p.OnDidFinishLoad(func() {
		a.browserLoading = false
		a.browserCanBack = p.CanGoBack()
		a.browserCanForward = p.CanGoForward()
		if u := p.URL(); u != "" {
			a.browserURL = u
			a.browserInput = u
		}
		a.pollBrowserStreams()
		go func() {
			_, _, _ = syncBrowserCookies()
		}()
		if a.win != nil {
			a.win.Invalidate()
		}
	})
	p.OnDidFailLoad(func(e *mygo.LoadError) {
		a.browserLoading = false
		if e != nil && e.Description != "" {
			a.toasts = append(a.toasts, "Couldn't open "+shortLink(firstNonEmpty(e.URL, a.browserURL))+": "+e.Description)
		}
		if a.win != nil {
			a.win.Invalidate()
		}
	})
}

func streamsEqual(a, b []detectedStream) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (a *App) pollBrowserStreams() {
	if a.browser == nil || a.browser.IsDestroyed() {
		return
	}
	p := a.browser.Page()
	prevStreams := append([]detectedStream(nil), a.detectedStreams...)
	prevPoster := a.browserPoster
	prevSite := a.browserSite
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		v, err := p.EvalContext(ctx, "window.__downitStreams ? JSON.stringify(window.__downitStreams()) : '[]'")
		if err != nil {
			return
		}
		raw, ok := v.(string)
		if !ok || raw == "" {
			return
		}
		var streams []detectedStream
		if json.Unmarshal([]byte(raw), &streams) != nil {
			return
		}
		// The page's own cover, for streams the player shows no poster of.
		poster, site := "", ""
		if w, err := p.EvalContext(ctx, "window.__downitPageInfo ? JSON.stringify(window.__downitPageInfo()) : ''"); err == nil {
			if s, _ := w.(string); s != "" {
				var info pageInfo
				if json.Unmarshal([]byte(s), &info) == nil {
					poster, site = info.Poster, info.Site
				}
			}
		}
		changed := !streamsEqual(streams, prevStreams) || (poster != "" && poster != prevPoster) || (site != "" && site != prevSite)
		if !changed {
			return
		}
		a.update(func() {
			a.detectedStreams = streams
			if poster != "" {
				a.browserPoster = poster
			}
			if site != "" {
				a.browserSite = site
			}
			a.probeMissingStreams(a.detectedStreams)
		})
	}()
}

func (a *App) clearBrowserStreams() {
	a.detectedStreams = nil
	if a.browser != nil && !a.browser.IsDestroyed() {
		p := a.browser.Page()
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_, _ = p.EvalContext(ctx, "window.__downitClearStreams && window.__downitClearStreams()")
		}()
	}
}

func (a *App) probeMissingStreams(streams []detectedStream) {
	if a.streamMeta == nil {
		a.streamMeta = map[string]*streamInfo{}
	}
	if len(a.streamMeta) > 256 {
		keep := map[string]bool{}
		for _, st := range streams {
			keep[st.URL] = true
		}
		for u := range a.streamMeta {
			if !keep[u] {
				delete(a.streamMeta, u)
			}
		}
	}
	pageURL := a.browserURL
	ua := ""
	if a.browser != nil {
		ua = a.browser.Page().UserAgent()
	}
	var proxy, cookieFile string
	if a.settings != nil {
		proxy = a.settings.Proxy
		cookieFile = config.ExpandHome(a.settings.Cookies)
		if cookieFile == "" && a.settings.BrowserCookies {
			cookieFile = config.File("browser-cookies.txt")
		}
	}
	for _, st := range streams {
		if st.Preview || isAdStreamURL(st.URL) {
			continue
		}
		info, ok := a.streamMeta[st.URL]
		if st.Duration > 0 && st.Kind != "hls" {
			if !ok {
				info = &streamInfo{}
				a.streamMeta[st.URL] = info
			}
			info.duration = st.Duration
			info.probing = false
			continue
		}
		if ok {
			continue
		}
		if st.Kind != "hls" && st.Kind != "video" && st.Kind != "audio" {
			continue
		}
		a.streamMeta[st.URL] = &streamInfo{probing: true}
		go a.probeStreamDuration(a.client, st, pageURL, ua, proxy, cookieFile)
	}
}

func (a *App) probeStreamDuration(shared *httpClient, st detectedStream, pageURL, ua, proxy, cookieFile string) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	var client *http.Client
	if shared != nil {
		client = shared.forProbe(proxy, cookieFile)
	}
	if client == nil {
		client = &http.Client{Timeout: 6 * time.Second}
	}
	headers := map[string]string{}
	if pageURL != "" {
		headers["Referer"] = pageURL
		if pu, err := url.Parse(pageURL); err == nil && pu.Host != "" {
			headers["Origin"] = pu.Scheme + "://" + pu.Host
		}
	}
	if ua != "" {
		headers["User-Agent"] = ua
	}

	var (
		dur      float64
		live     bool
		isMaster bool
		children []string
		finalURL string
		height   int
		size     int64
	)
	switch st.Kind {
	case "hls":
		dur, live, isMaster, children, finalURL, height = probeHLS(ctx, client, st.URL, headers)
	case "video", "audio":
		dur, size, finalURL = probeDirectMedia(ctx, client, st.URL, headers)
	}

	a.update(func() {
		if a.streamMeta == nil {
			a.streamMeta = map[string]*streamInfo{}
		}
		info := a.streamMeta[st.URL]
		if info == nil {
			info = &streamInfo{}
			a.streamMeta[st.URL] = info
		}
		info.probing = false
		if dur > 0 {
			info.duration = dur
		}
		if live {
			info.live = true
		}
		if isMaster {
			info.isMaster = true
			info.children = children
		}
		if finalURL != "" {
			info.finalURL = finalURL
		}
		if height > 0 {
			info.height = height
		}
		if size > 0 {
			info.size = size
		}
	})
}

func probeHLS(ctx context.Context, client *http.Client, u string, headers map[string]string) (dur float64, live bool, isMaster bool, children []string, finalURL string, maxHeight int) {
	body, resp, err := netx.Get(ctx, client, u, headers, 4<<20)
	if err != nil {
		return 0, false, false, nil, "", 0
	}
	final := u
	if resp != nil && resp.Request != nil {
		final = resp.Request.URL.String()
	}
	finalURL = final
	text := string(body)
	if hls.IsMaster(text) {
		m, err := hls.ParseMaster(final, text)
		if err != nil || len(m.Variants) == 0 {
			return 0, false, true, nil, finalURL, 0
		}
		isMaster = true
		for _, v := range m.Variants {
			if v.URL != "" {
				children = append(children, v.URL)
			}
			if v.Height > maxHeight {
				maxHeight = v.Height
			}
		}
		for _, r := range m.Renditions {
			if r.URL != "" {
				children = append(children, r.URL)
			}
		}
		body, resp, err = netx.Get(ctx, client, m.Variants[0].URL, headers, 4<<20)
		if err != nil {
			return 0, false, true, children, finalURL, maxHeight
		}
		final = m.Variants[0].URL
		if resp != nil && resp.Request != nil {
			final = resp.Request.URL.String()
		}
		text = string(body)
	}
	pl, err := hls.ParseMedia(final, text)
	if err != nil || len(pl.Segments) == 0 {
		return 0, false, isMaster, children, finalURL, maxHeight
	}
	if !pl.Ended {
		return 0, true, isMaster, children, finalURL, maxHeight
	}
	var total float64
	for _, seg := range pl.Segments {
		total += seg.Duration
	}
	return total, false, isMaster, children, finalURL, maxHeight
}

func probeDirectMedia(ctx context.Context, client *http.Client, u string, headers map[string]string) (dur float64, size int64, finalURL string) {
	for _, rng := range []string{"bytes=0-65535", "bytes=-65536"} {
		req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
		if err != nil {
			return 0, size, finalURL
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		req.Header.Set("Range", rng)
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
		resp.Body.Close()
		if resp.StatusCode >= 400 {
			continue
		}
		if resp.Request != nil {
			finalURL = resp.Request.URL.String()
		}
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		if strings.HasPrefix(ct, "text/") || strings.HasPrefix(ct, "image/") || strings.Contains(ct, "json") {
			continue
		}
		if size == 0 {
			if cr := resp.Header.Get("Content-Range"); cr != "" {
				if i := strings.LastIndexByte(cr, '/'); i >= 0 {
					if n, err := strconv.ParseInt(strings.TrimSpace(cr[i+1:]), 10, 64); err == nil && n > 0 {
						size = n
					}
				}
			} else if resp.StatusCode == http.StatusOK && resp.ContentLength > 0 {
				size = resp.ContentLength
			}
		}
		if d := parseMVHDDuration(data); d > 0 {
			return d, size, finalURL
		}
	}
	return 0, size, finalURL
}

func parseMVHDDuration(data []byte) float64 {
	tag := []byte("mvhd")
	for off := 0; ; {
		i := bytes.Index(data[off:], tag)
		if i < 0 {
			return 0
		}
		pos := off + i
		if pos >= 4 && pos+28 <= len(data) {
			boxSize := binary.BigEndian.Uint32(data[pos-4 : pos])
			ver := data[pos+4]
			if boxSize >= 100 && boxSize < 1024 && (ver == 0 || ver == 1) {
				if ver == 0 {
					ts := binary.BigEndian.Uint32(data[pos+16 : pos+20])
					du := binary.BigEndian.Uint32(data[pos+20 : pos+24])
					if ts > 0 && ts <= 1000000 {
						d := float64(du) / float64(ts)
						if d > 0 && d < 86400*30 {
							return d
						}
					}
				} else if pos+36 <= len(data) {
					ts := binary.BigEndian.Uint32(data[pos+24 : pos+28])
					du := binary.BigEndian.Uint64(data[pos+28 : pos+36])
					if ts > 0 && ts <= 1000000 {
						d := float64(du) / float64(ts)
						if d > 0 && d < 86400*30 {
							return d
						}
					}
				}
			}
		}
		off = pos + 4
	}
}

func formatStreamDuration(secs float64) string {
	n := int(secs + 0.5)
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf("%02d:%02d:%02d", n/3600, (n%3600)/60, n%60)
}

func (a *App) pollBrowserLoop() {
	t := time.NewTicker(1500 * time.Millisecond)
	defer t.Stop()
	for range t.C {
		mygo.RunOnMain(func() {
			if a.win != nil && a.page == "browser" && a.browser != nil {
				a.browserLoading = a.browser.Page().IsLoading()
				a.browserCanBack = a.browser.Page().CanGoBack()
				a.browserCanForward = a.browser.Page().CanGoForward()
				a.pollBrowserStreams()
			}
		})
	}
}

// browse shows a link in the Browser tab.
func (a *App) browse(u string) {
	a.page = "browser"
	a.navigateBrowser(u)
}

func (a *App) navigateBrowser(raw string) {
	u := normalizeBrowserURL(raw)
	if u == "" {
		return
	}
	a.browserURL = u
	a.browserInput = u
	a.detectedStreams = nil
	a.browserPoster = ""
	a.browserSite = ""
	a.browserLoading = true
	if a.browser != nil {
		_ = a.browser.Page().LoadURL(u)
	}
}

func normalizeBrowserURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return s
	}
	if !strings.ContainsAny(s, " \t") && strings.Contains(s, ".") {
		return "https://" + s
	}
	return "https://duckduckgo.com/?q=" + url.QueryEscape(s)
}

func (a *App) downloadFromBrowser(targetURL, title string, isStream bool) {
	if targetURL == "" {
		return
	}
	pageURL := a.browserURL
	poster := firstNonEmpty(a.posterFor(targetURL), a.browserPoster)
	var ua string
	if a.browser != nil {
		ua = a.browser.Page().UserAgent()
	}
	page := a.browserPage()
	go func() {
		_, _, _ = syncBrowserCookies()
		// The page's own idea of its title and cover beats a file name.
		info := readPageInfo(page)
		if title == "" {
			title = info.Title
		}
		if poster == "" {
			poster = info.Poster
		}
		if title == "" {
			title = info.Site
		}
		headers := map[string]string{}
		if isStream && pageURL != "" {
			headers["Referer"] = pageURL
			if pu, err := url.Parse(pageURL); err == nil && pu.Host != "" {
				headers["Origin"] = pu.Scheme + "://" + pu.Host
			}
		}
		if ua != "" {
			headers["User-Agent"] = ua
		}
		a.update(func() {
			opts := a.barOptions()
			opts.SubsOnly = false // the button says to download the media
			opts.Audio = a.audioIdx == 1
			opts.Headers, opts.Thumbnail = headers, poster
			settingsSnap := *a.settings
			it, started := a.startOnce(targetURL, opts, func(it *item, res core.Result) {
				// The CDN turned our own requests away but serves the page's:
				// download again from inside the page.
				if isStream && res.Err != nil && strings.Contains(res.Err.Error(), "403") {
					a.downloadThroughPage(it, targetURL, settingsSnap)
				}
			})
			if !started {
				a.toasts = append(a.toasts, startedText(0, 1))
				return
			}
			if title != "" {
				it.title, it.titled = title, true
			}
			if poster != "" {
				it.thumbURL = poster
				it.thumbRef = pageURL
				if b, ok := a.thumbs[poster]; ok {
					it.thumb = b
					it.asked = true
				}
			}
			a.toasts = append(a.toasts, "Added to Downloads: "+firstNonEmpty(title, shortLink(targetURL)))
		})
	}()
}

// posterFor returns the cover the page showed for a stream, if it caught one.
func (a *App) posterFor(u string) string {
	for _, st := range a.detectedStreams {
		if st.URL == u && st.Poster != "" {
			return st.Poster
		}
	}
	return ""
}

// browserPage is the built-in browser's page, nil when it's closed. It is
// safe from any goroutine.
func (a *App) browserPage() (p *mygo.Page) {
	mygo.RunOnMain(func() {
		if a.browser != nil && !a.browser.IsDestroyed() {
			p = a.browser.Page()
		}
	})
	return p
}

// readPageInfo asks a page for its title and cover art.
func readPageInfo(p *mygo.Page) pageInfo {
	if p == nil {
		return pageInfo{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	v, err := p.EvalContext(ctx, "window.__downitPageInfo ? JSON.stringify(window.__downitPageInfo()) : ''")
	if err != nil {
		return pageInfo{}
	}
	raw, _ := v.(string)
	var info pageInfo
	if raw == "" || json.Unmarshal([]byte(raw), &info) != nil {
		return pageInfo{}
	}
	return info
}

func (a *App) browserView(c *ui.Context) {
	t := c.Theme()
	bar := c.TitleBar()
	// Navigation & download bar.
	ui.Row(c).Gap(6).Padding(10, 14, 10, a.headerLeftPad(bar, 14)).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(t.Border).DragWindow().Children(func() {
		if a.iconButtonEl(c, "b-back", icBack, "Back").Disabled(!a.browserCanBack).Clicked() {
			if a.browser != nil {
				a.browser.Page().GoBack()
			}
		}
		if a.iconButtonEl(c, "b-fwd", icForward, "Forward").Disabled(!a.browserCanForward).Clicked() {
			if a.browser != nil {
				a.browser.Page().GoForward()
			}
		}
		if a.browserLoading {
			if a.iconButton(c, "b-stop", icClose, "Stop loading") {
				if a.browser != nil {
					a.browser.Page().Stop()
					a.browserLoading = false
				}
			}
		} else {
			if a.iconButton(c, "b-reload", icRefresh, "Reload") {
				if a.browser != nil {
					a.browser.Page().Reload()
				}
			}
		}

		addr := ui.TextInput(c.Key("b-addr"), &a.browserInput).Placeholder("Enter a website address or search…").Label("Address").Grow(1)
		if a.focusAddr {
			a.focusAddr = false
			addr.Focus()
		}
		if addr.Submitted() {
			a.navigateBrowser(a.browserInput)
		}

		// Quick sites menu.
		ui.PopoverMenuButton(c.Key("b-sites"), "Sites", func(m *ui.Menu) {
			for _, s := range quickSites {
				if m.Item(s.Name).Chosen() {
					a.navigateBrowser(s.URL)
				}
			}
		}).Tooltip("Jump to a supported site")

		// Browser cookies / sign-in status popover.
		cookieBtn := a.iconButtonEl(c, "b-cookies", icCookie, "Browser Sign-ins")
		if cookieBtn.Clicked() {
			a.cookieMenu = !a.cookieMenu
			go func() {
				n, doms, err := syncBrowserCookies()
				a.update(func() {
					if err == nil {
						a.browserCookieInfo = fmt.Sprintf("%d cookies from %d sites synced", n, doms)
					}
				})
			}()
		}
		ui.Popover(c, cookieBtn, &a.cookieMenu, func() {
			ui.Column(c).Width(260).Gap(8).Padding(4).Children(func() {
				ui.Text(c, "Browser Sign-ins").Bold()
				info := a.browserCookieInfo
				if info == "" {
					info = "Log into any site here; Downit shares these cookies with your downloads."
				}
				ui.Text(c, info).FontSize(12).TextColor(t.TextMuted)
				ui.Row(c).Gap(6).Children(func() {
					if ui.Button(c.Key("b-sync-c"), "Sync Now").Clicked() {
						go func() {
							n, doms, err := syncBrowserCookies()
							a.update(func() {
								if err != nil {
									a.toasts = append(a.toasts, err.Error())
								} else {
									a.browserCookieInfo = fmt.Sprintf("%d cookies from %d sites synced", n, doms)
									a.toasts = append(a.toasts, a.browserCookieInfo)
								}
							})
						}()
					}
					if ui.Button(c.Key("b-clear-c"), "Clear Browser Data").Clicked() {
						a.cookieMenu = false
						go func() {
							_ = mygo.DefaultSession().ClearData(mygo.SiteDataAll)
							_, _, _ = syncBrowserCookies()
							a.update(func() {
								a.browserCookieInfo = "Browser data cleared"
								a.toasts = append(a.toasts, "Browser cookies and caches cleared")
							})
						}()
					}
				})
			})
		})

		// Detected streams drawer toggle.
		streams := a.visibleStreams()
		streamLabel := "Media"
		if n := len(streams); n > 0 {
			streamLabel = fmt.Sprintf("Media (%d)", n)
		}
		streamBtn := ui.Button(c.Key("b-streams"), streamLabel).Tooltip("Streams detected on this page").Selected(a.streamDrawer)
		if streamBtn.Clicked() {
			a.streamDrawer = !a.streamDrawer
			a.pollBrowserStreams()
		}

		// Inspect the current page's link.
		canDL := strings.HasPrefix(a.browserURL, "http://") || strings.HasPrefix(a.browserURL, "https://")
		if ui.Button(c.Key("b-inspect"), "Inspect").Disabled(!canDL).Tooltip("Inspect formats & playlist items").Clicked() {
			a.openInspect(a.browserURL)
		}
	})

	// WebView + optional detected streams panel.
	ui.Row(c).Grow(1).MinHeight(0).AlignItems(ui.Stretch).Children(func() {
		if a.browser != nil {
			ui.WebView(c, a.browser).Grow(1)
		} else {
			ui.Column(c).Grow(1).Center().Gap(8).Children(func() {
				ui.Icon(c, icGlobe).FontSize(36).TextColor(t.TextMuted)
				ui.Text(c, "Built-in Browser").FontSize(16).Bold()
				ui.Text(c, "Sign into sites and play videos to detect streams.").TextColor(t.TextMuted)
			})
		}

		if a.streamDrawer {
			a.streamsPanel(c)
		}
	})
}

func (a *App) streamsPanel(c *ui.Context) {
	t := c.Theme()
	streams := a.visibleStreams()
	ui.Column(c).Width(310).BorderWidth(0, 0, 0, 1).BorderColor(t.Border).Background(t.Surface).Children(func() {
		ui.Row(c).Padding(10, 12).Gap(4).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			ui.Text(c, fmt.Sprintf("Detected Media (%d)", len(streams))).Bold().Grow(1)
			if len(a.detectedStreams) > 0 && a.iconButton(c, "st-clear", icTrash, "Clear detected streams") {
				a.clearBrowserStreams()
			}
			if a.iconButton(c, "st-refresh", icRefresh, "Rescan page") {
				a.pollBrowserStreams()
			}
		})
		if len(streams) == 0 {
			ui.Column(c).Grow(1).Center().Padding(20).Gap(6).Children(func() {
				ui.Icon(c, icStream).FontSize(28).TextColor(t.TextMuted)
				ui.Text(c, "No streams detected yet").Bold()
				ui.Text(c, "Play a video on the page and Downit will catch .m3u8, .mpd, .mp4 or audio streams.").
					FontSize(12).TextColor(t.TextMuted).TextAlign(ui.Center)
			})
			return
		}
		ui.Scroll(c.Key("streams-scroll")).Grow(1).Children(func() {
			ui.Column(c).Padding(8).Gap(6).Children(func() {
				for idx, st := range streams {
					st := st
					cover := a.coverFor(a.streamCoverURL(st))
					title := a.streamTitle(st)
					ui.Column(c.Key(fmt.Sprintf("st-%d-%s", idx, st.URL))).Padding(8, 10).Radius(8).Border(1, t.Border).Background(t.Background).Gap(8).Children(func() {
						// Cover, filling the card's width; the link it came from stays hidden.
						ui.Box(c).Radius(6).Clip().Background(t.Surface).Center().Children(func() {
							if cover != nil {
								ui.Image(c, cover).Grow(1).AspectRatio(16.0 / 9.0).Fit(ui.Cover)
							} else {
								ui.Box(c).Height(88).Center().Children(func() {
									ui.Icon(c, icFilm).FontSize(24).TextColor(t.TextMuted)
								})
							}
						})
						ui.Column(c).Gap(4).Children(func() {
							ui.Text(c, title).FontSize(13).Bold().MaxLines(2)
							if len(streams) > 1 {
								if lbl := streamLabel(st.URL); lbl != "" && lbl != title {
									ui.Text(c, lbl).FontSize(11).TextColor(t.TextMuted).SingleLine()
								}
							}
							ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
								ui.Badge(c, strings.ToUpper(st.Kind))
								if meta := a.streamMetaLabel(st); meta != "" {
									ui.Text(c, meta).FontSize(11).TextColor(t.TextMuted).FontFeatures("tnum").SingleLine()
								}
								ui.Row(c).Grow(1)
								cp := ui.Row(c.Key("cp")).Tooltip("Copy stream link").Children(func() {
									ui.Icon(c, icCopy).FontSize(15).TextColor(t.TextMuted)
								})
								if cp.Clicked() {
									mygo.Clipboard.WriteText(st.URL)
									c.Toast("Copied stream link")
								}
							})
						})
						if ui.PrimaryButton(c.Key("dl"), "Download").Grow(1).Clicked() {
							a.downloadFromBrowser(st.URL, title, true)
						}
					})
				}
			})
		})
	})
}

// streamCoverURL is where a stream's cover art is: the poster the player
// showed, else the page's own picture.
func (a *App) streamCoverURL(st detectedStream) string {
	if st.Poster != "" {
		return st.Poster
	}
	return a.browserPoster
}

// streamTitle is the page's title for a stream, or its file name.
func (a *App) streamTitle(st detectedStream) string {
	if t := strings.TrimSpace(a.browserTitle); t != "" {
		return t
	}
	return streamLabel(st.URL)
}

// coverFor returns the cover art at u, fetching it once and caching it.
func (a *App) coverFor(u string) *ui.Bitmap {
	if u == "" || a.thumbs == nil || a.client == nil {
		return nil
	}
	if b, ok := a.thumbs[u]; ok {
		return b
	}
	if a.thumbAsk == nil {
		a.thumbAsk = map[string]bool{}
	}
	if a.thumbAsk[u] {
		return nil
	}
	a.thumbAsk[u] = true
	client := a.client
	go func() {
		data, err := client.get(u)
		var b *ui.Bitmap
		if err == nil {
			b, _ = ui.DecodeBitmap(data)
		}
		a.update(func() {
			if b == nil {
				delete(a.thumbAsk, u)
				return
			}
			a.thumbs[u] = b
			a.pruneThumbs()
			for _, x := range a.items {
				if x.thumbURL == u {
					x.thumb = b
				}
			}
		})
	}()
	return nil
}

var (
	reAdStream    = regexp.MustCompile(`(?i)(doubleclick|googlesyndication|adservice|adsystem|imasdk|amazon-adsystem|smartadserver|teads|spotx|freewheel|springserve|innovid|/ads?(?:/|\?|=)|advert|preroll|pre-roll|midroll|postroll|/vast|vmap|popunder|/track(?:ing)?/|analytics|beacon)`)
	reAdHost      = regexp.MustCompile(`(?i)^(?:ads?|adserver|adserv|track|tracking|analytics|pixel|beacon|stats|metrics)[.-]|(?:^|[.-])ads?[.-]`)
	reAdName      = regexp.MustCompile(`(?i)(?:^|[/_.-])(?:ad|ads|advert|preroll|midroll|postroll|promo|sponsor|bumper)(?:[/_.-]|$)`)
	rePreviewName = regexp.MustCompile(`(?i)(?:^|[/_.-])(?:preview|previews|teaser|thumb|thumbs|thumbnail|hover)(?:[/_.-]|$)`)
)

func isAdStreamURL(raw string) bool {
	host := ""
	if u, err := url.Parse(raw); err == nil {
		host = u.Hostname()
	}
	return reAdHost.MatchString(host) || reAdStream.MatchString(raw) || reAdName.MatchString(raw)
}

func stripQuery(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func isMasterPlaylistName(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch strings.ToLower(path.Base(u.Path)) {
	case "playlist.m3u8", "master.m3u8", "index.m3u8", "manifest.m3u8":
		return true
	}
	return false
}

// filterDetectedStreams drops ads, hover previews, redundant HLS variant
// playlists that belong to a detected master playlist, and unknown-duration
// video clutter beside a confirmed main stream.
func filterDetectedStreams(in []detectedStream, meta map[string]*streamInfo) []detectedStream {
	if len(in) == 0 {
		return in
	}
	infoOf := func(st detectedStream) *streamInfo {
		if meta == nil {
			return nil
		}
		return meta[st.URL]
	}
	durOf := func(st detectedStream) float64 {
		if st.Duration > 0 {
			return st.Duration
		}
		if info := infoOf(st); info != nil {
			return info.duration
		}
		return 0
	}
	liveOf := func(st detectedStream) bool {
		info := infoOf(st)
		return info != nil && info.live
	}

	// 1. Drop obvious ads and DOM-marked thumbnail previews.
	cands := make([]detectedStream, 0, len(in))
	for _, st := range in {
		if st.Preview || isAdStreamURL(st.URL) {
			continue
		}
		cands = append(cands, st)
	}
	if len(cands) == 0 {
		return cands
	}

	// 2. Deduplicate redirect aliases (keep the final resolved URL when both appear).
	present := make(map[string]bool, len(cands))
	for _, st := range cands {
		present[st.URL] = true
	}
	seenFinal := map[string]bool{}
	dedup := make([]detectedStream, 0, len(cands))
	for _, st := range cands {
		info := infoOf(st)
		if info != nil && info.finalURL != "" {
			if info.finalURL != st.URL && present[info.finalURL] {
				continue
			}
			if seenFinal[info.finalURL] {
				continue
			}
			seenFinal[info.finalURL] = true
		}
		dedup = append(dedup, st)
	}

	// 3. Collapse HLS variant/rendition playlists under their master playlist.
	childExact := map[string]bool{}
	childNoQuery := map[string]bool{}
	type masterPrefix struct {
		host string
		dir  string
		dur  float64
	}
	var masterPrefixes []masterPrefix
	for _, st := range dedup {
		if st.Kind != "hls" {
			continue
		}
		info := infoOf(st)
		if info != nil && info.isMaster {
			for _, c := range info.children {
				childExact[c] = true
				childNoQuery[stripQuery(c)] = true
			}
		}
		if (info != nil && info.isMaster) || isMasterPlaylistName(st.URL) {
			if u, err := url.Parse(st.URL); err == nil && u.Host != "" {
				dir := path.Dir(u.Path)
				if !strings.HasSuffix(dir, "/") {
					dir += "/"
				}
				masterPrefixes = append(masterPrefixes, masterPrefix{
					host: strings.ToLower(u.Host),
					dir:  dir,
					dur:  durOf(st),
				})
			}
		}
	}
	hlsClean := make([]detectedStream, 0, len(dedup))
	for _, st := range dedup {
		if st.Kind == "hls" {
			info := infoOf(st)
			isMaster := info != nil && info.isMaster
			if !isMaster {
				if childExact[st.URL] || (info != nil && info.finalURL != "" && childExact[info.finalURL]) || childNoQuery[stripQuery(st.URL)] {
					continue
				}
				if u, err := url.Parse(st.URL); err == nil && !isMasterPlaylistName(st.URL) {
					h := strings.ToLower(u.Host)
					d := durOf(st)
					nested := false
					for _, mp := range masterPrefixes {
						if mp.host == h && strings.HasPrefix(u.Path, mp.dir) && strings.Contains(strings.TrimPrefix(u.Path, mp.dir), "/") {
							if mp.dur == 0 || d == 0 || math.Abs(mp.dur-d) <= 2 {
								nested = true
								break
							}
						}
					}
					if nested {
						continue
					}
				}
			}
		}
		hlsClean = append(hlsClean, st)
	}

	// 4. Filter preview-named URLs, short clips, and unprobed/tiny direct video
	// clutter when a full stream is already present.
	var longest float64
	hasStream := false
	hasLongStream := false
	hasNonPreviewName := false
	for _, st := range hlsClean {
		d := durOf(st)
		if d > longest {
			longest = d
		}
		if st.Kind == "hls" || st.Kind == "dash" {
			hasStream = true
			if d >= 60 || liveOf(st) {
				hasLongStream = true
			}
		}
		if !rePreviewName.MatchString(st.URL) {
			hasNonPreviewName = true
		}
	}
	longForm := longest >= 60 || hasStream

	out := make([]detectedStream, 0, len(hlsClean))
	for _, st := range hlsClean {
		if st.Kind != "hls" && st.Kind != "dash" {
			if (longForm || hasNonPreviewName) && rePreviewName.MatchString(st.URL) {
				continue
			}
			d := durOf(st)
			if longForm && d > 0 && d < 20 {
				continue
			}
			if hasLongStream && st.Kind == "video" && d == 0 {
				info := infoOf(st)
				var sz int64
				if info != nil {
					sz = info.size
				}
				// Hide unknown-duration video clutter (hover previews, WebM clips,
				// blocked ads) beside a confirmed long HLS/DASH stream unless probing
				// proves it is a substantial file.
				if sz < 5<<20 {
					continue
				}
			}
		}
		out = append(out, st)
	}

	// 5. Keep the strongest, playable streams at the top.
	rank := func(st detectedStream) int {
		d := durOf(st)
		if st.Kind == "hls" || st.Kind == "dash" {
			if d >= 60 || liveOf(st) {
				return 0
			}
			return 1
		}
		if d >= 60 {
			return 2
		}
		if d > 0 {
			return 3
		}
		return 4
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := rank(out[i]), rank(out[j])
		if ri != rj {
			return ri < rj
		}
		return durOf(out[i]) > durOf(out[j])
	})
	return out
}

// visibleStreams leaves out ads, previews, and duplicate HLS variants.
func (a *App) visibleStreams() []detectedStream {
	return filterDetectedStreams(a.detectedStreams, a.streamMeta)
}

func (a *App) streamMetaLabel(st detectedStream) string {
	var parts []string
	if a.streamMeta != nil {
		if info := a.streamMeta[st.URL]; info != nil && info.height > 0 {
			parts = append(parts, fmt.Sprintf("%dp", info.height))
		}
	}
	if d := a.streamDurationLabel(st); d != "" {
		parts = append(parts, d)
	}
	return strings.Join(parts, " · ")
}

func (a *App) streamDurationLabel(st detectedStream) string {
	if st.Duration > 0 {
		return formatStreamDuration(st.Duration)
	}
	if a.streamMeta != nil {
		if info := a.streamMeta[st.URL]; info != nil {
			if info.live {
				return "LIVE"
			}
			if info.duration > 0 {
				return formatStreamDuration(info.duration)
			}
		}
	}
	return ""
}

func streamLabel(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return shortLink(raw)
	}
	base := path.Base(u.Path)
	if base == "" || base == "/" || base == "." {
		return u.Host
	}
	return base
}
