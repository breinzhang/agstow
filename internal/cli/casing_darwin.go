//go:build darwin

package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

func darwinFgetpath(path string, extraFlags int) (string, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NONBLOCK|extraFlags, 0)
	if err != nil {
		return "", err
	}
	defer syscall.Close(fd)
	var buf [1024]byte
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), uintptr(syscall.F_GETPATH), uintptr(unsafe.Pointer(&buf[0])))
	if errno != 0 {
		return "", errno
	}
	if idx := bytes.IndexByte(buf[:], 0); idx >= 0 {
		return filepath.Clean(string(buf[:idx])), nil
	}
	return filepath.Clean(string(buf[:])), nil
}

func canonicalExistingDir(absDir string) string {
	target := filepath.Clean(absDir)
	if eval, err := filepath.EvalSymlinks(target); err == nil {
		target = filepath.Clean(eval)
	}
	if got, err := darwinFgetpath(target, syscall.O_DIRECTORY); err == nil && got != "" {
		return got
	}
	return target
}

func canonicalExistingLeaf(canonDir, base string) string {
	joined := filepath.Join(canonDir, base)
	st, err := os.Lstat(joined)
	if err != nil {
		return base
	}
	mode := st.Mode()
	// Never open non-regular/non-dir/non-symlink entries (FIFOs, sockets,
	// devices) via syscall.Open; fall back directly to directory listing.
	if !mode.IsRegular() && !st.IsDir() && mode&os.ModeSymlink == 0 {
		return resolveDirEntryCasing(canonDir, base)
	}
	if got, err := darwinFgetpath(joined, syscall.O_SYMLINK); err == nil && got != "" {
		if filepath.Clean(filepath.Dir(got)) == filepath.Clean(canonDir) && strings.EqualFold(filepath.Base(got), base) {
			return filepath.Base(got)
		}
	}
	return resolveDirEntryCasing(canonDir, base)
}
