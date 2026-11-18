package download

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestHLSRetriesMidStream403(t *testing.T) {
	var seg3Hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pl.m3u8":
			w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:5\n#EXTINF:5.0,\n/s1.ts\n#EXTINF:5.0,\n/s2.ts\n#EXTINF:5.0,\n/s3.ts\n#EXT-X-ENDLIST\n"))
		case "/s1.ts":
			w.Write([]byte("seg1-"))
		case "/s2.ts":
			w.Write([]byte("seg2-"))
		case "/s3.ts":
			if seg3Hits.Add(1) <= 2 {
				http.Error(w, "throttled", http.StatusForbidden)
				return
			}
			w.Write([]byte("seg3"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "out.ts")
	job := &Job{
		URL:      srv.URL + "/pl.m3u8",
		Dest:     dest,
		Client:   srv.Client(),
		Conns:    1,
		Progress: &Progress{},
	}
	fmp4, err := HLS(context.Background(), job)
	if err != nil {
		t.Fatalf("HLS failed: %v", err)
	}
	if fmp4 {
		t.Fatalf("expected TS, got fMP4")
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "seg1-seg2-seg3" {
		t.Fatalf("got %q, want seg1-seg2-seg3", string(got))
	}
}
