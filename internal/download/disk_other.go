//go:build !unix

package download

func checkDiskSpace(dir string, need int64) error { return nil }
