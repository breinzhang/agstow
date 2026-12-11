package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

const (
	skillGroupsStateLockFileName  = ".skill-groups.lock"
	globalConfigStateLockFileName = ".global-config.lock"
	projectStateLockFileName      = ".state.lock"
)

// atomicWriteFile writes data to a temporary file in the same directory as path,
// syncs and closes it, and atomically renames it into place. If path already
// exists, its existing permission bits are preserved; otherwise defaultPerm
// (defaulting to 0600) is applied.
func atomicWriteFile(path string, data []byte, defaultPerm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	perm := defaultPerm
	if perm == 0 {
		perm = 0600
	}
	if st, err := os.Lstat(path); err == nil {
		if !st.Mode().IsRegular() {
			return fmt.Errorf("refusing to overwrite non-regular state file %s (mode %s)", path, st.Mode())
		}
		if existingPerm := st.Mode().Perm(); existingPerm != 0 {
			perm = existingPerm
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil && runtime.GOOS != "windows" {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// withStateLock serializes read-modify-write operations on shared ~/.agstow
// state files across concurrent agstow processes.
//
// Lock ordering invariant: whenever both the global skill-groups lock and a
// per-project state lock are needed, ALWAYS acquire the global skill-groups
// lock BEFORE the per-project state lock.
func withStateLock(lockFileName string, fn func() error) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	stateDir := filepath.Join(home, configDirName)
	return withLockFile(filepath.Join(stateDir, lockFileName), fn)
}

// withProjectStateLock serializes read -> preflight -> mutate -> write cycles
// for a single project's managed config, lock files, and target links.
// Callers needing both the global skill-groups lock and this lock MUST acquire
// withStateLock(skillGroupsStateLockFileName, ...) first.
func withProjectStateLock(projectRoot string, fn func() error) error {
	dir, err := projectStateDir(projectRoot)
	if err != nil {
		return err
	}
	return withLockFile(filepath.Join(dir, projectStateLockFileName), fn)
}

func withProjectStateLockForHome(home, projectRoot string, fn func() error) error {
	dir, err := projectStateDirForHome(home, projectRoot)
	if err != nil {
		return err
	}
	return withLockFile(filepath.Join(dir, projectStateLockFileName), fn)
}

func withLockFile(lockPath string, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0755); err != nil {
		return err
	}
	return withLockFileInExistingDir(lockPath, fn)
}

func withLockFileInExistingDir(lockPath string, fn func() error) (retErr error) {
	file, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return fmt.Errorf("open state lock %s: %w", lockPath, err)
	}
	if err := lockStateFileBlocking(file); err != nil {
		_ = file.Close()
		return fmt.Errorf("acquire state lock %s: %w", lockPath, err)
	}
	defer func() {
		unlockErr := unlockRemoteSkillsFile(file)
		closeErr := file.Close()
		if retErr == nil {
			retErr = errors.Join(unlockErr, closeErr)
		}
	}()
	return fn()
}
