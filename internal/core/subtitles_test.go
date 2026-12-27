package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"downit/internal/config"
	"downit/internal/media"
	"downit/internal/ui"
)

func TestConvertSubtitleVTTToSRT(t *testing.T) {
	vtt := `WEBVTT
Kind: captions
Language: en

00:00:01.200 --> 00:00:03.360 align:start position:0%
Hello <c>world</c>

00:05.500 --> 00:08.000
Second &amp; line
`
	got, ext := ConvertSubtitle([]byte(vtt), "vtt", "srt")
	if ext != "srt" {
		t.Fatalf("got ext %q, want srt", ext)
	}
	s := string(got)
	if !strings.Contains(s, "1\n00:00:01,200 --> 00:00:03,360\nHello world\n") {
		t.Fatalf("unexpected srt cue 1: %q", s)
	}
	if !strings.Contains(s, "2\n00:00:05,500 --> 00:00:08,000\nSecond & line\n") {
		t.Fatalf("unexpected srt cue 2: %q", s)
	}
}

func TestConvertSubtitleBCC(t *testing.T) {
	bcc := `{"body":[{"from":1.5,"to":3.25,"content":"First line"},{"from":4.0,"to":6.0,"content":"Second line"}]}`
	vtt, ext := ConvertSubtitle([]byte(bcc), "bcc", "vtt")
	if ext != "vtt" || !strings.Contains(string(vtt), "00:00:01.500 --> 00:00:03.250\nFirst line") {
		t.Fatalf("bcc->vtt failed (%s): %q", ext, string(vtt))
	}
	srt, ext2 := ConvertSubtitle([]byte(bcc), "bcc", "srt")
	if ext2 != "srt" || !strings.Contains(string(srt), "1\n00:00:01,500 --> 00:00:03,250\nFirst line") {
		t.Fatalf("bcc->srt failed (%s): %q", ext2, string(srt))
	}
}

func TestPickSubtitlesAllFallbackToAuto(t *testing.T) {
	m := &media.Media{
		Subtitles: []media.Subtitle{
			{Lang: "es", Auto: true},
			{Lang: "en-orig", Auto: true},
		},
	}
	picked := PickSubtitles(m, []string{"all"})
	if len(picked) != 1 || picked[0].sub.Lang != "en-orig" {
		t.Fatalf("got %+v, want en-orig", picked)
	}

	m2 := &media.Media{
		Subtitles: []media.Subtitle{
			{Lang: "en", Auto: false},
			{Lang: "de", Auto: false},
			{Lang: "fr", Auto: true},
		},
	}
	picked2 := PickSubtitles(m2, []string{"all"})
	if len(picked2) != 2 || picked2[0].lang != "en" || picked2[1].lang != "de" {
		t.Fatalf("got %+v, want en and de", picked2)
	}
}

func TestFetchSubtitleBodyHLS(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/subs.m3u8":
			w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:5\n#EXTINF:5.0,\n/seg1.vtt\n#EXTINF:5.0,\n/seg2.vtt\n#EXT-X-ENDLIST\n"))
		case "/seg1.vtt":
			w.Write([]byte("WEBVTT\n\n00:00:00.000 --> 00:00:02.000\nOne\n"))
		case "/seg2.vtt":
			w.Write([]byte("WEBVTT\n\n00:00:02.000 --> 00:00:04.000\nTwo\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	body, err := FetchSubtitleBody(context.Background(), srv.Client(), &media.Subtitle{URL: srv.URL + "/subs.m3u8", Ext: "vtt"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	if strings.Count(s, "WEBVTT") != 1 || !strings.Contains(s, "One") || !strings.Contains(s, "Two") {
		t.Fatalf("unexpected merged HLS VTT: %q", s)
	}
}

func TestDownloadSubsOnly(t *testing.T) {
	t.Setenv("DOWNIT_HOME", t.TempDir())
	outDir := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("WEBVTT\n\n00:00:01.000 --> 00:00:02.500\nTest subtitle\n"))
	}))
	defer srv.Close()

	s := config.Defaults()
	s.Folder = outDir
	col := &ui.Collector{}
	r, err := New(&s, Options{SubsOnly: true, SubLangs: "en", SubFormat: "srt", Source: "cli"}, col)
	if err != nil {
		t.Fatal(err)
	}
	m := &media.Media{
		ID:        "vid1",
		Site:      "Test",
		Title:     "Hello Video",
		URL:       "https://example.com/v",
		Subtitles: []media.Subtitle{{Lang: "en", Ext: "vtt", URL: srv.URL + "/en.vtt"}},
	}
	res := r.RunTargets(context.Background(), []Target{{URL: m.URL, Media: m}})
	if len(res) != 1 || res[0].Err != nil {
		t.Fatalf("unexpected result: %+v", res)
	}
	wantPath := filepath.Join(outDir, "Hello Video.en.srt")
	if res[0].Path != wantPath {
		t.Fatalf("got path %q, want %q", res[0].Path, wantPath)
	}
	data, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "00:00:01,000 --> 00:00:02,500\nTest subtitle") {
		t.Fatalf("unexpected file contents: %q", string(data))
	}
}

func TestSafeSubLangPreventsPathTraversal(t *testing.T) {
	got := safeSubLang("../../etc/passwd")
	if strings.Contains(got, "/") || strings.Contains(got, "..") {
		t.Fatalf("unsafe lang escaped: %q", got)
	}
	if got := safeSubLang("zh-Hans"); got != "zh-Hans" {
		t.Fatalf("valid lang mangled: %q", got)
	}
}
