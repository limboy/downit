package dash

import (
	"errors"
	"testing"
)

func TestParseSegmentTemplateTimeline(t *testing.T) {
	mpd := `<?xml version="1.0" encoding="UTF-8"?>
<MPD type="static" mediaPresentationDuration="PT12S">
  <Period>
    <AdaptationSet mimeType="video/mp4" codecs="avc1.640028">
      <SegmentTemplate timescale="1000" initialization="init-$RepresentationID$.m4s" media="seg-$RepresentationID$-$Time$.m4s">
        <SegmentTimeline>
          <S t="0" d="4000" r="2"/>
        </SegmentTimeline>
      </SegmentTemplate>
      <Representation id="1080" bandwidth="4000000" width="1920" height="1080" frameRate="30000/1001"/>
    </AdaptationSet>
    <AdaptationSet mimeType="audio/mp4" codecs="mp4a.40.2" lang="en">
      <SegmentTemplate timescale="1000" duration="4000" startNumber="1" initialization="a-init.m4s" media="a-$Number%03d$.m4s"/>
      <Representation id="aud1" bandwidth="128000"/>
    </AdaptationSet>
  </Period>
</MPD>`
	fs, dur, live, err := Parse("https://cdn.example/live/manifest.mpd?tok=abc", []byte(mpd), nil)
	if err != nil {
		t.Fatal(err)
	}
	if live || dur != 12 {
		t.Fatalf("live=%v dur=%v", live, dur)
	}
	if len(fs) != 2 {
		t.Fatalf("got %d formats, want 2: %+v", len(fs), fs)
	}
	v := fs[0]
	if v.Protocol != "mpd" || v.Height != 1080 || len(v.Segments) != 3 {
		t.Fatalf("unexpected video format: %+v", v)
	}
	if v.InitURL != "https://cdn.example/live/init-1080.m4s?tok=abc" {
		t.Errorf("initURL = %q", v.InitURL)
	}
	if v.Segments[2] != "https://cdn.example/live/seg-1080-8000.m4s?tok=abc" {
		t.Errorf("seg[2] = %q", v.Segments[2])
	}
	a := fs[1]
	if a.VCodec != "none" || a.Ext != "m4a" || len(a.Segments) != 3 {
		t.Fatalf("unexpected audio format: %+v", a)
	}
	if a.Segments[0] != "https://cdn.example/live/a-001.m4s?tok=abc" {
		t.Errorf("audio seg[0] = %q", a.Segments[0])
	}
}

func TestParseDRMRejected(t *testing.T) {
	mpd := `<?xml version="1.0"?>
<MPD type="static" mediaPresentationDuration="PT10S">
  <Period>
    <AdaptationSet mimeType="video/mp4">
      <ContentProtection schemeIdUri="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed"/>
      <Representation id="v1" bandwidth="1000000" width="1280" height="720">
        <BaseURL>video.mp4</BaseURL>
      </Representation>
    </AdaptationSet>
  </Period>
</MPD>`
	_, _, _, err := Parse("https://cdn.example/drm.mpd", []byte(mpd), nil)
	if !errors.Is(err, ErrDRM) {
		t.Fatalf("expected ErrDRM, got %v", err)
	}
}
