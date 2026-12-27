package netx

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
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

func TestGetDetectsCloudflareChallenge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cf403":
			w.Header().Set("cf-mitigated", "challenge")
			w.WriteHeader(http.StatusForbidden)
		case "/cf503":
			w.Header().Set("Cf-Mitigated", "challenge")
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer srv.Close()

	_, _, err := Get(context.Background(), srv.Client(), srv.URL+"/cf403", nil, 1<<20)
	var se *StatusError
	if !errors.As(err, &se) || !se.Challenge || se.Code != 403 {
		t.Fatalf("expected 403 Challenge StatusError, got %T %v", err, err)
	}
	if !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "downit browse") {
		t.Errorf("unexpected challenge error text: %q", err.Error())
	}
	if !Permanent(err) {
		t.Errorf("expected challenge error to be permanent")
	}

	_, _, err = Get(context.Background(), srv.Client(), srv.URL+"/cf503", nil, 1<<20)
	if !errors.As(err, &se) || !se.Challenge || !Permanent(err) {
		t.Fatalf("expected 503 Challenge to be permanent, got %v", err)
	}

	_, _, err = Get(context.Background(), srv.Client(), srv.URL+"/plain403", nil, 1<<20)
	if !errors.As(err, &se) || se.Challenge || err.Error() != "HTTP 403 Forbidden" {
		t.Fatalf("expected plain 403 without challenge, got %+v (%v)", se, err)
	}
}
