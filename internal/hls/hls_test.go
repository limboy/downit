package hls

import "testing"

func TestParseMaster(t *testing.T) {
	m, err := ParseMaster("https://cdn.example/v/master.m3u8?tok=1", `#EXTM3U
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="aud",NAME="English, main",LANGUAGE="en",DEFAULT=YES,URI="audio/en.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=2000000,RESOLUTION=1280x720,CODECS="avc1.64001f,mp4a.40.2",FRAME-RATE=30,AUDIO="aud"
720/index.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=800000,RESOLUTION=640x360
360/index.m3u8
`)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Variants) != 2 || m.Variants[0].Height != 720 || m.Variants[0].FPS != 30 || m.Variants[0].AudioGroup != "aud" {
		t.Fatalf("variants: %+v", m.Variants)
	}
	if got := m.Variants[0].URL; got != "https://cdn.example/v/720/index.m3u8?tok=1" {
		t.Errorf("variant URL %s", got)
	}
	if r := m.Renditions[0]; r.Name != "English, main" || r.URL != "https://cdn.example/v/audio/en.m3u8?tok=1" || !r.Default {
		t.Errorf("rendition %+v", r)
	}
}

func TestParseMedia(t *testing.T) {
	p, err := ParseMedia("https://cdn.example/v/index.m3u8", `#EXTM3U
#EXT-X-TARGETDURATION:6
#EXT-X-MEDIA-SEQUENCE:7
#EXT-X-MAP:URI="init.mp4"
#EXT-X-KEY:METHOD=AES-128,URI="https://keys.example/k",IV=0x1
#EXTINF:6.0,
a.m4s
#EXT-X-BYTERANGE:100@0
#EXTINF:6.0,
all.m4s
#EXT-X-BYTERANGE:50
#EXTINF:4.5,
all.m4s
#EXT-X-ENDLIST
`)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Ended || len(p.Segments) != 3 || p.TotalDuration() != 16.5 {
		t.Fatalf("playlist %+v", p)
	}
	s := p.Segments
	if s[0].Seq != 7 || s[2].Seq != 9 || s[0].Map == nil || s[0].Key == nil || len(s[0].Key.IV) != 16 || s[0].Key.IV[15] != 1 {
		t.Errorf("segment 0 %+v", s[0])
	}
	if s[1].ByteRange.Offset != 0 || s[2].ByteRange.Offset != 100 || s[2].ByteRange.Length != 50 {
		t.Errorf("byte ranges %+v %+v", s[1].ByteRange, s[2].ByteRange)
	}
}
