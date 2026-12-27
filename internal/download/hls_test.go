package download

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestHLSRetriesMidStream403(t *testing.T) {
	var seg3Hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pl.m3u8":
			w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:5\n#EXTINF:5.0,\n/s1.ts\n#EXTINF:5.0,\n/s2.ts\n#EXTINF:5.0,\n/s3.ts\n#EXT-X-ENDLIST\n"))
		case "/s1.ts":
			w.Write([]byte("seg1-"))
		case "/s2.ts":
			w.Write([]byte("seg2-"))
		case "/s3.ts":
			if seg3Hits.Add(1) <= 2 {
				http.Error(w, "throttled", http.StatusForbidden)
				return
			}
			w.Write([]byte("seg3"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "out.ts")
	job := &Job{
		URL:      srv.URL + "/pl.m3u8",
		Dest:     dest,
		Client:   srv.Client(),
		Conns:    1,
		Progress: &Progress{},
	}
	fmp4, err := HLS(context.Background(), job)
	if err != nil {
		t.Fatalf("HLS failed: %v", err)
	}
	if fmp4 {
		t.Fatalf("expected TS, got fMP4")
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "seg1-seg2-seg3" {
		t.Fatalf("got %q, want seg1-seg2-seg3", string(got))
	}
}

func TestDecryptStrictPKCS7(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 16)
	iv := bytes.Repeat([]byte{0x01}, 16)
	plain := []byte("hello-hls!")
	pad := 16 - len(plain)%16
	padded := append(append([]byte(nil), plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	blk, _ := aes.NewCipher(key)
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(blk, iv).CryptBlocks(ct, padded)

	got, err := decrypt(append([]byte(nil), ct...), key, iv)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("valid decrypt failed: got=%q err=%v", got, err)
	}

	// Tamper with padding bytes so only last byte matches.
	bad := append([]byte(nil), padded...)
	bad[len(bad)-2] ^= 0xff
	cipher.NewCBCEncrypter(blk, iv).CryptBlocks(ct, bad)
	if _, err := decrypt(ct, key, iv); err == nil {
		t.Fatalf("expected invalid PKCS#7 padding to fail")
	}
}

func TestSegmentsDASHDownload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/init.mp4":
			w.Write([]byte("INIT:"))
		case "/s1.m4s":
			w.Write([]byte("A-"))
		case "/s2.m4s":
			w.Write([]byte("B"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "dash.mp4")
	job := &Job{Dest: dest, Client: srv.Client(), Conns: 2, Progress: &Progress{}}
	err := Segments(context.Background(), job, srv.URL+"/init.mp4", []string{srv.URL + "/s1.m4s", srv.URL + "/s2.m4s"})
	if err != nil {
		t.Fatalf("Segments failed: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "INIT:A-B" {
		t.Fatalf("got %q, want INIT:A-B", string(got))
	}
}
