package app

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"downit/internal/config"
	"downit/internal/ff"
	"downit/internal/hls"
	"downit/internal/naming"
	"downit/internal/store"
)

// pageFetchJS fetches u from inside the page, so the request carries what the
// player's carries: the browser's TLS, its cookies rules, its Referer. It
// answers base64, as the bridge can only carry text.
const pageFetchJS = `(async () => {
	try {
		const r = await fetch(%q, {redirect: "follow"});
		const b = await r.arrayBuffer();
		const s = new Uint8Array(b);
		let bin = "";
		for (let i = 0; i < s.length; i += 32768)
			bin += String.fromCharCode.apply(null, s.subarray(i, i + 32768));
		return {ok: r.ok, status: r.status, b64: btoa(bin)};
	} catch (e) {
		return {ok: false, status: 0, e: String(e && e.message || e)};
	}
})()`

// pageFetch downloads one URL through the page the video plays on.
func (a *App) pageFetch(u string) ([]byte, error) {
	if a.browser == nil || a.browser.IsDestroyed() {
		return nil, errors.New("the browser is closed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	v, err := a.browser.Page().EvalContext(ctx, fmt.Sprintf(pageFetchJS, u))
	if err != nil {
		return nil, err
	}
	raw, _ := v.(string)
	var r struct {
		OK     bool   `json:"ok"`
		Status int    `json:"status"`
		B64    string `json:"b64"`
		E      string `json:"e"`
	}
	if raw == "" || json.Unmarshal([]byte(raw), &r) != nil {
		return nil, errors.New("the page returned no answer")
	}
	if !r.OK {
		if r.E != "" {
			return nil, fmt.Errorf("the page's fetch failed: %s", r.E)
		}
		return nil, fmt.Errorf("HTTP %d", r.Status)
	}
	return base64.StdEncoding.DecodeString(r.B64)
}

// downloadThroughPage fetches an HLS stream with the page's own fetch when
// Downit's own requests are turned away (HTTP 403): the CDNs these pages use
// let their player's requests through, and in the page we are the player.
func (a *App) downloadThroughPage(it *item, streamURL string) {
	if it == nil {
		return
	}
	a.update(func() {
		it.status = stDownloading
		it.stage = "Downloading through the page"
		it.errMsg = ""
	})
	err := a.pageHLS(it, streamURL)
	a.update(func() {
		if err != nil {
			it.status, it.errMsg = stFailed, err.Error()
			_ = store.AddDownload(store.Download{URL: streamURL, Title: it.title, Status: "failed", Error: err.Error(), Source: "app"})
			return
		}
		it.status, it.stage = stDone, ""
	})
}

func (a *App) pageHLS(it *item, streamURL string) error {
	// The playlist, through the page.
	body, err := a.pageFetch(streamURL)
	if err != nil {
		return fmt.Errorf("reading the playlist: %w", err)
	}
	text := string(body)
	mediaURL := streamURL
	if hls.IsMaster(text) {
		m, err := hls.ParseMaster(streamURL, text)
		if err != nil || len(m.Variants) == 0 {
			return fmt.Errorf("the playlist has no variants")
		}
		best := m.Variants[0]
		for _, v := range m.Variants {
			if v.Bandwidth > best.Bandwidth {
				best = v
			}
		}
		mediaURL = best.URL
		if body, err = a.pageFetch(mediaURL); err != nil {
			return fmt.Errorf("reading the stream's playlist: %w", err)
		}
		text = string(body)
	}
	if strings.Contains(text, "SAMPLE-AES") {
		return errors.New("this stream is DRM-protected")
	}
	pl, err := hls.ParseMedia(mediaURL, text)
	if err != nil || len(pl.Segments) == 0 {
		return errors.New("the stream has no segments")
	}
	if !pl.Ended {
		return errors.New("live streams can't be downloaded through the page")
	}

	// Where the file goes.
	final := it.path
	if final == "" {
		final = a.pageDest(it.title)
	}
	stem := strings.TrimSuffix(final, filepath.Ext(final))
	dir := filepath.Dir(stem)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	segDir := stem + ".part.d"
	if err := os.MkdirAll(segDir, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(segDir)
	cleanPartFiles(stem)

	n := len(pl.Segments)
	var done atomic.Int64
	a.update(func() {
		it.total = 0
		it.frac = 0
		it.status = stDownloading
		it.stage = ""
	})

	keys := map[string][]byte{}
	var segErr error
	for i := 0; i < n && segErr == nil; i++ {
		s := pl.Segments[i]
		file := filepath.Join(segDir, fmt.Sprintf("%06d.seg", i))
		if _, err := os.Stat(file); err == nil {
			continue // an earlier run of this fallback finished it
		}
		b, err := a.pageFetch(s.URL)
		if err != nil {
			segErr = fmt.Errorf("segment %d of %d: %w", i+1, n, err)
			break
		}
		if s.Key != nil && s.Key.Method == "AES-128" {
			k, ok := keys[s.Key.URL]
			if !ok {
				if k, err = a.pageFetch(s.Key.URL); err != nil {
					segErr = fmt.Errorf("fetching the key: %w", err)
					break
				}
				keys[s.Key.URL] = k
			}
			iv := s.Key.IV
			if len(iv) != 16 {
				iv = make([]byte, 16)
				binary.BigEndian.PutUint64(iv[8:], uint64(s.Seq))
			}
			if b, err = pageDecrypt(b, k, iv); err != nil {
				segErr = err
				break
			}
		} else if s.Key != nil {
			segErr = errors.New("this stream is DRM-protected")
			break
		}
		if err := os.WriteFile(file, b, 0o644); err != nil {
			segErr = err
			break
		}
		d := done.Add(1)
		a.update(func() {
			it.frac = float64(d) / float64(n)
			it.done = d * int64(1024)
			it.total = int64(n) * int64(1024)
		})
	}
	if segErr != nil {
		return segErr
	}

	// Join the segments into one file.
	part := stem + ".part.ts"
	out, err := os.Create(part)
	if err != nil {
		return err
	}
	for i := range pl.Segments {
		if err := appendSeg(out, filepath.Join(segDir, fmt.Sprintf("%06d.seg", i))); err != nil {
			out.Close()
			return err
		}
	}
	out.Close()

	// Turn the joined file into what was asked for.
	fmp4 := len(pl.Segments) > 0 && pl.Segments[0].Map != nil
	ext := ".ts"
	if fmp4 {
		ext = ".mp4"
	}
	target := final
	if ffmpeg := ff.Path(); ffmpeg != "" && !fmp4 {
		if err := ff.Convert(context.Background(), ffmpeg, part, final); err == nil {
			os.Remove(part)
			_ = os.Chtimes(final, time.Now(), time.Now())
		} else {
			target = stem + ext
			if err := os.Rename(part, target); err != nil {
				return err
			}
		}
	} else {
		target = stem + ext
		if err := os.Rename(part, target); err != nil {
			return err
		}
	}
	fi, _ := os.Stat(target)
	var size int64
	if fi != nil {
		size = fi.Size()
	}
	a.update(func() {
		it.path, it.size = target, size
	})
	_ = store.AddDownload(store.Download{URL: it.url, Title: it.title, Site: it.site, Quality: it.quality,
		Path: target, Size: size, Status: "done", Source: "app"})
	return nil
}

// pageDest picks a file name in the downloads folder for a page download.
func (a *App) pageDest(title string) string {
	s := *a.settings
	tpl := s.Name
	if tpl == "" {
		tpl = "{title}"
	}
	rel := naming.Render(tpl, naming.Vars{Title: title})
	dir, base := filepath.Split(rel)
	out := filepath.Join(config.ExpandHome(s.Folder), dir, base) + ".mp4"
	for i := 2; ; i++ {
		if _, err := os.Stat(out); err != nil {
			return out
		}
		ext := filepath.Ext(out)
		out = strings.TrimSuffix(out, ext) + fmt.Sprintf(" (%d)", i) + ext
	}
}

func pageDecrypt(b, key, iv []byte) ([]byte, error) {
	if len(b)%aes.BlockSize != 0 {
		return nil, errors.New("encrypted segment has a bad length")
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	cipher.NewCBCDecrypter(blk, iv).CryptBlocks(b, b)
	if n := len(b); n > 0 {
		pad := int(b[n-1])
		if pad > 0 && pad <= aes.BlockSize && pad <= n {
			b = b[:n-pad]
		}
	}
	return b, nil
}

func appendSeg(out *os.File, p string) error {
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	_, err = out.Write(b)
	return err
}

// cleanPartFiles removes the engine's working files around stem.
func cleanPartFiles(stem string) {
	dir, base := filepath.Dir(stem), filepath.Base(stem)
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		n := e.Name()
		if strings.HasPrefix(n, base+".f") || strings.HasPrefix(n, base+".step") {
			os.RemoveAll(filepath.Join(dir, n))
		}
	}
	os.Remove(stem + ".part")
	os.Remove(stem + ".part.json")
}
