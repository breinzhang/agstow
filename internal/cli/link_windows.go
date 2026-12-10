//go:build windows

package cli

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf16"
)

const (
	fsctlSetReparsePoint         = 0x000900A4
	ioReparseTagMountPoint       = 0xA0000003
	fileFlagOpenReparsePoint     = 0x00200000
	maxReparseDataBufferByteSize = 16 * 1024
)

func createLink(it LinkItem, opts Options) (string, error) {
	absSource, err := absoluteCleanPath(it.Source)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(absSource)
	if err != nil {
		return "", err
	}
	it.Source = absSource
	if st.IsDir() {
		if isWindowsUNCPath(it.Source) {
			return createSymlinkFallback(it, "junction", fmt.Errorf("NTFS junctions do not support UNC target %s", it.Source))
		}
		junctionErr := createJunction(it.Source, it.Target)
		if junctionErr == nil {
			return "junction", nil
		}
		return createSymlinkFallback(it, "junction", junctionErr)
	}
	hardlinkErr := os.Link(it.Source, it.Target)
	if hardlinkErr == nil {
		return "hardlink", nil
	}
	return createSymlinkFallback(it, "hardlink", hardlinkErr)
}

func isWindowsUNCPath(p string) bool {
	cleaned := filepath.Clean(p)
	upper := strings.ToUpper(cleaned)
	if strings.HasPrefix(upper, `\\?\UNC\`) {
		return true
	}
	return strings.HasPrefix(cleaned, `\\`) && !strings.HasPrefix(cleaned, `\\?\`)
}

func createJunction(source, target string) (retErr error) {
	absSource, err := filepath.Abs(source)
	if err != nil {
		return err
	}
	if isWindowsUNCPath(absSource) {
		return fmt.Errorf("NTFS junctions do not support UNC target %s", absSource)
	}
	buf, err := buildMountPointReparseBuffer(absSource)
	if err != nil {
		return err
	}
	if err := os.Mkdir(target, 0755); err != nil {
		return fmt.Errorf("create junction directory %s: %w", target, err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			if rmErr := os.Remove(target); rmErr != nil && !os.IsNotExist(rmErr) {
				retErr = errors.Join(retErr, fmt.Errorf("cleanup failed junction directory %s: %w", target, rmErr))
			}
		}
	}()

	targetPtr, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return fmt.Errorf("encode junction target %s: %w", target, err)
	}
	handle, err := syscall.CreateFile(
		targetPtr,
		syscall.GENERIC_WRITE,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_EXISTING,
		syscall.FILE_FLAG_BACKUP_SEMANTICS|fileFlagOpenReparsePoint,
		0,
	)
	if err != nil {
		return fmt.Errorf("open junction target %s: %w", target, err)
	}

	var bytesReturned uint32
	ioctlErr := syscall.DeviceIoControl(
		handle,
		fsctlSetReparsePoint,
		&buf[0],
		uint32(len(buf)),
		nil,
		0,
		&bytesReturned,
		nil,
	)
	closeErr := syscall.CloseHandle(handle)
	if ioctlErr != nil {
		return errors.Join(
			fmt.Errorf("set junction reparse point %s -> %s: %w", target, absSource, ioctlErr),
			closeErr,
		)
	}
	if closeErr != nil {
		return fmt.Errorf("close junction handle %s: %w", target, closeErr)
	}
	cleanup = false
	return nil
}

func buildMountPointReparseBuffer(absSource string) ([]byte, error) {
	cleaned := filepath.Clean(absSource)
	printName := strings.TrimPrefix(cleaned, `\\?\`)
	substituteName := `\??\` + printName

	subUTF16 := utf16.Encode([]rune(substituteName))
	printUTF16 := utf16.Encode([]rune(printName))

	subByteLen := len(subUTF16) * 2
	printByteLen := len(printUTF16) * 2
	pathBufferByteLen := subByteLen + 2 + printByteLen + 2
	reparseDataLen := 8 + pathBufferByteLen
	totalLen := 8 + reparseDataLen
	if totalLen > maxReparseDataBufferByteSize || reparseDataLen > 0xFFFF {
		return nil, fmt.Errorf("junction target path too long: %s", absSource)
	}

	buf := make([]byte, totalLen)
	binary.LittleEndian.PutUint32(buf[0:4], ioReparseTagMountPoint)
	binary.LittleEndian.PutUint16(buf[4:6], uint16(reparseDataLen))
	binary.LittleEndian.PutUint16(buf[6:8], 0)  // Reserved
	binary.LittleEndian.PutUint16(buf[8:10], 0) // SubstituteNameOffset
	binary.LittleEndian.PutUint16(buf[10:12], uint16(subByteLen))
	binary.LittleEndian.PutUint16(buf[12:14], uint16(subByteLen+2)) // PrintNameOffset
	binary.LittleEndian.PutUint16(buf[14:16], uint16(printByteLen))

	offset := 16
	for _, u := range subUTF16 {
		binary.LittleEndian.PutUint16(buf[offset:offset+2], u)
		offset += 2
	}
	offset += 2 // UTF-16 NUL terminator for SubstituteName
	for _, u := range printUTF16 {
		binary.LittleEndian.PutUint16(buf[offset:offset+2], u)
		offset += 2
	}
	// Trailing 2 bytes are already zeroed (UTF-16 NUL terminator for PrintName).
	return buf, nil
}

func createSymlinkFallback(it LinkItem, primaryKind string, primaryErr error) (string, error) {
	if err := os.Symlink(it.Source, it.Target); err != nil {
		return "", fmt.Errorf(
			"create link failed: %s -> %s: %s failed (%w); symlink fallback failed (%w)\nOn Windows symlink fallback requires Developer Mode or Administrator.",
			it.Target, it.Source, primaryKind, primaryErr, err,
		)
	}
	return "symlink", nil
}
