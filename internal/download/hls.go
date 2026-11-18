package download

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"downit/internal/hls"
	"downit/internal/netx"
)

// ErrDRM means the stream is encrypted in a way only licensed players can open.
var ErrDRM = errors.New("this stream is DRM-protected, and DRM-protected media can't be downloaded")

type hlsRun struct {
	j      *Job
	dir    string
	keyMu  sync.Mutex
	keys   map[string][]byte
	mapMu  sync.Mutex
	maps   map[string]string // init segment URL+range → file
	nMaps  int
	isFMP4 bool
}

func isThrottle403(err error) bool {
	var se *netx.StatusError
	return errors.As(err, &se) && (se.Code == 403 || se.Code == 429)
}

func readBody(r io.Reader, sizeHint int64) ([]byte, error) {
	if sizeHint > 0 && sizeHint < 64<<20 {
		var buf bytes.Buffer
		buf.Grow(int(sizeHint))
		if _, err := buf.ReadFrom(r); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}
	return io.ReadAll(r)
}

func (r *hlsRun) fetch(ctx context.Context, u string, br *hls.ByteRange) ([]byte, error) {
	var out []byte
	var lastErr error
	const attempts = 6
	for i := 0; i < attempts; i++ {
		rng := ""
		if br != nil {
			rng = fmt.Sprintf("bytes=%d-%d", br.Offset, br.Offset+br.Length-1)
		}
		resp, err := r.j.request(ctx, u, rng)
		if err == nil {
			out, err = readBody(r.j.Limiter.Reader(ctx, resp.Body), resp.ContentLength)
			resp.Body.Close()
			if err == nil {
				return out, nil
			}
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Retry transient 403/429 mid-stream per worker with short backoff so
		// healthy workers keep streaming without tearing down connections.
		if isThrottle403(err) {
			if i == attempts-1 || (r.j.Progress.SegDone.Load() == 0 && i >= 1) {
				return nil, err
			}
		} else if netx.Permanent(err) || i == attempts-1 {
			return nil, err
		}
		d := time.Duration(1<<i) * 250 * time.Millisecond
		if d > 4*time.Second {
			d = 4 * time.Second
		}
		t := time.NewTimer(d)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		}
	}
	return nil, lastErr
}

func (r *hlsRun) key(ctx context.Context, k *hls.Key) ([]byte, error) {
	r.keyMu.Lock()
	defer r.keyMu.Unlock()
	if b, ok := r.keys[k.URL]; ok {
		return b, nil
	}
	b, err := r.fetch(ctx, k.URL, nil)
	if err != nil {
		return nil, fmt.Errorf("fetching key: %w", err)
	}
	if len(b) != 16 {
		return nil, fmt.Errorf("key is %d bytes, not 16", len(b))
	}
	r.keys[k.URL] = b
	return b, nil
}

func mapID(m *hls.Map) string {
	if m == nil {
		return ""
	}
	if m.ByteRange != nil {
		return fmt.Sprintf("%s@%d+%d", m.URL, m.ByteRange.Offset, m.ByteRange.Length)
	}
	return m.URL
}

// initFile downloads an EXT-X-MAP once and returns its local file.
func (r *hlsRun) initFile(ctx context.Context, m *hls.Map) (string, error) {
	id := mapID(m)
	r.mapMu.Lock()
	defer r.mapMu.Unlock()
	if p, ok := r.maps[id]; ok {
		return p, nil
	}
	r.isFMP4 = true
	p := filepath.Join(r.dir, fmt.Sprintf("init-%d.mp4", r.nMaps))
	r.nMaps++
	if !fileExists(p) {
		b, err := r.fetch(ctx, m.URL, m.ByteRange)
		if err != nil {
			return "", err
		}
		if err := writeFile(p, b); err != nil {
			return "", err
		}
	}
	r.maps[id] = p
	return p, nil
}

func writeFile(p string, b []byte) error {
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (r *hlsRun) segment(ctx context.Context, s hls.Segment, file string) error {
	if s.Key != nil && s.Key.Method != "AES-128" {
		return ErrDRM
	}
	if s.Map != nil {
		if _, err := r.initFile(ctx, s.Map); err != nil {
			return err
		}
	}
	if fi, err := os.Stat(file); err == nil {
		r.j.Progress.Downloaded.Add(fi.Size())
		return nil
	}
	b, err := r.fetch(ctx, s.URL, s.ByteRange)
	if err != nil {
		return err
	}
	if s.Key != nil {
		key, err := r.key(ctx, s.Key)
		if err != nil {
			return err
		}
		iv := s.Key.IV
		if len(iv) != 16 {
			iv = make([]byte, 16)
			binary.BigEndian.PutUint64(iv[8:], uint64(s.Seq))
		}
		if b, err = decrypt(b, key, iv); err != nil {
			return err
		}
	}
	r.j.Progress.Downloaded.Add(int64(len(b)))
	return writeFile(file, b)
}

func decrypt(b, key, iv []byte) ([]byte, error) {
	if len(b)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("encrypted segment has a bad length")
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

// HLS downloads an HLS stream to j.Dest. A live stream records until ctx
// ends, then saves what it has (unless j.Discard is closed). It reports
// whether the result is fragmented MP4 (otherwise MPEG-TS).
func HLS(ctx context.Context, j *Job) (bool, error) {
	if j.Conns < 1 {
		j.Conns = 1
	}
	r := &hlsRun{j: j, dir: j.Dest + ".part.d", keys: map[string][]byte{}, maps: map[string]string{}}
	pl, final, err := loadMedia(ctx, j, j.URL)
	if err != nil {
		return false, err
	}
	j.URL = final
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return false, err
	}
	if !pl.Ended {
		return r.live(ctx, pl)
	}
	j.Progress.SegTotal.Store(int64(len(pl.Segments)))
	j.Progress.Downloaded.Store(0)
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	queue := make(chan int)
	var (
		wg       sync.WaitGroup
		once     sync.Once
		firstErr error
	)
	workers := j.Conns
	if workers > len(pl.Segments) {
		workers = len(pl.Segments)
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range queue {
				if err := r.segment(cctx, pl.Segments[i], r.segPath(i)); err != nil {
					once.Do(func() { firstErr = err; cancel() })
					return
				}
				j.Progress.SegDone.Add(1)
			}
		}()
	}
feed:
	for i := range pl.Segments {
		select {
		case queue <- i:
		case <-cctx.Done():
			break feed
		}
	}
	close(queue)
	wg.Wait()
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if firstErr != nil {
		return false, firstErr
	}
	files := make([]string, len(pl.Segments))
	for i := range pl.Segments {
		files[i] = r.segPath(i)
	}
	return r.isFMP4, r.concat(pl.Segments, files)
}

func (r *hlsRun) segPath(i int) string { return filepath.Join(r.dir, fmt.Sprintf("%06d.seg", i)) }

func loadMedia(ctx context.Context, j *Job, u string) (*hls.Media, string, error) {
	var text, final string
	err := retry(ctx, 4, func() error {
		resp, err := j.request(ctx, u, "")
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		text, final = string(b), resp.Request.URL.String()
		return err
	})
	if err != nil {
		return nil, "", err
	}
	if hls.IsMaster(text) {
		m, err := hls.ParseMaster(final, text)
		if err != nil {
			return nil, "", err
		}
		best := m.Variants[0]
		for _, v := range m.Variants {
			if v.Bandwidth > best.Bandwidth {
				best = v
			}
		}
		return loadMedia(ctx, j, best.URL)
	}
	if strings.Contains(text, "#EXT-X-KEY") && strings.Contains(text, "METHOD=SAMPLE-AES") {
		return nil, "", ErrDRM
	}
	p, err := hls.ParseMedia(final, text)
	if err != nil {
		return nil, "", err
	}
	if len(p.Segments) == 0 && p.Ended {
		return nil, "", fmt.Errorf("the stream has no segments")
	}
	return p, final, nil
}

func (r *hlsRun) concat(segs []hls.Segment, files []string) error {
	part := r.j.Dest + ".part"
	out, err := os.Create(part)
	if err != nil {
		return err
	}
	last := ""
	for i, s := range segs {
		if id := mapID(s.Map); id != "" && id != last {
			p, err := r.initFile(context.Background(), s.Map)
			if err == nil {
				err = appendFile(out, p)
			}
			if err != nil {
				out.Close()
				return err
			}
			last = id
		}
		if err := appendFile(out, files[i]); err != nil {
			out.Close()
			return err
		}
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Rename(part, r.j.Dest); err != nil {
		return err
	}
	return os.RemoveAll(r.dir)
}

func appendFile(w io.Writer, p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return err
}

// liveEdgeSegments is how many recent segments a recording starts with.
const liveEdgeSegments = 3

// live records new segments as they appear until the stream ends or ctx ends.
func (r *hlsRun) live(ctx context.Context, pl *hls.Media) (bool, error) {
	r.j.Progress.Live.Store(true)
	var (
		done    []hls.Segment
		files   []string
		lastSeq int64 = -1
		misses  int
	)
	// Pick up segments from an interrupted earlier run? Live windows move on,
	// so a recording always starts fresh.
	os.RemoveAll(r.dir)
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return false, err
	}
	// Start at the live edge: streams with a rewind window list hours of
	// earlier segments, which a recording that starts now shouldn't include.
	if n := len(pl.Segments); n > liveEdgeSegments {
		lastSeq = pl.Segments[n-liveEdgeSegments-1].Seq
	}
	for {
		for _, s := range pl.Segments {
			if s.Seq <= lastSeq {
				continue
			}
			f := filepath.Join(r.dir, fmt.Sprintf("%012d.seg", s.Seq))
			if err := r.segment(ctx, s, f); err != nil {
				if ctx.Err() != nil {
					break
				}
				if errors.Is(err, ErrDRM) {
					return false, err
				}
				// A segment that's gone already is skipped, not fatal.
				lastSeq = s.Seq
				continue
			}
			lastSeq = s.Seq
			done = append(done, s)
			files = append(files, f)
			r.j.Progress.LiveMillis.Add(int64(s.Duration * 1000))
			r.j.Progress.SegDone.Add(1)
		}
		if pl.Ended || ctx.Err() != nil {
			break
		}
		wait := time.Duration(pl.TargetDuration*500) * time.Millisecond
		if wait < time.Second {
			wait = time.Second
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		next, _, err := loadMedia(ctx, r.j, r.j.URL)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			if misses++; misses > 10 {
				break // the stream went away; keep what we have
			}
			continue
		}
		misses = 0
		pl = next
	}
	if discarded(r.j.Discard) {
		os.RemoveAll(r.dir)
		return false, context.Canceled
	}
	if len(files) == 0 {
		os.RemoveAll(r.dir)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, fmt.Errorf("the live stream sent nothing")
	}
	sort.SliceStable(done, func(a, b int) bool { return done[a].Seq < done[b].Seq })
	sort.Strings(files)
	return r.isFMP4, r.concat(done, files)
}

func discarded(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}
