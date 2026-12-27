package download

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

type hlsState struct {
	Sig       string `json:"sig"`
	Committed int    `json:"committed"`
	Offset    int64  `json:"offset"`
	IsFMP4    bool   `json:"fmp4"`
	LastMap   string `json:"lastMap,omitempty"`
}

func isThrottle403(err error) bool {
	var se *netx.StatusError
	return errors.As(err, &se) && !se.Challenge && (se.Code == 403 || se.Code == 429)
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
	h := sha256.Sum256([]byte(id))
	p := filepath.Join(r.dir, "init-"+hex.EncodeToString(h[:6])+".mp4")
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
	if fi, err := os.Stat(file); err == nil && fi.Size() > 0 {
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

// decrypt decrypts an AES-128-CBC segment and strips verified PKCS#7 padding.
func decrypt(b, key, iv []byte) ([]byte, error) {
	if len(b) == 0 || len(b)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("encrypted segment has a bad length")
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	cipher.NewCBCDecrypter(blk, iv).CryptBlocks(b, b)
	n := len(b)
	pad := int(b[n-1])
	if pad < 1 || pad > aes.BlockSize || pad > n {
		return nil, fmt.Errorf("encrypted segment has invalid padding")
	}
	for i := n - pad; i < n; i++ {
		if int(b[i]) != pad {
			return nil, fmt.Errorf("encrypted segment has invalid padding")
		}
	}
	return b[:n-pad], nil
}

func playlistSig(final string, segs []hls.Segment) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%d|", final, len(segs))
	if len(segs) > 0 {
		fmt.Fprintf(h, "%s|%s", segs[0].URL, segs[len(segs)-1].URL)
	}
	return hex.EncodeToString(h.Sum(nil))[:24]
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

	part := j.Dest + ".part"
	statePath := j.Dest + ".hls.json"
	sig := playlistSig(final, pl.Segments)

	var st hlsState
	resumed := false
	if b, err := os.ReadFile(statePath); err == nil {
		if json.Unmarshal(b, &st) == nil && st.Sig == sig && st.Committed >= 0 && st.Committed <= len(pl.Segments) {
			if fi, err := os.Stat(part); err == nil && fi.Size() >= st.Offset {
				resumed = true
			}
		}
	}
	if !resumed {
		os.Remove(part)
		os.Remove(statePath)
		os.RemoveAll(r.dir)
		if err := os.MkdirAll(r.dir, 0o755); err != nil {
			return false, err
		}
		st = hlsState{Sig: sig}
	}

	out, err := os.OpenFile(part, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return false, err
	}
	if err := out.Truncate(st.Offset); err != nil {
		out.Close()
		return false, err
	}
	if _, err := out.Seek(st.Offset, io.SeekStart); err != nil {
		out.Close()
		return false, err
	}
	r.isFMP4 = st.IsFMP4

	j.Progress.SegTotal.Store(int64(len(pl.Segments)))
	j.Progress.SegDone.Store(int64(st.Committed))
	j.Progress.Downloaded.Store(st.Offset)

	var (
		commitMu  sync.Mutex
		completed = map[int]bool{}
	)
	commitReady := func(i int) error {
		commitMu.Lock()
		defer commitMu.Unlock()
		completed[i] = true
		wrote := false
		for completed[st.Committed] && st.Committed < len(pl.Segments) {
			idx := st.Committed
			s := pl.Segments[idx]
			if id := mapID(s.Map); id != "" && id != st.LastMap {
				p, err := r.initFile(ctx, s.Map)
				if err != nil {
					return err
				}
				n, err := appendFileCount(out, p)
				if err != nil {
					return err
				}
				st.Offset += n
				st.LastMap = id
				st.IsFMP4 = true
			}
			segFile := r.segPath(idx)
			n, err := appendFileCount(out, segFile)
			if err != nil {
				return err
			}
			_ = os.Remove(segFile)
			st.Offset += n
			delete(completed, idx)
			st.Committed++
			wrote = true
		}
		if wrote {
			if b, err := json.Marshal(&st); err == nil {
				_ = writeAtomic(statePath, b)
			}
		}
		return nil
	}

	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	queue := make(chan int)
	var (
		wg       sync.WaitGroup
		once     sync.Once
		firstErr error
	)
	todoCount := len(pl.Segments) - st.Committed
	workers := j.Conns
	if workers > todoCount {
		workers = todoCount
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
				if err := commitReady(i); err != nil {
					once.Do(func() { firstErr = err; cancel() })
					return
				}
			}
		}()
	}
feed:
	for i := st.Committed; i < len(pl.Segments); i++ {
		select {
		case queue <- i:
		case <-cctx.Done():
			break feed
		}
	}
	close(queue)
	wg.Wait()
	if ctx.Err() != nil {
		out.Close()
		return false, ctx.Err()
	}
	if firstErr != nil {
		out.Close()
		return false, firstErr
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return false, err
	}
	if err := out.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(part, j.Dest); err != nil {
		return false, err
	}
	os.Remove(statePath)
	os.RemoveAll(r.dir)
	return r.isFMP4 || st.IsFMP4, nil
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

func appendFileCount(w io.Writer, p string) (int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return io.Copy(w, f)
}

// liveEdgeSegments is how many recent segments a recording starts with.
const liveEdgeSegments = 3

// live records new segments as they appear until the stream ends or ctx ends.
// Playlist polling runs asynchronously from segment downloads so a slow
// segment fetch does not cause playlist polling to drift behind the live edge.
func (r *hlsRun) live(ctx context.Context, pl *hls.Media) (bool, error) {
	r.j.Progress.Live.Store(true)
	os.RemoveAll(r.dir)
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return false, err
	}

	part := r.j.Dest + ".part"
	out, err := os.Create(part)
	if err != nil {
		os.RemoveAll(r.dir)
		return false, err
	}

	var lastSeq int64 = -1
	if n := len(pl.Segments); n > liveEdgeSegments {
		lastSeq = pl.Segments[n-liveEdgeSegments-1].Seq
	}

	segCh := make(chan hls.Segment, 32)
	pollCtx, cancelPoll := context.WithCancel(ctx)
	defer cancelPoll()

	var pollWG sync.WaitGroup
	pollWG.Add(1)
	go func() {
		defer pollWG.Done()
		defer close(segCh)
		cur := pl
		misses := 0
		for {
			for _, s := range cur.Segments {
				if s.Seq <= lastSeq {
					continue
				}
				lastSeq = s.Seq
				select {
				case segCh <- s:
				case <-pollCtx.Done():
					return
				}
			}
			if cur.Ended || pollCtx.Err() != nil {
				return
			}
			wait := time.Duration(cur.TargetDuration*500) * time.Millisecond
			if wait < time.Second {
				wait = time.Second
			}
			t := time.NewTimer(wait)
			select {
			case <-t.C:
			case <-pollCtx.Done():
				t.Stop()
				return
			}
			next, _, err := loadMedia(pollCtx, r.j, r.j.URL)
			if err != nil {
				if pollCtx.Err() != nil {
					return
				}
				if misses++; misses > 10 {
					return
				}
				continue
			}
			misses = 0
			cur = next
		}
	}()

	var (
		lastMap  string
		segCount int
		drmErr   error
	)
	for s := range segCh {
		if ctx.Err() != nil {
			break
		}
		f := filepath.Join(r.dir, fmt.Sprintf("%012d.seg", s.Seq))
		if err := r.segment(ctx, s, f); err != nil {
			if ctx.Err() != nil {
				break
			}
			if errors.Is(err, ErrDRM) {
				drmErr = err
				cancelPoll()
				break
			}
			continue
		}
		if id := mapID(s.Map); id != "" && id != lastMap {
			if p, err := r.initFile(ctx, s.Map); err == nil {
				_, _ = appendFileCount(out, p)
				lastMap = id
			}
		}
		if _, err := appendFileCount(out, f); err == nil {
			segCount++
			r.j.Progress.LiveMillis.Add(int64(s.Duration * 1000))
			r.j.Progress.SegDone.Add(1)
		}
		_ = os.Remove(f)
	}
	cancelPoll()
	// Drain segCh so poller exits cleanly.
	for range segCh {
	}
	pollWG.Wait()
	_ = out.Close()

	if drmErr != nil {
		os.Remove(part)
		os.RemoveAll(r.dir)
		return false, drmErr
	}
	if discarded(r.j.Discard) {
		os.Remove(part)
		os.RemoveAll(r.dir)
		return false, context.Canceled
	}
	if segCount == 0 {
		os.Remove(part)
		os.RemoveAll(r.dir)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, fmt.Errorf("the live stream sent nothing")
	}
	if err := os.Rename(part, r.j.Dest); err != nil {
		return false, err
	}
	os.RemoveAll(r.dir)
	return r.isFMP4, nil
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
