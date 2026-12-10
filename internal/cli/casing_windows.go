//go:build windows

package cli

import (
	"os"
	"path/filepath"
	"syscall"
)

func canonicalExistingDir(absDir string) string {
	if eval, err := filepath.EvalSymlinks(absDir); err == nil {
		return filepath.Clean(eval)
	}
	return filepath.Clean(absDir)
}

func canonicalExistingLeaf(canonDir, base string) string {
	joined := filepath.Join(canonDir, base)
	if _, err := os.Lstat(joined); err != nil {
		return base
	}
	ptr, err := syscall.UTF16PtrFromString(joined)
	if err != nil {
		return base
	}
	var data syscall.Win32finddata
	h, err := syscall.FindFirstFile(ptr, &data)
	if err != nil {
		return resolveDirEntryCasing(canonDir, base)
	}
	_ = syscall.FindClose(h)
	name := syscall.UTF16ToString(data.FileName[:])
	if name != "" && name != "." && name != ".." {
		return name
	}
	return base
}
