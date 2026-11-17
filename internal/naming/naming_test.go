package naming

import (
	"path/filepath"
	"testing"
	"time"
)

func TestRender(t *testing.T) {
	v := Vars{Title: "A/B: test?", Site: "YouTube", Author: "Me", Quality: "1080p", Date: time.Date(2024, 3, 15, 0, 0, 0, 0, time.UTC)}
	if got, want := Render("{site}/{title} [{quality}]", v), filepath.Join("YouTube", "A-B： test？ [1080p]"); got != want {
		t.Errorf("got %q want %q", got, want)
	}
	if got := Render("{date} {author}", v); got != "2024-03-15 Me" {
		t.Errorf("got %q", got)
	}
}

func TestMediaServer(t *testing.T) {
	v := Vars{Title: "Hello", Author: "Chan", ID: "abc", Date: time.Date(2024, 3, 15, 0, 0, 0, 0, time.UTC)}
	_, dir, base := MediaServer("/m", v)
	if dir != filepath.Join("/m", "Chan", "Season 2024") || base != "Chan - S2024E0315 - Hello [abc]" {
		t.Errorf("%s %s", dir, base)
	}
}
