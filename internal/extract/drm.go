package extract

import (
	"context"
	"strings"

	"downit/internal/media"
	"downit/internal/netx"
)

// hlsEncrypted reports whether a stream's first playlist uses DRM
// (SAMPLE-AES / FairPlay / Widevine), which nothing but licensed players open.
func hlsEncrypted(ctx context.Context, x *Context, fs []media.Format) bool {
	for _, f := range fs {
		if f.Protocol != "m3u8" {
			continue
		}
		body, _, err := netx.Get(ctx, x.Client, f.URL, f.Headers, 2<<20)
		if err != nil {
			return false
		}
		s := string(body)
		return strings.Contains(s, "METHOD=SAMPLE-AES") || strings.Contains(s, "skd://") ||
			strings.Contains(s, "com.widevine") || strings.Contains(s, "urn:uuid:edef8ba9")
	}
	return false
}
