package download

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestHTTPRangedDownloadAndResume(t *testing.T) {
	payload := bytes.Repeat([]byte("0123456789abcdef"), 128<<10) // 2 MiB
	etag := `"v1"`
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("ETag", etag)
		rng := r.Header.Get("Range")
		if !strings.HasPrefix(rng, "bytes=") {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.Write(payload)
			return
		}
		a, b, _ := strings.Cut(strings.TrimPrefix(rng, "bytes="), "-")
		start, _ := strconv.Atoi(a)
		end, _ := strconv.Atoi(b)
		if end >= len(payload) {
			end = len(payload) - 1
		}
		chunk := payload[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(chunk)))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(chunk)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "file.bin")
	job := &Job{URL: srv.URL + "/file.bin", Dest: dest, Client: srv.Client(), Conns: 4, Progress: &Progress{}}
	if err := HTTP(context.Background(), job); err != nil {
		t.Fatalf("HTTP ranged download failed: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch: got %d bytes, want %d", len(got), len(payload))
	}
}

func TestHTTP200FallbackReusesProbeResponse(t *testing.T) {
	payload := []byte("hello world without range support")
	var reqs atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs.Add(1)
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		w.Write(payload)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "single.bin")
	job := &Job{URL: srv.URL + "/single.bin", Dest: dest, Client: srv.Client(), Conns: 4, Progress: &Progress{}}
	if err := HTTP(context.Background(), job); err != nil {
		t.Fatalf("HTTP 200 fallback failed: %v", err)
	}
	if reqs.Load() != 1 {
		t.Fatalf("expected 1 request by reusing probe 200 stream, got %d", reqs.Load())
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("got %q, want %q", got, payload)
	}
}
