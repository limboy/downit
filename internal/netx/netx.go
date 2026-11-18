// Package netx builds the HTTP client Downit uses: proxy, cookies, speed limit.
package netx

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	utls "github.com/refraction-networking/utls"
)

// UserAgent is sent with every request; many sites refuse unknown clients.
const UserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Safari/537.36"

// Options configure NewClient.
type Options struct {
	Proxy      string
	CookieFile string
}

// NewClient returns a client with the proxy and cookie file applied.
// Its TLS handshakes present a Chrome fingerprint: Cloudflare and other
// bot filters block handshakes that plainly look like Go's.
func NewClient(o Options) (*http.Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = 128
	tr.MaxIdleConnsPerHost = 32
	tr.ResponseHeaderTimeout = 30 * time.Second
	if o.Proxy == "" {
		tr.DialTLSContext = chromeDialTLS
		tr.ForceAttemptHTTP2 = false
	}
	if o.Proxy != "" {
		pu, err := url.Parse(o.Proxy)
		if err != nil || pu.Host == "" {
			return nil, fmt.Errorf("proxy %q is not a URL like socks5://127.0.0.1:1080", o.Proxy)
		}
		tr.Proxy = http.ProxyURL(pu)
	}
	c := &http.Client{Transport: uaTransport{tr}}
	if o.CookieFile != "" {
		jar, err := LoadCookies(o.CookieFile)
		if err != nil {
			return nil, err
		}
		c.Jar = jar
	}
	return c, nil
}

type uaTransport struct{ http.RoundTripper }

func (t uaTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Header.Get("User-Agent") == "" || r.Header.Get("Accept") == "" || r.Header.Get("Accept-Language") == "" {
		r = r.Clone(r.Context())
		if r.Header.Get("User-Agent") == "" {
			r.Header.Set("User-Agent", UserAgent)
		}
		if r.Header.Get("Accept") == "" {
			r.Header.Set("Accept", "*/*")
		}
		if r.Header.Get("Accept-Language") == "" {
			r.Header.Set("Accept-Language", "en-US,en;q=0.9")
		}
	}
	return t.RoundTripper.RoundTrip(r)
}

// chromeDialTLS dials and handshakes as Chrome would, so firewall rules
// that read the handshake let Downit's own downloads through.
func chromeDialTLS(ctx context.Context, network, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	conn, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	// HTTP/1.1 only: net/http speaks HTTP/1.1 on a connection of its own,
	// so the negotiated protocol has to match. The preset's ALPN extension
	// is rewritten before the hello is sent.
	cfg := &utls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	uconn := utls.UClient(conn, cfg, utls.HelloChrome_Auto)
	if err := uconn.BuildHandshakeState(); err != nil {
		conn.Close()
		return nil, err
	}
	for _, ext := range uconn.Extensions {
		if alpn, ok := ext.(*utls.ALPNExtension); ok {
			alpn.AlpnProtocols = []string{"http/1.1"}
		}
	}
	uconn.SetDeadline(time.Now().Add(15 * time.Second))
	if err := uconn.HandshakeContext(ctx); err != nil {
		conn.Close()
		return nil, err
	}
	uconn.SetDeadline(time.Time{})
	return uconn, nil
}

// LoadCookies reads a Netscape cookie file (the format browser extensions
// such as "Get cookies.txt" export).
func LoadCookies(path string) (http.CookieJar, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	jar, _ := cookiejar.New(nil)
	byURL := map[string][]*http.Cookie{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		httpOnly := false
		if strings.HasPrefix(line, "#HttpOnly_") {
			line, httpOnly = strings.TrimPrefix(line, "#HttpOnly_"), true
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p := strings.Split(line, "\t")
		if len(p) < 7 {
			continue
		}
		domain := p[0]
		exp, _ := strconv.ParseInt(p[4], 10, 64)
		val := strings.ReplaceAll(p[6], `"`, "")
		c := &http.Cookie{Name: p[5], Value: val, Path: p[2], Secure: strings.EqualFold(p[3], "TRUE"), HttpOnly: httpOnly}
		if exp > 0 {
			c.Expires = time.Unix(exp, 0)
		}
		host := strings.TrimPrefix(domain, ".")
		if strings.HasPrefix(domain, ".") {
			c.Domain = host
		}
		u := "https://" + host + "/"
		byURL[u] = append(byURL[u], c)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	for u, cs := range byURL {
		pu, _ := url.Parse(u)
		jar.SetCookies(pu, cs)
	}
	return jar, nil
}

// ParseRate turns "2M", "500K", "1.5m" or "300000" into bytes per second.
func ParseRate(s string) (int64, error) {
	s = strings.TrimSpace(strings.ToUpper(s))
	if s == "" || s == "0" {
		return 0, nil
	}
	s = strings.TrimSuffix(strings.TrimSuffix(s, "/S"), "B")
	mult := 1.0
	switch {
	case strings.HasSuffix(s, "K"):
		mult, s = 1024, s[:len(s)-1]
	case strings.HasSuffix(s, "M"):
		mult, s = 1024*1024, s[:len(s)-1]
	case strings.HasSuffix(s, "G"):
		mult, s = 1024*1024*1024, s[:len(s)-1]
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 {
		return 0, fmt.Errorf("speed limit %q: use a number like 2M or 500K", s)
	}
	return int64(f * mult), nil
}

// Limiter is a token bucket shared by every connection.
type Limiter struct {
	mu     sync.Mutex
	rate   float64
	tokens float64
	last   time.Time
}

// NewLimiter returns nil (no limit) for rate <= 0.
func NewLimiter(rate int64) *Limiter {
	if rate <= 0 {
		return nil
	}
	return &Limiter{rate: float64(rate), tokens: float64(rate), last: time.Now()}
}

// Wait blocks until n bytes may pass.
func (l *Limiter) Wait(ctx context.Context, n int) error {
	if l == nil || n <= 0 {
		return nil
	}
	l.mu.Lock()
	now := time.Now()
	l.tokens += now.Sub(l.last).Seconds() * l.rate
	if l.tokens > l.rate {
		l.tokens = l.rate
	}
	l.last = now
	l.tokens -= float64(n)
	var d time.Duration
	if l.tokens < 0 {
		d = time.Duration(-l.tokens / l.rate * float64(time.Second))
	}
	l.mu.Unlock()
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Reader wraps r so reads respect the limiter.
func (l *Limiter) Reader(ctx context.Context, r io.Reader) io.Reader {
	if l == nil {
		return r
	}
	return &limited{ctx: ctx, r: r, l: l}
}

type limited struct {
	ctx context.Context
	r   io.Reader
	l   *Limiter
}

func (lr *limited) Read(p []byte) (int, error) {
	if len(p) > 32<<10 {
		p = p[:32<<10]
	}
	n, err := lr.r.Read(p)
	if werr := lr.l.Wait(lr.ctx, n); werr != nil && err == nil {
		err = werr
	}
	return n, err
}

// StatusError is an HTTP response that was not a success.
type StatusError struct {
	Code int
	URL  string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("HTTP %d %s", e.Code, http.StatusText(e.Code))
}

// Permanent reports whether retrying cannot help.
func Permanent(err error) bool {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Code == 401 || se.Code == 403 || se.Code == 404 || se.Code == 410
	}
	return false
}

// Get fetches a URL with headers and returns the body as bytes (max limit bytes).
func Get(ctx context.Context, c *http.Client, u string, headers map[string]string, limit int64) ([]byte, *http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, resp, &StatusError{Code: resp.StatusCode, URL: u}
	}
	if limit <= 0 {
		limit = 16 << 20
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	return b, resp, err
}

// Cookie is one HTTP cookie for SaveCookies.
type Cookie struct {
	Domain   string
	Path     string
	Secure   bool
	HTTPOnly bool
	Expires  time.Time
	Name     string
	Value    string
}

// SaveCookies writes cookies in Netscape cookies.txt format atomically.
func SaveCookies(path string, cookies []Cookie) error {
	var b strings.Builder
	b.WriteString("# Netscape HTTP Cookie File\n")
	for _, c := range cookies {
		if c.Domain == "" || c.Name == "" {
			continue
		}
		p := c.Path
		if p == "" {
			p = "/"
		}
		flag := "FALSE"
		if strings.HasPrefix(c.Domain, ".") {
			flag = "TRUE"
		}
		sec := "FALSE"
		if c.Secure {
			sec = "TRUE"
		}
		exp := int64(0)
		if !c.Expires.IsZero() {
			exp = c.Expires.Unix()
		}
		if c.HTTPOnly {
			b.WriteString("#HttpOnly_")
		}
		// Strip tabs/newlines so the line stays valid Netscape format.
		val := strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(c.Value)
		name := strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(c.Name)
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n", c.Domain, flag, p, sec, exp, name, val)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// CheckPublic refuses URLs that point at this computer or the local network.
func CheckPublic(ctx context.Context, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("%q is not a web link", raw)
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".local") {
		return fmt.Errorf("%s is on this computer or network", host)
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return err
	}
	for _, ip := range ips {
		if ip.IP.IsLoopback() || ip.IP.IsPrivate() || ip.IP.IsLinkLocalUnicast() || ip.IP.IsUnspecified() || ip.IP.IsLinkLocalMulticast() {
			return fmt.Errorf("%s is on this computer or network", host)
		}
	}
	return nil
}
