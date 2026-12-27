package netx

import (
	"context"
	"net"
	"net/url"
	"path/filepath"
	"testing"
	"time"
)

func TestSaveAndLoadCookies(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cookies.txt")
	exp := time.Now().Add(time.Hour).Truncate(time.Second)
	in := []Cookie{
		{Domain: ".example.com", Path: "/", Secure: true, HTTPOnly: true, Expires: exp, Name: "sid", Value: `"quoted-val"`},
		{Domain: "sub.example.com", Path: "/app", Secure: false, HTTPOnly: false, Name: "theme", Value: "dark"},
		{Domain: ".example.com", Path: "/", Expires: time.Now().Add(-time.Hour), Name: "expired", Value: "gone"},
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
	for _, c := range cs {
		if c.Name == "sid" && c.Value != `"quoted-val"` {
			t.Errorf("cookie quotes stripped: got %q", c.Value)
		}
	}
}

func TestCheckPublicBlocksPrivateAndCGNAT(t *testing.T) {
	for _, ipStr := range []string{"127.0.0.1", "10.0.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "::1", "fe80::1"} {
		if err := CheckPublicIP(net.ParseIP(ipStr), ipStr); err == nil {
			t.Errorf("expected %s to be rejected", ipStr)
		}
	}
	if err := CheckPublicIP(net.ParseIP("93.184.216.34"), "93.184.216.34"); err != nil {
		t.Errorf("expected public IP to pass, got %v", err)
	}
	if err := CheckPublic(context.Background(), "http://localhost:8080/a"); err == nil {
		t.Errorf("expected localhost to be rejected")
	}
}

func TestDynamicLimiterSetRate(t *testing.T) {
	lim := NewDynamicLimiter(0)
	if err := lim.Wait(context.Background(), 1<<20); err != nil {
		t.Fatalf("unlimited wait failed: %v", err)
	}
	lim.SetRate(1000)
	if err := lim.Wait(context.Background(), 500); err != nil {
		t.Fatalf("within burst failed: %v", err)
	}
	lim.SetRate(0)
	if err := lim.Wait(context.Background(), 10<<20); err != nil {
		t.Fatalf("re-unlimited wait failed: %v", err)
	}
}
