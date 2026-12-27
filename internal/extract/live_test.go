//go:build live

package extract

import (
	"context"
	"testing"
	"time"

	"downit/internal/netx"
)

// TestLiveCanary checks built-in extractors against stable public URLs.
// Run manually or on a schedule with: go test -tags live -v ./internal/extract -run TestLiveCanary
func TestLiveCanary(t *testing.T) {
	c, err := netx.NewClient(netx.Options{})
	if err != nil {
		t.Fatal(err)
	}
	x := &Context{Client: c}

	cases := []struct {
		name string
		url  string
	}{
		{"YouTube", "https://www.youtube.com/watch?v=jNQXAC9IVRw"},
		{"InternetArchive", "https://archive.org/details/BigBuckBunny_124"},
		{"Bilibili", "https://www.bilibili.com/video/BV1xx411c7mD"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			m, err := Extract(ctx, x, tc.url)
			if err != nil {
				t.Fatalf("Extract(%s) failed: %v", tc.url, err)
			}
			if m.Title == "" {
				t.Errorf("empty title for %s", tc.url)
			}
			if !m.IsPlaylist && len(m.Formats) == 0 {
				t.Errorf("no formats for %s", tc.url)
			}
			t.Logf("%s: title=%q formats=%d subs=%d", tc.name, m.Title, len(m.Formats), len(m.Subtitles))
		})
	}
}
