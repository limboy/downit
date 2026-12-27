package extract

import (
	"context"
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
