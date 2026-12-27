package download

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

type segState struct {
	Sig       string `json:"sig"`
	Committed int    `json:"committed"`
	Offset    int64  `json:"offset"`
	InitDone  bool   `json:"initDone"`
}

// Segments downloads a pre-resolved list of media segments (e.g. from a DASH
// MPD manifest), optionally prefixed by an initialization segment, with
// concurrency, ordered sliding-window commits, and resume support.
func Segments(ctx context.Context, j *Job, initURL string, segURLs []string) error {
	if len(segURLs) == 0 {
		return fmt.Errorf("the stream has no segments")
	}
	if j.Conns < 1 {
		j.Conns = 1
	}
	r := &hlsRun{j: j, dir: j.Dest + ".part.d", keys: map[string][]byte{}, maps: map[string]string{}}
	part := j.Dest + ".part"
	statePath := j.Dest + ".seg.json"

	h := sha256.New()
	fmt.Fprintf(h, "%s|%d|%s|%s", initURL, len(segURLs), segURLs[0], segURLs[len(segURLs)-1])
	sig := hex.EncodeToString(h.Sum(nil))[:24]

	var st segState
	resumed := false
	if b, err := os.ReadFile(statePath); err == nil {
		if json.Unmarshal(b, &st) == nil && st.Sig == sig && st.Committed >= 0 && st.Committed <= len(segURLs) {
			if fi, err := os.Stat(part); err == nil && fi.Size() >= st.Offset {
				resumed = true
			}
		}
	}
	if !resumed {
		os.Remove(part)
		os.Remove(statePath)
		os.RemoveAll(r.dir)
		st = segState{Sig: sig}
	}
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return err
	}

	out, err := os.OpenFile(part, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	if err := out.Truncate(st.Offset); err != nil {
		out.Close()
		return err
	}
	if _, err := out.Seek(st.Offset, io.SeekStart); err != nil {
		out.Close()
		return err
	}

	if initURL != "" && !st.InitDone {
		b, err := r.fetch(ctx, initURL, nil)
		if err != nil {
			out.Close()
			return fmt.Errorf("fetching init segment: %w", err)
		}
		n, err := out.Write(b)
		if err != nil {
			out.Close()
			return err
		}
		st.Offset += int64(n)
		st.InitDone = true
		if jb, err := json.Marshal(&st); err == nil {
			_ = writeAtomic(statePath, jb)
		}
	}

	j.Progress.SegTotal.Store(int64(len(segURLs)))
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
		for completed[st.Committed] && st.Committed < len(segURLs) {
			idx := st.Committed
			sf := filepath.Join(r.dir, fmt.Sprintf("%06d.seg", idx))
			n, err := appendFileCount(out, sf)
			if err != nil {
				return err
			}
			_ = os.Remove(sf)
			st.Offset += n
			delete(completed, idx)
			st.Committed++
			wrote = true
		}
		if wrote {
			if jb, err := json.Marshal(&st); err == nil {
				_ = writeAtomic(statePath, jb)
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
	workers := j.Conns
	if todo := len(segURLs) - st.Committed; workers > todo {
		workers = todo
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range queue {
				sf := filepath.Join(r.dir, fmt.Sprintf("%06d.seg", i))
				if fi, err := os.Stat(sf); err == nil && fi.Size() > 0 {
					j.Progress.Downloaded.Add(fi.Size())
				} else {
					b, err := r.fetch(cctx, segURLs[i], nil)
					if err != nil {
						once.Do(func() { firstErr = err; cancel() })
						return
					}
					j.Progress.Downloaded.Add(int64(len(b)))
					if err := writeFile(sf, b); err != nil {
						once.Do(func() { firstErr = err; cancel() })
						return
					}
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
	for i := st.Committed; i < len(segURLs); i++ {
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
		return ctx.Err()
	}
	if firstErr != nil {
		out.Close()
		return firstErr
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Rename(part, j.Dest); err != nil {
		return err
	}
	os.Remove(statePath)
	os.RemoveAll(r.dir)
	return nil
}
