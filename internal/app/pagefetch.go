package app

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"

	"downit/internal/config"
	"downit/internal/ff"
	"downit/internal/hls"
	"downit/internal/naming"
	"downit/internal/store"
)

// pageFetchJS fetches u from inside the page, so the request carries what the
// player's carries: the browser's TLS, its cookies rules, its Referer. It
// answers JSON text with the bytes as base64.
const pageFetchJS = `(async () => {
	try {
		const r = await fetch(%q, {redirect: "follow"});
		const b = await r.arrayBuffer();
		const s = new Uint8Array(b);
		let bin = "";
		for (let i = 0; i < s.length; i += 32768)
			bin += String.fromCharCode.apply(null, s.subarray(i, i + 32768));
		return JSON.stringify({ok: r.ok, status: r.status, b64: btoa(bin)});
	} catch (e) {
		return JSON.stringify({ok: false, status: 0, e: String(e && e.message || e)});
	}
})()`

// pageFetch downloads one URL through the page the video plays on.
func (a *App) pageFetch(ctx context.Context, u string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	page := a.browserPage()
	if page == nil {
		return nil, errors.New("the browser is closed")
	}
	fctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	v, err := page.EvalContext(fctx, fmt.Sprintf(pageFetchJS, u))
	if err != nil {
		return nil, err
	}
	return decodePageFetch(v)
}

// decodePageFetch reads what pageFetchJS answered.
func decodePageFetch(v any) ([]byte, error) {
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
func (a *App) downloadThroughPage(it *item, streamURL string, settingsSnapshot config.Settings) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Remove the initial failed library entry written by core before fallback,
	// and attach a fresh cancelable job so the user can pause/stop the fallback.
	var failed func(store.Download) bool
	mygo.RunOnMain(func() {
		if it.status != stFailed || !slices.Contains(a.items, it) {
			return // taken off the list, or tried again, meanwhile
		}
		failed = libraryEntry(it)
		it.status = stDownloading
		it.stage = "Downloading through the page"
		it.errMsg = ""
		if it.job != nil {
			it.job.cancel = cancel
			it.job.runner = nil
		} else {
			it.job = &job{id: a.jobSeq.Add(1), url: streamURL, cancel: cancel, discard: make(chan struct{})}
		}
		a.syncRuntimeState()
		a.queueChanged()
		if a.win != nil {
			a.win.Invalidate()
		}
	})
	if failed == nil {
		return
	}
	_, _ = store.RemoveWhere(failed)

	err := a.pageHLS(ctx, it, streamURL, settingsSnapshot)
	a.update(func() {
		defer a.queueChanged()
		if err != nil {
			if errors.Is(err, context.Canceled) {
				it.status, it.stage = stStopped, ""
			} else {
				it.status, it.errMsg, it.stage = stFailed, err.Error(), ""
				_ = store.AddDownload(store.Download{URL: streamURL, Title: it.title, Status: "failed", Error: err.Error(), Source: "app"})
			}
			a.syncRuntimeState()
			return
		}
		it.status, it.stage, it.missing = stDone, "", false
		a.syncRuntimeState()
	})
}

func pageMapID(m *hls.Map) string {
	if m == nil {
		return ""
	}
	if m.ByteRange != nil {
		return fmt.Sprintf("%s@%d+%d", m.URL, m.ByteRange.Offset, m.ByteRange.Length)
	}
	return m.URL
}

func (a *App) pageHLS(ctx context.Context, it *item, streamURL string, s config.Settings) error {
	// The playlist, through the page.
	body, err := a.pageFetch(ctx, streamURL)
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
		if body, err = a.pageFetch(ctx, mediaURL); err != nil {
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
	var final, title, site, quality, origURL string
	mygo.RunOnMain(func() {
		final, title, site, quality, origURL = it.path, it.title, it.site, it.quality, it.url
	})
	if final == "" {
		final = pageDest(s, title)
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
	cleanPartFiles(stem)

	n := len(pl.Segments)
	var done atomic.Int64
	var totalBytes atomic.Int64
	began := time.Now()
	a.update(func() {
		it.total = 0
		it.done = 0
		it.frac = 0
		it.status = stDownloading
		it.stage = ""
	})

	keys := map[string][]byte{}
	initFiles := map[string]string{}
	fmp4 := false
	var segErr error
	for i := 0; i < n && segErr == nil; i++ {
		if err := ctx.Err(); err != nil {
			segErr = err
			break
		}
		seg := pl.Segments[i]
		if seg.Map != nil {
			fmp4 = true
			mid := pageMapID(seg.Map)
			if _, ok := initFiles[mid]; !ok {
				h := sha256.Sum256([]byte(mid))
				ip := filepath.Join(segDir, "init-"+hex.EncodeToString(h[:6])+".mp4")
				if _, err := os.Stat(ip); err != nil {
					ib, err := a.pageFetch(ctx, seg.Map.URL)
					if err != nil {
						segErr = fmt.Errorf("init segment: %w", err)
						break
					}
					if err := os.WriteFile(ip, ib, 0o644); err != nil {
						segErr = err
						break
					}
				}
				initFiles[mid] = ip
			}
		}
		file := filepath.Join(segDir, fmt.Sprintf("%06d.seg", i))
		if fi, err := os.Stat(file); err == nil && fi.Size() > 0 {
			d := done.Add(1)
			tb := totalBytes.Add(fi.Size())
			est := tb * int64(n) / d
			a.update(func() {
				it.frac = float64(d) / float64(n)
				it.done = tb
				it.total = est
			})
			continue
		}
		b, err := a.pageFetch(ctx, seg.URL)
		if err != nil {
			segErr = fmt.Errorf("segment %d of %d: %w", i+1, n, err)
			break
		}
		if seg.Key != nil && seg.Key.Method == "AES-128" {
			k, ok := keys[seg.Key.URL]
			if !ok {
				if k, err = a.pageFetch(ctx, seg.Key.URL); err != nil {
					segErr = fmt.Errorf("fetching the key: %w", err)
					break
				}
				if len(k) != 16 {
					segErr = fmt.Errorf("key is %d bytes, not 16", len(k))
					break
				}
				keys[seg.Key.URL] = k
			}
			iv := seg.Key.IV
			if len(iv) != 16 {
				iv = make([]byte, 16)
				binary.BigEndian.PutUint64(iv[8:], uint64(seg.Seq))
			}
			if b, err = pageDecrypt(b, k, iv); err != nil {
				segErr = err
				break
			}
		} else if seg.Key != nil {
			segErr = errors.New("this stream is DRM-protected")
			break
		}
		tmp := file + ".tmp"
		if err := os.WriteFile(tmp, b, 0o644); err != nil {
			segErr = err
			break
		}
		if err := os.Rename(tmp, file); err != nil {
			segErr = err
			break
		}
		d := done.Add(1)
		tb := totalBytes.Add(int64(len(b)))
		est := tb * int64(n) / d
		elapsed := time.Since(began).Seconds()
		var speed int64
		var eta int
		if elapsed > 0.3 {
			speed = int64(float64(tb) / elapsed)
			if speed > 0 && est > tb {
				eta = int(float64(est-tb)/float64(speed) + 0.5)
			}
		}
		a.update(func() {
			it.frac = float64(d) / float64(n)
			it.done = tb
			it.total = est
			it.speed = speed
			it.eta = eta
		})
	}
	if segErr != nil {
		if !errors.Is(segErr, context.Canceled) {
			os.RemoveAll(segDir)
		}
		return segErr
	}

	// Join the segments (including fMP4 init segments) into one file.
	part := stem + ".part.ts"
	if fmp4 {
		part = stem + ".part.mp4"
	}
	out, err := os.Create(part)
	if err != nil {
		return err
	}
	lastMap := ""
	for i, seg := range pl.Segments {
		if mid := pageMapID(seg.Map); mid != "" && mid != lastMap {
			if ip := initFiles[mid]; ip != "" {
				if err := appendSeg(out, ip); err != nil {
					out.Close()
					os.Remove(part)
					return err
				}
			}
			lastMap = mid
		}
		if err := appendSeg(out, filepath.Join(segDir, fmt.Sprintf("%06d.seg", i))); err != nil {
			out.Close()
			os.Remove(part)
			return err
		}
	}
	if err := out.Close(); err != nil {
		os.Remove(part)
		return err
	}
	os.RemoveAll(segDir)

	// Turn the joined file into what was asked for.
	ext := ".ts"
	if fmp4 {
		ext = ".mp4"
	}
	target := final
	if ffmpeg := ff.Path(); ffmpeg != "" && !fmp4 {
		a.update(func() {
			it.status = stProcessing
			it.stage = "Converting"
		})
		if err := ff.Convert(ctx, ffmpeg, part, final); err == nil {
			os.Remove(part)
			_ = os.Chtimes(final, time.Now(), time.Now())
		} else {
			if ctx.Err() != nil {
				os.Remove(part)
				return ctx.Err()
			}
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
		it.path, it.size, it.missing = target, size, false
	})
	_ = store.AddDownload(store.Download{URL: origURL, Title: title, Site: site, Quality: quality,
		Path: target, Size: size, Seconds: time.Since(began).Seconds(), Status: "done", Source: "app"})
	return nil
}

// pageDest picks a non-colliding file name in the downloads folder for a page download.
func pageDest(s config.Settings, title string) string {
	tpl := s.Name
	if tpl == "" {
		tpl = "{title}"
	}
	rel := naming.Render(tpl, naming.Vars{Title: title})
	dir, base := filepath.Split(rel)
	basePath := filepath.Join(config.ExpandHome(s.Folder), dir, base)
	out := basePath + ".mp4"
	for i := 2; ; i++ {
		if _, err := os.Stat(out); err != nil {
			return out
		}
		out = fmt.Sprintf("%s (%d).mp4", basePath, i)
	}
}

func pageDecrypt(b, key, iv []byte) ([]byte, error) {
	if len(b) == 0 || len(b)%aes.BlockSize != 0 {
		return nil, errors.New("encrypted segment has a bad length")
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	cipher.NewCBCDecrypter(blk, iv).CryptBlocks(b, b)
	n := len(b)
	pad := int(b[n-1])
	if pad < 1 || pad > aes.BlockSize || pad > n {
		return nil, errors.New("encrypted segment has invalid padding")
	}
	for i := n - pad; i < n; i++ {
		if int(b[i]) != pad {
			return nil, errors.New("encrypted segment has invalid padding")
		}
	}
	return b[:n-pad], nil
}

func appendSeg(out *os.File, p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(out, f)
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
	os.Remove(stem + ".hls.json")
}
