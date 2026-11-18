package app

import (
	"context"
	"net/http"
	"time"

	"downit/internal/netx"
)

// httpClient fetches small things for the window, such as thumbnails.
type httpClient struct{ c *http.Client }

func newHTTPClient() *httpClient {
	c, err := netx.NewClient(netx.Options{})
	if err != nil {
		c = http.DefaultClient
	}
	c.Timeout = 20 * time.Second
	return &httpClient{c: c}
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
