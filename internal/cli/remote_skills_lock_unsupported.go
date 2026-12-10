//go:build !windows && !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd

package cli

import (
	"errors"
	"os"
)

func tryLockRemoteSkillsFile(_ *os.File) error {
	return errors.New("OS advisory file locks are not supported on this platform")
}

func unlockRemoteSkillsFile(_ *os.File) error {
	return nil
}

func lockStateFileBlocking(_ *os.File) error {
	return errors.New("OS advisory file locks are not supported on this platform")
}
