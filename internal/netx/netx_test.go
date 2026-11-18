package netx

import (
	"net/url"
	"path/filepath"
	"testing"
	"time"
)

func TestSaveAndLoadCookies(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cookies.txt")
	exp := time.Now().Add(time.Hour).Truncate(time.Second)
	in := []Cookie{
		{Domain: ".example.com", Path: "/", Secure: true, HTTPOnly: true, Expires: exp, Name: "sid", Value: "abc123"},
		{Domain: "sub.example.com", Path: "/app", Secure: false, HTTPOnly: false, Name: "theme", Value: "dark"},
	}
	if err := SaveCookies(p, in); err != nil {
		t.Fatal(err)
	}
	jar, err := LoadCookies(p)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse("https://sub.example.com/app")
	cs := jar.Cookies(u)
	if len(cs) != 2 {
		t.Fatalf("got %d cookies, want 2: %+v", len(cs), cs)
	}
}
