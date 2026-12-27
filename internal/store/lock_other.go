//go:build !unix

package store

import (
	"errors"
	"os"
	"time"

	"downit/internal/config"
)

func flock(name string) (func(), error) {
	path := config.File(name + ".lock")
	deadline := time.Now().Add(10 * time.Second)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if fi, err := os.Stat(path); err == nil && time.Since(fi.ModTime()) > 30*time.Second {
			_ = os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			return nil, errors.New("timed out waiting for store lock")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
