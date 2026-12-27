// Package download fetches media: many connections at once, resumable,
// and HLS (including live).
package download

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"downit/internal/netx"
)

// Progress is shared between a download and whoever reports on it.
type Progress struct {
	Downloaded atomic.Int64
	Total      atomic.Int64 // 0 when unknown
	SegDone    atomic.Int64
	SegTotal   atomic.Int64
	LiveMillis atomic.Int64
	Live       atomic.Bool
}

// Estimate returns bytes done and a best guess at the total (0 = unknown).
func (p *Progress) Estimate() (int64, int64) {
	done, total := p.Downloaded.Load(), p.Total.Load()
	if total == 0 {
		if sd, st := p.SegDone.Load(), p.SegTotal.Load(); sd > 0 && st > 0 {
			total = done * st / sd
		}
	}
	if total > 0 && done > total {
		total = done
	}
	return done, total
}

// Job is one file to fetch.
type Job struct {
	URL      string
	Headers  map[string]string
	Dest     string
	Client   *http.Client
	Limiter  *netx.Limiter
	Conns    int
	Progress *Progress
	Discard  <-chan struct{} // closed on a second Ctrl-C: drop a live recording
}

func (j *Job) request(ctx context.Context, u string, rng string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range j.Headers {
		req.Header.Set(k, v)
	}
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	resp, err := j.Client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		resp.Body.Close()
		return nil, &netx.StatusError{Code: resp.StatusCode, URL: u}
	}
	return resp, nil
}

type state struct {
	Size         int64  `json:"size"`
	Chunk        int64  `json:"chunk"`
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"lastModified,omitempty"`
	Done         []bool `json:"done"`
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// retry runs fn with backoff unless the error is permanent or ctx ends.
func retry(ctx context.Context, attempts int, fn func() error) error {
	var err error
	for i := 0; i < attempts; i++ {
		if err = fn(); err == nil || ctx.Err() != nil || netx.Permanent(err) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		d := time.Duration(1<<i) * 500 * time.Millisecond
		t := time.NewTimer(d)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		}
	}
	return err
}

// HTTP downloads j.URL to j.Dest. With range support it splits the file into
// chunks fetched over j.Conns connections and resumes from <dest>.part.
func HTTP(ctx context.Context, j *Job) error {
	if j.Conns < 1 {
		j.Conns = 1
	}
	part := j.Dest + ".part"
	statePath := part + ".json"

	var (
		size     int64
		ranged   bool
		etag     string
		lastMod  string
		fullResp *http.Response
	)
	err := retry(ctx, 4, func() error {
		resp, err := j.request(ctx, j.URL, "bytes=0-0")
		if err != nil {
			return err
		}
		size, ranged = resp.ContentLength, false
		etag = resp.Header.Get("ETag")
		lastMod = resp.Header.Get("Last-Modified")
		if resp.StatusCode == 206 {
			cr := resp.Header.Get("Content-Range")
			if i := strings.LastIndexByte(cr, '/'); i >= 0 {
				if n, err := strconv.ParseInt(cr[i+1:], 10, 64); err == nil {
					size, ranged = n, true
				}
			}
			resp.Body.Close()
			return nil
		}
		// Server ignored Range and sent the full response: reuse this stream directly.
		if resp.StatusCode == 200 {
			fullResp = resp
			return nil
		}
		resp.Body.Close()
		return nil
	})
	if err != nil {
		return err
	}
	if !ranged || size <= 0 {
		if fullResp != nil {
			if err := checkDiskSpace(filepath.Dir(j.Dest), fullResp.ContentLength); err != nil {
				fullResp.Body.Close()
				return err
			}
			err := streamResp(ctx, j, fullResp, part)
			if err == nil || ctx.Err() != nil || netx.Permanent(err) {
				return err
			}
		}
		return single(ctx, j, part)
	}
	j.Progress.Total.Store(size)

	var st *state
	if b, err := os.ReadFile(statePath); err == nil && fileExists(part) {
		var s state
		if json.Unmarshal(b, &s) == nil && s.Size == size && s.Chunk > 0 &&
			(etag == "" || s.ETag == "" || s.ETag == etag) &&
			(lastMod == "" || s.LastModified == "" || s.LastModified == lastMod) {
			st = &s
		}
	}
	if st == nil {
		if err := checkDiskSpace(filepath.Dir(j.Dest), size); err != nil {
			return err
		}
		chunk := size / int64(j.Conns*4)
		const lo, hi = 1 << 20, 8 << 20 // big ranges get throttled by some CDNs
		if chunk < lo {
			chunk = lo
		}
		if chunk > hi {
			chunk = hi
		}
		n := (size + chunk - 1) / chunk
		st = &state{Size: size, Chunk: chunk, ETag: etag, LastModified: lastMod, Done: make([]bool, n)}
		f, err := os.Create(part)
		if err != nil {
			return err
		}
		if err := f.Truncate(size); err != nil {
			f.Close()
			os.Remove(part)
			return err
		}
		f.Close()
		if b, err := json.Marshal(st); err == nil {
			_ = writeAtomic(statePath, b)
		}
	}
	f, err := os.OpenFile(part, os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	chunkRange := func(i int) (int64, int64) {
		start := int64(i) * st.Chunk
		end := start + st.Chunk - 1
		if end >= size {
			end = size - 1
		}
		return start, end
	}
	var todo []int
	var have int64
	for i, d := range st.Done {
		if d {
			s, e := chunkRange(i)
			have += e - s + 1
		} else {
			todo = append(todo, i)
		}
	}
	j.Progress.Downloaded.Store(have)

	var smu sync.Mutex
	saveState := func(i int) {
		smu.Lock()
		defer smu.Unlock()
		st.Done[i] = true
		if b, err := json.Marshal(st); err == nil {
			_ = writeAtomic(statePath, b)
		}
	}

	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	queue := make(chan int)
	var (
		wg       sync.WaitGroup
		errOnce  sync.Once
		firstErr error
	)
	workers := j.Conns
	if workers > len(todo) {
		workers = len(todo)
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range queue {
				start, end := chunkRange(i)
				err := retry(cctx, 6, func() error { return fetchRange(cctx, j, f, start, end) })
				if err != nil {
					errOnce.Do(func() { firstErr = err; cancel() })
					return
				}
				saveState(i)
			}
		}()
	}
feed:
	for _, i := range todo {
		select {
		case queue <- i:
		case <-cctx.Done():
			break feed
		}
	}
	close(queue)
	wg.Wait()
	if firstErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return firstErr
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := f.Sync(); err != nil {
		return err
	}
	f.Close()
	os.Remove(statePath)
	return os.Rename(part, j.Dest)
}

// counter adds what passes through to the progress and remembers how much.
type counter struct {
	w io.Writer
	p *Progress
	n int64
}

func (c *counter) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.n += int64(n)
	c.p.Downloaded.Add(int64(n))
	return n, err
}

func fetchRange(ctx context.Context, j *Job, f *os.File, start, end int64) error {
	resp, err := j.request(ctx, j.URL, fmt.Sprintf("bytes=%d-%d", start, end))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	want := end - start + 1
	if resp.StatusCode != 206 && !(resp.StatusCode == 200 && start == 0 && resp.ContentLength == want) {
		return fmt.Errorf("server ignored the byte range (HTTP %d)", resp.StatusCode)
	}
	c := &counter{w: io.NewOffsetWriter(f, start), p: j.Progress}
	_, err = io.Copy(c, io.LimitReader(j.Limiter.Reader(ctx, resp.Body), want))
	if err == nil && c.n != want {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		j.Progress.Downloaded.Add(-c.n)
	}
	return err
}

func streamResp(ctx context.Context, j *Job, resp *http.Response, part string) error {
	defer resp.Body.Close()
	j.Progress.Downloaded.Store(0)
	if resp.ContentLength > 0 {
		j.Progress.Total.Store(resp.ContentLength)
	}
	f, err := os.Create(part)
	if err != nil {
		return err
	}
	c := &counter{w: f, p: j.Progress}
	_, err = io.Copy(c, j.Limiter.Reader(ctx, resp.Body))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && resp.ContentLength > 0 && c.n != resp.ContentLength {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		return err
	}
	return os.Rename(part, j.Dest)
}

// single streams a file whose server doesn't take byte ranges.
func single(ctx context.Context, j *Job, part string) error {
	return retry(ctx, 4, func() error {
		resp, err := j.request(ctx, j.URL, "")
		if err != nil {
			return err
		}
		if err := checkDiskSpace(filepath.Dir(j.Dest), resp.ContentLength); err != nil {
			resp.Body.Close()
			return err
		}
		return streamResp(ctx, j, resp, part)
	})
}

// IsCanceled reports whether err comes from stopping.
func IsCanceled(err error) bool {
	return errors.Is(err, context.Canceled)
}
