package app

import (
	"context"
	"net/http"
	"os"
	"sync"
	"time"

	"downit/internal/netx"
)

// httpClient fetches small things for the window, such as thumbnails and stream probes,
// reusing pooled connections across requests.
type httpClient struct {
	c     *http.Client
	proxy string

	mu       sync.Mutex
	probeKey string
	probe    *http.Client
}

func newHTTPClient(proxy string) *httpClient {
	c, err := netx.NewClient(netx.Options{Proxy: proxy})
	if err != nil {
		c = &http.Client{}
	}
	c.Timeout = 20 * time.Second
	return &httpClient{c: c, proxy: proxy}
}

func (h *httpClient) get(u string) ([]byte, error) {
	b, _, err := netx.Get(context.Background(), h.c, u, nil, 8<<20)
	return b, err
}

// getWithReferer fetches u, sending ref as the Referer when set.
func (h *httpClient) getWithReferer(u, ref string) ([]byte, error) {
	var headers map[string]string
	if ref != "" {
		headers = map[string]string{"Referer": ref}
	}
	b, _, err := netx.Get(context.Background(), h.c, u, headers, 8<<20)
	return b, err
}

// forProbe returns a cached HTTP client matching proxy and cookieFile (invalidated
// automatically when the cookie file's mtime changes).
func (h *httpClient) forProbe(proxy, cookieFile string) *http.Client {
	mtime := int64(0)
	if cookieFile != "" {
		if fi, err := os.Stat(cookieFile); err == nil {
			mtime = fi.ModTime().UnixNano()
		} else {
			cookieFile = ""
		}
	}
	key := proxy + "|" + cookieFile + "|" + time.Unix(0, mtime).UTC().Format(time.RFC3339Nano)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.probe != nil && h.probeKey == key {
		return h.probe
	}
	if h.probe != nil {
		h.probe.CloseIdleConnections()
	}
	c, err := netx.NewClient(netx.Options{Proxy: proxy, CookieFile: cookieFile})
	if err != nil {
		return h.c
	}
	h.probe = c
	h.probeKey = key
	return c
}
