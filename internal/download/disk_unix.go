//go:build unix

package download

import (
	"fmt"
	"syscall"
)

func checkDiskSpace(dir string, need int64) error {
	if need <= 0 {
		return nil
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return nil
	}
	avail := uint64(st.Bavail) * uint64(st.Bsize)
	if uint64(need) > avail {
		return fmt.Errorf("not enough disk space (need %d MB, available %d MB)", need>>20, avail>>20)
	}
	return nil
}
