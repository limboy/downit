// Package download fetches media: many connections at once, resumable,
// HLS (including live), and yt-dlp for protocols it doesn't speak.
package download

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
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
	Size  int64  `json:"size"`
	Chunk int64  `json:"chunk"`
	Done  []bool `json:"done"`
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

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
		select {
		case <-time.After(d):
		case <-ctx.Done():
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

	var size int64
	ranged := false
	err := retry(ctx, 4, func() error {
		resp, err := j.request(ctx, j.URL, "bytes=0-0")
		if err != nil {
			return err
		}
		resp.Body.Close()
		size, ranged = resp.ContentLength, false
		if resp.StatusCode == 206 {
			cr := resp.Header.Get("Content-Range")
			if i := strings.LastIndexByte(cr, '/'); i >= 0 {
				if n, err := strconv.ParseInt(cr[i+1:], 10, 64); err == nil {
					size, ranged = n, true
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !ranged || size <= 0 {
		return single(ctx, j, part)
	}
	j.Progress.Total.Store(size)

	var st *state
	if b, err := os.ReadFile(statePath); err == nil && fileExists(part) {
		var s state
		if json.Unmarshal(b, &s) == nil && s.Size == size && s.Chunk > 0 {
			st = &s
		}
	}
	if st == nil {
		chunk := size / int64(j.Conns*4)
		const lo, hi = 1 << 20, 8 << 20 // big ranges get throttled by some CDNs
		if chunk < lo {
			chunk = lo
		}
		if chunk > hi {
			chunk = hi
		}
		n := (size + chunk - 1) / chunk
		st = &state{Size: size, Chunk: chunk, Done: make([]bool, n)}
		f, err := os.Create(part)
		if err != nil {
			return err
		}
		if err := f.Truncate(size); err != nil {
			f.Close()
			return err
		}
		f.Close()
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
			_ = os.WriteFile(statePath, b, 0o644)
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

// single streams a file whose server doesn't take byte ranges.
func single(ctx context.Context, j *Job, part string) error {
	return retry(ctx, 4, func() error {
		j.Progress.Downloaded.Store(0)
		resp, err := j.request(ctx, j.URL, "")
		if err != nil {
			return err
		}
		defer resp.Body.Close()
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
	})
}

// IsCanceled reports whether err comes from stopping.
func IsCanceled(err error) bool {
	return errors.Is(err, context.Canceled)
}
