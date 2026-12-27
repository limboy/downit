package extract

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestOdyseeMatchDoesNotHijackOtherDomains(t *testing.T) {
	other, _ := url.Parse("https://example.com/$/embed/video")
	if odyseeSite.Match(other) {
		t.Fatalf("odyseeSite matched non-odysee URL %s", other)
	}
	valid1, _ := url.Parse("https://odysee.com/$/embed/clip-name/12345")
	valid2, _ := url.Parse("https://odysee.com/@chan:1/video:2")
	if !odyseeSite.Match(valid1) || !odyseeSite.Match(valid2) {
		t.Fatalf("odyseeSite should match valid Odysee URLs")
	}
}

func TestGenericUnescapesJSONMediaURLs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/clip.mp4" {
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Content-Length", "100")
			w.Write([]byte("0"))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		escaped := `http:\u002F\u002F` + r.Host + `\u002Fclip.mp4?a=1\u0026b=2`
		w.Write([]byte(`<html><head><title>Escaped</title></head><body><script>var u="` + escaped + `";</script></body></html>`))
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL + "/page")
	m, err := Generic(context.Background(), &Context{Client: srv.Client()}, u)
	if err != nil {
		t.Fatalf("Generic failed: %v", err)
	}
	if len(m.Formats) != 1 || m.Formats[0].URL != srv.URL+"/clip.mp4?a=1&b=2" {
		t.Fatalf("unexpected formats: %+v", m.Formats)
	}
}

func TestParseDescriptionChapters(t *testing.T) {
	desc := "Check out the sections:\n0:00 Intro\n01:30 Setup & Config\n05:00 Demo\n"
	chs := parseDescriptionChapters(desc, 600)
	if len(chs) != 3 {
		t.Fatalf("got %d chapters: %+v", len(chs), chs)
	}
	if chs[0].Start != 0 || chs[0].End != 90 || chs[0].Title != "Intro" {
		t.Errorf("ch[0] = %+v", chs[0])
	}
	if chs[2].Start != 300 || chs[2].End != 600 || chs[2].Title != "Demo" {
		t.Errorf("ch[2] = %+v", chs[2])
	}
}

func TestRedditMatchAndParse(t *testing.T) {
	for _, raw := range []string{
		"https://www.reddit.com/r/golang/comments/abc123/my_video/",
		"https://old.reddit.com/r/videos/comments/xyz999/clip",
		"https://v.redd.it/abcd1234",
		"https://redd.it/abc123",
	} {
		u, _ := url.Parse(raw)
		if !redditSite.Match(u) {
			t.Errorf("redditSite should match %s", raw)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v/DASH_720.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			w.Write([]byte("v"))
		case "/v/DASH_AUDIO_128.mp4":
			w.Header().Set("Content-Type", "audio/mp4")
			w.Header().Set("Content-Length", "42")
			w.Write([]byte("a"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	sample := `[{"data":{"children":[{"data":{"id":"abc123","title":"Cool Clip","author":"alice","permalink":"/r/test/comments/abc123/cool/","created_utc":1700000000,"crosspost_parent_list":[{"secure_media":{"reddit_video":{"fallback_url":"` + srv.URL + `/v/DASH_720.mp4","width":1280,"height":720,"duration":15}}}]}}]}}]`
	p, err := parseRedditPostJSON([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	pageURL, _ := url.Parse("https://www.reddit.com/r/test/comments/abc123/cool/")
	m, err := buildRedditMedia(context.Background(), &Context{Client: srv.Client()}, p, pageURL)
	if err != nil {
		t.Fatal(err)
	}
	if m.Title != "Cool Clip" || len(m.Formats) != 2 {
		t.Fatalf("unexpected reddit media: title=%q formats=%+v", m.Title, m.Formats)
	}
	if m.Formats[1].VCodec != "none" || m.Formats[1].ACodec != "mp4a" {
		t.Errorf("expected audio companion track, got %+v", m.Formats[1])
	}
}

func TestBilibiliBangumiMatch(t *testing.T) {
	for _, raw := range []string{
		"https://www.bilibili.com/bangumi/play/ep123456",
		"https://www.bilibili.com/bangumi/play/ss42000",
		"https://www.bilibili.com/video/BV1xx411c7mD",
	} {
		u, _ := url.Parse(raw)
		if !bilibiliSite.Match(u) {
			t.Errorf("bilibiliSite should match %s", raw)
		}
	}
}

func TestThreadsMatchAndParse(t *testing.T) {
	for _, raw := range []string{
		"https://www.threads.com/@mopadiy/post/DhabjL0kpyr",
		"https://www.threads.net/@alice/post/C123abc",
		"https://threads.com/t/C123abc",
	} {
		u, _ := url.Parse(raw)
		if !threadsSite.Match(u) {
			t.Errorf("threadsSite should match %s", raw)
		}
	}

	mpd := `<?xml version="1.0" encoding="UTF-8"?><MPD type="static" mediaPresentationDuration="PT12.5S"><Period><AdaptationSet contentType="video" mimeType="video/mp4"><Representation id="v1" bandwidth="900000" codecs="avc1.64001e" width="852" height="480" FBContentLength="1234567"><BaseURL>https://cdn.example/v480.mp4</BaseURL></Representation></AdaptationSet><AdaptationSet contentType="audio" mimeType="audio/mp4"><Representation id="a1" bandwidth="128000" codecs="mp4a.40.2" FBContentLength="200000"><BaseURL>https://cdn.example/a128.mp4</BaseURL></Representation></AdaptationSet></Period></MPD>`
	htmlDoc := `<html><body><script type="application/json">{"require":[[{"code":"DhabjL0kpyr","taken_at":1798290704,"original_width":852,"original_height":480,"has_audio":true,"caption":{"text":"Sample Threads clip"},"user":{"username":"mopadiy","full_name":"Alice"},"video_versions":[{"type":101,"url":"https://cdn.example/prog.mp4","width":852,"height":480}],"video_dash_manifest":` + mustJSONString(mpd) + `,"image_versions2":{"candidates":[{"url":"https://cdn.example/thumb.jpg","width":640,"height":360}]}}]]}</script></body></html>`

	p, err := parseThreadsHTML([]byte(htmlDoc), "DhabjL0kpyr")
	if err != nil {
		t.Fatal(err)
	}
	m, err := buildThreadsMedia(p, "https://www.threads.com/@mopadiy/post/DhabjL0kpyr", "")
	if err != nil {
		t.Fatal(err)
	}
	if m.Site != "Threads" || m.Title != "Sample Threads clip" || m.Author != "Alice" || m.Duration != 12.5 {
		t.Fatalf("unexpected threads media: %+v", m)
	}
	if len(m.Formats) != 3 {
		t.Fatalf("expected 3 formats (dash video, dash audio, progressive), got %d: %+v", len(m.Formats), m.Formats)
	}
	if m.Formats[0].Size != 1234567 {
		t.Errorf("expected FBContentLength size 1234567, got %d", m.Formats[0].Size)
	}
}

func TestXSyndicationURLAndExtract(t *testing.T) {
	cases := []struct {
		id   string
		want string
	}{
		{
			id:   "2136631672309211458",
			want: "https://cdn.syndication.twimg.com/tweet-result?id=2136631672309211458&lang=en&token=56gfckhqfof&p17n9b=1lqdw8z3d2ov&n8kems=9plg18ibellq&s9p9di=7vodx8e0osjb&7c3v66=7be6w8uxguhw&hn2bxj=c3a89icgtl8s&wogfyl=353l8adtdzgp",
		},
		{
			id:   "20",
			want: "https://cdn.syndication.twimg.com/tweet-result?id=20&lang=en&token=6dq1a2xwd93&ze8mfk=k88uky2gg23&j1ghe1=l489jzjbkh2l&pyx60j=68a70akmheav&cs3zr6=p84s16ahxl7f&fakayn=21k8d1xsh8oz&04bfdv=268jflo5t1gs&vntql1=2f8yq440qrk8",
		},
		{
			id:   "1000000000000000",
			want: "https://cdn.syndication.twimg.com/tweet-result?id=1000000000000000&lang=en&token=353i5ab8p5f&xli9gk=0&bhcq54=0&o3u2g2=0&bkmkx8=0&0ocbky=0&0f1s84=0",
		},
		{
			id:   "9999999999999999999",
			want: "https://cdn.syndication.twimg.com/tweet-result?id=9999999999999999999&lang=en&token=o8nxcsgioad&iondgk=0&k19h3b=d870bf040j8e&k6wzg5=0&y85ice=0&k7f84w=0&r5uch9=1h8pypwsqmqw",
		},
	}
	for _, tc := range cases {
		if got := xSyndicationURL(tc.id); got != tc.want {
			t.Fatalf("xSyndicationURL(%s) mismatch:\n got: %s\nwant: %s", tc.id, got, tc.want)
		}
	}

	var gotOrigin, gotReferer, gotToken string
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotOrigin = r.Header.Get("Origin")
		gotReferer = r.Header.Get("Referer")
		gotQuery = r.URL.Query()
		gotToken = gotQuery.Get("token")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"__typename":"Tweet","text":"Sample post https://t.co/abc","created_at":"2026-12-26T01:14:22.000Z","user":{"name":"kmdr","screen_name":"kmdrfx"},"mediaDetails":[{"type":"video","media_url_https":"https://pbs.twimg.com/thumb.jpg","video_info":{"duration_millis":81666,"variants":[{"bitrate":10368000,"content_type":"video/mp4","url":"https://video.twimg.com/amplify_video/1/vid/avc1/1920x1080/test.mp4"}]}}]}`))
	}))
	defer srv.Close()

	prevBase := xSyndicationBase
	xSyndicationBase = srv.URL
	defer func() { xSyndicationBase = prevBase }()

	u, _ := url.Parse("https://x.com/kmdrfx/status/2136631672309211458")
	m, err := xSite.Extract(context.Background(), &Context{Client: srv.Client()}, u)
	if err != nil {
		t.Fatalf("xSite.Extract failed: %v", err)
	}
	if gotOrigin != xEmbedOrigin || gotReferer != xEmbedOrigin+"/" {
		t.Fatalf("unexpected headers: Origin=%q Referer=%q", gotOrigin, gotReferer)
	}
	if gotToken != "56gfckhqfof" || gotQuery.Get("p17n9b") != "1lqdw8z3d2ov" {
		t.Fatalf("unexpected query params: %v", gotQuery)
	}
	if m.Title != "Sample post" || m.Author != "kmdr" || len(m.Formats) != 1 || m.Formats[0].Width != 1920 || m.Formats[0].Height != 1080 {
		t.Fatalf("unexpected extracted media: %+v", m)
	}
}

func mustJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
